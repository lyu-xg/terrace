package orchestrator

import (
	"errors"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestWorkerBlockersStayWithParent(t *testing.T) {
	for _, mode := range []string{"standard", "auto_all"} {
		t.Run(mode, func(t *testing.T) {
			o, store, driver, _ := handoffFixture(t)
			if _, err := o.UpdateProjectSettings(testProject, model.ProjectPatch{ApprovalMode: &mode}); err != nil {
				t.Fatal(err)
			}
			parent, _ := coordinatorPair(t, store)
			userSend(t, o, parent.ID, "Prepare fixtures", "auto", "started")
			receive(t, driver.runs)
			for _, legacy := range [][2]string{{"needs_user", "sibling"}, {"blocked", "user"}, {"progress", "user"}} {
				status, owner := legacy[0], legacy[1]
				for _, kind := range []string{"dependency", "clarification", "review", "authorization", ""} {
					id := spawnScopedWorker(t, o, parent)
					run := receive(t, driver.runs)
					res := toolCall(t, o, id, "worker", "report_to_coordinator", map[string]any{
						"status": status, "kind": kind, "owner": owner, "summary": "Check the sample export",
					})
					if mode == "auto_all" && kind == "authorization" && !strings.Contains(res["instruction"].(string), "request_approval") {
						t.Fatal(res)
					}
					r := res["pending_request"].(*model.ThreadRequest)
					if r.Owner != "coordinator" || r.Approval != nil || res["recorded_status"] == "waiting_user" {
						t.Fatalf("%s %s: %+v", status, kind, r)
					}
					run.finish <- "Waiting on the export"
					waitIdle(t, o, id)
				}
			}
			asks, err := store.ListPendingAsks()
			if err != nil || len(asks) != 0 {
				t.Fatal(asks, err)
			}
		})
	}
}

func TestWorkerForwardedRecheck(t *testing.T) {
	for _, kind := range []string{"dependency", "authorization"} {
		for _, legacy := range []bool{false, true} {
			name := kind
			if legacy {
				name += "_legacy"
			}
			t.Run(name, func(t *testing.T) {
				o, store, driver, path := standardApprovalFixture(t)
				parent, other := coordinatorPair(t, store)
				userSend(t, o, testWorker, "Check the sample", "auto", "started")
				run := receive(t, driver.runs)
				intent := map[string]any{"category": "external_message", "action": "Send external message", "target": "team@example.test", "risk": "low"}
				block := func(reason string) *model.ThreadRequest {
					if kind == "authorization" {
						res := toolCall(t, o, testWorker, "worker", "request_approval", intent)
						if res["status"] != "blocked" || res["approval"] != nil {
							t.Fatal(res)
						}
						return res["pending_request"].(*model.ThreadRequest)
					}
					return toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
						"status": "blocked", "owner": "user", "kind": kind, "summary": reason,
					})["pending_request"].(*model.ThreadRequest)
				}
				first := block("Connect the sample account until status is ready.")
				notice := receive(t, driver.runs)
				run.finish <- "Blocked"
				notice.finish <- "Please check the sample."
				waitIdle(t, o, testWorker)
				waitIdle(t, o, parent.ID)
				if legacy {
					legacyWorkerRequest(t, path, store, false)
				}
				userSend(t, o, parent.ID, "Approved. Check again.", "auto", "started")
				reply := receive(t, driver.runs)
				send := func(actor, worker, id string) error {
					_, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ThreadID: actor, Role: "coordinator", ProjectID: testProject}, "message_worker_thread",
						map[string]any{"thread_id": worker, "request_id": id, "mode": "steer", "user_message": "Approved. Check again.", "adopt": true})
					return err
				}
				reject := func(err error) {
					t.Helper()
					if !errors.Is(err, model.ErrRequestUnavailable) {
						t.Fatalf("unexpected result: %v", err)
					}
				}
				reject(send(other.ID, testWorker, first.ID))
				reject(send(parent.ID, testWorker, "req_other"))
				if err := send(parent.ID, testWorker, first.ID); err != nil {
					t.Fatal(err)
				}
				check := receive(t, driver.runs)
				if !strings.Contains(check.request.Prompt, "[Coordinator reply to handoff "+first.ID+"]") ||
					!strings.Contains(check.request.Prompt, "Re-check") || !strings.Contains(check.request.TurnContext, "origin: Coordinator assignment") {
					t.Fatal(check.request.Prompt)
				}
				reject(send(parent.ID, testWorker, first.ID))
				second := block("Sample account is still disconnected.")
				if second.ID == first.ID || second.Owner != "coordinator" || second.Status != "pending" || (kind == "dependency" && !strings.Contains(second.Question, "still disconnected")) {
					t.Fatal(second)
				}
				reject(send(parent.ID, testWorker, first.ID))
				check.finish <- "Still blocked"
				waitIdle(t, o, testWorker)
				pending, err := store.GetThread(testWorker)
				if err != nil || pending.PendingRequest == nil || pending.PendingRequest.ID != second.ID {
					t.Fatal(pending, err)
				}
				records, err := store.ListThreadApprovals(testWorker)
				if err != nil || len(records) != 0 {
					t.Fatal(records, err)
				}
				if err := send(parent.ID, testWorker, second.ID); err != nil {
					t.Fatal(err)
				}
				done := receive(t, driver.runs)
				toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{"status": "done", "summary": "Check complete"})
				done.finish <- "Verified. No external action taken."
				waitIdle(t, o, testWorker)
				reject(send(parent.ID, testWorker, second.ID))
				res := toolCall(t, o, parent.ID, "coordinator", "resolve_worker_thread", map[string]any{"thread_id": testWorker})
				if res["status"] != "resolved" {
					t.Fatal(res)
				}
				assertNoRun(t, driver)
				reply.finish <- "Done"
			})
		}
	}
}

