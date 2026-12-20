package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func handoffFixture(t *testing.T) (*Orchestrator, *db.Database, *testDriver, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "projects.db")
	store, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if _, _, err := store.CreateProject(model.Project{ID: testProject, Name: "Handoffs", WorkspacePath: filepath.Dir(path)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateThread(model.Thread{ID: testWorker, ProjectID: testProject, Title: "Worker"}); err != nil {
		t.Fatal(err)
	}
	o, driver := handoffRunner(t, store)
	return o, store, driver, path
}

func handoffRunner(t *testing.T, store *db.Database) (*Orchestrator, *testDriver) {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "t-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	driver := &testDriver{runs: make(chan driverRun, 32)}
	o := New(Options{Store: store, ApprovalCards: true, Drivers: func(string) (model.AgentDriver, error) { return driver, nil },
		DataDirs: DataDirs{HubSockPath: filepath.Join(sockDir, "hub.sock")}})
	t.Cleanup(func() { stopHandoffRunner(t, o) })
	return o, driver
}

func stopHandoffRunner(t *testing.T, o *Orchestrator) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := o.StopHubServer(ctx); err != nil {
		t.Fatal(err)
	}
}

func askHandoff(t *testing.T, o *Orchestrator) {
	t.Helper()
	toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
		"status": "needs_user", "summary": "May I publish the draft?",
	})
}

func TestHandoffSurvivesStopAndRestart(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
	receive(t, driver.runs)
	askHandoff(t, o)
	legacyWorkerRequest(t, path, store, false)
	receive(t, driver.runs)
	asked, err := store.GetThread(testWorker)
	if err != nil || asked.PendingRequest == nil || asked.PendingRequest.SourceMessageID == "" {
		t.Fatalf("missing persisted request anchor: %+v, %v", asked, err)
	}
	stopHandoffRunner(t, o)
	reopened, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.ResetRunningThreadsOnBoot(); err != nil {
		t.Fatal(err)
	}
	worker, err := reopened.GetThread(testWorker)
	if err != nil || worker.Status != "waiting_user" || !worker.PendingRequest.NeedsUserInput() ||
		worker.PendingRequest.ID != asked.PendingRequest.ID || worker.PendingRequest.SourceMessageID != asked.PendingRequest.SourceMessageID {
		t.Fatalf("stopped request after reboot = %+v, %v", worker, err)
	}
}

func TestHandoffHoldsEarlierFIFO(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
	worker := receive(t, driver.runs)
	userSend(t, o, testWorker, "Ordinary FIFO", "queue", "queued")
	askHandoff(t, o)
	legacyWorkerRequest(t, path, store, false)
	receive(t, driver.runs)
	o.mu.Lock()
	turn := o.threads[testWorker].active
	o.mu.Unlock()
	worker.finish <- "May I publish the draft?"
	receive(t, turn.done)
	thread, _ := store.GetThread(testWorker)
	queue, _ := store.ListQueuedTurns(testWorker)
	o.mu.Lock()
	workerState := o.threads[testWorker]
	running := workerState != nil && workerState.active != nil
	o.mu.Unlock()
	if thread.Status != "waiting_user" || len(queue) != 1 || running {
		t.Fatalf("FIFO crossed human gate: status=%s queue=%+v", thread.Status, queue)
	}
}

