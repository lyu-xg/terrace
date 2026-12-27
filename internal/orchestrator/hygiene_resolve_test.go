package orchestrator

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// Interpose a second SQLite writer after scheduler and preview checks, just
// before UpdateThread starts the resolve transaction.
type raceHygieneStore struct {
	model.Store
	before func()
}

func (s raceHygieneStore) UpdateThread(id string, patch model.ThreadPatch) (*model.Thread, error) {
	if patch.Hygiene != nil || patch.TopicHygiene != nil {
		s.before()
	}
	return s.Store.UpdateThread(id, patch)
}

func TestHygieneApplyRechecksDurableState(t *testing.T) {
	for _, test := range []struct{ name, sql, reason string }{
		{"queued", `INSERT INTO queued_turns(id,project_id,thread_id,content,created_at)
		 SELECT 'q',project_id,id,'input',created_at FROM threads WHERE id=?`, "active_turn"},
		{"detached", `INSERT INTO detached_turns(message_id,thread_id,token,spool_path,control_path,started_at,version,state)
		 VALUES('prior',?,'sample','spool','control','2000-01-01','test','{}')`, "active_turn"},
		{"answering", `INSERT INTO thread_requests(id,project_id,thread_id,kind,owner,question,status,created_at,updated_at)
		 SELECT 'r',project_id,id,'review','user','input','answering',created_at,created_at FROM threads WHERE id=?`, "open_request"},
		{"new_message", `INSERT INTO messages(id,thread_id,role,created_at) SELECT 'new',id,'user',created_at FROM threads WHERE id=?`, "cooldown"},
		{"reopened", `UPDATE threads SET status='idle' WHERE id=?`, "locked"},
		{"checkout", `UPDATE threads SET workspace_mode='worktree' WHERE id=?`, "locked"},
	} {
		t.Run(test.name, func(t *testing.T) {
			o, store, _, path := handoffFixture(t)
			conn, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			exec := func(q string) {
				t.Helper()
				if _, err := conn.Exec(q, testWorker); err != nil {
					t.Fatal(err)
				}
			}
			exec("UPDATE threads SET status='done' WHERE id=?")
			exec(`INSERT INTO messages(id,thread_id,role,created_at) VALUES('prior',?,'assistant','2000-01-01T00:00:00Z')`)
			called := false
			o.store = raceHygieneStore{store, func() { called = true; exec(test.sql) }}
			var log []model.DoneWorkerDecision
			r, err := o.ResolveDoneWorkers(t.Context(), DoneWorkerOptions{Policy: model.HygienePolicy{DoneWorkers: model.DefaultDoneWorkerPolicy()},
				Record: func(d model.DoneWorkerDecision) error { log = append(log, d); return nil }})
			if err != nil || !called || r.Resolved != 0 || len(log) != 1 || log[0].Reason != test.reason {
				t.Fatalf("called=%v result=%+v err=%v", called, r, err)
			}
			th, err := store.GetThread(testWorker)
			if err != nil || th.Status == "resolved" {
				t.Fatalf("unexpected worker state: %+v %v", th, err)
			}
		})
	}
}

func TestHygieneSchedulerGuards(t *testing.T) {
	o, store, _, path := handoffFixture(t)
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.Exec("UPDATE threads SET status='done' WHERE id=?", testWorker); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec("INSERT INTO messages(id,thread_id,role,created_at) VALUES('prior',?,'assistant','2000-01-01T00:00:00Z')", testWorker); err != nil {
		t.Fatal(err)
	}
	list, err := store.DoneWorkers(t.Context(), testProject, time.Now())
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	guard := model.HygieneGuard{ProjectID: testProject, Candidate: list[0], Policy: model.DefaultDoneWorkerPolicy()}
	for _, s := range []*threadState{{active: &activeTurn{}}, {settling: make(chan struct{})}, {delivered: &turnInput{}}, {steers: []string{"s"}}, {deleting: true}} {
		o.mu.Lock()
		o.threads[testWorker] = s
		o.mu.Unlock()
		reason, err := o.resolveEligible(t.Context(), guard)
		o.mu.Lock()
		delete(o.threads, testWorker)
		o.mu.Unlock()
		if err != nil || reason != "active_turn" {
			t.Fatal(reason, err)
		}
	}

	o.mu.Lock()
	o.stateLocked(testWorker).paused = true
	o.mu.Unlock()
	report, err := o.ResolveDoneWorkers(t.Context(), DoneWorkerOptions{Policy: model.HygienePolicy{DoneWorkers: model.DefaultDoneWorkerPolicy()}, Record: func(model.DoneWorkerDecision) error { return nil }})
	if err != nil || report.Resolved != 1 {
		t.Fatal(report, err)
	}
	assertLifecyclePruned(t, o, testProject, testWorker)
}

