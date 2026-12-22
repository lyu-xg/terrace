package db

import (
	"errors"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestRequestReplyAndOutboxTransactions(t *testing.T) {
	d := openTestDB(t)
	project, coordinator := createProject(t, d)
	other, otherCoordinator := createProject(t, d)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID})
	check(t, err)
	source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Content: "Publish?"}, nil)
	check(t, err)
	req := model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, Kind: "clarification",
		Owner: "user", Question: "Publish?", SourceMessageID: source.ID, NotifyCoordinator: true}
	notice := model.PendingCoordinatorUpdate{PayloadJSON: `{"Body":"Publish?"}`}
	created, err := d.UpsertThreadRequest(req, notice)
	check(t, err)
	id := created.PendingRequest.ID
	repeated, err := d.UpsertThreadRequest(req, notice)
	check(t, err)
	equal(t, repeated.PendingRequest.ID, id)
	equal(t, repeated.Status, "waiting_user")

	updates, err := d.ListCoordinatorUpdates(coordinator.ID)
	check(t, err)
	equal(t, len(updates), 1)
	equal(t, updates[0].RequestID, id)
	_, err = d.CreateMessage(model.Message{
		ThreadID: otherCoordinator.ID, Role: "worker_report", CoordinatorUpdateIDs: []string{updates[0].ID},
	}, nil)
	if err == nil {
		t.Fatal("different project consumed the update")
	}
	wrongTranscript, err := d.ListMessages(otherCoordinator.ID, 10)
	check(t, err)
	equal(t, len(wrongTranscript), 0)

	reply := model.QueuedTurn{ProjectID: project.ID, ThreadID: worker.ID, SenderRole: "coordinator", RequestID: id, Content: "No"}
	_, err = d.EnqueueQueuedTurn(reply)
	if !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("forwarded answer accepted: %v", err)
	}
	reply.SenderRole, reply.ProjectID = "user", other.ID
	_, err = d.EnqueueQueuedTurn(reply)
	if !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("cross-project answer accepted: %v", err)
	}
	reply.ProjectID = project.ID
	queued, err := d.EnqueueQueuedTurn(reply)
	check(t, err)
	persisted, err := d.GetThread(worker.ID)
	check(t, err)
	equal(t, persisted.PendingRequest.Status, "answering")
	if _, err := d.EnqueueQueuedTurn(reply); !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("duplicate answer accepted: %v", err)
	}
	input, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "user"}, []string{queued.ID})
	check(t, err)
	equal(t, input.Content, "No")

	result, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Status: "streaming"}, nil)
	check(t, err)
	outcome := model.PendingCoordinatorUpdate{ProjectID: project.ID, WorkerThreadID: worker.ID, RequestID: id, PayloadJSON: `{"Body":"Held the draft"}`}
	patch := model.MessagePatch{Content: pointer("Held the draft"), Status: pointer("done"), RequestResolution: &model.RequestResolution{
		RequestID: id, ExpectedStatus: "answering", Status: "completed", Summary: "Held the draft", Update: &outcome,
	}}
	check(t, d.UpdateMessage(result.ID, patch))
	check(t, d.UpdateMessage(result.ID, patch))
	persisted, err = d.GetThread(worker.ID)
	check(t, err)
	equal(t, persisted.PendingRequest, nil)
	var status, summary string
	check(t, d.conn.QueryRow("SELECT status, resolution_summary FROM thread_requests WHERE id=?", id).Scan(&status, &summary))
	equal(t, status, "completed")
	equal(t, summary, "Held the draft")
	updates, err = d.ListCoordinatorUpdates(coordinator.ID)
	check(t, err)
	equal(t, len(updates), 2)
	delivery := model.Message{ThreadID: coordinator.ID, Role: "worker_report",
		Content: "Publish?\n\nHeld the draft", CoordinatorUpdateIDs: []string{updates[0].ID, updates[1].ID}}
	_, err = d.CreateMessage(delivery, nil)
	check(t, err)
	_, err = d.CreateMessage(delivery, nil)
	if err == nil {
		t.Fatal("duplicate outbox delivery accepted")
	}
	actual, err := d.ListMessages(coordinator.ID, 10)
	check(t, err)
	equal(t, len(actual), 1)
}

