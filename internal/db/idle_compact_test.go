package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestIdleCompactCandidatesAndRecheck(t *testing.T) {
	d, b, _ := channelFixture(t)
	guard := model.IdleCompactGuard{IdleBefore: time.Now().Add(-12 * time.Minute), MinTokens: 150000, MinRatio: .4}
	cutoff := guard.IdleBefore.UTC().Format(timestampLayout)
	exec := func(query string, args ...any) { t.Helper(); _, err := d.conn.Exec(query, args...); check(t, err) }
	id := b.ThreadID
	exec("UPDATE threads SET remote_session_id='warm',context_tokens=150000,context_window=500000 WHERE id=?", id)
	exec("INSERT INTO channel_keys(binding_id,kind,value,thread_id,created_at) VALUES(?,'root','root',?,?)", b.ID, id, now())
	candidates := func(want int) {
		t.Helper()
		ids, err := d.IdleCompactCandidates(t.Context(), guard)
		check(t, err)
		equal(t, len(ids), want)
		if want > 0 {
			equal(t, ids[0], id)
		}
	}
	worker, err := d.CreateThread(model.Thread{ProjectID: b.ProjectID, Role: "worker", RemoteSessionID: "warm", ContextTokens: 200000})
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Content: "prior"}, nil)
	check(t, err)
	exec("UPDATE messages SET created_at=? WHERE thread_id=?", cutoff, worker.ID)
	candidates(0)
	msg, err := d.CreateMessage(model.Message{ThreadID: id, Role: "assistant", Content: "prior"}, nil)
	check(t, err)
	exec("UPDATE threads SET updated_at=? WHERE id=?", cutoff, id)
	candidates(0)
	exec("UPDATE messages SET created_at=? WHERE id=?", cutoff, msg.ID)
	exec("UPDATE threads SET updated_at=? WHERE id=?", now(), id)
	candidates(1)
	before, err := d.GetThread(id)
	check(t, err)
	head, err := d.CompactBoundary(*before, &guard)
	check(t, err)
	equal(t, head, msg.ID)
	// Simulate a stale candidate and a change during distillation. Both
	// reservation and the write transaction must see each blocker.
	blocked := func() {
		t.Helper()
		candidates(0)
		if _, err := d.CompactBoundary(*before, &guard); !errors.Is(err, model.ErrCompactConflict) {
			t.Fatalf("reservation: %v", err)
		}
		if _, err := d.CommitCompact(*before, head, "summary", "", &guard); !errors.Is(err, model.ErrCompactConflict) {
			t.Fatalf("commit: %v", err)
		}
	}
	for _, change := range []string{
		"status='resolved'", "status='running'", "status='done'", "worktree_cleaned=1",
		"remote_session_id=''", "context_tokens=149999", "context_window=0,context_tokens=9999",
	} {
		t.Log(change)
		exec("UPDATE threads SET "+change+" WHERE id=?", id)
		blocked()
		exec("UPDATE threads SET status='idle',worktree_cleaned=0,remote_session_id='warm',context_window=500000,context_tokens=150000 WHERE id=?", id)
	}
	exec(`INSERT INTO agent_bridges(id,name,mode,public_key_b64,created_at,updated_at) VALUES('b','test','runner','test',?,?)`, now(), now())
	exec(`INSERT INTO bridge_workers(thread_id,bridge_id,updated_at) VALUES(?,'b',?)`, id, now())
	blocked()
	exec("DELETE FROM bridge_workers WHERE thread_id=?", id)
	exec(`INSERT INTO detached_turns(message_id,thread_id,token,spool_path,control_path,started_at,version,state) VALUES(?,?,'','','','','','{}')`, msg.ID, id)
	blocked()
	exec("DELETE FROM detached_turns WHERE thread_id=?", id)
	q, err := d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: id, ProjectID: b.ProjectID, Content: "later"})
	check(t, err)
	blocked()
	_, err = d.DeleteQueuedTurn(id, q.ID)
	check(t, err)
	for _, r := range []struct{ kind, status, choices string }{
		{"authorization", "pending", ""}, {"clarification", "pending", `{"options":[{"id":"a"},{"id":"b"}]}`}, {"dependency", "answering", ""},
	} {
		exec(`INSERT INTO thread_requests(id,thread_id,project_id,owner,kind,status,choices_json,question,created_at,updated_at)
		VALUES('req',?,?,'user',?,?,?,'confirm',?,?)`, id, b.ProjectID, r.kind, r.status, r.choices, now(), now())
		blocked()
		exec("DELETE FROM thread_requests WHERE thread_id=?", id)
	}
	late, err := d.CreateMessage(model.Message{ThreadID: id, Role: "user", Content: "new input"}, nil)
	check(t, err)
	blocked()
	exec("UPDATE messages SET created_at=? WHERE id=?", cutoff, late.ID)
	candidates(1)
	if _, err := d.CommitCompact(*before, head, "summary", "", &guard); !errors.Is(err, model.ErrCompactConflict) {
		t.Fatal("changed message boundary", err)
	}
	m, err := d.CommitCompact(*before, late.ID, "summary", "", &guard)
	check(t, err)
	equal(t, m.Usage["trigger"], any("auto_idle"))
	var count int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_keys WHERE binding_id=? AND thread_id=? AND kind='root' AND value='root'", b.ID, id).Scan(&count))
	equal(t, count, 1)
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_outbox").Scan(&count))
	equal(t, count, 0)
}

