package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestHygieneQueriesBindProject(t *testing.T) {
	for name, query := range map[string]string{"threads": hygieneThreads, "workers": hygieneCandidates, "apply": hygieneCandidateByID, "turns": hygieneTurns, "memory": hygieneMemory, "keys": hygieneKeys} {
		if !strings.Contains(query, "project_id=?") {
			t.Errorf("%s has no project predicate", name)
		}
	}
}

func TestHygieneScopedReadAndActivityClock(t *testing.T) {
	d, b, _ := channelFixture(t)
	other, foreign := createProject(t, d)
	at := time.Now().UTC().Truncate(time.Microsecond)
	stamp := func(hours int) string { return at.Add(-time.Duration(hours) * time.Hour).Format(timestampLayout) }
	exec := func(query string, args ...any) { t.Helper(); _, err := d.conn.Exec(query, args...); check(t, err) }
	worker, err := d.CreateThread(model.Thread{ProjectID: b.ProjectID, Status: "done", Title: "worker-title"})
	check(t, err)
	exec("UPDATE threads SET context_tokens=50,context_window=100 WHERE id=?", b.ThreadID)
	exec("UPDATE threads SET status='done' WHERE id=?", foreign.ID)
	add := func(thread, role, status, usage, notice string, hours int) {
		exec(`INSERT INTO messages(id,thread_id,role,status,usage_json,runtime_notice,created_at,content)
		 VALUES(?,?,?,?,?,?,?,'message-body')`, newID("msg"), thread, role, status, usage, notice, stamp(hours))
	}
	add(worker.ID, "assistant", "done", "{}", "", 9*24)
	add(b.ThreadID, "assistant", "error", `{"context_tokens":75,"input_tokens":900000}`, "", 24)
	add(b.ThreadID, "assistant", "interrupted", `{"context_tokens":100}`, "", 25)
	add(b.ThreadID, "assistant", "done", `{"context_tokens":25}`, `{"reason":"fallback","retry":true}`, 1)
	for range 19 {
		add(b.ThreadID, "assistant", "done", `{"context_tokens":100}`, "", 1)
	}
	add(b.ThreadID, "user", "done", `{"context_tokens":40}`, "", 1)
	add(foreign.ID, "assistant", "error", `{"context_tokens":99}`, `{"reason":"fallback"}`, 1)
	long := strings.Repeat("文", 120)
	for _, p := range []string{b.ProjectID, other.ID} {
		exec(`INSERT INTO memory_items(id,project_id,category,key,content,updated_at,pinned)
		 VALUES(?,?,'notes',?,'memory-body',?,1)`, newID("mem"), p, long+"tail", stamp(15*24))
	}
	exec(`INSERT INTO memory_items(id,project_id,category,key,content,updated_at,superseded_by)
		 VALUES(?,?,'notes','old','memory-body',?,'new')`, newID("mem"), b.ProjectID, stamp(20*24))
	exec(`INSERT INTO memory_items(id,project_id,category,key,content,updated_at)
		 VALUES(?,?,'status','foreign-key','foreign-body',?)`, newID("mem"), other.ID, stamp(1))
	read := func() model.HygieneProject {
		t.Helper()
		r, err := d.HygieneReport(t.Context(), model.HygieneOptions{ProjectID: b.ProjectID, Titles: true, Keys: true}, at)
		check(t, err)
		equal(t, r.Instance.Schema, autoBindRunningModeVersion)
		equal(t, len(r.Projects), 1)
		data, err := json.Marshal(r)
		check(t, err)
		for _, bad := range []string{foreign.ID, other.ID, "foreign-key", "-body", "tail", "worker-path"} {
			if strings.Contains(string(data), bad) {
				t.Fatalf("unexpected %q in report", bad)
			}
		}
		return r.Projects[0]
	}
	p := read()
	equal(t, len(p.Threads), 2)
	th := p.Threads[0]
	equal(t, th.ThreadID, b.ThreadID)
	equal(t, th.ChannelBound, true)
	equal(t, th.Burn24h, int64(2000))
	equal(t, th.Pressure, "recommend")
	equal(t, p.Turns7d, model.HygieneTurns{Done: 20, Error: 1, Interrupted: 1, Fallbacks: 1, Retries: 1})
	equal(t, p.Memory.Live, 1)
	equal(t, p.Memory.Pinned, 1)
	equal(t, p.Memory.Superseded, 1)
	equal(t, p.Memory.Stale14d, 1)
	equal(t, p.Memory.ByCategory["notes"], 1)
	equal(t, len(p.Memory.Keys), 1)
	equal(t, p.Memory.Keys[0], long)
	equal(t, len(p.Candidates), 1)
	equal(t, p.Candidates[0].ActivityAgeDays, 9.0)
	equal(t, p.Candidates[0].Title, "worker-title")
	saved, err := d.GetThread(worker.ID)
	check(t, err)
	equal(t, saved.LastMessageAt, stamp(9*24))
	exec(`INSERT INTO thread_requests(id,project_id,thread_id,kind,owner,question,status,created_at,updated_at)
	 VALUES('req',?,?,'review','user','request-body','answering',?,?)`, b.ProjectID, worker.ID, stamp(72), stamp(48))
	c := read().Candidates[0]
	equal(t, c.OpenRequest, true)
	equal(t, c.ActivityAgeDays, 2.0)
	exec("UPDATE thread_requests SET status='completed' WHERE id='req'")
	exec(`INSERT INTO queued_turns(id,project_id,thread_id,content,created_at) VALUES('queued',?,?,'queue-body',?)`, b.ProjectID, worker.ID, stamp(12))
	c = read().Candidates[0]
	equal(t, c.Busy, true)
	equal(t, c.ActivityAgeDays, 0.5)
	exec("UPDATE threads SET context_tokens=90 WHERE id=?", b.ThreadID)
	critical, err := d.GetThread(b.ThreadID)
	check(t, err)
	equal(t, critical.Pressure, "critical")
	claimed, err := d.ClaimPressureAlert("owner", b.ProjectID, b.ThreadID, at)
	check(t, err)
	equal(t, claimed, true)
	var outbox int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_outbox").Scan(&outbox))
	equal(t, outbox, 0)
}

