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
