package orchestrator

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func coordinatorPair(t *testing.T, store *db.Database) (*model.Thread, *model.Thread) {
	t.Helper()
	a, err := store.GetCoordinatorThread(testProject)
	if err != nil || a == nil {
		t.Fatalf("default Coordinator: %v, %v", a, err)
	}
	b, err := store.CreateThread(model.Thread{Role: "coordinator", Title: "Review", ProjectID: testProject, Workdir: a.Workdir})
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func spawnScopedWorker(t *testing.T, o *Orchestrator, coord *model.Thread) string {
	t.Helper()
	result := toolCall(t, o, coord.ID, coord.Role, "spawn_worker_thread", map[string]any{
		"title": "Task for " + coord.Title, "brief": "Check fixtures", "workspace_mode": "shared",
	})
	return result["thread_id"].(string)
}

func TestConcurrentCoordinatorWorkerReports(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	a, b := coordinatorPair(t, store)
	workers := map[string]string{a.ID: spawnScopedWorker(t, o, a), b.ID: spawnScopedWorker(t, o, b)}
	// Completing both workers persists two transcripts and starts two more turns.
	// Bound the entire exchange; its correctness does not depend on per-turn latency.
	deadline := time.After(30 * time.Second)
	next := func() driverRun {
		t.Helper()
		select {
		case run := <-driver.runs:
			return run
		case <-deadline:
			t.Fatal("the workers and their Coordinators did not all start")
			return driverRun{}
		}
	}
	first, second := next(), next()
	for _, run := range []driverRun{first, second} {
		run.finish <- "Completed " + run.request.ThreadID
	}
	seen := map[string]bool{}
	for range workers {
		report := next()
		id := report.request.ThreadID
		if workers[id] == "" || seen[id] || !strings.Contains(report.request.Prompt, "Completed "+workers[id]) {
			t.Fatalf("unexpected recipient or report: %s, %s", id, report.request.Prompt)
		}
		seen[id] = true
		report.finish <- "Received"
	}
	for owner, worker := range workers {
		waitIdle(t, o, owner)
		messages, err := store.ListMessages(owner, 10)
		if err != nil {
			t.Fatal(err)
		}
		reports := 0
		for _, message := range messages {
			if message.Role == "worker_report" {
				reports++
				for _, other := range workers {
					if other != worker && strings.Contains(message.Content, other) {
						t.Fatalf("foreign worker in %s transcript: %s", owner, message.Content)
					}
				}
			}
		}
		if reports != 1 {
			t.Fatalf("%s received %d reports", owner, reports)
		}
	}
}

func TestApprovalBlocksOnlyOwningCoordinator(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	a, b := coordinatorPair(t, store)
	userSend(t, o, a.ID, "Prepare a release", "auto", "started")
	ask := receive(t, driver.runs)
	toolCall(t, o, a.ID, a.Role, "request_approval", map[string]any{
		"category": "git_push", "action": "Push release", "target": "origin", "risk": "high",
	})
	ask.finish <- "Waiting for approval."
	waitIdle(t, o, a.ID)
	workerA, workerB := spawnScopedWorker(t, o, a), spawnScopedWorker(t, o, b)
	first, second := receive(t, driver.runs), receive(t, driver.runs)
	first.finish <- "Worker complete"
	second.finish <- "Worker complete"
	waitIdle(t, o, workerA)
	waitIdle(t, o, workerB)
	report := receive(t, driver.runs)
	if report.request.ThreadID != b.ID || !strings.Contains(report.request.Prompt, workerB) {
		t.Fatalf("wrong delivery during approval: %+v", report.request)
	}
	blocked, err := o.CoordinatorActivity(a.ID)
	if err != nil || blocked.WaitingUserThreads != 1 || blocked.DeliverableCoordUpdates != 0 || blocked.ActiveTurns != 0 {
		t.Fatalf("blocked activity = %+v, %v", blocked, err)
	}
	active, err := o.CoordinatorActivity(b.ID)
	if err != nil || !active.CoordinatorRunning || active.WaitingUserThreads != 0 || active.DeliverableCoordUpdates != 1 {
		t.Fatalf("unblocked activity = %+v, %v", active, err)
	}
	total, err := o.ProjectActivity(testProject)
	if err != nil || total.DeliverableCoordUpdates != 1 || total.WaitingUserThreads != 1 || total.ActiveTurns != 1 {
		t.Fatalf("project activity = %+v, %v", total, err)
	}
	report.finish <- "Review complete"
	waitIdle(t, o, b.ID)
	updates, err := store.ListCoordinatorUpdates(a.ID)
	if err != nil || len(updates) != 1 || updates[0].WorkerThreadID != workerA || updates[0].DeliveryMessageID != "" {
		t.Fatalf("blocked report not preserved: %+v, %v", updates, err)
	}
}

func TestCoordinatorAdoptsRunningWorker(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	a, b := coordinatorPair(t, store)
	args := map[string]any{"thread_id": testWorker, "mode": "queue", "message": "First task"}
	toolCall(t, o, a.ID, a.Role, "message_worker_thread", args)
	first := receive(t, driver.runs)
	current, err := store.GetThread(testWorker)
	if err != nil || current.ParentThreadID == nil || *current.ParentThreadID != a.ID {
		t.Fatalf("first assignment owner: %+v, %v", current, err)
	}
	args["message"] = "Follow up"
	if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: b.ID, Role: b.Role}, "message_worker_thread", args); err == nil || !strings.Contains(err.Error(), a.ID) {
		t.Fatalf("missing owner-specific error: %v", err)
	}
	queue, err := store.ListQueuedTurns(testWorker)
	if err != nil || len(queue) != 0 {
		t.Fatalf("rejected assignment was queued: %v, %v", queue, err)
	}
	args["adopt"] = true
	toolCall(t, o, b.ID, b.Role, "message_worker_thread", args)
	queue, err = store.ListQueuedTurns(testWorker)
	if err != nil || len(queue) != 1 || queue[0].AuthorLabel != b.Title {
		t.Fatalf("adopted assignment has the wrong sender: %+v, %v", queue, err)
	}
	first.finish <- "Result from the original assignment"
	for range 2 {
		run := receive(t, driver.runs)
		switch run.request.ThreadID {
		case b.ID:
			if !strings.Contains(run.request.Prompt, "Result from the original assignment") {
				t.Fatalf("unexpected report: %s", run.request.Prompt)
			}
			run.finish <- "Received"
		case testWorker:
			run.finish <- "Follow-up complete"
		default:
			t.Fatalf("assignment routed to %s", run.request.ThreadID)
		}
	}
	last := receive(t, driver.runs)
	if last.request.ThreadID != b.ID || !strings.Contains(last.request.Prompt, "Follow-up complete") {
		t.Fatalf("unexpected final report: %+v", last.request)
	}
	last.finish <- "Received"
	waitIdle(t, o, b.ID)
}