func TestHygieneListCapsAndLiveThreadBurn(t *testing.T) {
	d := openTestDB(t)
	p, coord := createProject(t, d)
	exec := func(q string, args ...any) { t.Helper(); _, err := d.conn.Exec(q, args...); check(t, err) }
	exec("UPDATE threads SET context_tokens=60,context_window=100 WHERE id=?", coord.ID)
	for i := range 20 {
		exec(`INSERT INTO messages(id,thread_id,role,usage_json,created_at) VALUES(?,?,'assistant','{"context_tokens":100}',?)`, fmt.Sprint(i), coord.ID, now())
	}
	threads, err := d.ListThreads(p.ID)
	check(t, err)
	equal(t, threads[0].Pressure, "recommend")
	exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<201)
	 INSERT INTO memory_items(id,project_id,key,content,updated_at) SELECT 'm'||i,?,i,'example',? FROM seq`, p.ID, now())
	exec(`INSERT INTO threads(id,project_id,title,workdir,created_at,updated_at,status)
	 SELECT id,project_id,'title','worker-path',updated_at,updated_at,'done' FROM memory_items WHERE project_id=?`, p.ID)
	r, err := d.HygieneReport(t.Context(), model.HygieneOptions{Keys: true}, time.Now())
	check(t, err)
	proj := r.Projects[0]
	equal(t, len(proj.Threads), 200)
	equal(t, len(proj.Memory.Keys), 200)
	equal(t, proj.Memory.Live, 201)
	equal(t, len(proj.Candidates), 201)
}

func TestHygieneResolveProjectAndClock(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	other, _ := createProject(t, d)
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID, Status: "done"})
	check(t, err)
	at := time.Now().UTC().Truncate(time.Microsecond)
	old := at.Add(-7 * 24 * time.Hour).Format(timestampLayout)
	_, err = d.conn.Exec("UPDATE threads SET created_at=?,updated_at=? WHERE id=?", old, now(), w.ID)
	check(t, err)
	list, err := d.DoneWorkers(t.Context(), p.ID, at)
	check(t, err)
	policy := model.DefaultDoneWorkerPolicy()
	equal(t, list[0].Skip(policy), "cooldown")
	_, err = d.conn.Exec("INSERT INTO messages(id,thread_id,role,created_at) VALUES('a',?,'user',?)", w.ID, old)
	check(t, err)
	list, err = d.DoneWorkers(t.Context(), p.ID, at)
	check(t, err)
	equal(t, list[0].ActivityAgeDays, 7.0)
	equal(t, list[0].Skip(policy), "")
	status := "resolved"
	_, err = d.UpdateThread(w.ID, model.ThreadPatch{Status: &status, Hygiene: &model.HygieneGuard{ProjectID: other.ID, Candidate: list[0], Policy: policy}})
	if err != model.HygieneSkip("locked") {
		t.Fatal(err)
	}
	got, err := d.GetThread(w.ID)
	check(t, err)
	equal(t, got.Status, "done")
}
