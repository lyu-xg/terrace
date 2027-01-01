package db

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func makeChoice(t *testing.T, d *Database, c *model.Thread, origin *model.ChannelOrigin) model.ThreadRequest {
	t.Helper()
	cause := model.NewRoutingCause()
	if origin != nil {
		cause = cause.WithApprovalFloor(model.ApprovalFloorChannelNonOwner)
	}
	m, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Cause: cause, ChannelOrigin: origin}, nil)
	check(t, err)
	return model.ThreadRequest{
		ThreadID: c.ID, ProjectID: c.ProjectID, SourceMessageID: m.ID, Question: "Choose a format",
		Choice: &model.ChoicePrompt{Options: []model.ChoiceOption{{Label: "Table"}, {Label: "List"}}, AllowOther: true},
	}
}

func removeChoiceMigration(t *testing.T, d *Database) {
	t.Helper()
	removeChannelOutboundMigration(t, d)
	_, err := d.conn.Exec("ALTER TABLE thread_requests DROP COLUMN choices_json; DELETE FROM schema_migrations WHERE version=43")
	check(t, err)
}

func TestChoiceUpgradeRetryAndAtomicAnswer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	d, err := Open(path, "")
	check(t, err)
	_, c := createProject(t, d)
	removeChoiceMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, federationVersion)
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindPolicyVersion)
	req := makeChoice(t, d, c, &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: "binding", CausalID: "cause"}})
	thread, err := d.CreateChoiceRequest(req)
	check(t, err)
	id := thread.PendingRequest.ID
	retry, err := d.CreateChoiceRequest(req)
	check(t, err)
	equal(t, retry.PendingRequest.ID, id)
	req.Choice.Options[0].Label = "Grid"
	fresh, err := d.CreateChoiceRequest(req)
	check(t, err)
	a := model.ChoiceAnswer{AnsweredBy: "User", SelectedIDs: []string{"opt_1"}}
	_, _, err = d.AnswerChoiceRequest(c.ID, id, a)
	equal(t, err, model.ErrRequestUnavailable)
	id = fresh.PendingRequest.ID
	asks, err := d.ListPendingAsks()
	check(t, err)
	equal(t, len(asks), 0)
	_, err = d.conn.Exec("UPDATE threads SET status='waiting_user' WHERE id=?; CREATE TRIGGER fail_insert BEFORE INSERT ON queued_turns BEGIN SELECT RAISE(ABORT,'fixture'); END", c.ID)
	check(t, err)
	if _, _, err = d.AnswerChoiceRequest(c.ID, id, a); err == nil {
		t.Fatal("queue failure must roll back")
	}
	still, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, still.Status, "waiting_user")
	equal(t, still.PendingRequest.ID, id)
	_, err = d.conn.Exec("DROP TRIGGER fail_insert")
	check(t, err)
	var wg sync.WaitGroup
	wins := make(chan string, 4)
	for range 4 {
		wg.Go(func() {
			_, queueID, err := d.AnswerChoiceRequest(c.ID, id, a)
			if err != nil {
				t.Error(err)
			}
			if queueID != "" {
				wins <- queueID
			}
		})
	}
	wg.Wait()
	equal(t, len(wins), 1)
	a.AnsweredBy = "Different user"
	_, _, err = d.AnswerChoiceRequest(c.ID, id, a)
	equal(t, err, model.ErrRequestUnavailable)
	items, err := d.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(items), 1)
	q := items[0]
	equal(t, q.ID, <-wins)
	equal(t, q.RequestID, "")
	equal(t, q.ChoiceRequestID, id)
	equal(t, q.Content, "Grid")
	equal(t, q.Cause.ApprovalFloor, model.ApprovalFloorChannelNonOwner)
	equal(t, q.ChannelOrigin.Delivery.BindingID, "binding")
	equal(t, q.ChannelOrigin.Source, nil)
	equal(t, strings.Contains(q.HiddenContext, "[Choice answer]"), true)
	settled, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, settled.Status, "idle")
	equal(t, settled.PendingRequest, nil)
	cards, err := d.ListThreadChoices(c.ID)
	check(t, err)
	equal(t, len(cards), 2)
	equal(t, cards[0].Status, "dismissed")
	equal(t, cards[1].Status, "completed")
	equal(t, cards[1].Choice.Answer.AnsweredBy, "User")
	msg, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "user"}, []string{q.ID})
	check(t, err)
	equal(t, msg.ChoiceRequestID, id)
	stored, err := d.GetThreadMessage(c.ID, msg.ID)
	check(t, err)
	equal(t, stored.ChoiceRequestID, id)
	equal(t, stored.Content, q.Content)
	equal(t, stored.HiddenContext, q.HiddenContext)
	equal(t, stored.Cause.SameCause(q.Cause), true)
	reply, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Cause: stored.Cause}, nil)
	check(t, err)
	reloaded, err := d.GetThreadMessage(c.ID, reply.ID)
	check(t, err)
	equal(t, reloaded.ChoiceRequestID, "")
}

