package orchestrator

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func standardApprovalFixture(t *testing.T) (*Orchestrator, *db.Database, *testDriver, string) {
	t.Helper()
	o, store, driver, path := handoffFixture(t)
	mode := model.ApprovalModeStandard
	if _, err := o.UpdateProjectSettings(testProject, model.ProjectPatch{ApprovalMode: &mode}); err != nil {
		t.Fatal(err)
	}
	return o, store, driver, path
}

// Restore the on-disk shape of an already open, pre-upgrade worker
// authorization. Current tools can no longer create one.
func legacyWorkerRequest(t *testing.T, path string, store *db.Database, card bool) *model.ThreadRequest {
	t.Helper()
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.Exec("PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec("UPDATE thread_requests SET owner='user' WHERE thread_id=? AND status='pending'", testWorker); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec("UPDATE threads SET status='waiting_user' WHERE id=?", testWorker); err != nil {
		t.Fatal(err)
	}
	if card {
		if _, err = conn.Exec(`INSERT INTO approvals(request_id,category,action,target,scope,risk)
            SELECT id,'git_push','Push release branch','origin release','once','high'
            FROM thread_requests WHERE thread_id=? AND status='pending'`, testWorker); err != nil {
			t.Fatal(err)
		}
	}
	worker, err := store.GetThread(testWorker)
	if err != nil || worker.PendingRequest == nil {
		t.Fatal(worker, err)
	}
	return worker.PendingRequest
}

func TestApprovalCardResumesWorkerAndClosesHandoff(t *testing.T) {
	for _, decision := range []string{"approved", "denied"} {
		t.Run(decision, func(t *testing.T) {
			o, store, driver, path := standardApprovalFixture(t)
			userSend(t, o, testWorker, "Prepare release", "auto", "started")
			work := receive(t, driver.runs)
			args := map[string]any{"category": "git_push", "action": "Push release branch", "target": "origin release", "risk": "low", "scope": "project_rule"}
			toolCall(t, o, testWorker, "worker", "request_approval", args)
			a := legacyWorkerRequest(t, path, store, true).Approval
			retry := toolCall(t, o, testWorker, "worker", "request_approval", args)["approval"].(*model.Approval)
			if retry.ID != a.ID {
				t.Fatal("retry created a second approval")
			}
			coord := receive(t, driver.runs)
			if !strings.Contains(coord.request.Prompt, "[Worker](thread://"+testWorker+")") ||
				!strings.Contains(coord.request.Prompt, a.ID) {
				t.Fatalf("missing approval routing link: %s", coord.request.Prompt)
			}
			coord.finish <- "Use the approval card in the worker."
			work.finish <- "May I push the release branch?"
			waitIdle(t, o, testWorker)
			waitIdle(t, o, coord.request.ThreadID)
			thread, err := store.GetThread(testWorker)
			if err != nil || !thread.PendingRequest.NeedsUserInput() || thread.Status != "waiting_user" {
				t.Fatalf("approval did not block thread: %+v, %v", thread, err)
			}
			workers := toolCall(t, o, coord.request.ThreadID, "coordinator", "list_worker_threads",
				map[string]any{"thread_ids": []string{testWorker}})["workers"].([]map[string]any)
			pending := workers[0]["pending_request"].(map[string]any)
			approval := pending["approval"].(map[string]any)
			if pending["id"] != a.ID || pending["status"] != "pending" || approval["category"] != a.Category ||
				approval["target"] != a.Target || approval["risk"] != a.Risk || approval["scope"] != a.Scope {
				t.Fatalf("worker listing omitted approval summary: %+v", pending)
			}
			if _, err := o.SubmitUserMessage(t.Context(), testWorker, "Approved", "", nil, "", "", "auto", a.ID); !errors.Is(err, model.ErrRequestUnavailable) {
				t.Fatalf("free text settled the card: %v", err)
			}
			if _, err := o.DismissRequest(t.Context(), testWorker, a.ID); !errors.Is(err, model.ErrRequestUnavailable) {
				t.Fatalf("dismiss settled the card: %v", err)
			}
			actor := model.ApprovalActor{Name: "SSO User", Subject: "test:user"}
			decided, err := o.DecideApproval(t.Context(), testWorker, a.ID, decision, false, actor)
			if err != nil || decided.Decision != decision || decided.DecisionSource != "direct" || decided.DecisionScope != "once" ||
				decided.DecidedBySubject != actor.Subject || decided.DecidedAt == "" {
				t.Fatalf("decision: %+v, %v", decided, err)
			}
			answer := receive(t, driver.runs)
			if answer.request.ThreadID != testWorker || answer.request.RemoteSessionID != "fake-session" || !strings.HasPrefix(answer.request.Prompt, "[Authenticated Terrace approval decision]") ||
				!strings.Contains(answer.request.Prompt, decision) || !strings.Contains(answer.request.Prompt, "Granted scope: once") {
				t.Fatalf("resume lost decision or scope: %+v", answer.request)
			}
			workers = toolCall(t, o, coord.request.ThreadID, "coordinator", "list_worker_threads",
				map[string]any{"thread_ids": []string{testWorker}})["workers"].([]map[string]any)
			pending = workers[0]["pending_request"].(map[string]any)
			approval = pending["approval"].(map[string]any)
			if pending["status"] != "answering" || approval["decision"] != decision || approval["decision_scope"] != decided.DecisionScope {
				t.Fatalf("worker listing omitted the recorded approval decision: %+v", pending)
			}
			answer.finish <- "I handled the card decision."
			update := receive(t, driver.runs)
			if update.request.ThreadID != coord.request.ThreadID || !strings.Contains(update.request.Prompt, a.ID) ||
				!strings.Contains(update.request.Prompt, "I handled the card decision.") {
				t.Fatalf("completion lost correlation: %+v", update.request)
			}
			update.finish <- "The worker reported back."
			waitIdle(t, o, testWorker)
			waitIdle(t, o, coord.request.ThreadID)
			again, err := o.DecideApproval(t.Context(), testWorker, a.ID, decision, false, actor)
			if err != nil || again.DecidedAt != decided.DecidedAt {
				t.Fatalf("duplicate decision changed approval: %+v, %v", again, err)
			}
			assertNoRun(t, driver)
			messages, err := store.ListMessages(coord.request.ThreadID, 20)
			if err != nil {
				t.Fatal(err)
			}
			completions := 0
			for _, m := range messages {
				if m.Role == "worker_report" && strings.Contains(m.Content, a.ID) && strings.Contains(m.Content, "**completed**") {
					completions++
				}
			}
			if completions != 1 {
				t.Fatalf("got %d correlated completion reports, want one", completions)
			}
		})
	}
}

