package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func localFixture(t *testing.T) (*connection, *Job, *localTurn) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	manager, err := runner.New(dir, "", "test", Lease)
	if err != nil {
		t.Fatal(err)
	}
	turn := testLocalTurn(t, manager)
	worker := model.Thread{ID: "worker", ProjectID: "project", WorkspaceMode: "shared", Workdir: t.TempDir(), Repo: "repo"}
	path := filepath.Join(worker.Workdir, "file")
	if err := os.WriteFile(path, []byte("attachment"), 0600); err != nil {
		t.Fatal(err)
	}
	files := []model.Attachment{{ID: "file", ProjectID: worker.ProjectID, FilePath: path, Filename: "file.txt"}}
	job, err := Prepare(ctx, "device", turn.offer.TurnID, worker, files)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(job.Close)
	session := &Session{Mode: "runner", ready: true, ctx: ctx, pong: time.Now(), token: "test"}
	server := &Server{hooks: readOnlyGitHooks{job: job}, sessions: map[string]*Session{"device": session}}
	tls := httptest.NewTLSServer(http.HandlerFunc(server.bulk))
	t.Cleanup(tls.Close)
	c := &client{Identity: Identity{ID: "device"}, RunOptions: RunOptions{Dir: dir}, endpoint: endpoint{url: tls.URL, client: tls.Client()}, calls: make(chan localCall, 1)}
	s := &connection{client: c, ctx: ctx, welcome: incoming{Token: "test"}}
	c.active.Store(s)
	turn.offer.Thread, turn.offer.Project, turn.offer.MCP = worker.ID, worker.ProjectID, "token"
	turn.offer.Workspace, turn.offer.Attachments = job.Workspace, job.Attachments
	turn.offer.Workspace.ProjectName = "projectName"
	turn.offer.Workspace.Repo = "repoID"
	turn.offer.System, turn.offer.Prompt = "{{workspace}} {{workdir}}", "{{attachment:file}}"
	return s, job, turn
}

