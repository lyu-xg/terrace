package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/runner"
)

func testLocalTurn(t *testing.T, manager *runner.Manager) *localTurn {
	t.Helper()
	id, err := manager.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	files, err := manager.Turn(id)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	turn := &localTurn{files: files, ctx: ctx, cancel: cancel}
	turn.offer.TurnID = id
	return turn
}

func TestTurnReason(t *testing.T) {
	session := Session{token: "fixture-session"}
	got := session.TurnReason(" \x00failed\n to start\tfixture-session fixture-turn Bearer example password=value "+strings.Repeat("界", 500), "fixture-turn")
	if len(got) > maxReasonBytes || !utf8.ValidString(got) || !strings.HasPrefix(got, "failed to start [redacted] [redacted] Bearer [redacted] password=[redacted] 界") {
		t.Fatalf("unsafe diagnostic %q", got)
	}
	if turnReason("\x00\t\n") != "" {
		t.Fatal("blank reason must preserve missing-exit fallback")
	}
}

func TestTurnReasonSignedIdentity(t *testing.T) {
	dir := t.TempDir()
	s, err := identity.Open(filepath.Join(dir, identity.KeyFile), filepath.Join(dir, identity.PubFile), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Sign(identity.Claims{Audience: "example", Role: "worker", ActorKind: "service", ProjectID: "p", ThreadID: "th", TurnID: "turn"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A reattached server has no copy of the signed token to replace by value.
	if turnReason("echo "+token+" end") != "echo [redacted] end" {
		t.Fatal("signed identity was not fully redacted")
	}
}

func TestLocalHubSplitFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, err := runner.New(t.TempDir(), "", "test", Lease)
		if err != nil {
			t.Fatal(err)
		}
		turn := testLocalTurn(t, manager)
		turn.offer.MCP = "test"
		if err := os.Mkdir(turn.files.ControlPath(), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(turn.files.SpoolPath(), []byte("{\"seq\":7}\n"), 0600); err != nil {
			t.Fatal(err)
		}

		// Separate Pipe writes force the closing brace and newline into different
		// reads, exactly at the first json.Decoder refill boundary.
		const prefix = `{"token":"test","tool":"update_plan","args":{"text":"`
		const suffix = `"}}`
		payload := prefix + strings.Repeat("x", 512-len(prefix)-len(suffix)) + suffix
		c := client{calls: make(chan localCall, 2)}
		server, peer := net.Pipe()
		defer peer.Close()
		go c.localHub(turn, server)
		for _, part := range []string{payload, "\n"} {
			if _, err := io.WriteString(peer, part); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		if len(c.calls) != 1 {
			t.Fatalf("expected one call without cancellation, got %d frames", len(c.calls))
		}
		// Only EOF should cancel. Extra whitespace on a live connection is harmless.
		if _, err := io.WriteString(peer, " "); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(c.calls) != 1 {
			t.Fatal("unexpected cancellation on a live connection")
		}
		call := <-c.calls
		if call.reply == nil || call.frame.Tool != "update_plan" || call.frame.SpoolSeq != 7 {
			t.Fatal("invalid call or spool sequence")
		}
		call.respond("ok")
		var reply string
		if err := json.NewDecoder(peer).Decode(&reply); err != nil || reply != "ok" {
			t.Fatalf("reply %q: %v", reply, err)
		}
		if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("expected server close, got %v", err)
		}
	})
}

func TestLocalTurnCloseCleansResources(t *testing.T) {
	dir := t.TempDir()
	manager, err := runner.New(dir, "", "test", Lease)
	if err != nil {
		t.Fatal(err)
	}
	c := client{RunOptions: RunOptions{Dir: dir}, manager: manager}
	turn := testLocalTurn(t, manager)
	turn.attachmentDir = c.attachmentDir(turn.offer.TurnID)
	socket, err := c.listenHub(turn)
	if err != nil {
		t.Fatal(err)
	}
	defer turn.close()
	peer, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	peer.Close()

	// Simulate a download past its final cancellation check at shutdown.
	turn.preparing.Go(func() {
		<-turn.ctx.Done()
		if err := os.MkdirAll(turn.attachmentDir, 0700); err != nil {
			t.Error(err)
			return
		}
		if err := os.WriteFile(filepath.Join(turn.attachmentDir, "doc"), []byte("test"), 0600); err != nil {
			t.Error(err)
		}
	})
	turn.close()
	for _, path := range []string{filepath.Dir(socket), turn.attachmentDir} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s to be gone on return, got %v", path, err)
		}
	}
}

func TestRunnerSpoolRetention(t *testing.T) {
	dir := t.TempDir()
	manager, err := runner.New(dir, "", "test", Lease)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * runner.Retention)
	expired := func() *localTurn {
		t.Helper()
		turn := testLocalTurn(t, manager)
		path := turn.files.ControlPath()
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(turn.files.SpoolPath(), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(turn.files.SpoolPath(), old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		return turn
	}
	orphan := expired()
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // Exercise startup maintenance without dialing.
	if err := Run(ctx, Identity{Mode: "runner", Server: "unix:///unused"}, RunOptions{Dir: dir, MaxTurns: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan.files.SpoolPath()); !os.IsNotExist(err) {
		t.Fatalf("expired spool survived startup: %v", err)
	}
	finished, active := expired(), expired()
	c := client{manager: manager, turns: map[string]*localTurn{
		finished.offer.TurnID: finished,
		active.offer.TurnID:   active,
	}}
	c.finishTurn(finished.offer.TurnID)
	if _, err := os.Stat(finished.files.SpoolPath()); !os.IsNotExist(err) {
		t.Fatalf("expired spool survived turn completion: %v", err)
	}
	if _, err := os.Stat(active.files.SpoolPath()); err != nil {
		t.Fatalf("active spool removed: %v", err)
	}
}

func TestSweepOrphanAttachments(t *testing.T) {
	dir := t.TempDir()
	m, err := runner.New(dir, "", "test", Lease)
	if err != nil {
		t.Fatal(err)
	}
	active, orphan := testLocalTurn(t, m), testLocalTurn(t, m)
	c := client{RunOptions: RunOptions{Dir: dir}, manager: m, turns: map[string]*localTurn{active.offer.TurnID: active}}
	for _, turn := range []*localTurn{active, orphan} {
		turn.attachmentDir = c.attachmentDir(turn.offer.TurnID)
		if err := os.MkdirAll(turn.attachmentDir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	c.sweepSpools()
	if _, err := os.Stat(orphan.attachmentDir); !os.IsNotExist(err) {
		t.Fatal("orphaned attachments retained")
	}
	if _, err := os.Stat(active.attachmentDir); err != nil {
		t.Fatal(err)
	}
}