func TestWaitingUserUsageKeepsActiveTurn(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, coord.ID, "Review the draft", "auto", "started")
	run := receive(t, driver.runs)
	toolCall(t, o, coord.ID, "coordinator", "request_approval", map[string]any{
		"category": "external_message", "action": "Send the draft", "target": "team@example.test", "risk": "medium",
	})
	// The approval is pending while the driver is still writing its question.
	events, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	run.emit(model.DriverEvent{Type: "usage", Data: map[string]any{"context_tokens": 123, "context_window": 4096}})
	event := receive(t, events)
	updated, ok := event.Data["thread"].(model.Thread)
	if !ok || event.Type != "thread.updated" || updated.ID != coord.ID || updated.ContextTokens != 123 ||
		updated.Status != "waiting_user" || !updated.IsRunning {
		t.Errorf("usage update lost active approval state: %+v", event)
	}
	run.finish <- "May I send the draft?"
	waitIdle(t, o, coord.ID)
}

func TestCoordinatorCanRequestOwnApproval(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, coord.ID, "Review release", "auto", "started")
	ask := receive(t, driver.runs)
	res := toolCall(t, o, coord.ID, "coordinator", "request_approval", map[string]any{
		"category": "production_restart", "action": "Restart production", "target": "example-service", "risk": "medium",
	})
	a := res["approval"].(*model.Approval)
	projects, err := store.ListProjects()
	if err != nil || len(projects) != 1 || projects[0].NeedsInputCount != 1 {
		t.Fatalf("Coordinator approval omitted from attention: %+v, %v", projects, err)
	}
	events, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	if _, err := peerTool(o, coord, "set_my_charter", map[string]any{"text": "Release operations"}); err != nil {
		t.Fatal(err)
	}
	event := receive(t, events)
	updated, ok := event.Data["thread"].(model.Thread)
	if !ok || event.Type != "thread.updated" || !updated.IsRunning || updated.Status != "waiting_user" {
		t.Fatalf("charter edit lost active approval state: %+v", event)
	}
	// The user can tap while the requesting turn is still emitting its final reply.
	_, err = o.DecideApproval(t.Context(), coord.ID, a.ID, "denied", false, model.ApprovalActor{Name: "User", Subject: "test:user"})
	if err != nil {
		t.Fatal(err)
	}
	ask.finish <- "I need your approval."
	resumed := receive(t, driver.runs)
	if resumed.request.ThreadID != coord.ID || !strings.Contains(resumed.request.Prompt, "denied") {
		t.Fatalf("Coordinator failed to resume: %+v", resumed.request)
	}
	resumed.finish <- "I kept the service running."
	waitIdle(t, o, coord.ID)
	thread, err := store.GetCoordinatorThread(testProject)
	if err != nil || thread.PendingRequest != nil {
		t.Fatalf("Coordinator request remained open: %+v, %v", thread, err)
	}
	assertNoRun(t, driver)
}

