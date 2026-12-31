package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

type forkDriver struct {
	quotaDriver
	fork func(context.Context, string, string) (string, error)
}

func (d *forkDriver) ForkSession(ctx context.Context, id, dir string, _ *model.ExecutionPolicy) (string, error) {
	return d.fork(ctx, id, dir)
}

func TestForkCoordinatorHistoryAndNative(t *testing.T) {
	for _, tc := range []struct {
		name            string
		attempt, native bool
	}{
		{"latest", true, true}, {"explicit", true, true}, {"historical", false, false},
		{"unavailable", true, false}, {"same id", true, false}, {"busy", false, false}, {"streaming", false, false},
		{"other driver", false, false}, {"source changed", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, store, _, _ := handoffFixture(t)
			source, _ := coordinatorPair(t, store)
			driver, session, status := "codex", "original", "idle"
			if tc.name == "other driver" {
				driver = "pi"
			}
			if tc.name == "busy" {
				status = "running"
			}
			used, window := 100, 1000
			source, err := store.UpdateThread(source.ID, model.ThreadPatch{Driver: &driver, RemoteSessionID: &session, Status: &status, ContextTokens: &used, ContextWindow: &window})
			if err != nil {
				t.Fatal(err)
			}
			add := func(role, content string) string {
				msg, err := store.CreateMessage(model.Message{ThreadID: source.ID, Role: role, Content: content}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return msg.ID
			}
			first := add("user", "initial question")
			last := add("assistant", "original answer")
			if tc.name == "streaming" {
				if _, err := store.CreateMessage(model.Message{ThreadID: source.ID, Role: "assistant", Status: "streaming"}, nil); err != nil {
					t.Fatal(err)
				}
			}
			upTo := ""
			switch tc.name {
			case "historical":
				upTo = first
			case "explicit":
				upTo = last
			}
			called := false
			d := &forkDriver{fork: func(ctx context.Context, id, dir string) (string, error) {
				if _, ok := ctx.Deadline(); !ok || id != session || dir != source.Workdir {
					t.Fatal("unbounded or wrong fork request")
				}
				called = true
				switch tc.name {
				case "unavailable":
					return "", errors.New("unsupported")
				case "same id":
					return id, nil
				case "source changed":
					add("user", "new question")
				}
				return "native", nil
			}}
			var turns []model.TurnRequest
			d.run = func(r model.TurnRequest, emit func(model.DriverEvent)) {
				turns = append(turns, r)
				emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "continued"}})
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "next answer"}})
			}
			o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
			events, stop := o.bus.Subscribe()
			defer stop()
			peer, _, err := o.ForkCoordinator(t.Context(), source.ID, "", upTo)
			if err != nil {
				t.Fatal(err)
			}
			if called != tc.attempt {
				t.Fatal("unexpected native call", called)
			}
			select {
			case event := <-events:
				if event.Type != "thread.created" || event.Data["project_id"] != source.ProjectID || event.Data["thread"].(model.Thread).ID != peer.ID {
					t.Fatal("wrong event")
				}
			default:
				t.Fatal("no thread.created")
			}
			if tc.native {
				if peer.RemoteSessionID != "native" || peer.ContextWindow != window || peer.ContextTokens != used {
					t.Fatal("lost native context")
				}
			} else if peer.RemoteSessionID != "" || peer.ContextTokens != 0 {
				t.Fatal("session leaked")
			}
			send := func(text string) { userSend(t, o, peer.ID, text, "queue", "started"); waitIdle(t, o, peer.ID) }
			send("new input")
			send("follow up")
			if len(turns) != 2 || turns[0].RemoteSessionID != peer.RemoteSessionID || turns[1].RemoteSessionID != "continued" ||
				strings.Contains(turns[1].TurnContext, "Recent conversation") {
				t.Fatal("session replayed incorrectly")
			}
			history := turns[0].TurnContext
			if strings.Contains(history, "Recent conversation") == tc.native ||
				!tc.native && (!strings.Contains(history, `["user","initial question"]`) ||
					strings.Contains(history, `["assistant","original answer"]`) == (upTo == first) ||
					strings.Contains(history, `["user","new input"]`)) {
				t.Fatalf("unexpected history: %q", history)
			}
			if _, err := o.ResetThreadSession(t.Context(), peer.ID); err != nil {
				t.Fatal(err)
			}
			send("after reset")
			if len(turns) != 3 || strings.Contains(turns[2].TurnContext, "Recent conversation") {
				t.Fatal("reset replayed old history")
			}
		})
	}
}

func TestForkHistoryKeepsExternalRepliesOutOfLocalSessions(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	source, _ := coordinatorPair(t, store)
	cause := model.NewRoutingCause().WithExternalOrigin("remote")
	cause.ExternalLinkID, cause.ExternalExchangeID = "link", "exchange"
	for _, msg := range []model.Message{
		{Role: "user", Content: "local question"},
		{Role: "assistant", Content: "remote answer", Cause: cause},
	} {
		msg.ThreadID = source.ID
		if _, err := store.CreateMessage(msg, nil); err != nil {
			t.Fatal(err)
		}
	}
	peer, _, err := o.ForkCoordinator(t.Context(), source.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListMessages(peer.ID, 10)
	if err != nil || len(rows) != 2 || rows[1].Content != "remote answer" {
		t.Fatalf("missing transcript rows: %v", err)
	}
	if c := rows[1].Cause; !c.IsExternal() || c.ExternalLinkID != "" || c.ExternalExchangeID != "" || c.RootID != "" {
		t.Fatalf("unexpected fork provenance: %+v", c)
	}
	for _, thread := range []*model.Thread{source, peer} {
		next, err := store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user", Content: "follow up"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		history, _, err := o.recentHistory(*thread, next.ID, "")
		if err != nil || strings.Contains(history, "remote answer") || !strings.Contains(history, "local question") {
			t.Fatalf("unexpected history: %q, %v", history, err)
		}
	}
}
