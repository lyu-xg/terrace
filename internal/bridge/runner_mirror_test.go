package bridge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
)

func mirrorCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mirrorGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(t.Context(), dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func mirrorCommit(t *testing.T, dir, name string) string {
	t.Helper()
	mirrorCheck(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0600))
	mirrorGit(t, dir, "add", name)
	mirrorGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", name)
	return mirrorGit(t, dir, "rev-parse", "HEAD")
}

func mirrorSource(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mirrorGit(t, root, "init", "-q", "-b", "main")
	mirrorCheck(t, os.WriteFile(filepath.Join(root, ".gitattributes"), []byte("base filter=probe\n"), 0600))
	mirrorGit(t, root, "add", ".gitattributes")
	mirrorCommit(t, root, "base")
	return root
}

type mirrorFixture struct {
	*connection
	offer   incoming
	uploads atomic.Int32
	have    atomic.Bool
}

// Use the real HTTP handlers, including the database fence on receive-pack.
func newMirrorFixture(t *testing.T, shadow, ancestor string) *mirrorFixture {
	t.Helper()
	ctx := t.Context()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	mirrorCheck(t, err)
	t.Cleanup(func() { d.Close() })
	project, parent, err := d.CreateProject(model.Project{Name: "Example", WorkspacePath: shadow})
	mirrorCheck(t, err)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, ParentThreadID: &parent.ID, Role: "worker", WorkspaceMode: "worktree", Workdir: shadow, BranchName: "main"})
	mirrorCheck(t, err)
	mirrorCheck(t, d.CreateBridgePairing("hash", model.BridgePairing{Name: "test", AllowedMode: "runner"}))
	id, err := d.RedeemBridgePairing("hash", "runner", "key")
	mirrorCheck(t, err)
	epoch, err := d.ConnectBridge(id, "test", model.BridgeCapabilities{})
	mirrorCheck(t, err)
	mirrorCheck(t, d.AssignBridge(worker.ID, id))
	mirrorCheck(t, d.SetBridgeSync(worker.ID, id, "pending", "", ""))
	msg, _, err := d.CreateDetachedMessage(model.Message{ThreadID: worker.ID, Role: "assistant"}, model.DetachedTurn{BridgeID: id, BridgeState: "runner"}, nil, nil)
	mirrorCheck(t, err)
	repo := "../../repo"
	worker.RepoID, worker.Repo = &repo, "app"
	job, err := Prepare(ctx, id, msg.ID, *worker, nil)
	mirrorCheck(t, err)
	job.ProjectName = project.Name
	if job.Repo != repo || job.RepoName != "app" || job.Mode != "git" {
		t.Fatal("missing Git workspace metadata")
	}
	session := &Session{ID: id, Mode: "runner", Epoch: epoch, ready: true, ctx: ctx, pong: time.Now(), token: "token"}
	server := &Server{db: d, hooks: readOnlyGitHooks{job: job}, sessions: map[string]*Session{id: session}}
	f := &mirrorFixture{offer: incoming{Thread: worker.ID, Project: project.ID, Workspace: job.Workspace}}
	f.offer.TurnID = msg.ID
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("service") == "git-upload-pack" || strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			f.uploads.Add(1)
			if ancestor != "" && r.Method == "POST" {
				data, err := io.ReadAll(r.Body)
				if err == nil && bytes.Contains(data, []byte("have "+ancestor)) {
					f.have.Store(true)
				}
				r.Body = io.NopCloser(bytes.NewReader(data))
			}
		}
		server.bulk(w, r)
	}))
	t.Cleanup(httpServer.Close)
	f.connection = &connection{ctx: ctx, client: &client{Identity: Identity{ID: id}, RunOptions: RunOptions{Dir: t.TempDir(), MaxTurns: 2}, endpoint: endpoint{url: httpServer.URL, client: httpServer.Client()}}}
	f.welcome.Token = session.token
	return f
}

func (f *mirrorFixture) thread(name string) incoming {
	offer := f.offer
	offer.Thread = name
	offer.Workspace.Ref = "refs/terrace/runners/" + f.ID + "/" + name + "/" + offer.TurnID
	return offer
}

