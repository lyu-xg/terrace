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
	for name, query := range map[string]string{"topics": staleTopicCandidates, "topic apply": staleTopicCandidateByID, "threads": hygieneThreads, "workers": hygieneCandidates, "apply": hygieneCandidateByID, "turns": hygieneTurns, "memory": hygieneMemory, "keys": hygieneKeys} {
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
		equal(t, r.Instance.Schema, projectSchedulesVersion)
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

func TestStaleTopicGuards(t *testing.T) {
	for _, tc := range []struct{ name, change, reason string }{
		{"queued", `INSERT INTO queued_turns(id,project_id,thread_id,content,created_at) SELECT 'q',project_id,id,'new',created_at FROM threads WHERE id=?`, "active_turn"},
		{"detached", `INSERT INTO detached_turns(message_id,thread_id,token,spool_path,control_path,started_at,version,state) VALUES('prior',?,'token','spool','control','2000-01-01','test','{}')`, "active_turn"},
		{"request", `INSERT INTO thread_requests(id,project_id,thread_id,kind,owner,question,status,created_at,updated_at) SELECT 'r',project_id,id,'review','user','input','answering',created_at,created_at FROM threads WHERE id=?`, "open_request"},
		{"child request", `INSERT INTO thread_requests(id,project_id,thread_id,kind,owner,question,status,created_at,updated_at) SELECT 'r',project_id,id,'review','user','input','pending',created_at,created_at FROM threads WHERE parent_thread_id=?`, "open_request"},
		{"child", `UPDATE threads SET status='idle' WHERE parent_thread_id=?`, "open_worker"},
		{"dead", `UPDATE channel_outbox SET status='dead' WHERE thread_id=?`, "dead_outbox"},
		{"recent delivery", `UPDATE channel_outbox SET updated_at='2099-01-01T00:00:00Z' WHERE thread_id=?`, "cooldown"},
		{"claimed", `UPDATE channel_outbox SET status='dead',dead_notice_claimed=1,updated_at='2000-01-02T00:00:00Z' WHERE thread_id=?`, ""},
		{"pending", `UPDATE channel_outbox SET status='pending' WHERE thread_id=?`, "pending_outbox"},
		{"leased", `UPDATE channel_outbox SET status='leased' WHERE thread_id=?`, "pending_outbox"},
		{"outbound", `UPDATE channel_outbox SET created_at='2099-01-01T00:00:00Z' WHERE thread_id=?`, "cooldown"},
		{"inbound", `UPDATE channel_events SET created_at='2099-01-01T00:00:00Z' WHERE thread_id=?`, "cooldown"},
		{"message", `UPDATE messages SET created_at='2099-01-01T00:00:00Z' WHERE thread_id=?`, "cooldown"},
		{"update", `INSERT INTO pending_coordinator_updates(id,project_id,worker_thread_id,payload_json,created_at,target_thread_id) SELECT 'u',project_id,'child','{}',created_at,id FROM threads WHERE id=?`, "in_use"},
		{"exchange", `INSERT INTO peer_exchanges(id,sender,receiver,request_id,parent_id,origin) VALUES('prior',?,'receiver','r','','')`, "in_use"},
		{"link", `INSERT INTO federation_links(id,peer_id,project_id,thread_id,local_alias,remote_alias,created_by,created_by_subject,created_at,updated_at) SELECT 'link','peer',project_id,id,'local','remote','','',created_at,created_at FROM threads WHERE id=?`, "in_use"},
		{"missing", `UPDATE messages SET created_at='' WHERE thread_id=?`, "cooldown"},
		{"unbound", `DELETE FROM channel_keys WHERE thread_id=?`, "locked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, b, e := channelFixture(t)
			r, err := d.AcceptChannelEvent("mock", e, nil)
			check(t, err)
			exec := func(query string, args ...any) { t.Helper(); _, err := d.conn.Exec(query, args...); check(t, err) }
			exec("DELETE FROM queued_turns WHERE thread_id=?", r.ThreadID)
			exec("UPDATE channel_events SET created_at='' WHERE thread_id=?", r.ThreadID)
			exec("INSERT INTO messages(id,thread_id,role,created_at) VALUES('prior',?,'assistant','2000-01-01T00:00:00Z')", r.ThreadID)
			exec(`INSERT INTO channel_outbox(id,binding_id,thread_id,message_id,kind,origin_json,target_key,status,available_at,created_at,updated_at) VALUES('o',?,?,'prior','reply','{}','key','sent','','','')`, b.ID, r.ThreadID)
			exec(`INSERT INTO federation_peers(id,slug,instance_id,endpoint_url,public_key_b64,state,created_by,created_by_subject,created_at,updated_at) VALUES('peer','peer','remote','','','active','','','','')`)
			_, err = d.CreateThread(model.Thread{ID: "child", ProjectID: b.ProjectID, Role: "worker", ParentThreadID: &r.ThreadID, Status: "done"})
			check(t, err)
			_, err = d.CreateThread(model.Thread{ProjectID: b.ProjectID, Role: "coordinator", Title: "Manual"})
			check(t, err)
			base, err := d.CreateThread(model.Thread{ProjectID: b.ProjectID, Role: "coordinator", Title: "Base"})
			check(t, err)
			_, err = d.CreateChannelBinding(model.ChannelBinding{ProjectID: b.ProjectID, ThreadID: base.ID, AdapterID: "mock", ConversationID: "other", ConversationKind: "group"}, false)
			check(t, err)
			for _, id := range []string{b.ThreadID, base.ID} {
				exec("INSERT INTO channel_keys VALUES(?,'root',?,?,'')", b.ID, id, id)
			}
			exec("UPDATE threads SET updated_at='2099-01-01T00:00:00Z' WHERE id=?", r.ThreadID)
			list := func() []model.TopicCandidate {
				t.Helper()
				rows, err := d.StaleTopics(t.Context(), b.ProjectID, time.Now())
				check(t, err)
				return rows
			}
			before := list()
			policy := model.DefaultStaleTopicPolicy()
			if len(before) != 1 || before[0].ThreadID != r.ThreadID || before[0].Skip(policy) != "" {
				t.Fatal(before)
			}
			exec(tc.change, r.ThreadID)
			after := list()
			if tc.reason == "locked" {
				equal(t, len(after), 0)
			} else {
				equal(t, len(after), 1)
				equal(t, after[0].Skip(policy), tc.reason)
			}
			_, err = d.UpdateThread(r.ThreadID, model.ThreadPatch{Status: pointer("resolved"), TopicHygiene: &model.TopicHygieneGuard{ProjectID: b.ProjectID, Candidate: before[0], Policy: policy}})
			if tc.reason == "" {
				check(t, err)
				return
			}
			if err != model.HygieneSkip(tc.reason) {
				t.Fatalf("guard %v, want %s", err, tc.reason)
			}
		})
	}
}

func TestStaleTopicDisabledBindingMain(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	main, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "coordinator", Title: "Named desk"})
	check(t, err)
	b, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: main.ID, AdapterID: "mock", ConversationID: "room", ConversationKind: "group", TopicMode: "per_topic"}, false)
	check(t, err)
	_, err = d.conn.Exec("INSERT INTO channel_keys VALUES(?,'root','root',?,'')", b.ID, main.ID)
	check(t, err)
	_, err = d.conn.Exec("INSERT INTO messages(id,thread_id,role,created_at) VALUES('prior',?,'assistant','2000-01-01T00:00:00Z')", main.ID)
	check(t, err)
	check(t, d.ConfigureChannelBinding(p.ID, b.ID, nil, nil, nil, true))
	rows, err := d.StaleTopics(t.Context(), p.ID, time.Now())
	check(t, err)
	equal(t, len(rows), 0)
	g := model.TopicHygieneGuard{ProjectID: p.ID, Policy: model.DefaultStaleTopicPolicy()}
	g.Candidate.ThreadID = main.ID
	_, err = d.UpdateThread(main.ID, model.ThreadPatch{Status: pointer("resolved"), TopicHygiene: &g})
	if err != model.HygieneSkip("locked") {
		t.Fatal(err)
	}
}