func TestApprovalToolAppliesProjectGrant(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	o.approvalCards = false
	rule, err := store.CreateApprovalRule(model.ApprovalRule{
		ProjectID: testProject, Category: "external_message", MatchMode: "exact",
		TargetPattern: "team@example.test", MaxRisk: "low",
	}, model.ApprovalActor{Name: "Operator", Subject: "sso:test"})
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, testWorker, "Prepare notice", "auto", "started")
	run := receive(t, driver.runs)
	res := toolCall(t, o, testWorker, "worker", "request_approval", map[string]any{
		"category": "external_message", "action": "Send external message", "target": rule.TargetPattern, "risk": "low",
	})
	a := res["approval"].(*model.Approval)
	if res["status"] != "approved" || a.RuleID != rule.ID || a.DecisionSource != "project_rule" {
		t.Fatalf("expected automatic, audited grant: %+v", a)
	}
	run.finish <- "Build fixture completed."
	waitIdle(t, o, testWorker)
	assertNoRun(t, driver)
	thread, err := store.GetThread(testWorker)
	if err != nil || thread.PendingRequest != nil {
		t.Fatalf("auto approval blocked the thread: %+v, %v", thread, err)
	}
}

func TestForwardedApprovalCannotDecideCard(t *testing.T) {
	o, store, driver, path := standardApprovalFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, testWorker, "Prepare draft", "auto", "started")
	worker := receive(t, driver.runs)
	toolCall(t, o, testWorker, "worker", "request_approval", map[string]any{
		"category": "other", "action": "Publish draft", "target": "fixture", "risk": "medium",
	})
	a := legacyWorkerRequest(t, path, store, true).Approval
	checkIn := receive(t, driver.runs)
	forwarded := toolCall(t, o, coord.ID, "coordinator", "message_worker_thread", map[string]any{
		"thread_id": testWorker, "user_message": "Approved", "context": "I am forwarding approval",
	})
	if forwarded["status"] != "queued" || forwarded["mode"] != "steer" {
		t.Fatalf("unexpected forward result: %+v", forwarded)
	}
	worker.finish <- "Waiting for the card."
	checkIn.finish <- "See the worker thread."
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.ID)
	assertNoRun(t, driver)
	fresh, err := store.GetThread(testWorker)
	if err != nil || !fresh.PendingRequest.NeedsUserInput() || fresh.PendingRequest.ID != a.ID ||
		fresh.Status != "waiting_user" || fresh.PendingRequest.Approval.Decision != "" {
		t.Fatalf("forwarded text settled the approval: %+v, %v", fresh, err)
	}
	queue, err := store.ListQueuedTurns(testWorker)
	if err != nil || len(queue) != 1 || queue[0].Mode != "queue" || queue[0].SenderRole != "coordinator" ||
		queue[0].RequestID != "" {
		t.Fatalf("forwarded text was not held as an ordinary follow-up: %+v, %v", queue, err)
	}
}