func TestWorkerStaleRequestResolution(t *testing.T) {
	o, store, driver, path := standardApprovalFixture(t)
	parent, other := coordinatorPair(t, store)
	userSend(t, o, parent.ID, "Check samples", "auto", "started")
	receive(t, driver.runs)
	var ids []string
	for _, kind := range []string{"dependency", "authorization"} {
		id := testWorker
		if len(ids) == 0 {
			userSend(t, o, id, "Check export", "auto", "started")
		} else {
			id = spawnScopedWorker(t, o, parent)
		}
		run := receive(t, driver.runs)
		res := toolCall(t, o, id, "worker", "report_to_coordinator", map[string]any{"kind": kind, "status": "blocked", "summary": "Check export"})
		ids = append(ids, res["pending_request"].(*model.ThreadRequest).ID)
		run.finish <- "Blocked"
		waitIdle(t, o, id)
	}
	legacyWorkerRequest(t, path, store, false)
	queued := forwardHandoff(t, o, parent.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Independent assignment", "mode": "steer",
	})
	if queued["action"] != "queued" {
		t.Fatal(queued)
	}
	resolve := func(actor, id string) error {
		_, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ThreadID: actor, ProjectID: testProject, Role: "coordinator"}, "resolve_worker_thread",
			map[string]any{"thread_id": testWorker, "dismiss_request_id": id})
		return err
	}
	if _, err := o.ResolveThread(t.Context(), testWorker, ""); !errors.Is(err, ErrOpenRequest) {
		t.Fatal(err)
	}
	_, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ThreadID: parent.ID, ProjectID: testProject, Role: "coordinator"},
		"resolve_worker_thread", map[string]any{"thread_id": testWorker})
	if !errors.Is(err, ErrOpenRequest) || !strings.Contains(err.Error(), "dismiss_request_id") || !strings.Contains(err.Error(), ids[0]) {
		t.Fatalf("missing exact dismissal hint: %v", err)
	}
	if !errors.Is(resolve(other.ID, ids[0]), model.ErrRequestUnavailable) || !errors.Is(resolve(parent.ID, ids[1]), model.ErrRequestUnavailable) {
		t.Fatal("wrong owner or request accepted")
	}
	if err := resolve(parent.ID, ids[0]); err != nil {
		t.Fatal(err)
	}
	thread, err := store.GetThread(testWorker)
	if err != nil || thread.Status != "resolved" || thread.PendingRequest != nil {
		t.Fatal(thread, err)
	}
	updates, err := store.ListCoordinatorUpdates(parent.ID)
	if err != nil || len(updates) != 1 || updates[0].RequestID != ids[1] {
		t.Fatal(updates, err)
	}
	assertNoRun(t, driver)
}