func TestAdoptionDeliversWaitingWorkerHandoff(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	a, b := coordinatorPair(t, store)
	userSend(t, o, a.ID, "Finish local work", "auto", "started")
	receive(t, driver.runs)
	forwardHandoff(t, o, a.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Prepare a release",
	})
	run := receive(t, driver.runs)
	askHandoff(t, o)
	legacyWorkerRequest(t, path, store, false)
	run.finish <- "Waiting on the release decision."
	waitIdle(t, o, testWorker)

	forwardHandoff(t, o, b.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Check the decision first", "mode": "queue", "adopt": true,
	})
	handoff := receive(t, driver.runs)
	if handoff.request.ThreadID != b.ID || !strings.Contains(handoff.request.Prompt, "May I publish the draft?") {
		t.Fatalf("adopted handoff not delivered to new owner: %+v", handoff.request)
	}
	handoff.finish <- "Waiting for the user"
	waitIdle(t, o, b.ID)
}

func TestWorkerHandoffReactivatesResolvedOwner(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	_, b := coordinatorPair(t, store)
	worker, err := store.CreateThread(model.Thread{ProjectID: testProject, Title: "Audit", ParentThreadID: &b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := o.ResolveThread(t.Context(), b.ID, "Audit complete"); err != nil || resolved.Status != "resolved" {
		t.Fatalf("resolve owner: %+v, %v", resolved, err)
	}
	userSend(t, o, worker.ID, "Recheck the audit", "auto", "started")
	work := receive(t, driver.runs)
	toolCall(t, o, worker.ID, "worker", "report_to_coordinator", map[string]any{
		"status": "needs_user", "summary": "Which revision should I review?",
	})
	report := receive(t, driver.runs)
	if report.request.ThreadID != b.ID || !strings.Contains(report.request.Prompt, worker.ID) {
		t.Fatalf("wrong owner after resolve: %+v", report.request)
	}
	report.finish <- "Please confirm the revision."
	work.finish <- "Waiting for the revision."
	waitIdle(t, o, worker.ID)
	waitIdle(t, o, b.ID)
}

func TestCoordinatorWorkerScopeAndPersona(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	a, b := coordinatorPair(t, store)
	worker, err := store.CreateThread(model.Thread{ProjectID: testProject, Role: "worker", Title: "Review task", ParentThreadID: &b.ID})
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.GetProject(testProject)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*model.Thread{a, b} {
		ownedID, otherID := testWorker, worker.ID
		if c.ID == b.ID {
			ownedID, otherID = otherID, ownedID
		}
		list := func(args map[string]any) []map[string]any {
			return toolCall(t, o, c.ID, c.Role, "list_worker_threads", args)["workers"].([]map[string]any)
		}
		own := list(nil)
		if len(own) != 1 || own[0]["id"] != ownedID || own[0]["owner_thread_id"] != c.ID || own[0]["owner_title"] != c.Title {
			t.Fatalf("wrong owner scope: %+v", own)
		}
		if all := list(map[string]any{"scope": "project"}); len(all) != 2 {
			t.Fatalf("project scope: %+v", all)
		}
		if one := list(map[string]any{"thread_ids": []string{otherID}}); len(one) != 1 || one[0]["id"] != otherID {
			t.Fatalf("specific ID not found: %+v", one)
		}
		snapshot, err := o.BuildTurnSnapshot(*project, *c, "")
		if err != nil || !strings.Contains(snapshot, ownedID) || strings.Contains(snapshot, otherID) || !strings.Contains(snapshot, "other Coordinators: 1") {
			t.Fatalf("wrong snapshot for %s: %s, %v", c.ID, snapshot, err)
		}
		if _, err := store.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "Instructions from " + c.ID}, nil); err != nil {
			t.Fatal(err)
		}
	}
	siblings := toolCall(t, o, testWorker, "worker", "list_sibling_threads", nil)["threads"].([]map[string]any)
	var foundSibling bool
	for _, sibling := range siblings {
		if sibling["id"] == worker.ID {
			parent, ok := sibling["parent_thread_id"].(*string)
			foundSibling = ok && parent != nil && *parent == b.ID
		}
	}
	if !foundSibling {
		t.Fatalf("sibling list missing another Coordinator's worker and parent: %+v", siblings)
	}
	sys, err := o.BuildSystemContext(*project, *worker)
	if err != nil || !strings.Contains(sys, "thread://"+b.ID) || strings.Contains(sys, "thread://"+a.ID) {
		t.Fatalf("worker's owner link: %s, %v", sys, err)
	}
	intent, err := o.latestUserIntent(*worker)
	if err != nil || intent != "Instructions from "+b.ID {
		t.Fatalf("worker inherited another Coordinator's intent: %s, %v", intent, err)
	}
	o.SetHeadlessPersona(true, "You are the fixture assistant.")
	defaultPrompt, err := o.BuildSystemContext(*project, *a)
	if err != nil {
		t.Fatal(err)
	}
	peerPrompt, err := o.BuildSystemContext(*project, *b)
	if err != nil || peerPrompt != defaultPrompt || !strings.Contains(peerPrompt, "You are the fixture assistant.") {
		t.Fatalf("persona differs across Coordinators: %v", err)
	}
}