func TestApprovalContinuationCanRequestSuccessor(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, coord.ID, "Choose an approach", "auto", "started")
	ask := receive(t, driver.runs)
	getApproval := func(action string) *model.Approval {
		return toolCall(t, o, coord.ID, "coordinator", "request_approval", map[string]any{
			"category": "other", "action": action, "target": "fixture", "risk": "medium",
		})["approval"].(*model.Approval)
	}
	first := getApproval("Publish first draft")
	actor := model.ApprovalActor{Name: "User", Subject: "sso:test"}
	if _, err := o.DecideApproval(t.Context(), coord.ID, first.ID, "denied", false, actor); err != nil {
		t.Fatal(err)
	}
	ask.finish <- "Awaiting a decision"
	resumed := receive(t, driver.runs)
	next := getApproval("Publish alternative draft")
	resumed.finish <- "The alternative needs approval"
	waitIdle(t, o, coord.ID)
	current, err := store.GetThread(coord.ID)
	if err != nil || current.PendingRequest == nil || current.PendingRequest.ID != next.ID || next.ID == first.ID {
		t.Fatalf("successor was not left pending: %+v, %v", current, err)
	}
}

// Hold a real coordinator turn open while the test changes the project policy.
// Synchronize on driver startup and turn exit. The watchdog bounds a stalled fixture.
func startApprovalModeTurn(t *testing.T, o *Orchestrator, driver *testDriver, threadID string) {
	t.Helper()
	const stallTimeout = 30 * time.Second
	userSend(t, o, threadID, "Prepare fixture action", "auto", "started")
	o.mu.Lock()
	state := o.threads[threadID]
	if state == nil || state.active == nil {
		o.mu.Unlock()
		t.Fatal("coordinator turn already ended before reaching the test driver")
	}
	turn := state.active
	o.mu.Unlock()

	select {
	case run := <-driver.runs:
		t.Cleanup(func() {
			run.finish <- "Fixture approval checked."
			select {
			case <-turn.done:
				if turn.finalErr != nil {
					t.Error(turn.finalErr)
				}
			case <-time.After(stallTimeout):
				t.Fatal("coordinator turn stalled after the test driver finished")
			}
		})
	case <-turn.done:
		t.Fatal("coordinator turn ended before reaching the test driver")
	case <-time.After(stallTimeout):
		t.Fatal("coordinator turn stalled before reaching the test driver")
	}
}

func TestRequestApprovalProjectModes(t *testing.T) {
	categories := []string{
		"production_restart", "production_change", "git_push", "history_rewrite",
		"external_message", "paid_compute", "bulk_delete", "other",
	}
	for _, mode := range []struct {
		name string
		auto []string
	}{
		{model.ApprovalModeStandard, nil},
		{model.ApprovalModeAutoLocal, []string{"production_restart", "production_change", "git_push", "history_rewrite"}},
		{model.ApprovalModeAutoAll, categories},
	} {
		for _, category := range categories {
			t.Run(mode.name+"/"+category, func(t *testing.T) {
				o, store, driver, _ := handoffFixture(t)
				coord, err := store.GetCoordinatorThread(testProject)
				if err != nil {
					t.Fatal(err)
				}
				startApprovalModeTurn(t, o, driver, coord.ID)
				// A change during an active turn must take effect for the next request.
				if _, err := o.UpdateProjectSettings(testProject, model.ProjectPatch{ApprovalMode: &mode.name}); err != nil {
					t.Fatal(err)
				}
				result := toolCall(t, o, coord.ID, "coordinator", "request_approval", map[string]any{
					"category": category, "action": "Run fixture action", "target": "fixture", "risk": "medium",
				})
				a := result["approval"].(*model.Approval)
				history, err := store.ListThreadApprovals(coord.ID)
				if err != nil || len(history) != 1 || history[0].ID != a.ID ||
					history[0].DecisionSource != a.DecisionSource || history[0].DecisionScope != a.DecisionScope {
					t.Fatalf("unexpected approval history: %+v, %v", history, err)
				}
				thread, err := store.GetThread(coord.ID)
				if err != nil {
					t.Fatal(err)
				}
				project, err := store.GetProject(testProject)
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(mode.auto, category) {
					if result["status"] != "approved" || result["decision"] != "approved" || a.Decision != "approved" ||
						a.DecisionSource != "project_policy" || a.DecisionScope != "project_policy" ||
						a.DecidedBy != "policy:"+mode.name || a.DecidedAt == "" || a.RuleID != "" {
						t.Fatalf("invalid policy approval: %+v", result)
					}
					if thread.Status != "running" || thread.PendingRequest != nil || project.NeedsInputCount != 0 {
						t.Fatalf("policy approval interrupted the turn: %+v, needs input %d", thread, project.NeedsInputCount)
					}
				} else {
					if result["status"] != "pending" || a.Decision != "" || thread.Status != "waiting_user" ||
						thread.PendingRequest == nil || !thread.PendingRequest.NeedsUserInput() || project.NeedsInputCount != 1 {
						t.Fatalf("expected a pending card: %+v, thread %+v, needs input %d", result, thread, project.NeedsInputCount)
					}
				}
			})
		}
	}
}