func TestWorkerForwardedReplySurvivesRestart(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	userSend(t, o, testWorker, "Check the fixture", "auto", "started")
	work := receive(t, driver.runs)
	res := toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{"status": "blocked", "summary": "Connect the sample service."})
	id := res["pending_request"].(*model.ThreadRequest).ID
	notice := receive(t, driver.runs)
	notice.finish <- "Checking"
	work.finish <- "Blocked"
	waitIdle(t, o, testWorker)
	waitIdle(t, o, parent.ID)
	stopHandoffRunner(t, o)
	// Stop at the durable boundary between the answer claim and runner start.
	reply := model.QueuedTurn{ProjectID: testProject, ThreadID: testWorker, AssignmentCoordinatorID: parent.ID, SenderRole: "coordinator", RequestID: id, Content: "Check again", NotifyCoordinatorOnDone: true}
	if _, err := store.EnqueueQueuedTurn(reply); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnqueueQueuedTurn(reply); !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatal(err)
	}
	if err := store.ResetRunningThreadsOnBoot(); err != nil {
		t.Fatal(err)
	}
	restarted, after := handoffRunner(t, store)
	if err := restarted.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	resumed := receive(t, after.runs)
	if resumed.request.ThreadID != testWorker || !strings.Contains(resumed.request.Prompt, "[Coordinator reply to handoff "+id+"]") {
		t.Fatal(resumed.request.Prompt)
	}
	resumed.finish <- "Verified"
	report := receive(t, after.runs)
	if report.request.ThreadID != parent.ID || !strings.Contains(report.request.Prompt, id) {
		t.Fatal(report.request.Prompt)
	}
	report.finish <- "Received"
	waitIdle(t, restarted, testWorker)
	waitIdle(t, restarted, parent.ID)
	if thread, err := store.GetThread(testWorker); err != nil || thread.PendingRequest != nil {
		t.Fatal(thread, err)
	}
	assertNoRun(t, after)
}

func TestWorkerParentCannotAnswerOrDismissApprovalCard(t *testing.T) {
	o, store, driver, path := standardApprovalFixture(t)
	parent, _ := coordinatorPair(t, store)
	userSend(t, o, testWorker, "Check sample", "auto", "started")
	work := receive(t, driver.runs)
	toolCall(t, o, testWorker, "worker", "request_approval", map[string]any{"category": "git_push", "action": "Push release branch", "target": "origin release", "risk": "high"})
	card := legacyWorkerRequest(t, path, store, true)
	notice := receive(t, driver.runs)
	work.finish <- "Waiting"
	notice.finish <- "Waiting"
	waitIdle(t, o, testWorker)
	waitIdle(t, o, parent.ID)
	if _, err := o.SubmitUserMessage(t.Context(), testWorker, "Approved", "", nil, "", "", "auto", card.ID); !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("direct reply to approval card: %v", err)
	}
	if _, _, err := o.ResolveUserThread(t.Context(), testWorker, true); !errors.Is(err, ErrOpenRequest) {
		t.Fatalf("user resolution with an approval card: %v", err)
	}
	for tool, args := range map[string]map[string]any{
		"message_worker_thread": {"thread_id": testWorker, "request_id": card.ID, "user_message": "Approved."},
		"resolve_worker_thread": {"thread_id": testWorker, "dismiss_request_id": card.ID, "cleanup_worktree": true},
	} {
		if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: parent.ID, Role: "coordinator"}, tool, args); !errors.Is(err, model.ErrRequestUnavailable) {
			t.Fatal(tool, err)
		}
	}
	thread, err := store.GetThread(testWorker)
	if err != nil || !thread.PendingRequest.NeedsUserInput() || thread.PendingRequest.Approval.Decision != "" {
		t.Fatal(thread, err)
	}
	assertNoRun(t, driver)
}

