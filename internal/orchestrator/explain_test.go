package orchestrator

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestExplainWorkerCoordinatorIsolation(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil || coord == nil {
		t.Fatalf("get Coordinator: %v, %v", coord, err)
	}
	worker, err := o.SpawnWorker(t.Context(), testProject, "Explain", "Why?", "shared", "", nil, coord.ID, true,
		WorkerPlacement{ExplainContext: "Source paragraph"})
	if err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	activity, err := o.CoordinatorActivity(coord.ID)
	if err != nil || activity.RunningWorkers != 0 || activity.ActiveTurns != 0 {
		t.Errorf("Explain turn counted as Coordinator work: %+v, %v", activity, err)
	}
	project, err := o.ProjectActivity(testProject)
	if err != nil || project.RunningWorkers != 1 || project.ActiveTurns != 1 {
		t.Errorf("missing project activity: %+v, %v", project, err)
	}
	for _, args := range []map[string]any{
		nil, {"scope": "project"}, {"thread_ids": []string{testWorker, worker.ID}, "include_brief": true},
	} {
		rows := toolCall(t, o, coord.ID, coord.Role, "list_worker_threads", args)["workers"].([]map[string]any)
		if len(rows) != 1 || rows[0]["id"] != testWorker {
			t.Errorf("unexpected worker list for %v: %v", args, rows)
		}
	}
	siblings := toolCall(t, o, testWorker, "worker", "list_sibling_threads", nil)["threads"].([]map[string]any)
	if len(siblings) != 1 || siblings[0]["id"] != coord.ID {
		t.Errorf("unexpected sibling list: %v", siblings)
	}

	actor := mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: coord.Role}
	for _, tool := range []string{"message_worker_thread", "read_worker_thread", "get_worker_diff",
		"run_worker_check", "land_worker_thread", "cancel_worker_thread", "resolve_worker_thread"} {
		_, err := o.DispatchMCPTool(t.Context(), actor, tool, map[string]any{"thread_id": worker.ID, "message": "Check"})
		if err == nil || !strings.Contains(err.Error(), "Explain Worker") {
			t.Errorf("%s: expected Explain Worker rejection, got %v", tool, err)
		}
	}
	if o.LiveMessage(worker.ID) == nil {
		t.Fatal("Coordinator interrupted the Explain turn")
	}
	run.finish <- "Answer"
	waitIdle(t, o, worker.ID)
	assertNoRun(t, driver)
}

func TestExplainWorkerSilentAcrossRestart(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	a, b := coordinatorPair(t, store)
	worker, err := o.SpawnWorker(t.Context(), testProject, "Explain", "Why?", "worktree", "", nil, b.ID, true,
		WorkerPlacement{ExplainContext: "Source paragraph"})
	if err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	if run.request.ThreadID != worker.ID || worker.WorkspaceMode != "shared" || !strings.Contains(run.request.Prompt, "Source paragraph") {
		t.Fatal("unexpected Explain assignment")
	}
	id := mcp.Identity{ThreadID: worker.ID, ProjectID: testProject, Role: "worker"}
	for _, name := range []string{"report_to_coordinator", "request_approval", "project_memory_write"} {
		if _, err := o.DispatchMCPTool(t.Context(), id, name, map[string]any{"status": "blocked", "summary": "Wake up"}); err == nil {
			t.Fatalf("allowed %s", name)
		}
	}
	checkSilent := func(o *Orchestrator, store *db.Database, driver *testDriver, status string) {
		t.Helper()
		waitIdle(t, o, worker.ID)
		assertNoRun(t, driver)
		current, err := store.GetThread(worker.ID)
		if err != nil || current.Status != status {
			t.Fatalf("worker status, want %s: %v, %v", status, current, err)
		}
		for _, owner := range []*model.Thread{a, b} {
			if rows, err := store.ListMessages(owner.ID, 10); err != nil || len(rows) != 0 {
				t.Fatalf("unexpected Coordinator traffic: %v %v", rows, err)
			}
			if updates, err := store.ListCoordinatorUpdates(owner.ID); err != nil || len(updates) != 0 {
				t.Fatalf("unexpected pending update: %v %v", updates, err)
			}
		}
	}
	run.finish <- "Answer"
	checkSilent(o, store, driver, "done")
	stopHandoffRunner(t, o)

	reopened, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	next, d := handoffRunner(t, reopened)
	if err := next.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	// A stale notification flag on a restored input must not override the
	// persisted thread identity, even when the driver fails.
	_, err = next.submit(t.Context(), worker.ID, turnInput{
		prompt: "What else?", senderRole: "user", authorLabel: "User", notify: true, cause: model.NewRoutingCause(),
	}, "auto")
	if err != nil {
		t.Fatal(err)
	}
	follow := receive(t, d.runs)
	if follow.request.ThreadID != worker.ID || !strings.Contains(follow.request.SystemContext, "Work read-only") {
		t.Fatal("follow-up lost Explain role")
	}
	if strings.Contains(follow.request.TurnContext, "English report labels") {
		t.Error("Explain follow-up requested a Worker report")
	}
	follow.emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "fixture failure"}})
	follow.finish <- ""
	checkSilent(next, reopened, d, "error")

	userSend(t, next, worker.ID, "詳しく説明してください", "auto", "started")
	retry := receive(t, d.runs)
	if hint := retry.request.TurnContext; !strings.Contains(hint, "Japanese") || strings.Contains(hint, "English report labels") {
		t.Errorf("unexpected Explain language hint: %q", hint)
	}
	if ok, err := next.CancelThread(t.Context(), worker.ID); err != nil || !ok {
		t.Fatalf("user cancel: %v, %v", ok, err)
	}
	checkSilent(next, reopened, d, "idle")
}