func (f *mirrorFixture) open(t *testing.T, offer incoming) string {
	t.Helper()
	req, err := f.checkout(t.Context(), &localTurn{offer: offer})
	mirrorCheck(t, err)
	if mirrorGit(t, req.Workdir, "rev-parse", "HEAD") != offer.Workspace.Base {
		t.Fatal("wrong worker HEAD")
	}
	return req.Workdir
}

func (f *mirrorFixture) mirror(t *testing.T) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.Dir, "mirrors", "*.git"))
	mirrorCheck(t, err)
	if len(matches) != 1 {
		t.Fatalf("mirrors: %v", matches)
	}
	info, err := os.Stat(matches[0])
	mirrorCheck(t, err)
	if info.Mode().Perm() != 0700 {
		t.Fatal("mirror is not private")
	}
	return matches[0]
}

func TestRunnerMappedMirror(t *testing.T) {
	for _, delta := range []bool{false, true} {
		t.Run(fmt.Sprintf("delta=%t", delta), func(t *testing.T) {
			local := mirrorSource(t)
			ancestor := mirrorGit(t, local, "rev-parse", "HEAD")
			shadow := t.TempDir()
			mirrorGit(t, local, "clone", "--quiet", local, shadow)
			if delta {
				mirrorCommit(t, shadow, "new")
			}
			f := newMirrorFixture(t, shadow, ancestor)
			linked := filepath.Join(t.TempDir(), "linked")
			mirrorGit(t, local, "worktree", "add", "--detach", linked)
			f.Repos = map[string]string{"app": linked, f.offer.Project: "/invalid"}
			marker := filepath.Join(t.TempDir(), "executed")
			hook := filepath.Join(local, ".git/hooks/post-checkout")
			script := []byte("#!/bin/sh\ntouch '" + marker + "'\n")
			mirrorCheck(t, os.WriteFile(hook, script, 0700))
			mirrorGit(t, local, "config", "filter.probe.smudge", "touch '"+marker+"'; cat")
			mirrorCheck(t, os.WriteFile(filepath.Join(local, "base"), []byte("uncommitted"), 0600))
			state := func() string {
				return mirrorGit(t, local, "symbolic-ref", "HEAD") + mirrorGit(t, local, "show-ref") + mirrorGit(t, local, "status", "--porcelain") + mirrorGit(t, local, "diff")
			}
			before := state()
			root := f.open(t, f.offer)
			if (f.uploads.Load() > 0) != delta || f.have.Load() != delta {
				t.Fatalf("upload requests=%d, negotiated ancestor=%v", f.uploads.Load(), f.have.Load())
			}
			mirror := f.mirror(t)
			if mirrorGit(t, mirror, "remote") != "" || mirrorGit(t, mirror, "rev-parse", "refs/terrace/threads/"+f.offer.Thread) != f.offer.Workspace.Base {
				t.Fatal("unexpected remote or thread pin")
			}
			for _, dir := range []string{mirror, filepath.Join(root, ".git")} {
				if _, err := os.Stat(filepath.Join(dir, "hooks/post-checkout")); !os.IsNotExist(err) || strings.Contains(mirrorGit(t, dir, "config", "--list"), "filter.probe") {
					t.Fatal("local hook or filter copied")
				}
			}
			head := mirrorCommit(t, root, "result")
			snap, err := f.publish(t.Context(), f.offer)
			mirrorCheck(t, err)
			if snap.Head != head || mirrorGit(t, shadow, "rev-parse", "HEAD") != head || mirrorGit(t, shadow, "show", "HEAD:result") != "result" {
				t.Fatal("push did not advance shadow")
			}
			data, err := os.ReadFile(hook)
			mirrorCheck(t, err)
			if _, err := os.Stat(marker); !os.IsNotExist(err) || !bytes.Equal(data, script) || state() != before {
				t.Fatal("modified local checkout or executed local configuration")
			}
		})
	}
}

