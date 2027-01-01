package db

import (
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCreateSteerMessageSplitsLiveRow(t *testing.T) {
	d := openTestDB(t)
	p, coordinator, err := d.CreateProject(model.Project{Name: "Split", WorkspacePath: t.TempDir()})
	check(t, err)
	_ = p
	opening, err := d.CreateMessage(model.Message{ThreadID: coordinator.ID, Role: "user", Content: "Opening"}, nil)
	check(t, err)
	live, err := d.CreateMessage(model.Message{ThreadID: coordinator.ID, Role: "assistant", Status: "streaming",
		Usage: map[string]any{"input_tokens": 3}}, nil)
	check(t, err)
	// The turn started "later" than now, as after the clock went back. The
	// split must still order before < input < live without relying on rowid.
	const startedAt = "2999-01-01T00:00:00.000000Z"
	_, err = d.conn.Exec("UPDATE messages SET created_at=? WHERE id=?", startedAt, live.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE messages SET created_at='2998-01-01T00:00:00.000000Z' WHERE id=?", opening.ID)
	check(t, err)

	split := &model.SteerSplit{
		LiveID: live.ID,
		Before: &model.Message{ThreadID: coordinator.ID, Role: "assistant", Status: "done", Content: "Looking", WorkedMS: 40},
		Live:   model.Message{ToolCalls: []model.ToolCall{}, Usage: map[string]any{"input_tokens": 3}},
	}
	input, err := d.CreateSteerMessage(model.Message{ThreadID: coordinator.ID, Role: "user", Content: "New input"}, nil, split)
	check(t, err)
	if split.Before == nil || split.Before.ID == "" {
		t.Fatalf("split result = %+v", split)
	}
	equal(t, input.CreatedAt, "2999-01-01T00:00:00.000001Z")
	equal(t, split.Live.CreatedAt, "2999-01-01T00:00:00.000002Z")

	messages, err := d.ListMessages(coordinator.ID, 10)
	check(t, err)
	if len(messages) != 4 {
		t.Fatalf("messages = %+v", messages)
	}
	got := []string{messages[0].ID, messages[1].ID, messages[2].ID, messages[3].ID}
	want := []string{opening.ID, split.Before.ID, input.ID, live.ID}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
	equal(t, messages[1].Content, "Looking")
	equal(t, messages[1].CreatedAt, startedAt)
	equal(t, messages[2].CreatedAt, input.CreatedAt)
	equal(t, messages[1].WorkedMS, int64(40))
	equal(t, len(messages[1].Usage), 0)
	equal(t, messages[3].Status, "streaming")
	equal(t, messages[3].Content, "")
	equal(t, messages[3].CreatedAt, split.Live.CreatedAt)

	older, err := d.ListMessagesBefore(coordinator.ID, live.ID, 10, false)
	check(t, err)
	if len(older) != 3 || older[2].ID != input.ID {
		t.Fatalf("page before the live row = %+v", older)
	}

	// A settled turn is not split; its row already precedes the input.
	_, err = d.conn.Exec("UPDATE messages SET status='done' WHERE id=?", live.ID)
	check(t, err)
	late := &model.SteerSplit{LiveID: live.ID, Before: &model.Message{ThreadID: coordinator.ID, Role: "assistant", Content: "x"}}
	_, err = d.CreateSteerMessage(model.Message{ThreadID: coordinator.ID, Role: "user", Content: "Late"}, nil, late)
	check(t, err)
	if late.Before != nil || late.Live.CreatedAt != "" {
		t.Fatalf("settled turn was split: %+v", late)
	}
}

func TestSteerKeepsChoiceAnchorsAcrossTwoInputs(t *testing.T) {
	d := openTestDB(t)
	_, c := createProject(t, d)
	req := makeChoice(t, d, c, nil)
	_, err := d.conn.Exec("UPDATE messages SET status='streaming', author_label='agy' WHERE id=?", req.SourceMessageID)
	check(t, err)
	_, err = d.CreateChoiceRequest(req)
	check(t, err)
	req.Question = "Which layout?"
	thread, err := d.CreateChoiceRequest(req)
	check(t, err)
	id := thread.PendingRequest.ID

	// The text was already in flight when the choice opened. Moving both
	// the dismissed and pending cards must be atomic with recording it.
	live := model.Message{ID: req.SourceMessageID, ThreadID: c.ID, Role: "assistant", AuthorLabel: "agy", Status: "streaming"}
	input := model.Message{ThreadID: c.ID, Role: "user", Content: "Keep it brief"}
	_, err = d.conn.Exec(`CREATE TRIGGER reject_move BEFORE UPDATE OF source_message_id ON thread_requests
		BEGIN SELECT RAISE(ABORT, 'fixture'); END`)
	check(t, err)
	if _, err = d.CreateSteerMessage(input, nil, &model.SteerSplit{LiveID: live.ID, Live: live}); err == nil {
		t.Fatal("expected failed request move")
	}
	rows, err := d.ListMessages(c.ID, 10)
	check(t, err)
	equal(t, len(rows), 1)
	equal(t, rows[0].ID, live.ID)
	_, err = d.conn.Exec("DROP TRIGGER reject_move")
	check(t, err)

	first := &model.SteerSplit{LiveID: live.ID, Live: live}
	text, err := d.CreateSteerMessage(input, nil, first)
	check(t, err)
	if first.Before == nil || first.Before.ID == live.ID || first.Before.Content != "" || first.Before.Status != "done" {
		t.Fatalf("missing empty choice anchor: %+v", first.Before)
	}
	equal(t, first.Before.AuthorLabel, "agy")
	thread, err = d.GetThread(c.ID)
	check(t, err)
	equal(t, thread.PendingRequest.SourceMessageID, first.Before.ID)
	_, queueID, err := d.AnswerChoiceRequest(c.ID, id, model.ChoiceAnswer{AnsweredBy: "User", SelectedIDs: []string{"opt_2"}})
	check(t, err)
	second := &model.SteerSplit{LiveID: live.ID, Live: live}
	second.Live.Content = "List ready."
	answer, err := d.CreateSteerMessage(model.Message{ThreadID: c.ID, Role: "user"}, []string{queueID}, second)
	check(t, err)
	equal(t, second.Before, nil)
	equal(t, answer.ChoiceRequestID, id)
	rows, err = d.ListMessages(c.ID, 10)
	check(t, err)
	equal(t, len(rows), 4)
	for i, want := range []string{first.Before.ID, text.ID, answer.ID, live.ID} {
		equal(t, rows[i].ID, want)
		if i > 0 && rows[i-1].CreatedAt >= rows[i].CreatedAt {
			t.Fatalf("timestamps out of order: %+v", rows)
		}
	}
	equal(t, rows[3].Content, "List ready.")
	cards, err := d.ListThreadChoices(c.ID)
	check(t, err)
	equal(t, len(cards), 2)
	equal(t, cards[0].Status, "dismissed")
	equal(t, cards[1].Status, "completed")
	for _, card := range cards {
		equal(t, card.SourceMessageID, first.Before.ID)
	}
}

func TestNativeSteerMovesOnlyEarlierApprovals(t *testing.T) {
	d, project, c, _ := approvalFixture(t)
	mode := model.ApprovalModeAutoAll
	_, err := d.UpdateProject(project.ID, model.ProjectPatch{ApprovalMode: &mode})
	check(t, err)
	live, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "streaming"}, nil)
	check(t, err)
	ask := func(action string) {
		t.Helper()
		a, _, err := d.RequestApproval(model.Approval{
			ProjectID: project.ID, ThreadID: c.ID, SourceMessageID: live.ID,
			ApprovalIntent: model.ApprovalIntent{Category: "other", Action: action, Target: "fixture", Scope: "once", Risk: "low"},
		}, model.PendingCoordinatorUpdate{}, nil, true)
		check(t, err)
		equal(t, a.Decision, "approved")
	}
	ask("First check")
	split := &model.SteerSplit{LiveID: live.ID, Live: *live,
		Before: &model.Message{ThreadID: c.ID, Role: "assistant", Content: "Checking"}}
	_, err = d.CreateSteerMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "Check again"}, nil, split)
	check(t, err)
	ask("Second check")
	cards, err := d.ListThreadApprovals(c.ID)
	check(t, err)
	equal(t, len(cards), 2)
	equal(t, cards[0].SourceMessageID, split.Before.ID)
	equal(t, cards[1].SourceMessageID, live.ID)
}