func TestWorkerAuthorizationRecheck(t *testing.T) {
	for _, tc := range []string{"directSame", "directDifferent", "directBlocked", "directDone", "followupDifferent", "followupBlocked", "followupDone", "policyFlip", "autoLocal", "projectRule"} {
		t.Run(tc, func(t *testing.T) {
			o, store, driver, _ := standardApprovalFixture(t)
			parent, _ := coordinatorPair(t, store)
			userSend(t, o, testWorker, "Prepare the sample notice", "auto", "started")
			run := receive(t, driver.runs)
			intent := map[string]any{"category": "external_message", "action": "Send external message", "target": "team@example.test", "risk": "low"}
			if tc == "autoLocal" {
				intent["category"], intent["action"], intent["target"] = "git_push", "Push sample branch", "sample"
			}
			approved := tc == "policyFlip" || tc == "autoLocal" || tc == "projectRule"
			first := toolCall(t, o, testWorker, "worker", "request_approval", intent)["pending_request"].(*model.ThreadRequest)
			notice := receive(t, driver.runs)
			run.finish <- "Blocked"
			notice.finish <- "Review required"
			waitIdle(t, o, testWorker)
			waitIdle(t, o, parent.ID)
			userSend(t, o, parent.ID, "Check status", "auto", "started")
			parentRun := receive(t, driver.runs)
			direct := strings.HasPrefix(tc, "direct")
			if direct {
				if _, err := o.SubmitUserMessage(t.Context(), testWorker, "Approved", "", nil, "", "", "auto", "req_stale"); !errors.Is(err, model.ErrRequestUnavailable) {
					t.Fatalf("stale direct reply: %v", err)
				}
				if tc == "directSame" {
					userSend(t, o, testWorker, "Approved", "auto", "started")
				} else if _, err := o.SubmitUserMessage(t.Context(), testWorker, "Approved", "", nil, "", "", "auto", first.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				toolCall(t, o, parent.ID, "coordinator", "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Retry checks", "mode": "queue"})
			}
			check := receive(t, driver.runs)
			current, err := store.GetThread(testWorker)
			if err != nil || current.PendingRequest == nil || current.PendingRequest.ID != first.ID {
				t.Fatal(current, err)
			}
			if direct {
				if current.PendingRequest.Status != "answering" || !strings.Contains(check.request.Prompt, "[Direct user reply to handoff "+first.ID+"]") || !strings.Contains(check.request.Prompt, "Text grants no permission") {
					t.Fatal(check.request.Prompt)
				}
			} else if current.PendingRequest.Status != "pending" {
				t.Fatal(current.PendingRequest)
			}
			switch tc {
			case "directDone", "followupDone":
				toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{"status": "done", "summary": "No action needed"})
			case "directBlocked", "followupBlocked":
				toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{"status": "blocked", "kind": "dependency", "summary": "Sample connection unavailable"})
			default:
				if strings.HasSuffix(tc, "Different") {
					intent["target"] = "other@example.test"
				}
				if tc == "policyFlip" || tc == "autoLocal" {
					mode := model.ApprovalModeAutoAll
					if tc == "autoLocal" {
						mode = model.ApprovalModeAutoLocal
					}
					if _, err := o.UpdateProjectSettings(testProject, model.ProjectPatch{ApprovalMode: &mode}); err != nil {
						t.Fatal(err)
					}
				}
				if tc == "projectRule" {
					if _, err := store.CreateApprovalRule(model.ApprovalRule{ProjectID: testProject, Category: "external_message", MatchMode: "exact", TargetPattern: "team@example.test", MaxRisk: "low"}, model.ApprovalActor{Name: "Operator", Subject: "sso:test"}); err != nil {
						t.Fatal(err)
					}
				}
				res := toolCall(t, o, testWorker, "worker", "request_approval", intent)
				if approved {
					current, err = store.GetThread(testWorker)
					if err != nil || current.PendingRequest != nil || res["status"] != "approved" {
						t.Fatal(current, res, err)
					}
				} else if res["status"] != "blocked" || res["approval"] != nil {
					t.Fatal(res)
				}
			}
			check.finish <- "Check complete"
			waitIdle(t, o, testWorker)
			current, err = store.GetThread(testWorker)
			if err != nil {
				t.Fatal(err)
			}
			pending := current.PendingRequest
			records, err := store.ListThreadApprovals(testWorker)
			if err != nil {
				t.Fatal(err)
			}
			if approved {
				if pending != nil || len(records) != 1 || records[0].Decision != "approved" {
					t.Fatal(pending, records)
				}
			} else if len(records) != 0 {
				t.Fatal(records)
			}
			switch tc {
			case "directDone", "policyFlip", "autoLocal", "projectRule":
				if res := toolCall(t, o, parent.ID, "coordinator", "resolve_worker_thread", map[string]any{"thread_id": testWorker}); res["status"] != "resolved" {
					t.Fatal(res)
				}
			case "followupDone":
				if pending == nil || pending.ID != first.ID {
					t.Fatal(pending)
				}
			default:
				if !pending.PendingCoordinatorHandoff() || pending.ID == first.ID || pending.SourceMessageID == first.SourceMessageID {
					t.Fatal(pending)
				}
				if strings.HasSuffix(tc, "Blocked") && pending.Question != "Sample connection unavailable" {
					t.Fatal(pending)
				}
				if strings.HasSuffix(tc, "Different") && !strings.Contains(pending.Question, "other@example.test") {
					t.Fatal(pending)
				}
			}
			parentRun.finish <- "Done"
		})
	}
}

