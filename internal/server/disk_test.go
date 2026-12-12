package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestDiskAuth(t *testing.T) {
	auth := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example"}
	for _, sso := range []bool{false, true} {
		f := setup(t, func(c *config.Config) {
			c.RequireSSO = sso
			c.TrustedProxies = []string{"127.0.0.1/32"}
			c.ExpectedOrigin = "https://test.example"
		}, "")
		for _, mode := range []string{"real", "dry", "settings"} {
			f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"`+mode+`"}`), nil, 403)
		}
		if !sso {
			f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"real"}`), auth, 403)
			continue
		}
		data, _ := f.raw("GET", "/api/disk", nil, auth, 200)
		var got struct{ Policy diskPolicy }
		must(t, json.Unmarshal(data, &got))
		if got.Policy != (diskPolicy{false, 3, 30, 10}) {
			t.Fatal(got)
		}
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"settings","policy":{"enabled":true}}`), auth, 400)
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"dry"}`), auth, 200)
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"real"}`), auth, 409)
	}
}

func TestDiskLifecycle(t *testing.T) {
	setFixtureGitIdentity(t)
	f := setup(t, nil, "")
	repo := t.TempDir()
	must(t, f.wm.InitGitRepo(repo))
	p, _, err := f.store.CreateProject(model.Project{Name: "Synthetic", WorkspacePath: repo})
	must(t, err)
	dir, branch, base, err := f.wm.CreateWorktree(repo, filepath.Join(f.cfg.WorktreesDir, p.ID), "thr_fixture", "Sample")
	must(t, err)
	thread, err := f.store.CreateThread(model.Thread{ID: "thr_fixture", ProjectID: p.ID, Workdir: dir, WorkspaceMode: "worktree", Status: "resolved", BranchName: branch, BaseBranch: base})
	must(t, err)
	root := filepath.Join(f.cfg.DataDir, "archive")
	policy := f.s.disk.policy
	// Use a future cutoff without waiting for the idle interval.
	policy.Idle = -1
	snap, preview := f.s.scanDisk(t.Context(), policy, false)
	if preview.Eligible != 1 {
		t.Fatalf("%+v %+v", preview, snap.Rows)
	}
	if _, err = os.Stat(root); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	_, run := f.s.scanDisk(t.Context(), policy, true)
	if run.Removed != 1 || run.Failed {
		t.Fatal(run)
	}
	fresh, err := f.store.GetThread(thread.ID)
	must(t, err)
	if !fresh.WorktreeCleaned {
		t.Fatal("missing cleanup flag")
	}
	b, err := os.ReadFile(filepath.Join(root, "manifest.jsonl"))
	must(t, err)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatal(len(lines))
	}
	var entry manifestRow
	must(t, json.Unmarshal([]byte(lines[1]), &entry))
	if entry.Reason != "removed" || entry.Path != dir || entry.Bytes == 0 || entry.Archive != filepath.Join(root, p.ID, "thr_fixture.tar.zst") {
		t.Fatal(entry)
	}
	now := time.Now()
	old := now.AddDate(0, 0, -31)
	must(t, os.Chtimes(entry.Archive, old, old))
	other := filepath.Join(root, p.ID, "thr_fresh.tar.zst")
	must(t, os.WriteFile(other, nil, 0600))
	must(t, os.Symlink(other, filepath.Join(root, p.ID, "thr_link.tar.zst")))
	if n, failed := expireArchives(t.Context(), root, now.AddDate(0, 0, -30)); n != 1 || failed {
		t.Fatal(n, failed)
	}
	if _, err = os.Stat(entry.Archive); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = os.Stat(other); err != nil {
		t.Fatal(err)
	}
}
