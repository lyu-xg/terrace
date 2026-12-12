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

type submitFixture struct {
	*submission
	lease         *os.File
	calls, denyAt atomic.Int32
	must          func(error)
	run           func(string, ...string) string
	write         func(string, string)
	send          func(...string) map[string]string
}

func newSubmitFixture(t *testing.T) *submitFixture {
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
	t.Cleanup(func() { lease.Close() })
	const token = "fixture"
	f := &submitFixture{lease: lease, must: must, run: run, write: write}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.URL.Path != "/"+id+"/submit-check" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["token"] != token {
			t.Error("unexpected assignment check")
			w.WriteHeader(403)
			return
		}
		if f.calls.Add(1) == f.denyAt.Load() {
			w.WriteHeader(409)
		}
	}))
	t.Cleanup(server.Close)
	repo := filepath.Join(dir, "seed")
	cache := filepath.Join(dir, "repos", "worker.git")
	root := filepath.Join(dir, "worktrees", "worker")
	run(dir, "init", "-b", "main", repo)
	write(filepath.Join(repo, ".gitignore"), "ignored\n")
	write(filepath.Join(repo, "old", "remove"), "old")
	write(filepath.Join(repo, "edit"), "before")
	// text=auto keeps existing CRLF blobs unless explicitly renormalized.
	write(filepath.Join(repo, "legacy.auto"), "original\r\n")
	run(repo, "add", "legacy.auto")
	write(filepath.Join(repo, ".gitattributes"), "*.txt text eol=lf\n*.bat text eol=crlf\n*.bin -text\n*.auto text=auto\n")
	run(repo, "add", ".gitattributes", ".gitignore", "old/remove", "edit")
	run(repo, "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
	base := run(repo, "rev-parse", "HEAD")
	run(dir, "clone", "--bare", repo, cache)
	run(cache, "worktree", "add", "-b", "worker", root, base)
	o := &offer{ID: id, Base: base, Branch: "worker", Request: model.TurnRequest{ThreadID: "worker", Role: "worker", MCPToken: token}}
	s := &submission{client: &client{dir: dir, url: server.URL + "/", http: server.Client()}, offer: o, root: root, head: base, files: files}
	f.send = func(paths ...string) map[string]string {
		args, err := json.Marshal(submitArgs{Paths: paths, Message: "Reviewed changes"})
		must(err)
		return s.call(ctx, token, args)
	}
	f.submission = s
	return f
}

