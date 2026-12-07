package db

import (
	"errors"
	"slices"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestChannelPlanAtomicResetAndRetry(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	q, other, err := d.CreateProject(model.Project{Name: "Other", WorkspacePath: t.TempDir()})
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "History"}, nil)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET remote_session_id='original',context_tokens=99 WHERE id=?", c.ID)
	check(t, err)
	room := model.ChannelConversation{ID: "a", Kind: "group", Title: "Room A"}
	check(t, d.RecordChannelDiscovery("test", room))
	discovery, err := d.ListChannelDiscoveries()
	check(t, err)
	a := model.ChannelBindEntry{ProjectID: p.ID, AdapterID: "test", ConversationID: room.ID, ConversationKind: room.Kind, OwnerIDs: []string{"one", "two", "one"}}
	b := model.ChannelBindEntry{ProjectID: q.ID, AdapterID: "test", ConversationID: "b", ConversationKind: "direct", ThreadID: other.ID}
	rows, err := d.ApplyChannelBindings([]model.ChannelBindEntry{a}, false, nil)
	if !errors.Is(err, model.ErrChannelConflict) || len(rows) != 1 || rows[0].Status != "error" {
		t.Fatalf("history: %v, %v", rows, err)
	}
	assertUntouched := func() {
		t.Helper()
		inv, err := d.ChannelInventory("")
		check(t, err)
		if len(inv.Bindings) != 0 || !slices.Equal(inv.Discoveries, discovery) {
			t.Fatal(inv)
		}
		thread, err := d.GetThread(c.ID)
		check(t, err)
		equal(t, thread.RemoteSessionID, "original")
		equal(t, thread.ContextTokens, 99)
	}
	a.ResetSession = true
	plan := []model.ChannelBindEntry{a, b}
	rows, err = d.ApplyChannelBindings(plan, true, nil)
	check(t, err)
	equal(t, len(rows), 2)
	for _, r := range rows {
		equal(t, r.Status, "would_create")
		equal(t, r.Binding.ID, "")
	}
	equal(t, rows[0].ResetSession, true)
	equal(t, rows[0].ResetAllowed, true)
	equal(t, rows[1].ResetAllowed, false)
	equal(t, rows[0].Binding.ThreadID, c.ID)
	equal(t, rows[0].Binding.LastSeen, discovery[0].LastSeen)
	assertUntouched()
	clash := a
	clash.ConversationID = "another-room" // same Coordinator as the first tentative bind
	bad := b
	bad.ConversationKind = "unknown"
	for _, preview := range []bool{true, false} {
		rows, err = d.ApplyChannelBindings([]model.ChannelBindEntry{a, clash, b, bad}, preview, nil)
		if !errors.Is(err, model.ErrChannelConflict) || len(rows) != 4 {
			t.Fatalf("rejection: %v, %v", rows, err)
		}
		equal(t, rows[1].Status, "error")
		equal(t, rows[3].Status, "error")
		want := "not_applied"
		if preview {
			want = "would_create"
		}
		equal(t, rows[0].Status, want)
		equal(t, rows[0].ResetSession, preview)
		equal(t, rows[2].Status, want)
		assertUntouched()
	}
	rows, err = d.ApplyChannelBindings(plan, false, nil)
	check(t, err)
	equal(t, rows[0].Status, "created")
	equal(t, rows[1].Status, "created")
	firstID := rows[0].Binding.ID
	thread, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, thread.RemoteSessionID, "")
	equal(t, thread.ContextTokens, 0)
	_, err = d.conn.Exec("UPDATE threads SET remote_session_id='new-session' WHERE id=?", c.ID)
	check(t, err)
	plan[0].OwnerIDs = []string{"two", "one"}
	rows, err = d.ApplyChannelBindings(plan, false, nil)
	check(t, err)
	for _, r := range rows {
		equal(t, r.Status, "unchanged")
		equal(t, r.ResetSession, false)
	}
	equal(t, rows[0].Binding.ID, firstID)
	if !slices.Equal(rows[0].Binding.OwnerIDs, plan[0].OwnerIDs) {
		t.Fatal("no-op result did not use the requested owner membership", rows[0])
	}
	thread, err = d.GetThread(c.ID)
	check(t, err)
	equal(t, thread.RemoteSessionID, "new-session")
	equal(t, rows[0].Binding.ConversationTitle, room.Title)
	equal(t, rows[0].Binding.LastSeen, discovery[0].LastSeen)
	plan[0].RunningMode = "steer"
	rows, err = d.ApplyChannelBindings(plan, false, nil)
	if !errors.Is(err, model.ErrChannelConflict) || rows[0].Status != "error" {
		t.Fatal(rows, err)
	}
	inv, err := d.ChannelInventory("")
	check(t, err)
	equal(t, len(inv.Bindings), 2)
	equal(t, len(inv.Discoveries), 0)
	equal(t, inv.Bindings[0].RunningMode, "queue")
}

func TestChannelLastSeenUpgrade(t *testing.T) {
	d, b, event := channelFixture(t)
	_, err := d.AcceptChannelEvent(b.AdapterID, event, nil)
	check(t, err)
	var received string
	check(t, d.conn.QueryRow("SELECT max(created_at) FROM channel_events WHERE binding_id=?", b.ID).Scan(&received))
	if received == "" {
		t.Fatal("missing accepted event timestamp")
	}
	_, err = d.conn.Exec("ALTER TABLE channel_bindings DROP COLUMN last_seen; DELETE FROM schema_migrations WHERE version=32")
	check(t, err)
	check(t, d.migrate())
	inv, err := d.ChannelInventory(b.ProjectID)
	check(t, err)
	equal(t, inv.Bindings[0].LastSeen, received)
}