func TestHandoffDirectAnswerReportsExactlyOnce(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
	worker := receive(t, driver.runs)
	askHandoff(t, o)
	legacyWorkerRequest(t, path, store, false)
	coord := receive(t, driver.runs)
	waiting, _ := store.GetThread(testWorker)
	if !waiting.PendingRequest.NeedsUserInput() {
		t.Fatalf("missing pending request: %+v", waiting)
	}
	id := waiting.PendingRequest.ID
	coord.finish <- "Please answer in the worker"
	worker.finish <- "May I publish the draft?"
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.request.ThreadID)

	userSend(t, o, testWorker, "Keep it private", "auto", "started")
	answer := receive(t, driver.runs)
	answering, _ := store.GetThread(testWorker)
	if answering.PendingRequest == nil || answering.PendingRequest.ID != id || answering.PendingRequest.Status != "answering" {
		t.Fatalf("request did not move to answering: %+v", answering)
	}
	if answer.request.RemoteSessionID != "fake-session" ||
		!strings.Contains(answer.request.SystemContext, "direct user message") {
		t.Fatalf("answer lost session or provenance: %+v", answer.request)
	}
	answer.finish <- "I kept the draft private."
	outcome := receive(t, driver.runs)
	if outcome.request.ThreadID != coord.request.ThreadID ||
		!strings.Contains(outcome.request.Prompt, "I kept the draft private.") || !strings.Contains(outcome.request.Prompt, id) {
		t.Fatalf("missing correlated outcome: %+v", outcome.request)
	}
	outcome.finish <- "Thanks"
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.request.ThreadID)

	userSend(t, o, testWorker, "An unrelated question", "auto", "started")
	local := receive(t, driver.runs)
	local.finish <- "Stays local"
	waitIdle(t, o, testWorker)
	assertNoRun(t, driver)
	messages, _ := store.ListMessages(coord.request.ThreadID, 20)
	var outcomes int
	for _, message := range messages {
		if message.Role == "worker_report" && strings.Contains(message.Content, "I kept the draft private.") {
			outcomes++
		}
	}
	if outcomes != 1 {
		t.Fatalf("outcome appears %d times", outcomes)
	}
	if pending, err := store.ListCoordinatorUpdates(coord.request.ThreadID); err != nil || len(pending) != 0 {
		t.Fatalf("unrelated turn left Coordinator updates: %+v, %v", pending, err)
	}
}

func forwardHandoff(t *testing.T, o *Orchestrator, coord, tool string, args map[string]any) map[string]any {
	t.Helper()
	result, err := o.DispatchMCPTool(context.Background(), mcp.Identity{
		ProjectID: testProject, ThreadID: coord, Role: "coordinator",
	}, tool, args)
	if err != nil {
		t.Fatal(err)
	}
	return result.(map[string]any)
}

