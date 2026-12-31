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

func TestRunnerRequiresLocalWorkspace(t *testing.T) {
	for _, mode := range []string{"", "git", "other"} {
		if validWorkspace(Workspace{Mode: mode, Subdir: "."}) {
			t.Fatal("unexpected workspace mode", mode)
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

func TestRunnerOfferPermissions(t *testing.T) {
	s, _, turn := localFixture(t)
	turn.offer.Attachments = nil
	req, err := s.checkout(t.Context(), turn)
	if err != nil || req.Role != "worker" {
		t.Fatalf("legacy role: %v", err)
	}
	f := &turn.offer
	f.Role = "coordinator"
	f.ChannelBound, f.ForwardAsk, f.SVPRead, f.FederationTools, f.PinRuntime = true, true, true, true, true
	req, err = s.checkout(t.Context(), turn)
	if err != nil || req.Role != "coordinator" || !req.ChannelBound || !req.CanForwardAsk || !req.SVP || !req.FederationTools || !req.PinRuntime || !req.BridgeRunner {
		t.Fatalf("lost permissions: %v", err)
	}
}
