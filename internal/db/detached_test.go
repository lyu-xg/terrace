package db

import (
	"errors"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestDetachedClaimPreservesQueueForUnavailableWorkerRepo(t *testing.T) {
	d := openTestDB(t)
	project, _ := createProject(t, d)
	repos, err := d.ListProjectRepos(project.ID)
	check(t, err)
	worker, err := d.CreateThread(model.Thread{
		ProjectID: project.ID, Role: "worker", Status: "resolved",
		RepoID: &repos[0].ID, RepoPath: repos[0].Path,
	})
	check(t, err)
	_, err = d.conn.Exec("UPDATE project_repos SET path=? WHERE id=?", t.TempDir(), repos[0].ID)
	check(t, err)
	item, err := d.EnqueueQueuedTurn(model.QueuedTurn{
		ProjectID: project.ID, ThreadID: worker.ID, SenderRole: "user", Content: "Queued fixture",
	})
	check(t, err)
	_, _, err = d.CreateDetachedMessage(model.Message{ThreadID: worker.ID, Role: "assistant"},
		model.DetachedTurn{}, &model.Message{ThreadID: worker.ID, Role: "user"}, []string{item.ID})
	if !errors.Is(err, model.ErrWorkerRepoUnavailable) {
		t.Fatalf("detached claim returned %v, want unavailable repository", err)
	}
	queued, err := d.GetQueuedTurn(worker.ID, item.ID)
	check(t, err)
	if queued == nil {
		t.Fatal("rejected claim consumed its queued input")
	}
	records, err := d.ListDetachedTurns()
	check(t, err)
	equal(t, len(records), 0)
}

func TestInProcessClaimClearsDetachedContinuationAtomically(t *testing.T) {
	d := openTestDB(t)
	project, coordinator := createProject(t, d)
	message, err := d.CreateMessage(model.Message{ThreadID: coordinator.ID, Role: "assistant"}, nil)
	check(t, err)
	check(t, d.UpdateMessage(message.ID, model.MessagePatch{
		DetachedFinish: &model.DetachedFinish{ThreadID: coordinator.ID, Status: "idle",
			Continuation: &model.DetachedContinuation{Prefix: "Resume fixture"}},
	}))
	input := model.Message{ThreadID: coordinator.ID, Role: "user"}
	_, err = d.CreateMessage(input, []string{"missing_queue"})
	if !errors.Is(err, ErrQueuedTurnUnavailable) {
		t.Fatalf("missing input returned %v", err)
	}
	continuations, err := d.ListDetachedContinuations()
	check(t, err)
	equal(t, len(continuations), 1)
	item, err := d.EnqueueQueuedTurn(model.QueuedTurn{
		ProjectID: project.ID, ThreadID: coordinator.ID, SenderRole: "user", Content: "Queued fixture",
	})
	check(t, err)
	claimed, err := d.CreateMessage(input, []string{item.ID})
	check(t, err)
	equal(t, claimed.Content, "Queued fixture")
	continuations, err = d.ListDetachedContinuations()
	check(t, err)
	equal(t, len(continuations), 0)
}

func TestDeletingFinalReservedItemClearsContinuation(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	m, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "interrupted"}, nil)
	check(t, err)
	var steers []string
	for _, content := range []string{"First correction", "Second correction"} {
		item, err := d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: c.ID, ProjectID: p.ID, SenderRole: "user", Content: content, Mode: "steer"})
		check(t, err)
		steers = append(steers, item.ID)
	}
	check(t, d.UpdateMessage(m.ID, model.MessagePatch{ChannelInterruption: &model.DetachedContinuation{ThreadID: c.ID, Steers: steers}}))
	for i, id := range steers {
		_, err := d.DeleteQueuedTurn(c.ID, id)
		check(t, err)
		markers, err := d.ListDetachedContinuations()
		check(t, err)
		equal(t, len(markers), len(steers)-i-1)
	}
}