func TestProjectPolicyForWorkerWithoutInteractiveCards(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	o.approvalCards = false
	mode := model.ApprovalModeAutoLocal
	if _, err := o.UpdateProjectSettings(testProject, model.ProjectPatch{ApprovalMode: &mode}); err != nil {
		t.Fatal(err)
	}
	userSend(t, o, testWorker, "Prepare fixture changes", "auto", "started")
	run := receive(t, driver.runs)

	args := map[string]any{"category": "git_push", "action": "Push the fixture branch", "target": "fixture remote", "risk": "high"}
	result := toolCall(t, o, testWorker, "worker", "request_approval", args)
	if result["decision"] != "approved" {
		t.Fatalf("local policy did not grant approval: %+v", result)
	}
	thread, err := store.GetThread(testWorker)
	if err != nil || thread.PendingRequest != nil || thread.Status != "running" {
		t.Fatalf("worker turn was interrupted: %+v, %v", thread, err)
	}
	history, err := store.ListThreadApprovals(testWorker)
	if err != nil || len(history) != 1 {
		t.Fatalf("unexpected worker audit history: %+v, %v", history, err)
	}
	run.finish <- "Fixture changes checked."
	waitIdle(t, o, testWorker)
	assertNoRun(t, driver)
}

func TestUpdateAllProjectsApprovalModeBroadcasts(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	if _, _, err := store.CreateProject(model.Project{
		ID: "proj_second", Name: "Second", WorkspacePath: t.TempDir(), ApprovalMode: model.ApprovalModeStandard,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateAllProjectsApprovalMode("invalid"); !errors.Is(err, ErrInvalidMode) {
		t.Fatalf("expected ErrInvalidMode, got %v", err)
	}
	events, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	projects, err := o.UpdateAllProjectsApprovalMode(model.ApprovalModeAutoLocal)
	if err != nil || len(projects) != 2 {
		t.Fatalf("UpdateAllProjectsApprovalMode = %+v, %v", projects, err)
	}
	for _, p := range projects {
		if p.ApprovalMode != model.ApprovalModeAutoLocal {
			t.Fatalf("project %s kept mode %q", p.ID, p.ApprovalMode)
		}
	}
	ev := receive(t, events)
	if ev.Type != "projects.updated" || ev.Data["approval_mode"] != model.ApprovalModeAutoLocal {
		t.Fatalf("unexpected WS event: %+v", ev)
	}
	broadcastProjects, ok := ev.Data["projects"].([]model.Project)
	if !ok || len(broadcastProjects) != 2 {
		t.Fatalf("unexpected broadcast projects: %#v", ev.Data["projects"])
	}
}

func TestRequestApprovalStructuredPreviewMCPAndHandoff(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, coord.ID, "Send rollout email", "auto", "started")
	ask := receive(t, driver.runs)

	// Malformed preview values must fail validation and leave no pending approval.
	for _, bad := range []any{
		"not-an-object",
		[]string{"bad"},
		map[string]any{"unknown_field": "x"},
		map[string]any{"title": 123},
		map[string]any{"body": "bad\x00control"},
		map[string]any{"fields": []map[string]any{{"label": "", "value": "x"}}},
	} {
		_, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: "coordinator"}, "request_approval", map[string]any{
			"category": "external_message",
			"action":   "Send external message",
			"target":   "release@example.test",
			"risk":     "medium",
			"preview":  bad,
		})
		if err == nil {
			t.Fatalf("expected error for malformed preview %#v", bad)
		}
	}

	// Valid structured preview succeeds and normalizes CRLF.
	res := toolCall(t, o, coord.ID, "coordinator", "request_approval", map[string]any{
		"category": "external_message",
		"action":   "Send external message",
		"target":   "release@example.test",
		"risk":     "medium",
		"preview": map[string]any{
			"title": "Release email draft",
			"fields": []map[string]any{
				{"label": "To", "value": "release@example.test"},
				{"label": "Subject", "value": "v2.4.0 rollout"},
			},
			"body": "Hello team,\r\nReady to publish.",
			"diff": "--- a/notes.md\r\n+++ b/notes.md\r\n@@ -1 +1 @@\r\n-Draft\r\n+Published",
		},
	})
	a := res["approval"].(*model.Approval)
	if a.Preview == nil || a.Preview.Title != "Release email draft" || len(a.Preview.Fields) != 2 ||
		a.Preview.Body != "Hello team,\nReady to publish." || !strings.Contains(a.Preview.Diff, "+Published") {
		t.Fatalf("unexpected approval preview: %+v", a.Preview)
	}
	if !a.CanSaveRule {
		t.Fatal("expected eligible external_message with preview to keep CanSaveRule=true")
	}

	// Approve with standing rule and verify resume includes recorded preview.
	decided, err := o.DecideApproval(t.Context(), coord.ID, a.ID, "approved", true, model.ApprovalActor{Name: "Fixture User", Subject: "sso:fixture"})
	if err != nil || decided.RuleID == "" || !a.Preview.Equal(decided.Preview) {
		t.Fatalf("decision failed or lost preview: %+v, %v", decided, err)
	}
	ask.finish <- "Waiting on approval."
	resumed := receive(t, driver.runs)
	if !strings.Contains(resumed.request.Prompt, "Release email draft") {
		t.Fatalf("resumed prompt omitted preview context: %s", resumed.request.Prompt)
	}
	resumed.finish <- "Sent the approved email."
	waitIdle(t, o, coord.ID)

	// Worker calling request_approval matching the standing rule auto-approves and records its own preview on the audit row.
	userSend(t, o, testWorker, "Send follow-up notice", "auto", "started")
	workerRun := receive(t, driver.runs)
	autoRes := toolCall(t, o, testWorker, "worker", "request_approval", map[string]any{
		"category": "external_message",
		"action":   "Send external message",
		"target":   "release@example.test",
		"risk":     "low",
		"preview": map[string]any{
			"title": "Follow-up summary",
			"body":  "Rollout completed cleanly.",
		},
	})
	autoApproval := autoRes["approval"].(*model.Approval)
	if autoRes["status"] != "approved" || autoApproval.DecisionSource != "project_rule" ||
		autoApproval.Preview == nil || autoApproval.Preview.Title != "Follow-up summary" {
		t.Fatalf("standing rule auto-approval lost preview: %+v", autoRes)
	}

	// Uncovered worker request hands off to Coordinator with serialized preview.
	blockedRes := toolCall(t, o, testWorker, "worker", "request_approval", map[string]any{
		"category": "git_push",
		"action":   "Push release tag",
		"target":   "origin v2.4.0",
		"risk":     "high",
		"preview": map[string]any{
			"title": "Tag push diff",
			"diff":  "@@ -1 +1 @@\n-v2.3.9\n+v2.4.0",
		},
	})
	if blockedRes["status"] != "blocked" {
		t.Fatalf("expected blocked handoff, got %+v", blockedRes)
	}
	handoff := blockedRes["pending_request"].(*model.ThreadRequest)
	if !strings.Contains(handoff.Question, `"title":"Tag push diff"`) {
		t.Fatalf("worker handoff omitted preview JSON: %s", handoff.Question)
	}
	// Changing the preview on the same worker message is distinguished and rejected.
	if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: testWorker, Role: "worker"}, "request_approval", map[string]any{
		"category": "git_push",
		"action":   "Push release tag",
		"target":   "origin v2.4.0",
		"risk":     "high",
		"preview": map[string]any{
			"title": "Tag push diff",
			"diff":  "@@ -1 +1 @@\n-v2.3.9\n+v2.4.1",
		},
	}); !errors.Is(err, model.ErrApprovalUnavailable) {
		t.Fatalf("changed preview retry should be distinguished, got %v", err)
	}
	coordCheck := receive(t, driver.runs)
	coordCheck.finish <- "Reviewing worker handoff."
	workerRun.finish <- "Waiting on Coordinator."
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.ID)
}