func TestRunnerSharedMirror(t *testing.T) {
	f := newMirrorFixture(t, mirrorSource(t), "")
	// Start two independent comparisons against the same cold cache.
	done := make(chan error, 2)
	for _, name := range []string{"first", "second"} {
		go func() {
			_, err := f.checkout(t.Context(), &localTurn{offer: f.thread(name)})
			done <- err
		}()
	}
	for range 2 {
		mirrorCheck(t, <-done)
	}
	if n := f.uploads.Swap(0); n != 2 {
		t.Fatalf("expected one advertisement and one fetch, got %d requests", n)
	}
	mirror := f.mirror(t)
	objects, err := filepath.EvalSymlinks(filepath.Join(mirror, "objects"))
	mirrorCheck(t, err)
	for _, name := range []string{"first", "second", "third"} {
		root := f.open(t, f.thread(name))
		data, err := os.ReadFile(filepath.Join(root, ".git/objects/info/alternates"))
		mirrorCheck(t, err)
		if string(data) != objects+"\n" || mirrorGit(t, mirror, "rev-parse", "refs/terrace/threads/"+name) != f.offer.Workspace.Base {
			t.Fatalf("bad alternate or pin: %q", data)
		}
		if name == "first" {
			mirrorCommit(t, root, "private")
		}
	}
	if f.uploads.Load() != 0 {
		t.Fatal("warm mirror fetched again")
	}
}

func TestRunnerMirrorUpgrade(t *testing.T) {
	shadow := mirrorSource(t)
	f := newMirrorFixture(t, shadow, "")
	root := filepath.Join(f.Dir, "worktrees", f.offer.Thread)
	mirrorGit(t, shadow, "clone", "--quiet", shadow, root)
	f.offer.Workspace.Mode = ""
	f.open(t, f.offer)
	alt := filepath.Join(root, ".git/objects/info/alternates")
	data, err := os.ReadFile(alt)
	mirrorCheck(t, err)
	other := t.TempDir()
	mirrorCheck(t, os.WriteFile(alt, []byte(other), 0600))
	f.open(t, f.offer)
	f.open(t, f.offer)
	updated, err := os.ReadFile(alt)
	mirrorCheck(t, err)
	if string(updated) != other+"\n"+string(data) || f.uploads.Load() != 0 {
		t.Fatalf("upgrade: %q, %d requests", updated, f.uploads.Load())
	}
	f.Repos = map[string]string{f.offer.Workspace.ProjectName: shadow}
	f.offer.Workspace.Base = mirrorCommit(t, shadow, "newer")
	f.open(t, f.offer)
	f.offer.Workspace.Base = mirrorCommit(t, shadow, "latest")
	f.open(t, f.offer)
	if f.uploads.Load() != 0 {
		t.Fatal("did not refresh local refs")
	}
	mirrorGit(t, root, "config", "filter.bad.clean", "false")
	if _, err := f.checkout(t.Context(), &localTurn{offer: f.offer}); err == nil || !strings.Contains(err.Error(), "filters") {
		t.Fatalf("accepted external filter: %v", err)
	}
}

func TestRunnerGitDisconnect(t *testing.T) {
	realGit, err := exec.LookPath("git")
	mirrorCheck(t, err)
	source := mirrorSource(t)
	base := mirrorGit(t, source, "rev-parse", "HEAD")
	for _, step := range []string{"init --bare", "checkout -B"} {
		t.Run(step, func(t *testing.T) {
			// Wait until the selected subprocess is running, then disconnect
			// the session while leaving the turn context alive.
			bin := t.TempDir()
			wrapper := filepath.Join(bin, "git")
			script := fmt.Sprintf(`#!/bin/sh
case " $* " in
  *" %s "*) : > "$0.ready"; exec sleep 30 ;;
esac
exec %q "$@"
`, step, realGit)
			mirrorCheck(t, os.WriteFile(wrapper, []byte(script), 0700))
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			ctx, disconnect := context.WithCancel(t.Context())
			defer disconnect()
			s := &connection{ctx: ctx, client: &client{Identity: Identity{ID: "device"}, RunOptions: RunOptions{Dir: t.TempDir()}}}
			f := incoming{Thread: "worker", Workspace: Workspace{Repo: "app", Base: base, Branch: "main", Subdir: ".", Ref: "refs/terrace/runners/device/worker/turn"}}
			f.TurnID = "turn"
			done := make(chan error, 1)
			go func() {
				if step == "init --bare" {
					_, err := s.prepareMirror(ctx, f, "", "")
					done <- err
					return
				}
				s.Repos = map[string]string{"app": source}
				_, err := s.checkout(t.Context(), &localTurn{offer: f})
				done <- err
			}()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					if _, err := os.Stat(wrapper + ".ready"); err == nil {
						disconnect()
						tick.Stop()
					}
				case err := <-done:
					if err != context.Canceled || t.Context().Err() != nil {
						t.Fatalf("expected retryable disconnect, got %v", err)
					}
					return
				}
			}
		})
	}
}