func TestHandoffOutboxReplaysAfterBoot(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, coord.ID, "Keep the Coordinator busy", "auto", "started")
	receive(t, driver.runs)
	userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
	worker := receive(t, driver.runs)
	askHandoff(t, o)
	legacyWorkerRequest(t, path, store, false)
	thread, _ := store.GetThread(testWorker)
	id := thread.PendingRequest.ID
	userSend(t, o, testWorker, "Declined", "queue", "queued")
	thread, _ = store.GetThread(testWorker)
	if thread.PendingRequest == nil || thread.PendingRequest.Status != "answering" {
		t.Fatalf("queued answer did not claim the request: %+v", thread)
	}
	worker.finish <- "May I publish the draft?"
	reply := receive(t, driver.runs)
	if !strings.Contains(reply.request.Prompt, id) || !strings.HasSuffix(reply.request.Prompt, "Declined") {
		t.Fatalf("unexpected reply prompt: %q", reply.request.Prompt)
	}
	reply.finish <- "Draft remains private."
	waitIdle(t, o, testWorker)
	thread, _ = store.GetThread(testWorker)
	items, err := store.ListCoordinatorUpdates(coord.ID)
	if err != nil || len(items) != 2 || thread.PendingRequest != nil {
		t.Fatalf("request/outbox before restart: %+v, %+v, %v", thread.PendingRequest, items, err)
	}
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
	update := receive(t, after.runs)
	if update.request.ThreadID != coord.ID || strings.Count(update.request.Prompt, id) != 2 ||
		!strings.Contains(update.request.Prompt, "Draft remains private.") {
		t.Fatalf("outbox did not replay the handoff and the outcome: %+v", update.request)
	}
	// Interrupt the Coordinator after the transcript row exists. Boot must
	// resume processing without inserting another copy of that row.
	stopHandoffRunner(t, restarted)
	if err := reopened.ResetRunningThreadsOnBoot(); err != nil {
		t.Fatal(err)
	}
	again, afterAgain := handoffRunner(t, reopened)
	if err := again.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	replayed := receive(t, afterAgain.runs)
	if replayed.request.Prompt != update.request.Prompt {
		t.Fatalf("interrupted Coordinator report changed: %s", replayed.request.Prompt)
	}
	replayed.finish <- "Received both"
	waitIdle(t, again, coord.ID)
	if items, err := reopened.ListCoordinatorUpdates(coord.ID); err != nil || len(items) != 0 {
		t.Fatalf("outbox not cleared after delivery: %+v, %v", items, err)
	}
	messages, err := reopened.ListMessages(coord.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var reports int
	for _, message := range messages {
		if message.Role == "worker_report" {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("restart duplicated the Coordinator transcript: %d reports", reports)
	}
	stopHandoffRunner(t, again)
	last, afterLast := handoffRunner(t, reopened)
	if err := last.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	assertNoRun(t, afterLast)
}

func TestForwardedHandoffContextAndDeliveryAction(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, _ := store.GetCoordinatorThread(testProject)
	spawn := forwardHandoff(t, o, coord.ID, "spawn_worker_thread", map[string]any{
		"title": "Prepare release", "user_message": "Draft a release", "brief": "Keep details internal",
		"sender_role": "user", "workspace_mode": "shared",
	})
	worker := spawn["thread_id"].(string)
	stored, err := store.GetThread(worker)
	if err != nil || stored.Brief != "Keep details internal" || spawn["status"] != "running" {
		t.Fatalf("spawn lost brief or status: %+v, %+v, %v", stored, spawn, err)
	}
	initial := receive(t, driver.runs)
	if !strings.Contains(initial.request.Prompt, "[Visible message forwarded by the Coordinator]\nDraft a release") ||
		!strings.Contains(initial.request.Prompt, "[Coordinator-authored context]\nKeep details internal") ||
		!strings.Contains(initial.request.TurnContext, "[Terrace turn origin: Coordinator assignment]") {
		t.Fatalf("spawn prompt lost the split or provenance: %+v", initial.request)
	}
	queued := forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": worker, "user_message": "Check grammar", "context": "Use the short draft", "sender_role": "user", "mode": "queue",
	})
	if queued["status"] != "queued" || queued["action"] != "queued" || queued["mode"] != "queue" {
		t.Fatalf("busy delivery returned %+v", queued)
	}
	assertNoRun(t, driver)
	// Keep the Coordinator busy so the fixture can observe the two worker turns in order.
	userSend(t, o, coord.ID, "Hold reports", "auto", "started")
	receive(t, driver.runs)
	initial.finish <- "Draft prepared"
	followUp := receive(t, driver.runs)
	if !strings.Contains(followUp.request.Prompt, "Check grammar") ||
		!strings.Contains(followUp.request.Prompt, "[Coordinator-authored context]\nUse the short draft") ||
		!strings.Contains(followUp.request.TurnContext, "[Terrace turn origin: Coordinator assignment]") {
		t.Fatalf("queued context was not delivered: %s", followUp.request.Prompt)
	}
	followUp.finish <- "Checked"
	waitIdle(t, o, worker)
	started := forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": worker, "message": "Legacy follow-up",
	})
	if started["status"] != "started" || started["action"] != "started" || started["mode"] != "steer" {
		t.Fatalf("idle delivery returned %+v", started)
	}
	legacy := receive(t, driver.runs)
	if legacy.request.Prompt != "Legacy follow-up" {
		t.Fatalf("legacy follow-up changed: %q", legacy.request.Prompt)
	}
	messages, _ := store.ListMessages(worker, 20)
	for _, want := range []struct{ visible, hidden string }{
		{"Draft a release", "Keep details internal"}, {"Check grammar", "Use the short draft"}, {"Legacy follow-up", ""},
	} {
		var found bool
		for _, message := range messages {
			if message.Content == want.visible {
				found = true
				if message.HiddenContext != want.hidden || message.Role != "coordinator" {
					t.Fatalf("forwarded transcript split/role: %+v", message)
				}
			}
		}
		if !found {
			t.Fatalf("missing visible message %q", want.visible)
		}
	}
}

