package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestDiskAuth(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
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
			f.raw("GET", "/api/disk", nil, nil, 200)
			f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"real"}`), auth, 403)
			continue
		}
		data, _ := f.raw("GET", "/api/disk", nil, auth, 200)
		var got struct{ Policy diskPolicy }
		must(t, json.Unmarshal(data, &got))
		if got.Policy != defaultDiskPolicy {
			t.Fatal(got)
		}
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"settings","policy":{"enabled":true}}`), auth, 400)
		for _, hours := range []int{0, 8761} {
			policy := defaultDiskPolicy
			policy.TempHours = hours
			b, err := json.Marshal(response{"mode": "settings", "policy": policy})
			must(t, err)
			f.raw("POST", "/api/disk", strings.NewReader(string(b)), auth, 400)
		}
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"dry"}`), auth, 200)
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"real"}`), auth, 409)
	}
}

func TestDiskResolvedIdleSettings(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
	auth := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example"}
	for _, test := range []struct {
		field string
		want  int
	}{
		{"", 24},
		{`,"resolved_idle_hours":0`, 24},
		{`,"resolved_idle_hours":1`, 1},
		{`,"resolved_idle_hours":8760`, 8760},
	} {
		policy := `{"idle_days":7,"retention_days":30,"warning_percent":10` + test.field + "}"
		f := setup(t, func(c *config.Config) {
			c.RequireSSO = true
			c.TrustedProxies = []string{"127.0.0.1/32"}
			c.ExpectedOrigin = "https://test.example"
			must(t, os.WriteFile(filepath.Join(c.DataDir, "janitor.json"), []byte(policy), 0600))
		}, "")
		eq(t, f.s.disk.policy.Idle, 7)
		eq(t, f.s.disk.policy.ResolvedIdleHours, test.want)
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"settings","policy":`+policy+"}"), auth, 200)
		body, err := os.ReadFile(filepath.Join(f.cfg.DataDir, "janitor.json"))
		must(t, err)
		var saved diskPolicy
		must(t, json.Unmarshal(body, &saved))
		eq(t, saved.ResolvedIdleHours, test.want)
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
	policy.ResolvedIdleHours = -1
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
	if len(lines) != 4 {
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
	bundle := filepath.Join(root, p.ID, "thr_fixture.bundle")
	must(t, os.WriteFile(bundle, nil, 0600))
	must(t, os.Chtimes(bundle, old, old))
	must(t, os.Symlink(bundle, filepath.Join(root, p.ID, "thr_link.bundle")))
	other := filepath.Join(root, p.ID, "thr_fresh.tar.zst")
	must(t, os.WriteFile(other, nil, 0600))
	must(t, os.Symlink(other, filepath.Join(root, p.ID, "thr_link.tar.zst")))
	if n, failed := expireArchives(t.Context(), root, now.AddDate(0, 0, -30)); n != 2 || failed {
		t.Fatal(n, failed)
	}
	if _, err = os.Stat(bundle); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = os.Lstat(filepath.Join(root, p.ID, "thr_link.bundle")); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(filepath.Join(root, "manifest.jsonl"))
	must(t, err)
	if !strings.Contains(string(b), bundle) || strings.Count(string(b), `"reason":"expired"`) != 2 {
		t.Fatal("archive expiry missing from manifest")
	}
	if _, err = os.Stat(entry.Archive); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = os.Stat(other); err != nil {
		t.Fatal(err)
	}
}

func ageTree(t *testing.T, dir string) {
	t.Helper()
	old := time.Now().Add(-4 * 24 * time.Hour)
	must(t, filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return err
		}
		return os.Chtimes(path, old, old)
	}))
}

func TestDiskTicker(t *testing.T) {
	setFixtureGitIdentity(t)
	f := setup(t, nil, "")
	repo := t.TempDir()
	must(t, f.wm.InitGitRepo(repo))
	p, _, err := f.store.CreateProject(model.Project{Name: "Synthetic", WorkspacePath: repo})
	must(t, err)
	root := filepath.Join(f.cfg.WorktreesDir, p.ID)
	checkout := func(id string) string {
		dir, _, _, err := f.wm.CreateWorktree(repo, root, id, "Synthetic")
		must(t, err)
		ageTree(t, dir)
		return dir
	}
	orphan := checkout("thr_orphan")
	branch := f.wm.GetCurrentBranch(orphan)
	busy := checkout("thr_open")
	file, err := os.Open(filepath.Join(busy, ".git"))
	must(t, err)
	defer file.Close()
	recent := checkout("thr_recent")
	must(t, os.Chtimes(filepath.Join(recent, ".git"), time.Now(), time.Now()))
	local := checkout("thr_local")
	must(t, os.WriteFile(filepath.Join(local, "sample"), []byte("one"), 0600))
	must(t, exec.Command("git", "-C", local, "add", "sample").Run())
	must(t, exec.Command("git", "-C", local, "commit", "-m", "Synthetic").Run())
	ageTree(t, local)
	stale := filepath.Join(f.cfg.TempDir(), "sample")
	must(t, os.WriteFile(stale, []byte("old"), 0600))
	ageTree(t, stale)

	// Start disabled, then signal the same event as the hourly timer.
	d := &f.s.disk
	ticks := make(chan time.Time, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.s.monitorDisk(ctx, ticks) }()
	defer func() { cancel(); <-done }()
	wait := func(real bool) (*diskSnapshot, *diskRun) {
		t.Helper()
		deadline := time.After(30 * time.Second)
		for {
			d.mu.Lock()
			snap, run := d.snapshot, d.last
			d.mu.Unlock()
			if snap != nil && (!real || run != nil) {
				return snap, run
			}
			select {
			case <-deadline:
				t.Fatal("monitor did not finish")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	snap, _ := wait(false)
	if snap.Sizes["tmp"] != 3 || snap.Temp.Eligible != 1 || len(snap.Rows) != 4 {
		t.Fatalf("preview %+v", snap)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.policy.Enabled = true
	d.mu.Unlock()
	ticks <- time.Now()
	snap, run := wait(true)
	if run.Failed || run.Temp.Removed != 1 || run.Removed != 1 || run.Orphans != 4 || run.Skipped != 3 || run.Reasons["local"] != 1 || run.Reasons["recent"] != 1 || run.Reasons["busy"] != 1 || snap.Sizes["tmp"] != 0 {
		t.Fatalf("run %+v rows %+v", run, snap.Rows)
	}
	for _, path := range []string{orphan, stale} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal(path, err)
		}
	}
	for _, path := range []string{local, busy, recent, filepath.Join(f.cfg.DataDir, "archive", p.ID, "thr_orphan.tar.zst")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	must(t, exec.Command("git", "-C", repo, "show-ref", "--verify", "refs/heads/"+branch).Run())
	out, err := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
	must(t, err)
	if strings.Contains(string(out), orphan) {
		t.Fatal("orphan registration survived cleanup")
	}
}

func TestDiskTempSafety(t *testing.T) {
	f := setup(t, nil, "")
	system := t.TempDir()
	t.Setenv("TMPDIR", system)
	dir := f.cfg.TempDir()
	info, err := os.Stat(dir)
	must(t, err)
	if info.Mode().Perm() != 0700 {
		t.Fatal(info.Mode())
	}
	write := func(path string) string {
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, []byte("data"), 0600))
		return path
	}
	stale := write(filepath.Join(dir, "stale"))
	locked := write(filepath.Join(dir, "job", ".lock"))
	working := write(filepath.Join(dir, "busy"))
	open, err := os.Open(working)
	must(t, err)
	defer open.Close()
	fresh := write(filepath.Join(dir, "recent", "new"))
	link := filepath.Join(dir, "link")
	must(t, os.Symlink(stale, link))
	oldSystem := write(filepath.Join(system, "terrace-old", "sample"))
	other := write(filepath.Join(system, "other", "sample"))
	kept := write(filepath.Join(system, "terrace-exec-kept", "sample"))
	mixed := write(filepath.Join(system, "terrace-mixed", "sample"))
	must(t, os.Symlink(other, filepath.Join(filepath.Dir(mixed), "link")))
	ageTree(t, system)
	ageTree(t, dir)
	must(t, os.Chtimes(fresh, time.Now(), time.Now()))
	root, err := os.OpenRoot(system)
	must(t, err)
	defer root.Close()
	if items, _ := tempInventory(t.Context(), root, "terrace-old", time.Now(), true, uint32(os.Getuid())+1); len(items) != 0 {
		t.Fatal("accepted a directory owned by another UID")
	}
	p := defaultDiskPolicy
	p.TempEnabled = false
	_, run := f.s.scanDisk(t.Context(), p, true)
	if run.Temp.Removed != 0 {
		t.Fatal(run)
	}
	p.TempEnabled = true
	snap, run := f.s.scanDisk(t.Context(), p, false)
	if snap.Temp.Eligible != 1 || run.Temp.Removed != 0 || snap.Temp.Bytes != 4 {
		t.Fatal(run)
	}
	p.SystemTemp = true
	// A writable shared directory requires the sticky bit, as on /tmp.
	must(t, os.Chmod(system, 0770))
	if sweepTemp(t.Context(), system, true, time.Now(), false, activePaths{}, &tempSweep{}) {
		t.Fatal("accepted a shared temporary directory without the sticky bit")
	}
	must(t, os.Chmod(system, os.ModeSticky|0770))
	_, run = f.s.scanDisk(t.Context(), p, true)
	if run.Failed || run.Temp.Removed != 2 || run.Temp.RemovedBytes != 8 {
		t.Fatal(run)
	}
	for _, path := range []string{stale, oldSystem} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal(path, err)
		}
	}
	for _, path := range []string{working, locked, link, fresh, other, kept, mixed} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(f.cfg.DataDir, "archive", "manifest.jsonl"))
	must(t, err)
	var record manifestRow
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	must(t, json.Unmarshal([]byte(lines[len(lines)-1]), &record))
	if record.Reason != "tmp_sweep" || record.Temp == nil || record.Temp.RemovedBytes != 8 {
		t.Fatal(record)
	}
}

func TestDiskResolvedGraceAndLocalBundle(t *testing.T) {
	setFixtureGitIdentity(t)
	f := setup(t, nil, "")
	repo := t.TempDir()
	must(t, f.wm.InitGitRepo(repo))
	must(t, os.WriteFile(filepath.Join(repo, ".git/info/exclude"), []byte(".env\nout.log\n"), 0600))
	must(t, os.WriteFile(filepath.Join(repo, ".env"), []byte("fixture"), 0600))
	p, _, err := f.store.CreateProject(model.Project{Name: "Local", WorkspacePath: repo, WorktreeCopyPaths: []string{".env"}})
	must(t, err)
	root := filepath.Join(f.cfg.WorktreesDir, p.ID)
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer conn.Close()
	create := func(id, status string, age time.Duration) string {
		dir, branch, base, err := f.wm.CreateWorktree(repo, root, id, id)
		must(t, err)
		must(t, f.wm.PrepareWorktree(repo, dir, branch, p.WorktreeCopyPaths, "", p.ExecPolicy))
		reviewCommit(t, dir, "worker.txt", id)
		must(t, os.WriteFile(filepath.Join(dir, "out.log"), []byte("output"), 0600))
		_, err = f.store.CreateThread(model.Thread{ID: id, ProjectID: p.ID, Workdir: dir, WorkspaceMode: "worktree", Status: status, BranchName: branch, BaseBranch: base})
		must(t, err)
		_, err = conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", time.Now().Add(-age).UTC().Format(time.RFC3339Nano), id)
		must(t, err)
		return dir
	}
	dir := create("thr_resolved", "resolved", 25*time.Hour)
	branch := f.wm.GetCurrentBranch(dir)
	tip := gitReviewTest(t, dir, "rev-parse", "HEAD")
	create("thr_recent", "resolved", 23*time.Hour)
	create("thr_done", "done", 25*time.Hour)
	create("thr_old", "done", 73*time.Hour)
	policy := defaultDiskPolicy
	policy.TempEnabled = false
	archive := filepath.Join(f.cfg.DataDir, "archive")
	preview, dry := f.s.scanDisk(t.Context(), policy, false)
	if dry.Eligible != 1 || dry.Reasons["recent"] != 2 || dry.Reasons["local"] != 1 || dry.Failed {
		t.Fatalf("%+v %+v", dry, preview.Rows)
	}
	if _, err := os.Lstat(archive); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	policy.ResolvedIdleHours = 48
	_, dry = f.s.scanDisk(t.Context(), policy, false)
	if dry.Eligible != 0 || dry.Reasons["recent"] != 3 || dry.Reasons["local"] != 1 {
		t.Fatal(dry)
	}
	policy.ResolvedIdleHours = 24
	_, run := f.s.scanDisk(t.Context(), policy, true)
	if run.Removed != 1 || run.Failed || run.Reasons["local"] != 1 || run.Reasons["recent"] != 2 {
		t.Fatal(run)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	bundle := filepath.Join(archive, p.ID, "thr_resolved.bundle")
	gitReviewTest(t, repo, "bundle", "verify", bundle)
	eq(t, gitReviewTest(t, repo, "rev-parse", "refs/heads/"+branch), tip)
	if _, err := os.Stat(filepath.Join(archive, p.ID, "thr_resolved.tar.zst")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(archive, "manifest.jsonl"))
	must(t, err)
	if strings.Count(string(data), bundle) != 2 {
		t.Fatal("bundle missing from prepared or removed entry")
	}
	for _, id := range []string{"thr_done", "thr_old", "thr_recent"} {
		if _, err := os.Stat(filepath.Join(root, id)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDiskReconcileMissingCheckouts(t *testing.T) {
	setFixtureGitIdentity(t)
	f := setup(t, nil, "")
	repo := t.TempDir()
	must(t, f.wm.InitGitRepo(repo))
	p, _, err := f.store.CreateProject(model.Project{Name: "Missing", WorkspacePath: repo})
	must(t, err)
	root := filepath.Join(f.cfg.WorktreesDir, p.ID)
	create := func(id, status string) *model.Thread {
		dir, branch, base, err := f.wm.CreateWorktree(repo, root, id, id)
		must(t, err)
		thread, err := f.store.CreateThread(model.Thread{ID: id, ProjectID: p.ID, Workdir: dir, WorkspaceMode: "worktree", Status: status, BranchName: branch, BaseBranch: base})
		must(t, err)
		return thread
	}
	gone := create("thr_gone", "resolved")
	registered := create("thr_registered", "resolved")
	done := create("thr_done", "done")
	gitReviewTest(t, repo, "worktree", "remove", gone.GitDir())
	gitReviewTest(t, repo, "worktree", "remove", done.GitDir())
	must(t, os.Rename(registered.GitDir(), filepath.Join(t.TempDir(), "moved")))
	check := func(thread *model.Thread, cleaned bool) {
		t.Helper()
		got, err := f.store.GetThread(thread.ID)
		must(t, err)
		eq(t, got.WorktreeCleaned, cleaned)
		eq(t, got.UpdatedAt, thread.UpdatedAt)
	}
	policy := defaultDiskPolicy
	policy.TempEnabled = false
	f.s.scanDisk(t.Context(), policy, false)
	check(gone, false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f.s.scanDisk(ctx, policy, true)
	check(gone, false)
	_, run := f.s.scanDisk(t.Context(), policy, true)
	if run.Failed || run.Reconciled != 1 || run.Removed != 0 {
		t.Fatal(run)
	}
	check(gone, true)
	check(registered, false)
	check(done, false)
	at := run.At
	_, run = f.s.scanDisk(t.Context(), policy, true)
	eq(t, run.Reconciled, 0)
	data, err := os.ReadFile(filepath.Join(f.cfg.DataDir, "archive", "manifest.jsonl"))
	must(t, err)
	// The retry must not append a second record.
	var entry manifestRow
	must(t, json.Unmarshal(data, &entry))
	if entry.Reason != "reconciled" || entry.Project != p.ID || entry.Thread != gone.ID || entry.Status != "resolved" ||
		entry.Path != gone.GitDir() || !entry.At.Equal(at) || entry.Archive != "" || entry.Bundle != "" || entry.Title != "" {
		t.Fatal(entry)
	}
}