func TestRunnerMirrorSourceDisappears(t *testing.T) {
	shadow := mirrorSource(t)
	f := newMirrorFixture(t, shadow, "")
	local := filepath.Join(t.TempDir(), "local")
	mirrorGit(t, shadow, "clone", "--quiet", shadow, local)
	f.Repos = map[string]string{f.offer.Workspace.Repo: local}
	if f.localRepo(t.Context(), f.offer) == "" {
		t.Fatal("missing initial mapping")
	}
	mirrorCheck(t, os.Rename(local, local+"-offline"))
	log, err := os.CreateTemp(t.TempDir(), "stderr")
	mirrorCheck(t, err)
	defer log.Close()
	func() {
		old := os.Stderr
		os.Stderr = log
		defer func() { os.Stderr = old }()
		f.open(t, f.offer)
		f.open(t, f.thread("warm"))
	}()
	data, err := os.ReadFile(log.Name())
	mirrorCheck(t, err)
	if bytes.Count(data, []byte("mapped repo")) != 1 || f.uploads.Load() == 0 {
		t.Fatalf("expected warning and fallback, got %s", data)
	}
}

func TestRunnerMirrorSharedSource(t *testing.T) {
	shadow := mirrorSource(t)
	f := newMirrorFixture(t, shadow, "")
	borrower := t.TempDir()
	mirrorGit(t, shadow, "clone", "--shared", "--quiet", shadow, borrower)
	f.Repos = map[string]string{f.offer.Workspace.Repo: borrower, "app": "/invalid"}
	f.open(t, f.offer)
	mirror := f.mirror(t)
	if _, err := os.Lstat(filepath.Join(mirror, "objects/info/alternates")); !os.IsNotExist(err) || f.uploads.Load() != 0 {
		t.Fatal("mirror borrowed or downloaded objects")
	}
	mirrorGit(t, mirror, "fsck", "--full")
}

func TestRunnerMirrorRejectsUnsafeCheckout(t *testing.T) {
	f := newMirrorFixture(t, mirrorSource(t), "")
	root := filepath.Join(f.Dir, "worktrees", f.offer.Thread)
	mirrorCheck(t, os.MkdirAll(root, 0700))
	mirrorGit(t, root, "init", "-q", "-b", "main")
	mirrorGit(t, root, "config", "filter.probe.smudge", "false")
	if _, err := f.checkout(t.Context(), &localTurn{offer: f.offer}); err == nil || !strings.Contains(err.Error(), "filters") || f.uploads.Load() != 0 {
		t.Fatalf("failed to reject filters before initial checkout: %v", err)
	}
	mirrorGit(t, root, "config", "--unset", "filter.probe.smudge")
	bad := f.offer
	bad.Workspace.Base = strings.Repeat("a", 40)
	if _, err := f.checkout(t.Context(), &localTurn{offer: bad}); err == nil || !strings.Contains(err.Error(), "unexpected bridge base") {
		t.Fatalf("accepted unexpected FETCH_HEAD: %v", err)
	}
	target := filepath.Join(t.TempDir(), "outside")
	mirrorCheck(t, os.WriteFile(target, []byte("unchanged"), 0600))
	mirrorCheck(t, os.Symlink(target, filepath.Join(root, ".git/objects/info/alternates")))
	if _, err := f.checkout(t.Context(), &localTurn{offer: f.offer}); err == nil {
		t.Fatal("accepted symlinked alternates")
	}
	data, err := os.ReadFile(target)
	mirrorCheck(t, err)
	if string(data) != "unchanged" {
		t.Fatal("modified symlink target")
	}
}