func TestWorkerMessageModeValidation(t *testing.T) {
	o, _, driver := testOrchestrator(t, nil)
	identity := mcp.Identity{ProjectID: testProject, ThreadID: testCoord, Role: "coordinator"}
	for _, invalid := range []any{"auto", "later", true, nil} {
		result, err := o.DispatchMCPTool(t.Context(), identity, "message_worker_thread", map[string]any{
			"thread_id": testWorker, "message": "Follow up", "mode": invalid,
		})
		if result != nil || err == nil || !strings.Contains(err.Error(), "mode must be") {
			t.Fatalf("invalid mode %v returned %v, %v", invalid, result, err)
		}
	}
	assertNoRun(t, driver)
	result := forwardHandoff(t, o, testCoord, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Follow up", "mode": " \t ",
	})
	if result["mode"] != "steer" || result["action"] != "started" {
		t.Fatalf("blank mode returned %+v", result)
	}
}

func TestWorkerMessageSteerWaitsForUserAnswer(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
	initial := receive(t, driver.runs)
	askHandoff(t, o)
	legacyWorkerRequest(t, path, store, false)
	checkIn := receive(t, driver.runs)
	initial.finish <- "May I publish the draft?"
	waitIdle(t, o, testWorker)
	waiting, err := store.GetThread(testWorker)
	if err != nil || waiting.Status != "waiting_user" || !waiting.PendingRequest.NeedsUserInput() {
		t.Fatalf("worker did not open a user gate: %+v, %v", waiting, err)
	}
	result := forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Review the title", "context": "Check the short title",
	})
	if result["mode"] != "steer" || result["action"] != "queued" || result["status"] != "queued" {
		t.Fatalf("follow-up crossed the user gate: %+v", result)
	}
	fresh, err := store.GetThread(testWorker)
	if err != nil || fresh.Status != "waiting_user" || !fresh.PendingRequest.NeedsUserInput() ||
		fresh.PendingRequest.ID != waiting.PendingRequest.ID {
		t.Fatalf("user gate changed: %+v, %v", fresh, err)
	}
	assertNoRun(t, driver)
	userSend(t, o, testWorker, "Keep it private", "auto", "started")
	answer := receive(t, driver.runs)
	if !strings.HasSuffix(answer.request.Prompt, "Keep it private") {
		t.Fatalf("direct answer did not run first: %q", answer.request.Prompt)
	}
	answer.finish <- "The draft is private."
	followup := receive(t, driver.runs)
	if followup.request.Prompt != "Review the title\n\n[Coordinator-authored context]\nCheck the short title" ||
		!strings.Contains(followup.request.TurnContext, "[Terrace turn origin: Coordinator assignment]") {
		t.Fatalf("queued follow-up lost context or provenance: %+v", followup.request)
	}
	followup.finish <- "Reviewed."
	waitIdle(t, o, testWorker)
	checkIn.finish <- "Received."
}