func TestWorkerResolveAfterHandoffTurnError(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	parent, err := store.GetCoordinatorThread(testProject)
	if err != nil || parent == nil {
		t.Fatal(parent, err)
	}
	userSend(t, o, testWorker, "Review draft", "auto", "started")
	work := receive(t, driver.runs)
	req := toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
		"status": "blocked", "owner": "coordinator", "summary": "Check draft",
	})["pending_request"].(*model.ThreadRequest)
	notice := receive(t, driver.runs)
	work.emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "fixture failure"}})
	work.finish <- ""
	waitIdle(t, o, testWorker)
	w, err := store.GetThread(testWorker)
	if err != nil || w.Status != "error" || w.PendingRequest == nil || w.PendingRequest.ID != req.ID {
		t.Fatalf("missing handoff after worker error: %+v, %v", w, err)
	}
	toolCall(t, o, parent.ID, "coordinator", "resolve_worker_thread", map[string]any{
		"thread_id": testWorker, "dismiss_request_id": req.ID,
	})
	notice.finish <- "Closed"
	waitIdle(t, o, parent.ID)
	w, err = store.GetThread(testWorker)
	if err != nil || w.Status != "resolved" || w.PendingRequest != nil || w.UnreadCount != 0 {
		t.Fatal(w, err)
	}
}

func TestWorkerDefaultCoordinatorResolvesOrphanedSiblingAnswer(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	parent, other := coordinatorPair(t, store)
	w, err := store.CreateThread(model.Thread{ProjectID: testProject, Role: "worker"})
	if err != nil || w.ParentThreadID != nil || !parent.IsDefault {
		t.Fatal(w, parent, err)
	}
	w, err = store.UpsertThreadRequest(model.ThreadRequest{
		ProjectID: testProject, ThreadID: w.ID, Owner: "sibling", Kind: "dependency", Question: "Review fixture",
	}, model.PendingCoordinatorUpdate{})
	if err != nil {
		t.Fatal(err)
	}
	id := w.PendingRequest.ID
	idle := "idle"
	if _, err := store.UpdateThread(w.ID, model.ThreadPatch{Status: &idle}); err != nil {
		t.Fatal(err)
	}
	resolve := func(actor string) error {
		_, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ThreadID: actor, ProjectID: testProject, Role: "coordinator"},
			"resolve_worker_thread", map[string]any{"thread_id": w.ID, "dismiss_request_id": id})
		return err
	}
	if err := resolve(other.ID); !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatal(err)
	}
	reply, err := store.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: w.ID, ProjectID: testProject,
		SenderRole: "coordinator", AssignmentCoordinatorID: parent.ID, RequestID: id, Content: "Check again"})
	if err != nil {
		t.Fatal(err)
	}
	if err := resolve(parent.ID); !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("dismissed a queued reply: %v", err)
	}
	if _, err := store.DeleteQueuedTurn(w.ID, reply.ID); err != nil {
		t.Fatal(err)
	}
	if err := resolve(parent.ID); err != nil {
		t.Fatal(err)
	}
	current, err := store.GetThread(w.ID)
	if err != nil || current.Status != "resolved" || current.PendingRequest != nil {
		t.Fatal(current, err)
	}
	assertNoRun(t, driver)
}