func TestRunnerSubmit(t *testing.T) {
	f := newSubmitFixture(t)
	s, ctx, lease := f.submission, t.Context(), f.lease
	o, root, base, dir := s.offer, s.root, s.head, s.client.dir
	cache, repo := filepath.Join(dir, "repos", "worker.git"), filepath.Join(dir, "seed")
	calls, denyAt, token := &f.calls, &f.denyAt, o.Request.MCPToken
	run, write, send, must := f.run, f.write, f.send, f.must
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

func TestRunnerSubmitStopped(t *testing.T) {
	f := newSubmitFixture(t)
	f.write(filepath.Join(f.root, "edit"), "local")
	f.must(f.files.Stop("stop"))
	if f.send("edit")["error"] == "" || f.run(f.root, "rev-parse", "HEAD") != f.offer.Base {
		t.Fatal("stopped turn committed changes")
	}
}

func TestRunnerSubmitLineEndings(t *testing.T) {
	f := newSubmitFixture(t)
	const crlf = "first\r\nsecond\r\n"
	const lf = "first\nsecond\n"
	const binary = "a\x00b\r\n"
	cases := []struct{ path, input, blob string }{
		{"result.txt", crlf, lf},
		{"-result.bat", crlf, lf},
		{"literal file.bin", crlf, crlf},
		{"nested/text.auto", crlf, lf},
		{"legacy.auto", crlf, crlf},
		{"nested/data.auto", binary, binary},
	}
	var paths []string
	for _, tc := range cases {
		f.write(filepath.Join(f.root, tc.path), tc.input)
		paths = append(paths, tc.path)
	}
	if res := f.send(paths...); res["commit"] == "" {
		t.Fatalf("submit failed: %v", res)
	}
	for _, tc := range cases {
		got, err := command(t.Context(), f.root, "cat-file", "blob", "HEAD:"+tc.path).Output()
		if err != nil || string(got) != tc.blob {
			t.Errorf("%s blob = %q, want %q (%v)", tc.path, got, tc.blob, err)
		}
		raw, err := os.ReadFile(filepath.Join(f.root, tc.path))
		if err != nil || string(raw) != tc.input {
			t.Errorf("changed worktree bytes for %s", tc.path)
		}
	}
	if head, err := f.cleanHead(t.Context()); err != nil || head != f.head {
		t.Errorf("cannot deliver after submit: %v, status %s", err, f.run(f.root, "status", "--porcelain"))
	}
	if f.run(f.root, "rev-parse", "main") != f.offer.Base {
		t.Fatal("main advanced")
	}
}

func TestRunnerSubmitMissingAttributes(t *testing.T) {
	f := newSubmitFixture(t)
	// The editor removed the tracked rules without including the deletion.
	// Git can fall back to the indexed rules when checking the new index.
	if err := os.Remove(filepath.Join(f.root, ".gitattributes")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.root, "result.txt")
	f.write(path, "keep\r\n")
	res := f.send("result.txt")
	if res["commit"] != "" {
		if f.run(f.root, "diff", "--name-only", "--", "result.txt") != "" {
			t.Fatal("published a dirty result")
		}
	} else if !strings.Contains(res["error"], ".gitattributes") || f.run(f.root, "rev-parse", "HEAD") != f.offer.Base || f.run(f.root, "diff", "--cached", "--name-only") != "" {
		t.Fatalf("expected safe refusal before publishing: %v", res)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep\r\n" {
		t.Fatal("edit lost")
	}
}

func TestRunnerSubmitUnsupported(t *testing.T) {
	for _, attr := range []string{"filter=fixture", "filter=unknown", "working-tree-encoding=UTF-16", "ident"} {
		t.Run(attr, func(t *testing.T) {
			f := newSubmitFixture(t)
			marker := filepath.Join(f.client.dir, "filter-ran")
			f.write(filepath.Join(f.root, ".gitattributes"), "edit "+attr+"\n")
			if attr == "filter=fixture" {
				f.run(f.root, "config", "filter.fixture.clean", "touch '"+marker+"'; cat")
			}
			path := filepath.Join(f.root, "edit")
			f.write(path, "changed\r\n")
			index := filepath.Join(f.gitDir(), "index")
			before, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			res := f.send("edit")
			if !strings.Contains(res["error"], strings.Split(attr, "=")[0]) || f.run(f.root, "rev-parse", "HEAD") != f.offer.Base {
				t.Fatalf("expected actionable refusal before commit: %v", res)
			}
			if after, err := os.ReadFile(index); err != nil || string(before) != string(after) {
				t.Fatal("index changed")
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "changed\r\n" {
				t.Fatal("edit lost")
			}
			if attr == "filter=fixture" {
				if _, err := f.cleanHead(t.Context()); err == nil || !strings.Contains(err.Error(), "filter") {
					t.Fatal("runner status did not guard against external filters")
				}
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("filter ran")
			}
		})
	}
}

func TestRunnerPushMismatchedCheckout(t *testing.T) {
	f := newSubmitFixture(t)
	other := filepath.Join(f.client.dir, "other")
	f.run(f.client.dir, "clone", "-b", "worker", filepath.Join(f.client.dir, "repos", "worker.git"), other)
	f.write(filepath.Join(f.root, ".git"), "gitdir: "+filepath.Join(other, ".git")+"\n")
	if err := f.client.push(t.Context(), f.offer, f.root); !errors.Is(err, errStale) {
		t.Fatalf("redirected push was not fenced: %v", err)
	}
}
