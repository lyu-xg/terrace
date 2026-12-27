package orchestrator

import (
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
	if patch.Hygiene != nil {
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
