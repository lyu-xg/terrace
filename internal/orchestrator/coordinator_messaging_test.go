package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestAddressedNotifyIsSilentOutsideBoundRecipient(t *testing.T) {
	o, store, d, a, desk, _ := peerFixture(t)
	target, err := store.CreateThread(model.Thread{ProjectID: desk.ProjectID, Role: "coordinator", Title: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	bindTestChannel(t, o, target, "queue")
	handle := "release-review"
	_, err = store.UpdateThread(target.ID, model.ThreadPatch{Handle: &handle})
	if err != nil {
		t.Fatal(err)
	}
	marker, err := store.CreateMessage(model.Message{ThreadID: desk.ID, Role: "assistant", Content: "Before audit"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.MarkThreadRead(desk.ID, &marker.ID, false); err != nil {
		t.Fatal(err)
	}
	userSend(t, o, a.ID, "Send an update", "queue", "started")
	source := receive(t, d.runs)
	raw, err := peerTool(o, a, "message_coordinator", map[string]any{"to": "Birch/release-review", "message": "private body", "expect_reply": false})
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(map[string]any)
	if res["status"] != "queued" || res["kind"] != "notify" || res["recipient_thread_id"] != target.ID {
		t.Fatal(res)
	}
	in := receive(t, d.runs)
	if in.request.ThreadID != target.ID || !strings.Contains(in.request.TurnContext, "no reply requested") {
		t.Fatal(in.request)
	}
	audits, err := store.ListMessages(desk.ID, 20)
	if err != nil || len(audits) != 2 || audits[1].Role != "peer_audit" || audits[1].Content != "" || audits[1].Peer.ThreadID != target.ID {
		t.Fatalf("audit: %+v %v", audits, err)
	}
	desk, err = store.MarkThreadRead(desk.ID, &marker.ID, false)
	if err != nil || desk.UnreadCount != 0 {
		t.Fatal("silent audit affected unread", desk, err)
	}
	src, err := store.ListMessages(a.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	count, err := store.PendingPeerCount(a.ID, src[0].ID)
	if err != nil || count != 0 {
		t.Fatal(count, err)
	}
	in.finish <- "private local completion"
	waitIdle(t, o, target.ID)
	msg, err := store.GetThreadMessage(a.ID, res["message_id"].(string))
	if err != nil || msg.Peer.State != "delivered" || strings.Contains(msg.Content, "completion") {
		t.Fatal(msg, err)
	}
	source.finish <- "finished"
	waitIdle(t, o, a.ID)
	assertNoRun(t, d)
	outItems(t, store, 0)
}

func TestAddressedLocalAskAndRemoval(t *testing.T) {
	o, store, d, a, _, _ := peerFixture(t)
	target, err := store.CreateThread(model.Thread{ProjectID: a.ProjectID, Title: "Planning", Role: "coordinator"})
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, a.ID, "Ask planning", "queue", "started")
	root := receive(t, d.runs)
	if _, err := peerTool(o, a, "message_project_coordinator", map[string]any{"project_id": target.ProjectID, "message": "old"}); err == nil || !strings.Contains(err.Error(), "Unknown tool") || !strings.Contains(err.Error(), "message_coordinator") {
		t.Fatal(err)
	}
	if _, err := peerTool(o, a, "message_coordinator", map[string]any{"to": "planning", "message": "ask", "expect_reply": "false"}); err == nil {
		t.Fatal("accepted non-boolean")
	}
	if _, err = peerTool(o, a, "message_coordinator", map[string]any{"to": "planning", "message": "ask"}); err != nil {
		t.Fatal(err)
	}
	in := receive(t, d.runs)
	if in.request.ThreadID != target.ID || !strings.Contains(in.request.TurnContext, "in this project") {
		t.Fatal(in.request)
	}
	var problem *model.AddressError
	if _, err = peerTool(o, target, "message_coordinator", map[string]any{"to": a.ID, "message": "cycle"}); !errors.As(err, &problem) || problem.Code != "cycle" {
		t.Fatal(err)
	}
	root.finish <- "waiting"
	waitIdle(t, o, a.ID)
	in.finish <- "local answer"
	reply := receive(t, d.runs)
	if reply.request.ThreadID != a.ID || !strings.Contains(reply.request.Prompt, "local answer") {
		t.Fatal(reply.request)
	}
	o.mu.Lock()
	cause := o.activeCauseLocked(a.ID)
	o.mu.Unlock()
	if cause.Depth != 0 || len(cause.Ancestry) != 1 || cause.Ancestry[0] != a.ID {
		t.Fatal(cause)
	}
	resolved := "resolved"
	waitIdle(t, o, target.ID)
	if _, err = store.UpdateThread(target.ID, model.ThreadPatch{Status: &resolved}); !errors.Is(err, model.ErrCoordinatorInUse) {
		t.Fatalf("pending ask should protect target: %v", err)
	}
	reply.finish <- "done"
	waitIdle(t, o, a.ID)
	if _, err = store.UpdateThread(target.ID, model.ThreadPatch{Status: &resolved}); err != nil {
		t.Fatal(err)
	}
	userSend(t, o, a.ID, "Another root", "queue", "started")
	root = receive(t, d.runs)
	raw, err := peerTool(o, a, "message_coordinator", map[string]any{"to": target.ID, "message": "closed"})
	if err != nil || raw.(map[string]any)["code"] != "target_resolved" {
		t.Fatal(raw, err)
	}
	root.finish <- "done"
	assertNoRun(t, d)
}

func TestPausedNotifyReturnsReceipt(t *testing.T) {
	o, _, d, a, b, _ := peerFixture(t)
	userSend(t, o, b.ID, "running", "queue", "started")
	receive(t, d.runs)
	if _, err := o.CancelThread(context.Background(), b.ID); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, b.ID)
	userSend(t, o, a.ID, "independent", "queue", "started")
	root := receive(t, d.runs)
	raw, err := peerTool(o, a, "message_coordinator", map[string]any{"to": b.ID, "message": "info", "expect_reply": false})
	if err != nil || raw.(map[string]any)["code"] != "target_paused" {
		t.Fatal(raw, err)
	}
	root.finish <- "done"
	assertNoRun(t, d)
}

func TestNotifyDoesNotHoldAnAskersParentExchange(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	_, c, err := store.CreateProject(model.Project{Name: "Third", WorkspacePath: a.Workdir})
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, c.ID, "Busy", "queue", "started")
	busy := receive(t, d.runs)
	userSend(t, o, a.ID, "Ask B", "queue", "started")
	root := receive(t, d.runs)
	if _, err = peerTool(o, a, "message_coordinator", map[string]any{"to": b.ID, "message": "Question"}); err != nil {
		t.Fatal(err)
	}
	ask := receive(t, d.runs)
	root.finish <- "Waiting"
	waitIdle(t, o, a.ID)
	if _, err = peerTool(o, b, "message_coordinator", map[string]any{"to": c.ID, "message": "FYI", "expect_reply": false}); err != nil {
		t.Fatal(err)
	}
	ask.finish <- "Answer"
	back := receive(t, d.runs)
	if back.request.ThreadID != a.ID || !strings.Contains(back.request.Prompt, "Answer") {
		t.Fatal(back.request)
	}
	back.finish <- "Done"
	waitIdle(t, o, a.ID)
	busy.finish <- "Done"
	note := receive(t, d.runs)
	if note.request.ThreadID != c.ID {
		t.Fatal(note.request)
	}
	note.finish <- "Local"
	waitIdle(t, o, c.ID)
	assertNoRun(t, d)
}