func TestContextPressureBurnWindow(t *testing.T) {
	d := openTestDB(t)
	_, c := createProject(t, d)
	_, other := createProject(t, d)
	for _, row := range []struct {
		id, role, usage string
		age             int
	}{
		{c.ID, "assistant", `{"context_tokens":20000}`, 1},
		{c.ID, "assistant", `{"context_tokens":99}`, 25},
		{c.ID, "assistant", `{"context_tokens":99}`, -1},
		{c.ID, "user", `{"context_tokens":99}`, 1},
		{c.ID, "assistant", "invalid", 1},
		{other.ID, "assistant", `{"context_tokens":99}`, 1},
	} {
		_, err := d.conn.Exec(`INSERT INTO messages(id,thread_id,role,content,status,usage_json,created_at) VALUES(?,?,?,'','done',?,?)`,
			newID("msg"), row.id, row.role, row.usage, time.Now().UTC().Add(-time.Duration(row.age)*time.Hour).Format(timestampLayout))
		check(t, err)
	}
	for _, tc := range []struct {
		tokens int
		burn   int64
		level  string
	}{
		{499, 0, "ok"}, {500, 20000, "recommend"}, {749, 20000, "recommend"}, {750, 0, "recommend"}, {900, 0, "critical"},
	} {
		_, err := d.conn.Exec("UPDATE threads SET context_window=1000,context_tokens=? WHERE id=?", tc.tokens, c.ID)
		check(t, err)
		threads, err := d.ListThreads(c.ProjectID)
		check(t, err)
		equal(t, threads[0].ContextPressure.Burn24h, tc.burn)
		equal(t, threads[0].ContextPressure.Level, tc.level)
	}
}

