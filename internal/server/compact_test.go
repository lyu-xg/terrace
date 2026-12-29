package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func compactFixture(t *testing.T) (*fixture, model.Thread, func()) {
	f := setup(t, nil, "")
	c := f.project("Compact", f.cfg.WorkspaceScanRoot).Coordinator
	f.run.run = func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
		f.run.started <- req
		if req.Compact {
			emit(model.DriverEvent{Type: "session_id", Data: response{"session_id": "temporary"}})
			emit(model.DriverEvent{Type: "usage", Data: response{"context_tokens": 100}})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case text := <-f.run.finish:
			switch text {
			case "fail":
				return errors.New("failed before session")
			case "error":
				emit(model.DriverEvent{Type: "error", Data: response{"error": "failed"}})
			case "capture":
				emit(model.DriverEvent{Type: "session_id", Data: response{"session_id": "new-session"}})
			}
			emit(model.DriverEvent{Type: "done", Data: response{"response": text}})
			return nil
		}
	}
	events, cancel := f.bus.Subscribe()
	t.Cleanup(cancel)
	return f, c, func() {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				if thread, ok := e.Data["thread"].(model.Thread); ok && e.Type == "thread.updated" && thread.ID == c.ID && !thread.IsRunning && thread.Status != "running" && f.s.orch.LiveMessage(c.ID) == nil {
					return
				}
			case <-timer.C:
				t.Fatal("turn did not settle")
			}
		}
	}
}

func TestCompactHTTP(t *testing.T) {
	for _, focus := range []string{"", "保留路径"} {
		t.Run("focus="+focus, func(t *testing.T) {
			f, c, settled := compactFixture(t)
			f.s.orch.SetGlobalInstructions("Use short replies.")
			url := "/api/threads/" + c.ID
			_, err := f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: c.ProjectID, ThreadID: c.ID, AdapterID: "mock", ConversationID: "group", ConversationKind: "group"}, false)
			must(t, err)
			_, err = f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "prior text"}, nil)
			must(t, err)
			const session = "prior-session"
			_, err = f.store.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new(session), ContextTokens: new(142000), ContextWindow: new(200000), LastSummary: new("original")})
			must(t, err)
			var body any
			if focus != "" {
				body = response{"focus": "  " + focus + "  "}
			}
			start := decodeResponse[struct {
				OK     bool
				Thread model.Thread
			}](t, f.request("POST", url+"/compact", body, 200))
			eq(t, start.OK, true)
			eq(t, start.Thread.IsRunning, true)
			req := receiveRun(t, f.run)
			eq(t, req.SystemContext, "Summarize only. No tools or actions are permitted.")
			if !req.Compact || !req.ReadOnly || req.UnrestrictedMode || req.ChannelBound || req.MCPToken != "" || req.HubSock != "" || len(req.MCPBridgeCmd) != 0 || req.RemoteSessionID != session || !strings.Contains(req.Prompt, focus) {
				t.Fatal("unexpected compact request")
			}
			f.request("POST", url+"/compact", nil, 409)
			f.run.finish <- "## Goal\nShip release"
			settled()
			got, err := f.store.GetThread(c.ID)
			must(t, err)
			rows, err := f.store.ListMessagesSummary(c.ID, 10)
			must(t, err)
			eq(t, len(rows), 2)
			eq(t, rows[0].Content, "prior text")
			m := rows[1]
			eq(t, m.Role, "handoff")
			eq(t, m.Status, "done")
			eq(t, got.RemoteSessionID, "")
			eq(t, got.ContextTokens, 0)
			eq(t, got.HistoryAfter, m.ID)
			eq(t, got.LastSummary, "original")
			eq(t, got.UnreadCount, 0)
			eq(t, m.Usage["trigger"], any("compact"))
			eq(t, m.Usage["focus"], any(focus))
			eq(t, m.Usage["remote_session_id_sha256"], any(fmt.Sprintf("%x", sha256.Sum256([]byte(session)))))
			eq(t, m.Usage["context_tokens_before"], any(float64(142000)))
			eq(t, m.Usage["context_window"], any(float64(200000)))
			f.request("POST", url+"/compact", response{}, 409)
			if export := string(f.request("GET", url+"/export", nil, 200)); !strings.Contains(export, "Ship release") || strings.Contains(export, session) {
				t.Fatal("incomplete export or session leak")
			}
			items, _, err := f.store.ClaimChannelOutbox("mock", 10)
			must(t, err)
			eq(t, len(items), 0)
			for _, reply := range []string{"fail", "capture", "last"} {
				f.request("POST", url+"/messages", response{"content": "continue"}, 200)
				req = receiveRun(t, f.run)
				eq(t, strings.Contains(req.Instruction(), "### Session handoff (compacted "), reply != "last")
				eq(t, strings.Contains(req.Instruction(), "Ship release"), reply != "last")
				if reply == "last" {
					eq(t, req.RemoteSessionID, "new-session")
				}
				f.run.finish <- reply
				settled()
			}
		})
	}
}

func TestCompactAbort(t *testing.T) {
	f, c, settled := compactFixture(t)
	url := "/api/threads/" + c.ID
	m, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Content: "prior"}, nil)
	must(t, err)
	_, err = f.store.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new("prior"), ContextTokens: new(333), HistoryAfter: &m.ID})
	must(t, err)
	for _, result := range []string{"stop", "fail", "error", "   "} {
		f.request("POST", url+"/compact", response{}, 200)
		receiveRun(t, f.run)
		if result == "stop" {
			f.request("POST", url+"/cancel", nil, 200)
		} else {
			f.run.finish <- result
		}
		settled()
		got, err := f.store.GetThread(c.ID)
		must(t, err)
		eq(t, got.RemoteSessionID, "prior")
		eq(t, got.HistoryAfter, m.ID)
		eq(t, got.ContextTokens, 333)
		rows, err := f.store.ListMessagesSummary(c.ID, 5)
		must(t, err)
		eq(t, len(rows), 1)
	}
}

func TestCompactGuards(t *testing.T) {
	f, c, settled := compactFixture(t)
	path := "/api/threads/" + c.ID
	f.request("POST", path+"/compact", nil, 409)
	f.request("POST", path+"/compact", response{"focus": strings.Repeat("字", 501)}, 400)
	f.request("POST", path+"/messages", response{"content": "test"}, 200)
	receiveRun(t, f.run)
	f.request("POST", path+"/compact", nil, 409)
	f.run.finish <- "answer"
	settled()
	q, err := f.store.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: c.ProjectID, ThreadID: c.ID, Content: "later"})
	must(t, err)
	f.request("POST", path+"/compact", nil, 409)
	_, err = f.store.DeleteQueuedTurn(c.ID, q.ID)
	must(t, err)
	f.request("POST", path+"/compact", response{"focus": strings.Repeat("字", 500)}, 200)
	req := receiveRun(t, f.run)
	if !strings.Contains(req.Instruction(), "answer") {
		t.Fatal("missing transcript without session")
	}
	f.run.finish <- "summary"
	settled()
	worker, err := f.store.CreateThread(model.Thread{ProjectID: c.ProjectID, WorktreeCleaned: true, RemoteSessionID: "prior"})
	must(t, err)
	f.request("POST", "/api/threads/"+worker.ID+"/compact", nil, 409)
}
