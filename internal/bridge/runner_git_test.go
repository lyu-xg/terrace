package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunnerWorkspaceBranch(t *testing.T) {
	f := incoming{Thread: "worker", Workspace: Workspace{Base: strings.Repeat("a", 40), Subdir: ".", Ref: "refs/terrace/runners/device/worker/job"}}
	f.TurnID = "job"
	for _, branch := range []string{"main", "workers/release-1.2", "feature/更新"} {
		f.Workspace.Branch = branch
		if !validWorkspace(f, "device") {
			t.Errorf("rejected branch %q", branch)
		}
	}
	for _, branch := range []string{"", "-opt", "main:refs/heads/other", "a b", "a\tb", "x\ny", "a\u00a0b", "a\x00b", "a\x7fb", "a..b", "a/*", "x/.hidden", "a//b", "a.lock", "a@{1}"} {
		f.Workspace.Branch = branch
		if validWorkspace(f, "device") {
			t.Errorf("accepted unsafe branch %q", branch)
		}
	}
}

type attachmentTransport func(*http.Request) (*http.Response, error)

func (fn attachmentTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestRunnerAttachmentAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts int
		admittedAt := time.Now().Add(150 * time.Millisecond)
		transport := attachmentTransport(func(*http.Request) (*http.Response, error) {
			attempts++
			status := http.StatusForbidden
			if !time.Now().Before(admittedAt) {
				status = http.StatusOK
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("data"))}, nil
		})
		s := connection{client: &client{RunOptions: RunOptions{Dir: t.TempDir()}, endpoint: endpoint{url: "http://fixture", client: &http.Client{Transport: transport}}}}
		a := Attachment{ID: "doc", Size: 4, Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("data")))}
		if _, err := s.download(t.Context(), "job", a); err != nil || attempts != 3 {
			t.Fatalf("admission race: attempts=%d err=%v", attempts, err)
		}
		admittedAt, attempts = time.Now().Add(time.Hour), 0
		if _, err := s.download(t.Context(), "job", a); err == nil || attempts != 11 {
			t.Fatalf("permanent denial: attempts=%d err=%v", attempts, err)
		}
		attempts = 0
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(time.Millisecond, cancel)
		if _, err := s.download(ctx, "job", a); err != context.Canceled || attempts != 1 {
			t.Fatalf("canceled backoff: attempts=%d err=%v", attempts, err)
		}
	})
}

func TestRunnerAttachmentCanceledDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		body, writer := io.Pipe()
		transport := attachmentTransport(func(*http.Request) (*http.Response, error) {
			go func() {
				_, _ = writer.Write([]byte("partial"))
				cancel()
				writer.CloseWithError(io.ErrUnexpectedEOF)
			}()
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})
		s := connection{client: &client{endpoint: endpoint{url: "http://fixture", client: &http.Client{Transport: transport}}}}
		_, err := s.download(ctx, "job", Attachment{ID: "doc", Size: 128})
		if err != context.Canceled {
			t.Fatalf("lost connection cancellation: %v", err)
		}
	})
}

func TestRunnerReadOnlyTurnSkipsPush(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	root := filepath.Join(dir, "worktrees", "worker")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		out, err := git(ctx, root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	runGit("init", "-q", "-b", "main")
	commit := func() string {
		runGit("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "test")
		return runGit("rev-parse", "HEAD")
	}
	var offer incoming
	if err := json.Unmarshal([]byte(`{"thread_id":"worker","turn_id":"turn","access_mode":"read_only","unrestricted_mode":true}`), &offer); err != nil {
		t.Fatal(err)
	}
	offer.Workspace = Workspace{Base: commit(), Branch: "main", Subdir: ".", Ref: "refs/terrace/runners/device/worker/turn"}
	transport := attachmentTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected Git transfer: %s", r.URL)
		return nil, fmt.Errorf("unexpected Git transfer")
	})
	s := connection{ctx: ctx, client: &client{Identity: Identity{ID: "device"}, RunOptions: RunOptions{Dir: dir}, endpoint: endpoint{url: "http://fixture", client: &http.Client{Transport: transport}}}}
	req, err := s.checkout(ctx, &localTurn{offer: offer})
	if err != nil {
		t.Fatal(err)
	}
	if !req.ReadOnly || req.ExternalReadOnly || req.UnrestrictedMode {
		t.Fatal("worker access mode was not applied independently of external read-only mode")
	}
	// A cooperative driver could still change HEAD. Report it without sending objects.
	head := commit()
	if snap, err := s.publish(ctx, offer); err != nil || snap.Head != head || snap.GitOp != "" {
		t.Fatalf("snapshot %+v, err %v", snap, err)
	}
}