func TestLocalWorkspace(t *testing.T) {
	s, j, turn := localFixture(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	marker := filepath.Join(bin, "called")
	t.Setenv("MARKER", marker)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho git >\"$MARKER\"\nexit 1"), 0700); err != nil {
		t.Fatal(err)
	}
	check := func(root string) {
		t.Helper()
		req, err := s.checkout(t.Context(), turn)
		if err != nil {
			t.Fatal(err)
		}
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, turn.offer.Workspace.Subdir)
		if req.SystemContext != root+" "+dir || req.Workdir != dir || turn.root != root || turn.dir != dir || req.Prompt != filepath.Join(s.attachmentDir(turn.offer.TurnID), "file") {
			t.Fatal("wrong workspace or attachment paths")
		}
		if data, err := os.ReadFile(req.Prompt); err != nil || string(data) != "attachment" {
			t.Fatal("missing attachment")
		}
		if snap, err := s.publish(t.Context(), turn.offer); err != nil || snap != (Snapshot{}) {
			t.Fatal("local publish failed")
		}
	}
	check(filepath.Join(s.Dir, "workspaces", "worker"))
	resp, err := s.bulk(t.Context(), turn.offer.TurnID, "GET", "git/info/refs?service=git-upload-pack", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatal("local job exposed Git endpoints")
	}
	s.DefaultWorkdir = t.TempDir()
	check(s.DefaultWorkdir)
	s.Workspaces = map[string]string{}
	for _, key := range []string{"repo", "repoID", "projectName", "project"} {
		s.Workspaces[key] = t.TempDir()
		check(s.Workspaces[key])
	}
	base := s.Workspaces["project"]
	if err := os.Mkdir(filepath.Join(base, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	turn.offer.Workspace.Subdir = "sub"
	check(base)
	if err := os.Symlink(t.TempDir(), filepath.Join(base, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"escape", "../outside", "/tmp", "missing"} {
		turn.offer.Workspace.Subdir = path
		if _, err := s.checkout(t.Context(), turn); err == nil {
			t.Fatalf("accepted %s", path)
		}
	}
	turn.offer.Workspace.Subdir = "."
	missing := filepath.Join(base, "absent")
	s.Workspaces["project"] = missing
	if _, err := s.checkout(t.Context(), turn); err == nil {
		t.Fatal("created a mapped path")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("created arbitrary directory")
	}
	restored := Restore(t.Context(), model.Thread{}, j.Workspace, nil, nil)
	if restored.Mode != "local" || restored.Finish(nil) != "synced" || j.Finish(&Snapshot{Dirty: true}) != "synced" {
		t.Fatal("local job required reconciliation")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("unexpected git command")
	}
}

func TestRunnerLocalHubEvidence(t *testing.T) {
	s, j, turn := localFixture(t)
	if _, err := s.checkout(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(turn.files.ControlPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(turn.files.SpoolPath(), []byte("{\"seq\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(turn.dir, "example.txt")
	if err := os.WriteFile(path, []byte("evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	server, peer := net.Pipe()
	defer peer.Close()
	go s.localHub(turn, server)
	if err := json.NewEncoder(peer).Encode(message{"token": "token", "tool": "project_library_promote_file", "args": message{"path": "example.txt"}, "evidence_upload_id": "forged"}); err != nil {
		t.Fatal(err)
	}
	select {
	case call := <-s.calls:
		id := call.frame.EvidenceUploadID
		name, data, err := j.TakeEvidence(id)
		if err != nil || name != "example.txt" || string(data) != "evidence" {
			t.Fatalf("bad upload: %v", err)
		}
		if _, _, err := j.TakeEvidence(id); err == nil {
			t.Fatal("reused upload")
		}
		call.respond(message{"ok": true})
	case <-time.After(5 * time.Second):
		t.Fatal("hub did not send upload")
	}
	var reply message
	if err := json.NewDecoder(peer).Decode(&reply); err != nil || reply["ok"] != true {
		t.Fatal("missing response")
	}
	if err := os.Symlink(path, filepath.Join(turn.dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(turn.dir, filepath.Join(turn.dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(turn.dir, ".env.txt"), []byte("value"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"link.txt", "link/example.txt", "../example.txt", filepath.Join(t.TempDir(), "outside"), ".env.txt", ""} {
		args, _ := json.Marshal(message{"path": bad})
		if _, err := s.uploadFile(turn, args); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	s.endpoint.client = &http.Client{Transport: attachmentTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"upload_id":"forged","sha256":"wrong","size_bytes":8}`))}, nil
	})}
	if _, err := s.uploadFile(turn, []byte(`{"path":"example.txt"}`)); err == nil {
		t.Fatal("accepted wrong receipt hash")
	}
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.uploadFile(turn, []byte(`{"path":"example.txt"}`)); err == nil {
		t.Fatal("accepted executable")
	}
}

func TestEvidenceLimitsAndCleanup(t *testing.T) {
	for _, end := range []string{"cancel", "finish", "close"} {
		t.Run(end, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			j := Restore(ctx, model.Thread{}, Workspace{Mode: "local"}, nil, nil)
			defer j.Close()
			post := func(name, hash string, status int) {
				t.Helper()
				r := httptest.NewRequest("POST", "/evidence", strings.NewReader("x"))
				r.Header.Set("X-Terrace-Evidence-Name", name)
				r.Header.Set("X-Terrace-Evidence-SHA256", hash)
				w := httptest.NewRecorder()
				j.uploadEvidence(ctx, w, r)
				if w.Code != status {
					t.Fatalf("got %d, want %d", w.Code, status)
				}
			}
			hash := fmt.Sprintf("%x", sha256.Sum256([]byte("x")))
			for _, name := range []string{"", "..", "../x", "a\tb", "secret.key"} {
				post(name, hash, 400)
			}
			post("x.txt", "bad", 400)
			post("x.txt", strings.Repeat("0", 64), 409)
			post("x.txt", hash, 200)
			dir := j.evidence.dir
			if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
				t.Fatal("staging permissions")
			}
			for id := range j.evidence.names {
				if info, err := os.Stat(filepath.Join(dir, id)); err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("file permissions")
				}
			}
			j.evidence.total = 64 << 20
			post("x.txt", hash, 413)
			j.evidence.count = 16
			post("x.txt", hash, 429)
			switch end {
			case "finish":
				j.Finish(nil)
			case "close":
				j.Close()
			default:
				cancel()
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				if _, err := os.Stat(dir); os.IsNotExist(err) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("staged file survived job")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}