func TestCoordinatorReplyCanClearDependencyWithoutExtraToolCall(t *testing.T) {
	for _, action := range []string{"started", "steered"} {
		t.Run(action, func(t *testing.T) {
			o, store, driver, _ := handoffFixture(t)
			coord, _ := store.GetCoordinatorThread(testProject)
			native := make(chan struct{}, 1)
			driver.steer = func(context.Context, string, string) (bool, error) {
				native <- struct{}{}
				return true, nil
			}
			userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
			first := receive(t, driver.runs)
			toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
				"status": "blocked", "owner": "sibling", "summary": "Waiting for the draft outline",
			})
			notice := receive(t, driver.runs)
			worker, _ := store.GetThread(testWorker)
			if worker.Status == "waiting_user" || worker.PendingRequest.Owner != "sibling" {
				t.Fatalf("sibling request assigned human attention: %+v", worker)
			}
			id := worker.PendingRequest.ID
			if action == "started" {
				first.finish <- "I need the outline."
				waitIdle(t, o, testWorker)
			}
			result := forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
				"thread_id": testWorker, "message": "The outline is ready",
			})
			notice.finish <- "I will provide it"
			waitIdle(t, o, coord.ID)
			if result["action"] != action {
				t.Fatalf("dependency follow-up returned %+v, want %s", result, action)
			}
			select {
			case <-native:
				t.Fatal("native steer left the dependency attached to the blocked turn")
			default:
			}
			continuation := receive(t, driver.runs)
			continuation.finish <- "Finished the draft using the outline."
			outcome := receive(t, driver.runs)
			if outcome.request.ThreadID != coord.ID || !strings.Contains(outcome.request.Prompt, id) ||
				!strings.Contains(outcome.request.Prompt, "Finished the draft using the outline.") {
				t.Fatalf("missing dependency outcome: %+v", outcome.request)
			}
			worker, _ = store.GetThread(testWorker)
			if worker.PendingRequest != nil {
				t.Fatalf("finished dependency stayed open: %+v", worker.PendingRequest)
			}
		})
	}
}

func TestWorkerMessageDefaultNativeSteerRetainsContext(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, _ := store.GetCoordinatorThread(testProject)
	steered := make(chan string, 1)
	driver.steer = func(_ context.Context, _, prompt string) (bool, error) {
		steered <- prompt
		return true, nil
	}
	userSend(t, o, coord.ID, "Prepare a draft", "auto", "started")
	parent := receive(t, driver.runs)
	forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Prepare a draft"})
	active := receive(t, driver.runs)
	result := forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "user_message": "Review the draft", "context": "Only review section four.",
	})
	if result["mode"] != "steer" || result["action"] != "steered" || result["status"] != "steered" {
		t.Fatalf("default native steer returned %+v", result)
	}
	if prompt := receive(t, steered); !strings.HasPrefix(prompt, "[New instruction from the Coordinator]\n") ||
		!strings.Contains(prompt, "[Visible message forwarded by the Coordinator]\nReview the draft") ||
		!strings.Contains(prompt, "[Coordinator-authored context]\nOnly review section four.") {
		t.Fatalf("native steer dropped Coordinator provenance or context: %q", prompt)
	}
	assertNoRun(t, driver)
	messages, err := store.ListMessages(testWorker, 20)
	if err != nil {
		t.Fatal(err)
	}
	// The live assistant row continues after the accepted input.
	steer, live := messages[len(messages)-2], messages[len(messages)-1]
	if steer.Role != "coordinator" || steer.Content != "Review the draft" || steer.HiddenContext != "Only review section four." ||
		live.Role != "assistant" || live.Status != "streaming" {
		t.Fatalf("native steer transcript mismatch: %+v", messages)
	}
	active.finish <- "Review finished"
	parent.finish <- "Waiting for the worker."
}

func TestWorkerMessageDefaultSteerRestartsNonNativeTurn(t *testing.T) {
	o, _, driver := testOrchestrator(t, nil)
	userSend(t, o, testCoord, "Hold reports", "auto", "started")
	receive(t, driver.runs)
	userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
	initial := receive(t, driver.runs)
	result := forwardHandoff(t, o, testCoord, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Verify the draft", "context": "Check section four.",
	})
	if result["mode"] != "steer" || result["action"] != "steered" {
		t.Fatalf("default steer returned %+v", result)
	}
	restarted := receive(t, driver.runs)
	if restarted.request.ThreadID != testWorker || restarted.request.MCPToken == initial.request.MCPToken ||
		!strings.Contains(restarted.request.TurnContext, "[Terrace turn origin: Coordinator assignment]") ||
		!strings.Contains(restarted.request.Prompt, "[Steered Mid-Turn]") ||
		!strings.HasSuffix(restarted.request.Prompt, "Verify the draft\n\n[Coordinator-authored context]\nCheck section four.") {
		t.Fatalf("restarted turn lost context or provenance: %+v", restarted.request)
	}
	restarted.finish <- "Verified."
	waitIdle(t, o, testWorker)
}