func TestChangedOrDismissedQuestionCannotBeAnswered(t *testing.T) {
	d := openTestDB(t)
	project, coordinator := createProject(t, d)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID})
	check(t, err)
	req := model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, Kind: "clarification",
		Owner: "user", Question: "Stage the draft?", NotifyCoordinator: true}
	notice := model.PendingCoordinatorUpdate{PayloadJSON: `{"Body":"Stage the draft?"}`}
	first, err := d.UpsertThreadRequest(req, notice)
	check(t, err)
	req.Question = "Publish the draft?"
	notice.PayloadJSON = `{"Body":"Publish the draft?"}`
	second, err := d.UpsertThreadRequest(req, notice)
	check(t, err)
	if first.PendingRequest.ID == second.PendingRequest.ID {
		t.Fatal("changed approval question retained the old ID")
	}
	oldID := first.PendingRequest.ID
	_, err = d.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: project.ID, ThreadID: worker.ID, SenderRole: "user", RequestID: oldID})
	if !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("stale approval applied to the changed question: %v", err)
	}
	_, err = d.FinishPendingRequest(worker.ID, oldID, "dismissed", "idle", "")
	if !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("stale dismissal applied to the changed question: %v", err)
	}
	updates, err := d.ListCoordinatorUpdates(coordinator.ID)
	check(t, err)
	equal(t, len(updates), 1)
	equal(t, updates[0].RequestID, second.PendingRequest.ID)
	_, err = d.FinishPendingRequest(worker.ID, second.PendingRequest.ID, "dismissed", "idle", "")
	check(t, err)
	updates, err = d.ListCoordinatorUpdates(coordinator.ID)
	check(t, err)
	equal(t, len(updates), 0)
}

func TestBootRetiresOnlyLegacyPendingLandReviews(t *testing.T) {
	d := openTestDB(t)
	project, _ := createProject(t, d)
	newRequest := func(kind, action string) *model.Thread {
		t.Helper()
		worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker"})
		check(t, err)
		thread, err := d.UpsertThreadRequest(model.ThreadRequest{
			ProjectID: project.ID, ThreadID: worker.ID, Kind: kind, Action: action, Owner: "user", Question: "Please review",
		}, model.PendingCoordinatorUpdate{})
		check(t, err)
		return thread
	}
	legacy := newRequest("review", "land")
	other := newRequest("review", "")
	approval := newRequest("clarification", "")
	_, err := d.conn.Exec("UPDATE thread_requests SET kind='authorization' WHERE id=?", approval.PendingRequest.ID)
	check(t, err)
	check(t, d.ResetRunningThreadsOnBoot())
	check(t, d.ResetRunningThreadsOnBoot())
	landed, err := d.GetThread(legacy.ID)
	check(t, err)
	equal(t, landed.Status, "done")
	equal(t, landed.LastSummary, "")
	equal(t, landed.PendingRequest == nil, true)
	for _, thread := range []*model.Thread{other, approval} {
		open, err := d.GetThread(thread.ID)
		check(t, err)
		equal(t, open.Status, "waiting_user")
		equal(t, open.PendingRequest.ID, thread.PendingRequest.ID)
	}
	current, err := d.GetProject(project.ID)
	check(t, err)
	equal(t, current.NeedsInputCount, 2)
}

func TestUpdateMessageStatesRequestAsk(t *testing.T) {
	d := openTestDB(t)
	project, _, err := d.CreateProject(model.Project{Name: "Asks", WorkspacePath: t.TempDir(), ApprovalMode: model.ApprovalModeStandard})
	check(t, err)
	const status, ask = "Status: the draft is ready and the unit tests pass.", "May I publish the draft?"
	raise := func(owner string) (*model.Thread, *model.Message) {
		t.Helper()
		worker, err := d.CreateThread(model.Thread{ProjectID: project.ID})
		check(t, err)
		source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Status: "streaming"}, nil)
		check(t, err)
		_, err = d.UpsertThreadRequest(model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, Kind: "clarification",
			Owner: owner, Question: status, SourceMessageID: source.ID}, model.PendingCoordinatorUpdate{})
		check(t, err)
		return worker, source
	}
	question := func(thread *model.Thread) (string, string) {
		t.Helper()
		got, err := d.GetThread(thread.ID)
		check(t, err)
		return got.PendingRequest.Question, got.LastSummary
	}

	worker, source := raise("user")
	later, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant"}, nil)
	check(t, err)
	check(t, d.UpdateMessage(later.ID, model.MessagePatch{Status: pointer("done"), RequestAsk: "Another ask?"}))
	if q, summary := question(worker); q != status || summary != status {
		t.Fatalf("a message that did not raise the request changed it: %q, %q", q, summary)
	}
	check(t, d.UpdateMessage(source.ID, model.MessagePatch{Status: pointer("done"), RequestAsk: ask}))
	if q, summary := question(worker); q != ask || summary != ask {
		t.Fatalf("request ask = %q, summary %q", q, summary)
	}
	got, err := d.GetThread(worker.ID)
	check(t, err)
	equal(t, got.Status, "waiting_user")
	equal(t, got.PendingRequest.Status, "pending")

	blocked, blockedSource := raise("coordinator")
	check(t, d.UpdateMessage(blockedSource.ID, model.MessagePatch{Status: pointer("done"), RequestAsk: ask}))
	if q, _ := question(blocked); q != ask {
		t.Fatalf("Coordinator clarification lost the final question: %q", q)
	}

	approver, err := d.CreateThread(model.Thread{ProjectID: project.ID})
	check(t, err)
	approvalSource, err := d.CreateMessage(model.Message{ThreadID: approver.ID, Role: "assistant", Status: "streaming"}, nil)
	check(t, err)
	_, _, err = d.RequestApproval(model.Approval{ApprovalIntent: model.ApprovalIntent{Category: "other",
		Action: "Restart the staging server", Target: "staging", Scope: "once", Risk: "low"},
		ThreadID: approver.ID, ProjectID: project.ID, SourceMessageID: approvalSource.ID}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	before, _ := question(approver)
	check(t, d.UpdateMessage(approvalSource.ID, model.MessagePatch{Status: pointer("done"), RequestAsk: ask}))
	if after, _ := question(approver); after != before {
		t.Fatalf("approval question changed from %q to %q", before, after)
	}
}