func prepareStaleTopic(t *testing.T, o *Orchestrator, store model.Store, base *model.Thread, path string) (string, func(string)) {
	t.Helper()
	_, err := o.BindChannel(model.ChannelBinding{ProjectID: base.ProjectID, ThreadID: base.ID, AdapterID: "mock", ConversationID: base.ID, ConversationKind: "group", TopicMode: "per_topic", RunningMode: "queue", OwnerIDs: []string{"owner"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.AcceptChannelEvent("mock", chatEvent(base, "first"), nil)
	if err != nil || first.ThreadID == base.ID {
		t.Fatal(first, err)
	}
	id := first.ThreadID
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	exec := func(query string) {
		t.Helper()
		if _, err := conn.Exec(query, id); err != nil {
			t.Fatal(err)
		}
	}
	exec("DELETE FROM queued_turns WHERE thread_id=?")
	exec("UPDATE channel_events SET created_at='2000-01-01T00:00:00Z' WHERE thread_id=?")
	exec("INSERT INTO messages(id,thread_id,role,created_at) VALUES('prior',?,'assistant','2000-01-01T00:00:00Z')")
	exec("UPDATE threads SET remote_session_id='session',unread_count=3 WHERE id=?")
	return id, exec
}

func TestStaleTopicHygieneAndChannelReopen(t *testing.T) {
	o, store, driver, base, _, path := peerFixture(t)
	id, exec := prepareStaleTopic(t, o, store, base, path)
	before, err := store.GetThread(id)
	if err != nil {
		t.Fatal(err)
	}
	opts := DoneWorkerOptions{Policy: model.HygienePolicy{StaleTopics: model.DefaultStaleTopicPolicy()}, Record: func(model.DoneWorkerDecision) error { return nil }}
	run := func(reason string) {
		t.Helper()
		r, err := o.ResolveStaleTopics(t.Context(), opts)
		if err != nil || len(r.Topics) != 1 || r.Topics[0].Reason != reason {
			t.Fatal(r, err)
		}
	}
	o.mu.Lock()
	o.stateLocked(id).guardIncident = "incident"
	o.mu.Unlock()
	run("guard_incident")
	o.mu.Lock()
	o.stateLocked(id).guardIncident = ""
	o.guards.open = map[string]model.GuardIncident{"timing:" + id: {}}
	o.mu.Unlock()
	run("guard_incident")
	o.mu.Lock()
	delete(o.guards.open, "timing:"+id)
	o.stateLocked(id).active = &activeTurn{}
	o.mu.Unlock()
	run("active_turn")
	o.mu.Lock()
	o.stateLocked(id).active = nil
	o.stateLocked(id).paused = true
	o.mu.Unlock()
	run("paused")
	apply := opts.Record
	opts.Record = nil
	run("paused")
	opts.Record = apply
	opts.Automatic = true
	opts.Policy.StaleTopics.Auto = true
	run("paused")
	opts.Automatic = false
	o.mu.Lock()
	paused := o.stateLocked(id).paused
	o.stateLocked(id).paused = false
	if o.bridgeWaiting == nil {
		o.bridgeWaiting = make(map[string]bridgeWait)
	}
	o.bridgeWaiting[id] = bridgeWait{}
	o.mu.Unlock()
	if !paused {
		t.Fatal("manual pause lost")
	}
	run("active_turn")
	o.mu.Lock()
	_, waiting := o.bridgeWaiting[id]
	delete(o.bridgeWaiting, id)
	o.mu.Unlock()
	if !waiting {
		t.Fatal("bridge wait lost")
	}
	// Interleave an inbound writer after the scheduler check and before BEGIN IMMEDIATE.
	o.store = raceHygieneStore{store, func() {
		r, err := store.AcceptChannelEvent("mock", chatEvent(base, "race"), nil)
		if err != nil || r.ThreadID != id {
			t.Fatal(r, err)
		}
	}}
	run("active_turn")
	o.store = store
	queued, err := store.GetThread(id)
	if err != nil || queued.Status != "idle" {
		t.Fatal(queued, err)
	}
	exec("DELETE FROM queued_turns WHERE thread_id=?")
	run("cooldown")
	exec("UPDATE channel_events SET created_at='2000-01-01T00:00:00Z' WHERE thread_id=?")
	run("eligible")
	o.mu.Lock()
	leaked := o.threads[id] != nil && o.threads[id].paused
	o.mu.Unlock()
	after, err := store.GetThread(id)
	if err != nil || leaked || after.Status != "resolved" || after.Handle != before.Handle || after.RemoteSessionID != "session" || after.LastReadMessageID != "prior" || after.UnreadCount != 0 {
		t.Fatal(leaked, after, err)
	}
	for _, include := range []bool{false, true} {
		var args map[string]any
		if include {
			args = map[string]any{"include_resolved": true}
		}
		raw, err := peerTool(o, base, "list_coordinators", args)
		if err != nil {
			t.Fatal(err)
		}
		dir := raw.(model.CoordinatorDirectory)
		if len(dir.Coordinators)+dir.OmittedResolvedCount != 2 || include != (dir.OmittedResolvedCount == 0) {
			t.Fatal(dir)
		}
	}
	r, err := o.ReceiveChannelEvent(t.Context(), "mock", chatEvent(base, "reply"))
	if err != nil || r.ThreadID != id || r.Created {
		t.Fatal(r, err)
	}
	turn := receive(t, driver.runs)
	if turn.request.ThreadID != id {
		t.Fatal(turn.request.ThreadID)
	}
	turn.finish <- "reopened"
	waitIdle(t, o, id)
	items := outItems(t, store, 1)
	if items[0].Content != "reopened" {
		t.Fatal(items)
	}
}

func TestStaleTopicConcurrentReset(t *testing.T) {
	o, store, _, base, _, path := peerFixture(t)
	id, _ := prepareStaleTopic(t, o, store, base, path)

	// Wait for reset to reserve the topic, then finish the interrupted
	// turn only after the housekeeping apply has observed the reservation.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	o.mu.Lock()
	o.stateLocked(id).active = &activeTurn{cancel: cancel, done: done}
	o.mu.Unlock()
	result := make(chan error, 1)
	go func() { _, err := o.ResetThreadSession(t.Context(), id); result <- err }()
	select {
	case <-ctx.Done():
	case err := <-result:
		t.Fatalf("reset returned early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("reset did not reserve topic")
	}
	o.mu.Lock()
	o.stateLocked(id).active = nil
	o.mu.Unlock()
	r, err := o.ResolveStaleTopics(t.Context(), DoneWorkerOptions{Policy: model.HygienePolicy{StaleTopics: model.DefaultStaleTopicPolicy()}, Record: func(model.DoneWorkerDecision) error { return nil }})
	close(done)
	if resetErr := <-result; resetErr != nil {
		t.Fatal(resetErr)
	}
	if err != nil || r.Resolved != 0 || r.SkippedByReason["active_turn"] != 1 {
		t.Fatal(r, err)
	}
	thread, err := store.GetThread(id)
	if err != nil || thread.Status != "idle" || thread.RemoteSessionID != "" || thread.HistoryAfter != "prior" {
		t.Fatal(thread, err)
	}
}
