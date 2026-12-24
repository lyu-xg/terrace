package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCompactIsolationAndBudget(t *testing.T) {
	d, b, _ := channelFixture(t)
	_, err := d.conn.Exec(`INSERT INTO channel_keys(binding_id,kind,value,thread_id,created_at) VALUES(?,'root','root',?,?)`, b.ID, b.ThreadID, now())
	check(t, err)
	other, foreign := createProject(t, d)
	sibling, err := d.CreateThread(model.Thread{ProjectID: b.ProjectID, Role: "coordinator", Title: "Another topic"})
	check(t, err)
	for _, w := range []model.Thread{
		{ProjectID: b.ProjectID, ParentThreadID: &b.ThreadID, Title: "Ship build", BranchName: "release", Status: "done"},
		{ProjectID: b.ProjectID, ParentThreadID: &b.ThreadID, Title: "Review build", Status: "running"},
		{ProjectID: b.ProjectID, ParentThreadID: &sibling.ID, Title: "Other topic"},
		{ProjectID: other.ID, ParentThreadID: &foreign.ID, Title: "Other project"},
	} {
		worker, err := d.CreateThread(w)
		check(t, err)
		_, err = d.conn.Exec(`INSERT INTO thread_requests(id,thread_id,project_id,owner,kind,question,created_at,updated_at)
 VALUES(?,?,?,'user','clarification',?,?,?)`, newID("req"), worker.ID, w.ProjectID, "Confirm "+w.Title, now(), now())
		check(t, err)
	}
	before, err := d.UpdateThread(b.ThreadID, model.ThreadPatch{RemoteSessionID: new("prior-session"), Plan: &model.ThreadPlan{Steps: []model.PlanStep{{ID: "one", Title: "Build packages", Status: "in_progress"}}}})
	check(t, err)
	snapshot := func() string {
		var out strings.Builder
		for _, table := range []string{"channel_bindings", "channel_keys", "channel_threads"} {
			rows, err := d.conn.Query("SELECT * FROM " + table + " ORDER BY 1,2")
			check(t, err)
			cols, err := rows.Columns()
			check(t, err)
			for rows.Next() {
				values := make([]any, len(cols))
				ptr := make([]any, len(cols))
				for i := range values {
					ptr[i] = &values[i]
				}
				check(t, rows.Scan(ptr...))
				check(t, json.NewEncoder(&out).Encode(values))
			}
			check(t, rows.Err())
			check(t, rows.Close())
		}
		return out.String()
	}
	channels := snapshot()
	m, err := d.CommitCompact(*before, "", "prior-session"+strings.Repeat("界", 8000), "focus", nil)
	check(t, err)
	equal(t, snapshot(), channels)
	var count int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_outbox").Scan(&count))
	equal(t, count, 0)
	if !utf8.ValidString(m.Content) || len(m.Content) > 12*1024 || strings.Contains(m.Content, "Other") || strings.Contains(m.Content, "prior-session") {
		t.Fatal("invalid handoff length or isolation")
	}
	for _, s := range []string{"Build packages", "[done]", "release", "Confirm Ship build", "[running]", "Review build"} {
		if !strings.Contains(m.Content, s) {
			t.Errorf("missing fact %q", s)
		}
	}
	got, err := d.MarkThreadRead(b.ThreadID, new(""), true)
	check(t, err)
	equal(t, got.UnreadCount, 0)
}

func TestCompactAtomicRollbackAndDetached(t *testing.T) {
	d := openTestDB(t)
	_, c := createProject(t, d)
	c, err := d.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new("original"), ContextTokens: new(1234)})
	check(t, err)
	_, err = d.conn.Exec(`CREATE TRIGGER reject_reset BEFORE UPDATE OF history_after ON threads BEGIN SELECT RAISE(ABORT,'reject reset'); END`)
	check(t, err)
	_, err = d.CommitCompact(*c, "", "summary", "", nil)
	if err == nil || !strings.Contains(err.Error(), "reject reset") {
		t.Fatal(err)
	}
	messages, err := d.ListMessages(c.ID, 10)
	check(t, err)
	equal(t, len(messages), 0)
	got, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, got.ContextTokens, 1234)
	equal(t, got.RemoteSessionID, "original")
	_, _, err = d.CreateDetachedMessage(model.Message{ThreadID: c.ID, Role: "assistant"}, model.DetachedTurn{ThreadID: c.ID}, nil, nil)
	check(t, err)
	if _, err = d.CompactBoundary(*c, nil); !errors.Is(err, model.ErrCompactConflict) || !strings.Contains(err.Error(), "detached") {
		t.Fatal(err)
	}
}
