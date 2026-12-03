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
	req := model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, Kind: "authorization",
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
	req := model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, Kind: "authorization",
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
	approval := newRequest("authorization", "")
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
