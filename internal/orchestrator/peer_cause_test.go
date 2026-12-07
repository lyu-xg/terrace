package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestWorkerRequestResumesDispatchCause(t *testing.T) {
	for _, kind := range []string{"approval", "question"} {
		t.Run(kind, func(t *testing.T) {
			o, store, drv, a, b, _ := peerFixture(t)
			bindTestChannel(t, o, a, "queue")
			channelSend(t, o, a, "root")
			parent := receive(t, drv.runs)
			o.mu.Lock()
			cause, origin := o.activeCauseLocked(a.ID), o.activeDeliveryLocked(a.ID)
			o.mu.Unlock()
			if cause == nil || origin == nil {
				t.Fatal("no parent cause/origin")
			}
			toolCall(t, o, a.ID, "coordinator", "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Handle this request", "mode": "queue"})
			work := receive(t, drv.runs)
			if kind == "approval" {
				toolCall(t, o, testWorker, "worker", "request_approval", map[string]any{"category": "external_message", "action": "Send", "target": "fixture", "risk": "low"})
			} else {
				askHandoff(t, o)
			}
			worker, err := store.GetThread(testWorker)
			if err != nil {
				t.Fatal(err)
			}
			req := worker.PendingRequest
			if req == nil || !req.Cause.SameCause(cause) || !req.ChannelOrigin.SameRequest(origin) || req.ChannelOrigin.FromChat() {
				t.Fatalf("request lost dispatch: %#v", req)
			}
			if kind == "approval" {
				_, err = o.DecideApproval(context.Background(), testWorker, req.ID, "approved", false, model.ApprovalActor{Name: "Fixture", Subject: "fixture"})
			} else {
				_, err = o.SubmitUserMessage(context.Background(), testWorker, "Yes", "User", nil, "", "", "queue", req.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			rows, err := store.ListQueuedTurns(testWorker)
			if err != nil || len(rows) != 1 || !rows[0].Cause.SameCause(cause) || !rows[0].ChannelOrigin.SameRequest(origin) {
				t.Fatalf("queued continuation: %+v %v", rows, err)
			}
			work.finish <- "Waiting"
			resumed := receive(t, drv.runs)
			o.mu.Lock()
			got := o.activeCauseLocked(testWorker)
			gotOrigin := o.activeDeliveryLocked(testWorker)
			o.mu.Unlock()
			if !got.SameCause(cause) || !gotOrigin.SameRequest(origin) {
				t.Fatal("resumed with different root or destination")
			}
			resumed.finish <- "Final worker result"
			waitIdle(t, o, testWorker)
			updates, err := store.ListCoordinatorUpdates(a.ID)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, row := range updates {
				var p model.WorkerUpdatePayload
				if err := json.Unmarshal([]byte(row.PayloadJSON), &p); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(p.Body, "Final worker result") {
					found = p.Cause.SameCause(cause) && p.Origin.SameRequest(origin)
				}
			}
			if !found {
				t.Fatalf("missing causally linked report: %+v", updates)
			}
			quietChannel(t, o, a)
			parent.finish <- "Wait"
			report := receive(t, drv.runs)
			o.mu.Lock()
			got = o.activeCauseLocked(a.ID)
			o.mu.Unlock()
			if !got.SameCause(cause) {
				t.Fatal("worker_report minted a new root")
			}
			if _, err := peerTool(o, a, "message_coordinator", map[string]any{"to": b.ID, "message": "FYI", "expect_reply": false}); err != nil {
				t.Fatal(err)
			}
			recv := receive(t, drv.runs)
			o.mu.Lock()
			child := o.activeCauseLocked(b.ID)
			o.mu.Unlock()
			if child == nil || child.RootID != cause.RootID || child.Depth != 1 {
				t.Fatalf("peer send from report: %+v", child)
			}
			recv.finish <- "local only"
			quietChannel(t, o, a)
			report.finish <- "done"
		})
	}
}

func TestNativeSteerSeparatesWebAssignmentRoots(t *testing.T) {
	o, store, drv, a, _, _ := peerFixture(t)
	drv.steer = func(context.Context, string, string) (bool, error) {
		t.Error("cross-root native injection")
		return false, nil
	}
	dispatch := func(msg string) {
		toolCall(t, o, a.ID, "coordinator", "message_worker_thread", map[string]any{"thread_id": testWorker, "message": msg, "mode": "steer"})
	}
	userSend(t, o, a.ID, "First root", "queue", "started")
	first := receive(t, drv.runs)
	dispatch("first task")
	old := receive(t, drv.runs)
	o.mu.Lock()
	r := o.activeCauseLocked(testWorker)
	o.mu.Unlock()
	first.finish <- "delegated"
	waitIdle(t, o, a.ID)
	userSend(t, o, a.ID, "Independent root", "queue", "started")
	second := receive(t, drv.runs)
	dispatch("second task")
	current := receive(t, drv.runs)
	o.mu.Lock()
	s := o.activeCauseLocked(testWorker)
	o.mu.Unlock()
	if r.SameCause(s) || s == nil || old.request.MCPToken == current.request.MCPToken || strings.Contains(current.request.Prompt, "first task") {
		t.Fatal("independent roots merged")
	}
	// Even for one root, distinct paths/depths are separate batches.
	var ids []string
	for _, c := range []*model.RoutingCause{r, r, s, s.AtSender("different"), s.ToReceiver("different")} {
		q, err := store.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: testWorker, ProjectID: a.ProjectID, SenderRole: "coordinator", Content: "steer", Cause: c})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, q.ID)
	}
	for _, want := range []int{2, 1, 1, 1} {
		o.mu.Lock()
		items, n, err := o.nextSteersLocked(testWorker, ids)
		o.mu.Unlock()
		if err != nil || n != want || len(items) != n {
			t.Fatalf("batch: %d %d %v", n, len(items), err)
		}
		for _, q := range items {
			_, err = store.DeleteQueuedTurn(testWorker, q.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
		ids = ids[n:]
	}
	current.finish <- "done"
	second.finish <- "delegated"
}

func TestDeferredNativeReportCarriesDispatchCause(t *testing.T) {
	o, store, drv, a, _, _ := peerFixture(t)
	bindTestChannel(t, o, a, "queue")
	channelSend(t, o, a, "initial")
	parent := receive(t, drv.runs)
	started, release := make(chan struct{}), make(chan struct{})
	drv.steer = func(ctx context.Context, _, _ string) (bool, error) {
		close(started)
		return true, waitFor(ctx, release)
	}
	toolCall(t, o, a.ID, "coordinator", "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Start"})
	work := receive(t, drv.runs)
	o.mu.Lock()
	cause, origin := o.activeCauseLocked(testWorker), o.activeDeliveryLocked(testWorker)
	o.mu.Unlock()
	events, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	result := make(chan error, 1)
	go func() {
		_, err := peerTool(o, a, "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Clarify"})
		result <- err
	}()
	receive(t, started)
	work.finish <- "Result while steering"
	for receive(t, events).Type != "message.done" {
	}
	if rows, err := store.ListCoordinatorUpdates(a.ID); err != nil || len(rows) != 0 {
		t.Fatalf("premature report: %v %v", rows, err)
	}
	close(release)
	if err := receive(t, result); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, testWorker)
	rows, err := store.ListCoordinatorUpdates(a.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("deferred report: %v %v", rows, err)
	}
	var payload model.WorkerUpdatePayload
	if err := json.Unmarshal([]byte(rows[0].PayloadJSON), &payload); err != nil || !payload.Cause.SameCause(cause) || !payload.Origin.SameRequest(origin) {
		t.Fatalf("deferred payload: %+v %v", payload, err)
	}
	quietChannel(t, o, a)
	parent.finish <- "done"
}
