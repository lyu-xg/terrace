package bridge

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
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