func TestReadShutdownDoesNotReleaseDetachedWorkerForDeletion(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	thread, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	turn := &activeTurn{ctx: ctx, cancel: cancel, done: make(chan struct{}), detached: &detachedTurn{}}
	o.mu.Lock()
	state := o.stateLocked(testWorker)
	state.active = turn
	o.mu.Unlock()

	result := make(chan error, 1)
	go func() {
		_, err := o.DeleteThreadAndCleanup(t.Context(), testWorker)
		result <- err
	}()
	select {
	case <-ctx.Done(): // Delete reserved the lifecycle and requested a Stop.
	case <-time.After(3 * time.Second):
		t.Fatal("delete did not wait for the detached turn")
	}
	o.completeTurn(*thread, state, turn, &turnStream{}, errDetachedShutdown)
	if err := receive(t, result); !errors.Is(err, ErrClosed) {
		t.Fatalf("delete returned %v after only the reader stopped", err)
	}
	current, err := store.GetThread(testWorker)
	if err != nil || current == nil {
		t.Fatalf("worker record did not survive reader shutdown: %v", err)
	}
}

func TestDismissCardlessAuthorizationDrainsQueuedCoordinatorTurns(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil || coord == nil {
		t.Fatalf("missing coordinator thread: %+v, %v", coord, err)
	}
	userSend(t, o, testWorker, "Run host command", "auto", "started")
	worker := receive(t, driver.runs)
	toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
		"status":  "needs_user",
		"kind":    "authorization",
		"summary": "May I run the host maintenance script?",
	})
	legacyWorkerRequest(t, path, store, false)
	coordRun := receive(t, driver.runs)
	coordRun.finish <- "Waiting on user authorization."
	worker.finish <- "Please approve running the host maintenance script."
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.ID)

	waiting, err := store.GetThread(testWorker)
	if err != nil || !waiting.PendingRequest.NeedsUserInput() || waiting.PendingRequest.Kind != "authorization" || waiting.PendingRequest.Approval != nil {
		t.Fatalf("expected cardless authorization request: %+v, %v", waiting, err)
	}
	reqID := waiting.PendingRequest.ID

	// Coordinator queues two follow-ups while the worker is blocked on user input.
	forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Coordinator follow-up 1",
	})
	forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Coordinator follow-up 2",
	})
	queue, err := o.ListQueuePublic(testWorker)
	if err != nil || len(queue) != 2 {
		t.Fatalf("expected 2 queued turns while waiting_user, got %+v, %v", queue, err)
	}
	// Steering a queued item while needs_user is open must fail with ErrOpenRequest.
	if _, err := o.PromoteQueuedItemToSteer(t.Context(), testWorker, queue[0].ID); !errors.Is(err, ErrOpenRequest) {
		t.Fatalf("expected ErrOpenRequest steering queued item under pending request, got %v", err)
	}

	// Dismissing the cardless request must clear it, resume queued follow-up 1 immediately,
	// and return the fresh running thread state (not stale idle).
	dismissed, err := o.DismissRequest(t.Context(), testWorker, reqID)
	if err != nil {
		t.Fatalf("DismissRequest failed: %v", err)
	}
	if dismissed.PendingRequest != nil || dismissed.Status != "running" || !dismissed.IsRunning {
		t.Fatalf("DismissRequest returned stale thread state: %+v", dismissed)
	}
	// Drain both queued Coordinator follow-ups and their worker-update reports to the Coordinator.
	var sawQ1, sawQ2, sawQ2Report bool
	for !(sawQ1 && sawQ2 && sawQ2Report) {
		run := receive(t, driver.runs)
		switch run.request.ThreadID {
		case testWorker:
			switch {
			case strings.Contains(run.request.Prompt, "Coordinator follow-up 1"):
				sawQ1 = true
				run.finish <- "Handled follow-up 1."
			case strings.Contains(run.request.Prompt, "Coordinator follow-up 2"):
				sawQ2 = true
				run.finish <- "Handled follow-up 2."
			default:
				t.Fatalf("unexpected worker turn: %+v", run.request)
			}
		case coord.ID:
			if strings.Contains(run.request.Prompt, "Handled follow-up 2.") {
				sawQ2Report = true
			}
			run.finish <- "Noted."
		default:
			t.Fatalf("unexpected thread run: %+v", run.request)
		}
	}
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.ID)

	remaining, err := o.ListQueuePublic(testWorker)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("queue did not drain after dismiss: %+v, %v", remaining, err)
	}
	settled, err := store.GetThread(testWorker)
	if err != nil || settled.PendingRequest != nil || settled.Status == "waiting_user" {
		t.Fatalf("worker remained blocked after dismiss: %+v, %v", settled, err)
	}
}

