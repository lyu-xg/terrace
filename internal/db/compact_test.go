package db

import (
	"encoding/json"
	"errors"
	"fmt"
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

func TestCompactWorkerBacklog(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	worker := func(status, title string) string {
		t.Helper()
		w, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID, Status: status, Title: title})
		check(t, err)
		return w.ID
	}
	waiting := worker("idle", "Awaiting input")
	_, err := d.conn.Exec(`INSERT INTO thread_requests(id,thread_id,project_id,owner,kind,question,created_at,updated_at)
 VALUES('req',?,?,'user','clarification','Confirm schedule',?,?)`, waiting, p.ID, now(), now())
	check(t, err)
	worker("running", "Build package")
	worker("running", "Test package")
	for i := range 16 {
		worker("idle", "Inactive "+strings.Repeat("x", 160))
		id := worker("done", fmt.Sprintf("Finished %02d", i))
		_, err := d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", fmt.Sprintf("2025-01-%02d", i+1), id)
		check(t, err)
	}
	worker("resolved", "Archived")
	c, err = d.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new("prior-session")})
	check(t, err)
	summary := strings.Repeat("abcdefgh", 1024)
	m, err := d.CommitCompact(*c, "", summary, "", nil)
	check(t, err)
	facts, ok := strings.CutPrefix(m.Content, summary)
	if !ok || len(facts) > 2*1024 {
		t.Fatalf("summary intact: %v, handoff bytes: %d", ok, len(m.Content))
	}
	for _, want := range []string{"Awaiting input", "Confirm schedule", "Build package", "Test package", "Finished 15", "Finished 14", "(+30 more open workers; call list_worker_threads)"} {
		if !strings.Contains(facts, want) {
			t.Errorf("missing %q in %s", want, facts)
		}
	}
	equal(t, strings.Count(facts, "- Worker "), 5)
	if strings.Contains(facts, "Inactive") || strings.Contains(facts, "Archived") {
		t.Fatal("historical worker in facts")
	}
}

func TestCompactFactsPriorityAndUTF8(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	long := strings.Repeat("界🌐", 60)
	plan := &model.ThreadPlan{}
	for i := range model.MaxPlanSteps {
		plan.Steps = append(plan.Steps, model.PlanStep{ID: fmt.Sprint(i), Status: "pending", Title: long})
	}
	c, err := d.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new("prior-session"), Plan: plan})
	check(t, err)
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID, Status: "done", Title: "Waiting"})
	check(t, err)
	for _, id := range []string{c.ID, w.ID} {
		_, err := d.conn.Exec(`INSERT INTO thread_requests(id,thread_id,project_id,owner,kind,status,question,created_at,updated_at)
 VALUES(?,?,?,'user','clarification','answering',?,?,?)`, newID("req"), id, p.ID, "Check "+id+long, now(), now())
		check(t, err)
	}
	for range 17 {
		_, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID, Status: "running", Title: long, BranchName: long})
		check(t, err)
	}
	m, err := d.CommitCompact(*c, "", strings.Repeat("x", 12*1024), "", nil)
	check(t, err)
	summary, facts, found := strings.Cut(m.Content, "\n\n### Terrace records at compaction\n")
	if !found || !utf8.ValidString(m.Content) || len(summary) < 10*1024 || len(m.Content) > 12*1024 {
		t.Fatalf("invalid handoff: summary bytes %d, total bytes %d", len(summary), len(m.Content))
	}
	equal(t, strings.Count(facts, "- Worker "), 8)
	equal(t, strings.Count(facts, "[running]"), 7)
	for _, want := range []string{"- Plan [pending]", "Check " + c.ID, "Check " + w.ID, "Waiting", "(+10 more open workers; call list_worker_threads)"} {
		if !strings.Contains(facts, want) {
			t.Errorf("missing %q in %s", want, facts)
		}
	}
}
