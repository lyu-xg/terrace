package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func TestRunnerSubmit(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(err)
	ctx := t.Context()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(ctx, dir, args...)
		must(err)
		return out
	}
	write := func(path, data string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(path), 0700))
		must(os.WriteFile(path, []byte(data), 0700))
	}
	manager, err := runner.New(dir, "", "test", time.Minute)
	must(err)
	id, err := manager.Allocate()
	must(err)
	files, err := manager.Turn(id)
	must(err)
	lease, err := files.OpenLease()
	must(err)
	defer lease.Close()
	const token = "fixture"
	var calls, denyAt atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.URL.Path != "/"+id+"/submit-check" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["token"] != token {
			t.Error("unexpected assignment check")
			w.WriteHeader(403)
			return
		}
		if calls.Add(1) == denyAt.Load() {
			w.WriteHeader(409)
		}
	}))
	defer server.Close()
	repo := filepath.Join(dir, "seed")
	cache := filepath.Join(dir, "repos", "worker.git")
	root := filepath.Join(dir, "worktrees", "worker")
	run(dir, "init", "-b", "main", repo)
	write(filepath.Join(repo, ".gitignore"), "ignored\n")
	write(filepath.Join(repo, "old", "remove"), "old")
	write(filepath.Join(repo, "edit"), "before")
	run(repo, "add", ".gitignore", "old/remove", "edit")
	run(repo, "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
	base := run(repo, "rev-parse", "HEAD")
	run(dir, "clone", "--bare", repo, cache)
	run(cache, "worktree", "add", "-b", "worker", root, base)
	o := &offer{ID: id, Base: base, Branch: "worker", Request: model.TurnRequest{ThreadID: "worker", Role: "worker", MCPToken: token}}
	s := &submission{client: &client{dir, server.URL + "/", server.Client()}, offer: o, root: root, head: base, files: files}
	write(filepath.Join(root, "edit"), "after")
	write(filepath.Join(root, "extra"), "unrelated")
	write(filepath.Join(root, "new file"), "fixture")
	write(filepath.Join(root, "ignored"), "private")
	write(filepath.Join(root, ".env.local"), "fixture")
	write(filepath.Join(root, "example.key"), "fixture")
	write(filepath.Join(root, "fixture"), "-----BEGIN TEST PRIVATE KEY-----")
	write(filepath.Join(root, "nested", ".git", "config"), "")
	write(filepath.Join(root, "nested", "text"), "fixture")
	must(os.Remove(filepath.Join(root, "old", "remove")))
	must(os.Remove(filepath.Join(root, "old")))
	must(os.Symlink(dir, filepath.Join(root, "link")))
	must(os.Symlink("edit", filepath.Join(root, "alias")))
	must(os.Link(filepath.Join(repo, "edit"), filepath.Join(root, "hard")))
	hook := filepath.Join(dir, "hook-ran")
	write(filepath.Join(cache, "hooks", "reference-transaction"), "#!/bin/sh\ntouch '"+hook+"'\nexit 1\n")
	// The runner must not invoke a repository-provided filter or a hook.
	write(filepath.Join(root, ".gitattributes"), "edit filter=fixture\n")
	run(root, "config", "filter.fixture.clean", "touch '"+hook+"'; cat")
	send := func(paths ...string) map[string]string {
		args, err := json.Marshal(submitArgs{Paths: paths, Message: "Reviewed changes"})
		must(err)
		return s.call(ctx, token, args)
	}
	reject := func(result map[string]string) {
		t.Helper()
		if result["error"] == "" || run(root, "rev-parse", "HEAD") != base {
			t.Fatalf("accepted unsafe request: %v", result)
		}
	}
	request := json.RawMessage(`{"paths":["edit"],"message":"test"}`)
	reject(s.call(ctx, "another", request))
	reject(s.call(ctx, "", request))
	reject(s.call(ctx, token, json.RawMessage(`{"paths":["edit"],"message":"a\nb"}`)))
	reject(s.call(ctx, token, json.RawMessage(`{"paths":["edit"],"message":"test","branch":"main"}`)))
	if calls.Load() != 0 {
		t.Fatal("invalid call reached the master")
	}
	for _, path := range []string{".", "", "..", "../seed/edit", "/tmp/file", ".git", "a/.GIT/config", ":(all)", "*", "edit", "ignored", ".env.local", "example.key", "fixture", "link/seed/edit", "hard", "alias", "nested/text", "nested", "absent"} {
		t.Run("reject "+path, func(t *testing.T) {
			if result := send("edit", path); result["error"] == "" || run(root, "rev-parse", "HEAD") != base || run(root, "diff", "--cached", "--name-only") != "" {
				t.Fatalf("unsafe path %q changed the branch or index", path)
			}
		})
	}
	run(root, "add", "--", "extra")
	reject(send("edit"))
	if run(root, "diff", "--cached", "--name-only") != "extra" {
		t.Fatal("staged content lost")
	}
	run(root, "restore", "--staged", "--", "extra")
	denyAt.Store(calls.Load() + 2)
	late := send("edit")
	reject(late)
	if calls.Load() != denyAt.Load() {
		t.Fatalf("missing final assignment check: %v", late)
	}
	// An editable .git file cannot redirect submit to another repository.
	dot := filepath.Join(root, ".git")
	original, err := os.ReadFile(dot)
	must(err)
	write(dot, "gitdir: "+filepath.Join(repo, ".git")+"\n")
	if res := send("edit"); res["error"] == "" || run(repo, "rev-parse", "HEAD") != base {
		t.Fatal("accepted redirected .git file")
	}
	must(os.WriteFile(dot, original, 0600))
	run(root, "symbolic-ref", "HEAD", "refs/heads/main")
	reject(send("edit"))
	run(root, "symbolic-ref", "HEAD", "refs/heads/worker")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	reject(s.call(canceled, token, request))
	res := send("edit", "new file", "old/remove")
	if res["commit"] == "" || res["commit"] != run(root, "rev-parse", "HEAD") {
		t.Fatalf("submit failed: %v", res)
	}
	if run(root, "diff", "--no-renames", "--name-only", base, "HEAD") != "edit\nnew file\nold/remove" ||
		run(root, "diff", "--cached", "--name-only") != "" || run(root, "rev-parse", "HEAD^") != base ||
		run(root, "show", "HEAD:edit") != "after" || run(root, "rev-parse", "main") != base {
		t.Fatal("unexpected commit or index")
	}
	if _, err := os.Stat(hook); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("external command executed")
	}
	if res := send("edit"); res["error"] == "" {
		t.Fatal("empty commit")
	}
	must(lease.Close())
	if res := send("extra"); res["error"] == "" || run(root, "rev-parse", "HEAD") != s.head {
		t.Fatal("dead supervisor submitted")
	}
	if !strings.Contains(recovery(o), "worktrees/worker") {
		t.Fatal("missing recovery path")
	}
}