func TestCardlessAuthorizationPlainReplyCompletesAndDrainsQueue(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil || coord == nil {
		t.Fatalf("missing coordinator thread: %+v, %v", coord, err)
	}
	userSend(t, o, testWorker, "Run host check", "auto", "started")
	worker := receive(t, driver.runs)
	toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
		"status":  "needs_user",
		"kind":    "authorization",
		"summary": "May I inspect host status?",
	})
	legacyWorkerRequest(t, path, store, false)
	coordRun := receive(t, driver.runs)
	coordRun.finish <- "Approve directly in the worker."
	worker.finish <- "May I inspect host status?"
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.ID)

	waiting, err := store.GetThread(testWorker)
	if err != nil || !waiting.PendingRequest.NeedsUserInput() || waiting.PendingRequest.Kind != "authorization" {
		t.Fatalf("expected cardless authorization request: %+v, %v", waiting, err)
	}
	reqID := waiting.PendingRequest.ID

	forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Summarize after approval",
	})

	res, err := o.SubmitUserMessage(t.Context(), testWorker, "Approved.", "", nil, "", "", "auto", reqID)
	if err != nil || res["action"] != "started" {
		t.Fatalf("a plain reply submission failed: %+v, %v", res, err)
	}
	answer := receive(t, driver.runs)
	if answer.request.ThreadID != testWorker || !strings.Contains(answer.request.Prompt, "Approved.") ||
		!strings.Contains(answer.request.TurnContext, "direct user message") || !strings.Contains(answer.request.Prompt, "Text grants no permission") {
		t.Fatalf("reply lost provenance: %+v", answer.request)
	}
	answer.finish <- "No action taken without a grant."

	// Both the Coordinator completion report, the queued Coordinator follow-up,
	// and the follow-up's completion report must run.
	var sawCoordReport, sawFollowup, sawFollowupReport bool
	for !(sawCoordReport && sawFollowup && sawFollowupReport) {
		run := receive(t, driver.runs)
		switch run.request.ThreadID {
		case coord.ID:
			if strings.Contains(run.request.Prompt, reqID) && strings.Contains(run.request.Prompt, "No action taken without a grant.") {
				sawCoordReport = true
			}
			if strings.Contains(run.request.Prompt, "Summary complete.") {
				sawFollowupReport = true
			}
			run.finish <- "Acknowledged."
		case testWorker:
			if strings.Contains(run.request.Prompt, "Summarize after approval") {
				sawFollowup = true
			}
			run.finish <- "Summary complete."
		default:
			t.Fatalf("unexpected thread run: %+v", run.request)
		}
	}
	waitIdle(t, o, testWorker)
	waitIdle(t, o, coord.ID)

	finalThread, err := store.GetThread(testWorker)
	if err != nil || finalThread.PendingRequest != nil {
		t.Fatalf("request remained open after a plain reply: %+v, %v", finalThread, err)
	}
	remaining, err := o.ListQueuePublic(testWorker)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("queued turn did not drain after a plain reply: %+v, %v", remaining, err)
	}
}