func TestPeerCoordinatorReportReplaysAfterRestart(t *testing.T) {
	for _, mode := range []string{"in-process", "detached"} {
		t.Run(mode, func(t *testing.T) {
			original, store, _, path := handoffFixture(t)
			a, b := coordinatorPair(t, store)
			worker, err := store.CreateThread(model.Thread{ProjectID: testProject, Title: "Review files", ParentThreadID: &b.ID})
			if err != nil {
				t.Fatal(err)
			}
			report, err := original.workerUpdateLocked(worker, "done", "Verified the fixtures.")
			if err != nil {
				t.Fatal(err)
			}
			report.ID = "update_review"
			source, err := store.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Content: "Verified the fixtures."}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateMessage(source.ID, model.MessagePatch{CoordinatorUpdate: &report}); err != nil {
				t.Fatal(err)
			}
			// Reopen a database containing a report input that has already been claimed.
			manager, id, files := detachedFixtureFiles(t)
			input := model.Message{ThreadID: b.ID, Role: "worker_report", Content: "Verified the fixtures.", CoordinatorUpdateIDs: []string{report.ID}}
			if mode == "detached" {
				state, err := json.Marshal(detachedState{Prompt: input.Content, SenderRole: input.Role, UpdateIDs: input.CoordinatorUpdateIDs})
				if err != nil {
					t.Fatal(err)
				}
				events := "{\"seq\":1,\"start\":{\"pid\":1,\"version\":\"fixture\"}}\n" +
					"{\"seq\":2,\"event\":{\"type\":\"text_delta\",\"data\":{\"delta\":\"Received\"}}}\n" +
					"{\"seq\":3,\"event\":{\"type\":\"done\",\"data\":{\"response\":\"Received\"}}}\n{\"seq\":4,\"exit\":{}}\n"
				if err := os.WriteFile(files.SpoolPath(), []byte(events), 0600); err != nil {
					t.Fatal(err)
				}
				_, _, err = store.CreateDetachedMessage(model.Message{ID: id, ThreadID: b.ID, Role: "assistant", Status: "streaming"},
					model.DetachedTurn{MessageID: id, ThreadID: b.ID, State: string(state), SpoolPath: files.SpoolPath(), ControlPath: files.ControlPath()}, &input, nil)
				if err != nil {
					t.Fatal(err)
				}
			} else if _, err := store.CreateMessage(input, nil); err != nil {
				t.Fatal(err)
			}
			stopHandoffRunner(t, original)
			reopened, err := db.Open(path, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reopened.Close() })
			if err := reopened.ResetRunningThreadsOnBoot(); err != nil {
				t.Fatal(err)
			}
			restarted, driver := handoffRunner(t, reopened)
			if mode == "detached" {
				restarted.runner = manager
			}
			if err := restarted.StartHubServer(); err != nil {
				t.Fatal(err)
			}
			if mode == "in-process" {
				replayed := receive(t, driver.runs)
				if replayed.request.ThreadID != b.ID || !strings.Contains(replayed.request.Prompt, input.Content) {
					t.Fatalf("unexpected replay: %+v", replayed.request)
				}
				replayed.emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "Received"}})
				replayed.finish <- "Received"
			}
			waitIdle(t, restarted, b.ID)
			updates, err := reopened.ListCoordinatorUpdateTargets(testProject)
			if err != nil || len(updates) != 0 {
				t.Fatalf("unacknowledged report: %+v, %v", updates, err)
			}
			messages, err := reopened.ListMessages(b.ID, 10)
			if err != nil || len(messages) != 2 || messages[0].Role != "worker_report" || messages[1].Status != "done" || !strings.Contains(messages[1].Content, "Received") {
				t.Fatalf("wrong peer transcript after replay: %+v, %v", messages, err)
			}
			foreign, err := reopened.ListMessages(a.ID, 10)
			if err != nil || len(foreign) != 0 {
				t.Fatalf("report replayed in default transcript: %+v, %v", foreign, err)
			}
		})
	}
}
