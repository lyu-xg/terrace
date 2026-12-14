package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/lyu-xg/terrace/internal/db"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestWorkerRequestResumesDispatchCause(t *testing.T) {
	for _, kind := range []string{"approval", "question"} {
		t.Run(kind, func(t *testing.T) {
			o, store, drv, a, b, path := peerFixture(t)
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
				legacyWorkerRequest(t, path, store, true)
			} else {
				askHandoff(t, o)
				legacyWorkerRequest(t, path, store, false)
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
	drv.steer = func(ctx context.Context, _, prompt string) (bool, error) {
		if strings.Contains(prompt, "from the user") {
			return true, nil
		}
		close(started)
		return true, waitFor(ctx, release)
	}
	toolCall(t, o, a.ID, "coordinator", "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Start"})
	work := receive(t, drv.runs)
	if _, err := o.SubmitUserMessage(context.Background(), testWorker, "Direct correction", "User", nil, "", "", "steer"); err != nil {
		t.Fatal(err)
	}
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

func TestWorkerReportsKeepIndependentRootBudgetsAcrossRestart(t *testing.T) {
	o, store, _, a, b, path := peerFixture(t)
	stopHandoffRunner(t, o)
	r, s := model.NewRoutingCause().AtSender(a.ID), model.NewRoutingCause().AtSender(a.ID)
	for range 4 {
		sender, err := store.CreateThread(model.Thread{ProjectID: a.ProjectID, Role: "coordinator", Title: "Earlier sender"})
		if err != nil {
			t.Fatal(err)
		}
		for range 4 {
			sent, err := store.SendPeerMessage(*sender, model.PeerSend{To: b.ID, TargetID: b.ID, Cause: r, Body: "earlier", Notify: true})
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.FailPeerDelivery(model.PeerDelivery{ID: sent[0].ID, Sender: sender.ID, Receiver: b.ID, RequestID: sent[1].ID, Notify: true}, "closed")
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, report := range []struct {
		cause *model.RoutingCause
		text  string
	}{{r, "Report R"}, {s, "Report S"}} {
		m, err := store.CreateMessage(model.Message{Role: "assistant", ThreadID: testWorker, Content: report.text, Status: "done", Cause: report.cause}, nil)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(model.WorkerUpdatePayload{Body: report.text, WorkerTitle: "Worker", Cause: report.cause})
		if err != nil {
			t.Fatal(err)
		}
		err = store.UpdateMessage(m.ID, model.MessagePatch{CoordinatorUpdate: &model.PendingCoordinatorUpdate{ID: "report_" + m.ID, ProjectID: a.ProjectID, WorkerThreadID: testWorker, PayloadJSON: string(payload)}})
		if err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	next, driver := handoffRunner(t, reopened)
	if err := next.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	first := receive(t, driver.runs)
	if !strings.Contains(first.request.Prompt, "Report R") || strings.Contains(first.request.Prompt, "Report S") {
		t.Fatal(first.request.Prompt)
	}
	args := map[string]any{"to": b.ID, "message": "after report", "expect_reply": false}
	var failure *model.AddressError
	if _, err := peerTool(next, a, "message_coordinator", args); !errors.As(err, &failure) || failure.Code != "send_limit" {
		t.Fatalf("root R replenished: %v", err)
	}
	first.finish <- "done R"
	second := receive(t, driver.runs)
	if !strings.Contains(second.request.Prompt, "Report S") {
		t.Fatal(second.request.Prompt)
	}
	if _, err := peerTool(next, a, "message_coordinator", args); err != nil {
		t.Fatal(err)
	}
	remote := receive(t, driver.runs)
	remote.finish <- "done"
	second.finish <- "done S"
}

func TestIndependentAssignmentDoesNotAnswerUnrelatedDependency(t *testing.T) {
	for _, queuedFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "queued-before-request", false: "queued-after-request"}[queuedFirst], func(t *testing.T) {
			o, store, drv, a, _, _ := peerFixture(t)
			bindTestChannel(t, o, a, "queue")
			channelSend(t, o, a, "old-channel")
			channel := receive(t, drv.runs)
			forwardHandoff(t, o, a.ID, "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Channel assignment", "mode": "queue"})
			work := receive(t, drv.runs)
			quietChannel(t, o, a)
			channel.finish <- "waiting"
			waitIdle(t, o, a.ID)
			userSend(t, o, a.ID, "Independent Web task", "queue", "started")
			web := receive(t, drv.runs)
			o.mu.Lock()
			webCause := o.activeCauseLocked(a.ID)
			o.mu.Unlock()
			queue := func() {
				forwardHandoff(t, o, a.ID, "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Queued Web assignment", "mode": "queue"})
			}
			block := func() {
				toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{"status": "blocked", "kind": "dependency", "owner": "coordinator", "summary": "Which channel release?"})
			}
			if queuedFirst {
				queue()
				block()
			} else {
				block()
				queue()
			}
			work.finish <- "Waiting for clarification"
			next := receive(t, drv.runs)
			o.mu.Lock()
			in := o.threads[testWorker].active.input
			o.mu.Unlock()
			if !in.cause.SameCause(webCause) || in.origin != nil || in.dependencyID != "" {
				t.Fatalf("Web work picked up channel dependency: %+v", in)
			}
			if _, err := o.reportToCoordinator(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: testWorker, Role: "worker"},
				map[string]any{"status": "blocked", "kind": "clarification", "summary": "Unrelated question"}); !errors.Is(err, model.ErrRequestUnavailable) {
				t.Fatalf("independent assignment replaced the open handoff: %v", err)
			}
			toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{"status": "done", "summary": "Web assignment finished"})
			next.finish <- "Web result"
			waitIdle(t, o, testWorker)
			worker, err := store.GetThread(testWorker)
			if err != nil || worker.PendingRequest == nil || worker.PendingRequest.Status != "pending" {
				t.Fatalf("other root closed request: %+v %v", worker, err)
			}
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
				if strings.Contains(p.Body, "Web result") {
					found = p.Cause.SameCause(webCause) && p.Origin == nil
				}
			}
			if !found {
				t.Fatal("wrong Web report return address")
			}
			web.finish <- "done"
			outItems(t, store, 0)
		})
	}
}

func TestStandaloneNotifyWaitsDurablyForServingProcess(t *testing.T) {
	o, store, drv, a, b, path := peerFixture(t)
	o.standalone = true
	userSend(t, o, a.ID, "notify in standalone", "queue", "started")
	user := receive(t, drv.runs)
	res, err := peerTool(o, a, "message_coordinator", map[string]any{"to": b.ID, "message": "later", "expect_reply": false})
	if err != nil || res.(map[string]any)["status"] != "queued" {
		t.Fatal(res, err)
	}
	user.finish <- "done"
	waitIdle(t, o, a.ID)
	assertNoRun(t, drv)
	stopHandoffRunner(t, o)
	rows, err := store.PeerDeliveries(b.ID)
	if err != nil || len(rows) != 1 || rows[0].Started {
		t.Fatal(rows, err)
	}
	other, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	next, d := handoffRunner(t, other)
	if err := next.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	run := receive(t, d.runs)
	if run.request.ThreadID != b.ID {
		t.Fatal(run.request)
	}
	run.finish <- "done"
	waitIdle(t, next, b.ID)
	assertNoRun(t, d)
	sent, err := other.GetThreadMessage(a.ID, res.(map[string]any)["message_id"].(string))
	if err != nil || sent.Peer.State != "delivered" {
		t.Fatal(sent, err)
	}
}