func TestIdleCompactOwnedWorkers(t *testing.T) {
	d := openTestDB(t)
	p, root := createProject(t, d)
	peer, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "coordinator", Title: "Second topic"})
	check(t, err)
	guard := model.IdleCompactGuard{IdleBefore: time.Now().Add(-time.Hour), MinTokens: 1000, MinRatio: .4}
	exec := func(query string, args ...any) { t.Helper(); _, err := d.conn.Exec(query, args...); check(t, err) }
	for _, c := range []*model.Thread{root, peer} {
		_, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Content: "prior"}, nil)
		check(t, err)
		exec("UPDATE messages SET created_at=? WHERE thread_id=?", guard.IdleBefore.UTC().Format(timestampLayout), c.ID)
		exec("UPDATE threads SET remote_session_id='warm',context_tokens=1000 WHERE id=?", c.ID)
	}
	for _, status := range []string{"idle", "done", "resolved"} {
		_, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &root.ID, Status: status})
		check(t, err)
	}
	other, _ := createProject(t, d)
	_, err = d.CreateThread(model.Thread{ProjectID: other.ID, Status: "running"})
	check(t, err)
	exec(`INSERT INTO agent_bridges(id,name,mode,public_key_b64,created_at,updated_at) VALUES('b','test','runner','test',?,?)`, now(), now())
	for _, activity := range []string{"running", "detached", "bridge", "queued", "pending", "answering", "orphan", "invalid parent"} {
		t.Run(activity, func(t *testing.T) {
			owner, unaffected := peer.ID, root.ID
			if activity == "orphan" || activity == "invalid parent" {
				owner, unaffected = root.ID, peer.ID
			}
			before, err := d.GetThread(owner)
			check(t, err)
			head, err := d.CompactBoundary(*before, &guard)
			check(t, err)
			w, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &owner, Title: "Active job"})
			check(t, err)
			defer exec("DELETE FROM threads WHERE id=?", w.ID)
			switch activity {
			case "running":
				exec("UPDATE threads SET status='running' WHERE id=?", w.ID)
			case "orphan":
				exec("UPDATE threads SET parent_thread_id=NULL,status='running' WHERE id=?", w.ID)
			case "invalid parent":
				exec("UPDATE threads SET parent_thread_id=id,status='running' WHERE id=?", w.ID)
			case "detached":
				msg, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Content: "prior"}, nil)
				check(t, err)
				exec(`INSERT INTO detached_turns(message_id,thread_id,token,spool_path,control_path,started_at,version,state) VALUES(?,?,'','','','','','{}')`, msg.ID, w.ID)
			case "bridge":
				exec("INSERT INTO bridge_workers(thread_id,bridge_id,updated_at) VALUES(?,'b',?)", w.ID, now())
			case "queued":
				_, err := d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: w.ID, ProjectID: p.ID, Content: "later"})
				check(t, err)
			case "pending", "answering":
				exec("UPDATE threads SET status='done' WHERE id=?", w.ID)
				exec(`INSERT INTO thread_requests(id,thread_id,project_id,owner,kind,status,question,created_at,updated_at)
 VALUES('req',?,?,'user','clarification',?,'confirm',?,?)`, w.ID, p.ID, activity, now(), now())
			}
			ids, err := d.IdleCompactCandidates(t.Context(), guard)
			check(t, err)
			equal(t, len(ids), 1)
			equal(t, ids[0], unaffected)
			if _, err := d.CompactBoundary(*before, &guard); !errors.Is(err, model.ErrCompactConflict) {
				t.Fatalf("reservation: %v", err)
			}
			if _, err := d.CommitCompact(*before, head, "summary", "", &guard); !errors.Is(err, model.ErrCompactConflict) {
				t.Fatalf("commit: %v", err)
			}
			head, err = d.CompactBoundary(*before, nil)
			check(t, err)
			m, err := d.CommitCompact(*before, head, "summary", "", nil)
			check(t, err)
			equal(t, m.Usage["trigger"], any("compact"))
			if !strings.Contains(m.Content, "Active job") {
				t.Fatal("manual handoff omitted active worker")
			}
			// Restore the warm session for the next activity.
			exec("DELETE FROM messages WHERE id=?", m.ID)
			exec("UPDATE threads SET history_after='',remote_session_id='warm',context_tokens=1000 WHERE id=?", owner)
		})
	}
	ids, err := d.IdleCompactCandidates(t.Context(), guard)
	check(t, err)
	equal(t, len(ids), 2)
	before, err := d.GetThread(root.ID)
	check(t, err)
	head, err := d.CompactBoundary(*before, &guard)
	check(t, err)
	_, err = d.CommitCompact(*before, head, "summary", "", &guard)
	check(t, err)
}
