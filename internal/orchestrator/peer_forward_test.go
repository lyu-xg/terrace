package orchestrator

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

// Keep B's ordinary turn alive after cancellation, as a driver with in-flight
// MCP calls can do. Dispatch via the usual tool handler while C owns the ask.
func TestForwardFencesOldTurnToolsAndFinal(t *testing.T) {
	o, store, driver, a, b, _ := peerFixture(t)
	_, c, err := store.CreateProject(model.Project{Name: "Cedar", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	bRun := receive(t, driver.runs)
	if !bRun.request.CanForwardAsk {
		t.Fatal("missing front desk tool")
	}
	o.mu.Lock()
	bTurn := o.threads[b.ID].active
	messageID := bTurn.live.ID
	cancel := bTurn.cancel
	bTurn.cancel = func() {}
	o.mu.Unlock()
	defer cancel()
	_, err = peerTool(o, b, "forward_request", map[string]any{"to": c.ID, "note": strings.Repeat("界", model.MaxForwardNoteRunes+1)})
	var invalid *model.AddressError
	if !errors.As(err, &invalid) || invalid.Code != "invalid_argument" {
		t.Fatal(err)
	}
	f := map[string]any{"to": c.ID, "note": "Check the release"}
	first, err := peerTool(o, b, "forward_request", f)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := peerTool(o, b, "forward_request", f)
	if err != nil || retry.(map[string]any)["exchange_id"] != first.(map[string]any)["exchange_id"] {
		t.Fatal(retry, err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"forward_request", map[string]any{"to": a.ID}}, {"message_coordinator", map[string]any{"to": c.ID, "message": "late"}},
		{"spawn_worker_thread", map[string]any{"title": "Late", "workspace_mode": "shared"}}, {"message_worker_thread", map[string]any{"thread_id": testWorker, "message": "late"}},
	} {
		_, err = peerTool(o, b, tc.name, tc.args)
		var e *model.AddressError
		if !errors.As(err, &e) || e.Code != "stale_peer_leg" {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	bRun.finish <- "Late text from B"
	waitIdle(t, o, b.ID)
	msg, err := store.GetThreadMessage(b.ID, messageID)
	if err != nil || msg.Status != "done" || strings.Contains(msg.Content, "stopped by user") {
		t.Fatal(msg, err)
	}
	cRun := receive(t, driver.runs)
	if cRun.request.ThreadID != c.ID || !strings.Contains(cRun.request.Prompt, "[Forwarding note from Birch]") || !strings.Contains(cRun.request.Prompt, "Which version ships?") {
		t.Fatal(cRun.request.Prompt)
	}
	cRun.finish <- "Only C can answer"
	reply := receive(t, driver.runs)
	if reply.request.ThreadID != a.ID || reply.request.CanForwardAsk || !strings.Contains(reply.request.Prompt, "Only C can answer") {
		t.Fatal(reply.request.Prompt)
	}
	reply.finish <- "Done"
	waitIdle(t, o, a.ID)
}

func TestForwardCrashBeforeOldDetachedCheckpoint(t *testing.T) {
	for _, mode := range []string{"committed", "missing_exit", "user_stopped", "asker_deleted_before", "asker_deleted_after"} {
		t.Run(mode, func(t *testing.T) {
			o, store, _, a, b, _ := peerFixture(t)
			_, c, err := store.CreateProject(model.Project{Name: "Cedar", WorkspacePath: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "question", Cause: model.NewRoutingCause()})
			if err != nil {
				t.Fatal(err)
			}
			legs, err := store.PeerDeliveries(b.ID)
			if err != nil || len(legs) != 1 {
				t.Fatal(legs, err)
			}
			old := legs[0]
			if err = store.StartPeerDelivery(old); err != nil {
				t.Fatal(err)
			}
			manager, id, files := detachedFixtureFiles(t)
			snapshot := detachedState{Peer: &old}
			if mode == "user_stopped" {
				snapshot.Reason = "stop"
			}
			raw, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			record := model.DetachedTurn{MessageID: id, ThreadID: b.ID, Token: "old-desk", State: string(raw), ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath()}
			_, _, err = store.CreateDetachedMessage(model.Message{ID: id, ThreadID: b.ID, Role: "assistant", Status: "streaming"}, record, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "asker_deleted_before" {
				_, err = store.ForwardPeerRequest(*b, old, model.PeerForward{To: c.ID, TargetID: c.ID})
			}
			if err != nil {
				t.Fatal(err)
			}
			deleted := strings.HasPrefix(mode, "asker_deleted")
			if deleted {
				if _, err = store.DeleteProject(a.ProjectID); err != nil {
					t.Fatal(err)
				}
			}
			spool := "{\"seq\":1,\"start\":{\"pid\":1,\"version\":\"fixture\"}}\n"
			if mode != "missing_exit" {
				spool += "{\"seq\":2,\"exit\":{}}\n"
			}
			if err = os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
				t.Fatal(err)
			}
			o.mu.Lock()
			o.runner = manager
			err = o.reattachTurnLocked(record)
			if err == nil && o.threads[b.ID].paused != (mode == "user_stopped") {
				t.Errorf("restored pause = %t", o.threads[b.ID].paused)
			}
			o.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			waitIdle(t, o, b.ID)
			msg, err := store.GetThreadMessage(b.ID, id)
			want := "done"
			if mode == "asker_deleted_before" {
				want = "interrupted"
			}
			if err != nil || msg == nil || msg.Status != want || strings.Contains(msg.Content, "stopped by user") {
				t.Fatal(msg, err)
			}
			legs, err = store.PeerDeliveries(c.ID)
			if deleted {
				if err != nil || len(legs) != 0 {
					t.Fatal(legs, err)
				}
				return
			}
			if err != nil || len(legs) != 1 || legs[0].Generation != 1 || legs[0].Started {
				t.Fatal(legs, err)
			}
		})
	}
}

func TestForwardRecoveryRejectsDifferentActiveLeg(t *testing.T) {
	for _, field := range []string{"receiver", "request", "generation", "server_owned"} {
		t.Run(field, func(t *testing.T) {
			o, store, _, a, b, _ := peerFixture(t)
			_, c, err := store.CreateProject(model.Project{Name: "Cedar", WorkspacePath: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "ask", Cause: model.NewRoutingCause()})
			if err != nil {
				t.Fatal(err)
			}
			legs, err := store.PeerDeliveries(b.ID)
			if err != nil || len(legs) != 1 {
				t.Fatal(legs, err)
			}
			old := legs[0]
			if err = store.StartPeerDelivery(old); err != nil {
				t.Fatal(err)
			}
			_, err = store.ForwardPeerRequest(*b, old, model.PeerForward{To: c.ID, TargetID: c.ID})
			if err != nil {
				t.Fatal(err)
			}
			legs, err = store.PeerDeliveries(c.ID)
			if err != nil || len(legs) != 1 {
				t.Fatal(legs, err)
			}
			current := legs[0]
			if err = store.StartPeerDelivery(current); err != nil {
				t.Fatal(err)
			}
			stale := current
			switch field {
			case "receiver":
				stale.Receiver = old.Receiver
			case "request":
				stale.RequestID = old.RequestID
			default:
				stale.Generation = old.Generation
			}
			o.mu.Lock()
			state := o.stateLocked(c.ID)
			state.active = &activeTurn{input: turnInput{peer: &stale}}
			// Leave A's reply queued so this test observes the committed receipt.
			o.stateLocked(a.ID).paused = true
			if field == "server_owned" {
				o.serverOwned = map[string]bool{c.ID: true}
			}
			err = o.recoverPeerDeliveriesLocked()
			state.active = nil
			o.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			reply, err := store.GetThreadMessage(a.ID, old.ID+"_reply")
			if err != nil || (reply == nil) != (field == "server_owned") {
				t.Fatal(reply, err)
			}
		})
	}
}

func TestRejectedForwardKeepsLocalAnswer(t *testing.T) {
	o, store, driver, a, b, _ := peerFixture(t)
	_, c, err := store.CreateProject(model.Project{Name: "Cedar", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.stateLocked(c.ID).paused = true
	o.mu.Unlock()
	if _, err = sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	deskRun := receive(t, driver.runs)
	_, err = peerTool(o, b, "forward_request", map[string]any{"to": c.ID})
	var rejected *model.AddressError
	if !errors.As(err, &rejected) || rejected.Code != "target_paused" {
		t.Fatal(err)
	}
	deskRun.finish <- "I can answer locally."
	reply := receive(t, driver.runs)
	if reply.request.ThreadID != a.ID || !strings.Contains(reply.request.Prompt, "I can answer locally.") {
		t.Fatal(reply.request.Prompt)
	}
	reply.finish <- "Received."
	waitIdle(t, o, a.ID)
}

func TestForwardedParentWaitsForChild(t *testing.T) {
	o, store, driver, a, b, _ := peerFixture(t)
	_, c, err := store.CreateProject(model.Project{Name: "Cedar", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, d, err := store.CreateProject(model.Project{Name: "Dogwood", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	receive(t, driver.runs)
	if _, err = peerTool(o, b, "forward_request", map[string]any{"to": c.ID}); err != nil {
		t.Fatal(err)
	}
	parent := receive(t, driver.runs)
	if _, err = sendQuestion(o, c, d); err != nil {
		t.Fatal(err)
	}
	child := receive(t, driver.runs)
	parent.finish <- "Consulting Dogwood."
	waitIdle(t, o, c.ID)
	child.finish <- "Child result"
	synthesis := receive(t, driver.runs)
	if synthesis.request.ThreadID != c.ID || synthesis.request.CanForwardAsk {
		t.Fatal(synthesis.request.ThreadID)
	}
	synthesis.finish <- "Cedar answer"
	answer := receive(t, driver.runs)
	if answer.request.ThreadID != a.ID || !strings.Contains(answer.request.Prompt, "Cedar answer") {
		t.Fatal(answer.request.Prompt)
	}
	answer.finish <- "Done"
	waitIdle(t, o, a.ID)
}

func TestForwardCompletionMatchesToolArguments(t *testing.T) {
	hop := &model.PeerHop{Address: "C", Note: "Today"}
	for _, tc := range []struct {
		to, note string
		matches  bool
	}{{"C", "Today", true}, {"C", "Tomorrow", false}, {"D", "Today", false}} {
		call := model.ToolCall{Name: "mcp__project_hub__forward_request", Parameters: map[string]any{"to": tc.to, "note": tc.note}}
		if matchesForwardCall(call, hop) != tc.matches {
			t.Fatal(tc)
		}
	}
}