// A user answer or dismissal can commit just before the worker's final
// message. The ask then leaves the settled request alone; committed after the
// ask, both still work on the restated request.
func TestRequestAskRacesWithAnswerAndDismiss(t *testing.T) {
	d := openTestDB(t)
	project, _, err := d.CreateProject(model.Project{Name: "Asks", WorkspacePath: t.TempDir()})
	check(t, err)
	const status, ask = "Status: the draft is ready.", "May I publish the draft?"
	raise := func() (*model.Thread, *model.Message, string) {
		t.Helper()
		worker, err := d.CreateThread(model.Thread{ProjectID: project.ID})
		check(t, err)
		source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Status: "streaming"}, nil)
		check(t, err)
		created, err := d.UpsertThreadRequest(model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, Kind: "clarification",
			Owner: "user", Question: status, SourceMessageID: source.ID}, model.PendingCoordinatorUpdate{})
		check(t, err)
		return worker, source, created.PendingRequest.ID
	}
	answer := func(worker *model.Thread, id string) {
		t.Helper()
		_, err := d.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: project.ID, ThreadID: worker.ID, SenderRole: "user", RequestID: id, Content: "Yes"})
		check(t, err)
	}
	dismiss := func(worker *model.Thread, id string) {
		t.Helper()
		_, err := d.FinishPendingRequest(worker.ID, id, "dismissed", "idle", "")
		check(t, err)
	}
	request := func(id string) (question, state string) {
		t.Helper()
		check(t, d.conn.QueryRow("SELECT question, status FROM thread_requests WHERE id=?", id).Scan(&question, &state))
		return question, state
	}
	finish := func(source *model.Message) {
		t.Helper()
		check(t, d.UpdateMessage(source.ID, model.MessagePatch{Status: pointer("done"), RequestAsk: ask}))
	}

	for _, settle := range []struct {
		name  string
		apply func(*model.Thread, string)
		state string
	}{{"answer", answer, "answering"}, {"dismiss", dismiss, "dismissed"}} {
		worker, source, id := raise()
		settle.apply(worker, id)
		finish(source)
		if question, state := request(id); question != status || state != settle.state {
			t.Fatalf("%s before the final message: request %q, %s", settle.name, question, state)
		}
		if got, err := d.GetThread(worker.ID); err != nil || got.LastSummary == ask {
			t.Fatalf("%s before the final message changed the summary: %+v, %v", settle.name, got, err)
		}

		worker, source, id = raise()
		finish(source)
		settle.apply(worker, id)
		if question, state := request(id); question != ask || state != settle.state {
			t.Fatalf("%s after the final message: request %q, %s", settle.name, question, state)
		}
	}
}

func TestResolveDetachedWorkerPreservesAnswer(t *testing.T) {
	d := openTestDB(t)
	p, parent := createProject(t, d)
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID})
	check(t, err)
	source, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant"}, nil)
	check(t, err)
	w, err = d.UpsertThreadRequest(model.ThreadRequest{ProjectID: p.ID, ThreadID: w.ID, Owner: "user",
		Kind: "review", Question: "Review draft", SourceMessageID: source.ID},
		model.PendingCoordinatorUpdate{PayloadJSON: `{"Body":"Review"}`})
	check(t, err)
	id := w.PendingRequest.ID
	_, err = d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: w.ID, ProjectID: p.ID, RequestID: id, SenderRole: "user", Content: "Reply"})
	check(t, err)
	_, err = d.conn.Exec(`INSERT INTO detached_turns(message_id, thread_id, token, spool_path, control_path, started_at, version, state)
		VALUES (?, ?, '', '', '', '', '', '{}')`, source.ID, w.ID)
	check(t, err)
	patch := model.ThreadPatch{Status: pointer("resolved"), DismissRequestID: id, DismissByUser: true}
	_, err = d.UpdateThread(w.ID, patch)
	equal(t, err, model.ErrRequestUnavailable)
	answer, err := d.GetQueuedRequestReply(w.ID, id)
	check(t, err)
	equal(t, answer.Content, "Reply")
	updates, err := d.ListCoordinatorUpdates(parent.ID)
	check(t, err)
	equal(t, len(updates), 1)
	_, err = d.conn.Exec("DELETE FROM detached_turns WHERE thread_id=?", w.ID)
	check(t, err)
	_, err = d.UpdateThread(w.ID, patch)
	check(t, err)
	var status, summary string
	check(t, d.conn.QueryRow("SELECT status, resolution_summary FROM thread_requests WHERE id=?", id).Scan(&status, &summary))
	equal(t, status, "dismissed")
	equal(t, summary, "Closed on resolution")
}
