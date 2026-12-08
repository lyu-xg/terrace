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
	// Force a clock tie: the input and the moved live row would otherwise
	// share a timestamp and fall back to insertion order.
	_, err = d.conn.Exec("UPDATE messages SET created_at='2999-01-01T00:00:00.000000Z' WHERE id=?", live.ID)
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
	_, err = d.conn.Exec("UPDATE messages SET created_at='2999-06-01T00:00:00.000000Z' WHERE id=?", input.ID)
	check(t, err)
	if split.Before == nil || split.Before.ID == "" || split.Live.CreatedAt == "" {
		t.Fatalf("split result = %+v", split)
	}
	// Re-time the live row through the store's tie rule against the input.
	_, err = d.conn.Exec("UPDATE messages SET created_at=? WHERE id=?", laterTimestamp("2999-06-01T00:00:00.000000Z"), live.ID)
	check(t, err)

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
	equal(t, messages[1].CreatedAt, "2999-01-01T00:00:00.000000Z")
	equal(t, messages[1].WorkedMS, int64(40))
	equal(t, len(messages[1].Usage), 0)
	equal(t, messages[3].Status, "streaming")
	equal(t, messages[3].Content, "")
	equal(t, messages[3].CreatedAt, "2999-06-01T00:00:00.000001Z")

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