func TestChoiceApprovalExclusionAndCorruptRead(t *testing.T) {
	d, _, c, _ := approvalFixture(t)
	req := makeChoice(t, d, c, nil)
	ask, err := d.CreateChoiceRequest(req)
	check(t, err)
	intent := model.ApprovalIntent{Category: "other", Action: "Run check", Target: "fixture", Risk: "low", Scope: "once"}
	_, _, err = d.RequestApproval(model.Approval{ThreadID: c.ID, ProjectID: c.ProjectID, SourceMessageID: req.SourceMessageID, ApprovalIntent: intent}, model.PendingCoordinatorUpdate{}, nil, true)
	if !errors.Is(err, model.ErrApprovalUnavailable) {
		t.Fatal(err)
	}
	_, err = d.conn.Exec("UPDATE thread_requests SET choices_json='{' WHERE id=?", ask.PendingRequest.ID)
	check(t, err)
	got, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, got.PendingRequest.Choice, nil)
	_, err = d.FinishPendingRequest(c.ID, ask.PendingRequest.ID, "dismissed", "idle", "")
	check(t, err)
	approval := recordApproval(t, d, c, intent)
	_, err = d.CreateChoiceRequest(req)
	equal(t, err, model.ErrRequestUnavailable)
	_, _, err = d.AnswerChoiceRequest(c.ID, approval.ID, model.ChoiceAnswer{OtherText: "yes"})
	equal(t, err, model.ErrRequestUnavailable)
	got, err = d.GetThread(c.ID)
	check(t, err)
	equal(t, got.PendingRequest.Approval.ID, approval.ID)
}

func TestChoiceRejectsResolvedThread(t *testing.T) {
	d := openTestDB(t)
	_, c := createProject(t, d)
	thread, err := d.CreateChoiceRequest(makeChoice(t, d, c, nil))
	check(t, err)
	// Simulate a stale pending row that outlived its owning thread.
	_, err = d.conn.Exec("UPDATE threads SET status='resolved' WHERE id=?", c.ID)
	check(t, err)
	_, _, err = d.AnswerChoiceRequest(c.ID, thread.PendingRequest.ID, model.ChoiceAnswer{SelectedIDs: []string{"opt_1"}, AnsweredBy: "User"})
	equal(t, err, model.ErrRequestUnavailable)
	got, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, got.Status, "resolved")
	equal(t, got.PendingRequest.Status, "pending")
	equal(t, got.PendingRequest.Choice.Answer, nil)
	items, err := d.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(items), 0)
}

func TestChoiceRejectsHandoffQueueClaim(t *testing.T) {
	d := openTestDB(t)
	_, c := createProject(t, d)
	thread, err := d.CreateChoiceRequest(makeChoice(t, d, c, nil))
	check(t, err)
	_, err = d.EnqueueQueuedTurn(model.QueuedTurn{
		ProjectID: c.ProjectID, ThreadID: c.ID, SenderRole: "user",
		RequestID: thread.PendingRequest.ID, Content: "Use a chart",
	})
	equal(t, err, model.ErrRequestUnavailable)
	got, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, got.PendingRequest.Status, "pending")
	items, err := d.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(items), 0)
}
