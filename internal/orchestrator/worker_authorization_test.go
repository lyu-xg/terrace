package orchestrator

import (
	"errors"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestWorkerAuthorizationRoutesToCoordinator(t *testing.T) {
	for _, tc := range []struct {
		name, mode        string
		cards, structured bool
	}{
		{"report_auto_all", "auto_all", true, false},
		{"report_standard", "standard", false, false},
		{"request_standard", "standard", true, true},
		{"request_auto_local", "auto_local", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, store, driver, _ := handoffFixture(t)
			o.approvalCards = tc.cards
			if _, err := o.UpdateProjectSettings(testProject, model.ProjectPatch{ApprovalMode: &tc.mode}); err != nil {
				t.Fatal(err)
			}
			userSend(t, o, testWorker, "Prepare update", "auto", "started")
			work := receive(t, driver.runs)
			tool := "report_to_coordinator"
			args := map[string]any{"status": "needs_user", "kind": "authorization", "owner": "user", "summary": "Sign-in is required", "details": "Connect the example service"}
			if tc.structured {
				tool = "request_approval"
				args = map[string]any{"category": "external_message", "action": "Send external message", "target": "team@example.test", "risk": "medium", "scope": "thread", "alternative": "Save a draft"}
			}
			result := toolCall(t, o, testWorker, "worker", tool, args)
			req, _ := result["pending_request"].(*model.ThreadRequest)
			if req == nil || req.Owner != "coordinator" || req.Kind != "authorization" || req.Approval != nil || req.NeedsUserInput() || result["approval"] != nil || result["decision"] == "approved" {
				t.Fatalf("unexpected routing: %+v, request %+v", result, req)
			}
			if tc.structured && result["status"] != "blocked" {
				t.Fatal(result)
			}
			retry := toolCall(t, o, testWorker, "worker", tool, args)
			if retry["pending_request"].(*model.ThreadRequest).ID != req.ID {
				t.Fatal("duplicate request")
			}
			coord := receive(t, driver.runs)
			for _, want := range []string{req.ID, "**blocked**"} {
				if !strings.Contains(coord.request.Prompt, want) {
					t.Fatal(coord.request.Prompt)
				}
			}
			if tc.structured {
				for _, v := range args {
					if !strings.Contains(coord.request.Prompt, v.(string)) {
						t.Fatal(coord.request.Prompt)
					}
				}
			} else if !strings.Contains(coord.request.Prompt, "Connect the example service") {
				t.Fatal(coord.request.Prompt)
			}
			work.finish <- "Blocked.\nNeeds from user | None"
			waitIdle(t, o, testWorker)
			p, err := store.GetProject(testProject)
			if err != nil || p.NeedsInputCount != 0 {
				t.Fatal(p, err)
			}
			asks, err := store.ListPendingAsks()
			if err != nil || len(asks) != 0 {
				t.Fatal(asks, err)
			}
			records, err := store.ListThreadApprovals(testWorker)
			if err != nil || len(records) != 0 {
				t.Fatal(records, err)
			}
			if _, err := o.DecideApproval(t.Context(), testWorker, req.ID, "approved", false, model.ApprovalActor{Name: "Example", Subject: "test:example"}); !errors.Is(err, model.ErrApprovalUnavailable) {
				t.Fatal(err)
			}
			coord.finish <- "Reviewing the dependency."
			waitIdle(t, o, coord.request.ThreadID)
			assertNoRun(t, driver)
		})
	}
}

func TestWorkerAuthorizationCoordinatorDecisionAndContinuation(t *testing.T) {
	for _, decision := range []string{"approved", "denied"} {
		t.Run(decision, func(t *testing.T) {
			o, store, driver, _ := standardApprovalFixture(t)
			desk, owner := coordinatorPair(t, store)
			userSend(t, o, owner.ID, "Prepare the example message", "auto", "started")
			assignment := receive(t, driver.runs)
			wid := spawnScopedWorker(t, o, owner)
			work := receive(t, driver.runs)
			args := map[string]any{"category": "external_message", "action": "Send external message", "target": "team@example.test", "scope": "once", "risk": "low"}
			blocked := toolCall(t, o, wid, "worker", "request_approval", args)["pending_request"].(*model.ThreadRequest)
			assignment.finish <- "Assigned."
			review := receive(t, driver.runs)
			if review.request.ThreadID != owner.ID || !strings.Contains(review.request.Prompt, blocked.ID) {
				t.Fatalf("wrong review destination: %s", review.request.ThreadID)
			}
			work.finish <- "Waiting for review."
			waitIdle(t, o, wid)
			card := toolCall(t, o, owner.ID, "coordinator", "request_approval", args)["approval"].(*model.Approval)
			asks, err := store.ListPendingAsks()
			if err != nil || len(asks) != 1 || asks[0].ThreadID != owner.ID || asks[0].RequestID != card.ID {
				t.Fatal(asks, err)
			}
			review.finish <- "Waiting for a decision."
			waitIdle(t, o, owner.ID)
			actor := model.ApprovalActor{Name: "Example", Subject: "test:fixture"}
			// Only a saved project grant may authorize the worker to retry.
			grant := decision == "approved"
			for range 2 {
				a, err := o.DecideApproval(t.Context(), owner.ID, card.ID, decision, grant, actor)
				if err != nil || a.DecisionSource != "direct" || a.Decision != decision {
					t.Fatal(a, err)
				}
			}
			resume := receive(t, driver.runs)
			if resume.request.ThreadID != owner.ID || !strings.Contains(resume.request.Prompt, card.ID) {
				t.Fatal(resume.request.ThreadID)
			}
			toolCall(t, o, owner.ID, "coordinator", "message_worker_thread", map[string]any{"thread_id": wid, "message": "Check the recorded permission or keep the draft private.", "mode": "queue"})
			follow := receive(t, driver.runs)
			if follow.request.ThreadID != wid || strings.Contains(follow.request.Prompt, "[Authenticated Terrace approval decision]") {
				t.Fatal(follow.request.Prompt)
			}
			if grant {
				record := toolCall(t, o, wid, "worker", "request_approval", args)["approval"].(*model.Approval)
				if record.RuleID == "" || record.DecisionSource != "project_rule" || record.DecidedBySubject != actor.Subject {
					t.Fatal(record)
				}
			}
			resume.finish <- "Follow-up sent."
			follow.finish <- "Review complete."
			report := receive(t, driver.runs)
			if report.request.ThreadID != owner.ID || !strings.Contains(report.request.Prompt, blocked.ID) {
				t.Fatal(report.request.Prompt)
			}
			report.finish <- "Complete."
			waitIdle(t, o, owner.ID)
			waitIdle(t, o, wid)
			for _, id := range []string{wid, owner.ID, desk.ID} {
				thread, err := store.GetThread(id)
				if err != nil || thread.PendingRequest != nil {
					t.Fatal(thread, err)
				}
			}
			records, err := store.ListThreadApprovals(wid)
			if err != nil || (!grant && len(records) != 0) || (grant && len(records) != 1) {
				t.Fatal(records, err)
			}
			assertNoRun(t, driver)
		})
	}
}

func TestWorkerAuthorizationReplaysToOwner(t *testing.T) {
	o, store, driver, path := standardApprovalFixture(t)
	desk, owner := coordinatorPair(t, store)
	userSend(t, o, owner.ID, "Check the branch", "auto", "started")
	receive(t, driver.runs)
	worker := spawnScopedWorker(t, o, owner)
	work := receive(t, driver.runs)
	res := toolCall(t, o, worker, "worker", "request_approval", map[string]any{
		"category": "git_push", "action": "Publish branch", "target": "origin example", "risk": "low", "scope": "project_rule",
	})
	req := res["pending_request"].(*model.ThreadRequest)
	work.finish <- "Awaiting review."
	waitIdle(t, o, worker)
	stopHandoffRunner(t, o)
	reopened, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	if err := reopened.ResetRunningThreadsOnBoot(); err != nil {
		t.Fatal(err)
	}
	restarted, after := handoffRunner(t, reopened)
	if err := restarted.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	review := receive(t, after.runs)
	if review.request.ThreadID != owner.ID {
		t.Fatal(review.request.ThreadID)
	}
	for _, want := range []string{req.ID, "origin example", `"scope":"once"`, `"risk":"high"`, "**blocked**"} {
		if !strings.Contains(review.request.Prompt, want) {
			t.Fatal(review.request.Prompt)
		}
	}
	review.finish <- "Review received."
	waitIdle(t, restarted, owner.ID)
	for _, id := range []string{owner.ID, desk.ID} {
		if rows, err := reopened.ListCoordinatorUpdates(id); err != nil || len(rows) != 0 {
			t.Fatal(rows, err)
		}
	}
	if asks, err := reopened.ListPendingAsks(); err != nil || len(asks) != 0 {
		t.Fatal(asks, err)
	}
}
