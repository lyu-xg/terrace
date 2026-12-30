package orchestrator

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func assertLifecyclePruned(t *testing.T, o *Orchestrator, project, id string) {
	t.Helper()
	o.mu.Lock()
	if s := o.threads[id]; s != nil {
		t.Errorf("retained %s: paused=%t, settling=%t, active=%t", id, s.paused, s.settling != nil, s.active != nil)
	}
	o.mu.Unlock()
	if a, err := o.ProjectActivity(project); err != nil || a.PausedThreads != 0 || a.RunnableQueuedTurns != 0 {
		t.Fatalf("activity: %+v, %v", a, err)
	}
}

func TestLifecycleResetPeerDelivery(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	_, c, err := store.CreateProject(model.Project{Name: "Cedar", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []*model.Thread{b, c} {
		if _, err = o.ResetThreadSession(t.Context(), target.ID); err != nil {
			t.Fatal(err)
		}
		assertLifecyclePruned(t, o, target.ProjectID, target.ID)
	}
	if _, err = sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	if r := receive(t, d.runs); r.request.ThreadID != b.ID {
		t.Fatal(r.request.ThreadID)
	}
	if _, err = peerTool(o, b, "forward_request", map[string]any{"to": c.ID}); err != nil {
		t.Fatal(err)
	}
	r := receive(t, d.runs)
	if r.request.ThreadID != c.ID {
		t.Fatal(r.request.ThreadID)
	}
	r.finish <- "answer"
	receive(t, d.runs).finish <- "received"
	waitIdle(t, o, a.ID)
}

func TestLifecycleResetPause(t *testing.T) {
	for _, mode := range []string{"running", "error", "stop", "worker", "running worker", "queued", "queued worker"} {
		t.Run(mode, func(t *testing.T) {
			o, store, d, c, _, _ := peerFixture(t)
			id := c.ID
			if mode == "worker" || mode == "running worker" || mode == "queued worker" {
				id = testWorker
			}
			if mode != "worker" {
				if mode == "error" {
					o.store = &failFinalWrite{Store: store}
				}
				userSend(t, o, id, "work", "auto", "started")
				r := receive(t, d.runs)
				switch mode {
				case "queued", "queued worker":
					userSend(t, o, id, "later", "queue", "queued")
				case "error":
					r.finish <- "done"
				case "stop":
					if _, err := o.CancelThread(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "error" || mode == "stop" {
					waitIdle(t, o, id)
					if a, err := o.ProjectActivity(testProject); err != nil || a.PausedThreads != 1 {
						t.Fatal(a, err)
					}
				}
			}
			if _, err := o.ResetThreadSession(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if mode == "queued" || mode == "queued worker" {
				assertLifecycleQueuePaused(t, o, d, id)
			} else {
				assertLifecyclePruned(t, o, testProject, id)
			}
		})
	}
}

func TestLifecycleResolvePause(t *testing.T) {
	for _, mode := range []string{"resolve", "user", "done", "coordinator"} {
		t.Run(mode, func(t *testing.T) {
			o, store, _, _ := handoffFixture(t)
			id := testWorker
			var err error
			if mode == "coordinator" {
				_, c := coordinatorPair(t, store)
				id = c.ID
			}
			if mode == "done" {
				status := "done"
				if _, err = store.UpdateThread(id, model.ThreadPatch{Status: &status}); err != nil {
					t.Fatal(err)
				}
				o.mu.Lock()
				o.stateLocked(id).snapshotSessionID = "prior"
				o.stateLocked(id).paused = true
				o.mu.Unlock()
			}
			switch mode {
			case "done":
				var rows []model.Thread
				rows, err = o.ResolveDone(testProject)
				if len(rows) != 1 {
					t.Fatal(rows, err)
				}
			case "user":
				_, _, err = o.ResolveUserThread(t.Context(), id, false)
			default:
				_, err = o.ResolveThread(t.Context(), id, "")
			}
			if err != nil {
				t.Fatal(err)
			}
			if row, err := store.GetThread(id); err != nil || row.Status != "resolved" {
				t.Fatal(row, err)
			}
			assertLifecyclePruned(t, o, testProject, id)
			o.mu.Lock()
			o.stateLocked(id).snapshotSessionID = "prior"
			o.stateLocked(id).paused = true
			o.mu.Unlock()
			if _, err = o.ReopenThread(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			assertLifecyclePruned(t, o, testProject, id)
		})
	}
}

func TestLifecycleGuardPause(t *testing.T) {
	o, store, driver, c, _, _ := peerFixture(t)
	o.mu.Lock()
	o.publishGuardLocked(model.GuardIncident{GuardTrip: model.GuardTrip{Incident: "shared", ScopeID: testProject, Scope: "project"}, ProjectID: testProject, ThreadID: testWorker})
	o.mu.Unlock()
	if _, err := o.ResetThreadSession(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.ResolveThread(t.Context(), testWorker, ""); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	for _, id := range []string{c.ID, testWorker} {
		if s := o.threads[id]; s == nil || !s.paused || s.guardIncident != "shared" {
			t.Errorf("missing guard pause on %s", id)
		}
	}
	o.mu.Unlock()
	if a, err := o.ProjectActivity(testProject); err != nil || a.PausedThreads != 1 {
		t.Fatal(a, err)
	}
	if _, err := store.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: testWorker, ProjectID: testProject, Content: "later"}); err != nil {
		t.Fatal(err)
	}
	if err := o.ResumeGuard(c.ID, "shared"); err != nil {
		t.Fatal(err)
	}
	assertLifecyclePruned(t, o, testProject, testWorker)
	assertNoRun(t, driver)
	if q, err := store.ListQueuedTurns(testWorker); err != nil || len(q) != 1 {
		t.Fatal(q, err)
	}
}

type failedSettlement struct{ model.Store }

func (failedSettlement) UpdateThread(string, model.ThreadPatch) (*model.Thread, error) {
	return nil, context.Canceled
}

func TestLifecycleFailedReset(t *testing.T) {
	o, store, _, c, _, _ := peerFixture(t)
	o.store = failedSettlement{store}
	for _, tc := range []struct {
		paused   bool
		incident string
	}{{false, ""}, {true, ""}, {true, "shared"}} {
		o.mu.Lock()
		s := o.stateLocked(c.ID)
		s.paused, s.guardIncident = tc.paused, tc.incident
		if tc.incident != "" {
			o.publishGuardLocked(model.GuardIncident{GuardTrip: model.GuardTrip{Incident: tc.incident, ScopeID: testProject, Scope: "project"}, ProjectID: testProject, ThreadID: c.ID})
		}
		o.mu.Unlock()
		if _, err := o.ResetThreadSession(t.Context(), c.ID); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		o.mu.Lock()
		s = o.threads[c.ID]
		if (s != nil && s.paused) != tc.paused || s != nil && s.guardIncident != tc.incident {
			t.Errorf("lost prior pause %+v", tc)
		}
		o.mu.Unlock()
	}
}

func TestLifecycleResetPendingReport(t *testing.T) {
	o, store, d, c, _, _ := peerFixture(t)
	userSend(t, o, c.ID, "wait", "auto", "started")
	receive(t, d.runs)
	userSend(t, o, testWorker, "prepare", "auto", "started")
	work := receive(t, d.runs)
	askHandoff(t, o)
	if rows, err := store.ListCoordinatorUpdates(c.ID); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if _, err := o.ResetThreadSession(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	report := receive(t, d.runs)
	if report.request.ThreadID != c.ID {
		t.Fatal(report.request.ThreadID)
	}
	work.finish <- "waiting"
	report.finish <- "received"
	waitIdle(t, o, c.ID)
	waitIdle(t, o, testWorker)
}

func assertLifecycleQueuePaused(t *testing.T, o *Orchestrator, driver *testDriver, id string) {
	t.Helper()
	assertNoRun(t, driver)
	if q, err := o.store.ListQueuedTurns(id); err != nil || len(q) != 1 {
		t.Fatal(q, err)
	}
	if a, err := o.ProjectActivity(testProject); err != nil || a.PausedThreads != 1 || a.RunnableQueuedTurns != 0 {
		t.Fatal(a, err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if s := o.threads[id]; s == nil || !s.paused || s.active != nil || s.settling != nil {
		t.Fatal("thread did not settle paused")
	}
}

func TestLifecycleCancelledReset(t *testing.T) {
	o, _, d, c, _, _ := peerFixture(t)
	checkCancelledLifecycle(t, o, d, c.ID)
}

func TestLifecycleCancelledWorkerResolve(t *testing.T) {
	o, _, d, _ := handoffFixture(t)
	checkCancelledLifecycle(t, o, d, testWorker)
}

func checkCancelledLifecycle(t *testing.T, o *Orchestrator, driver *testDriver, id string) {
	t.Helper()
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	o.drivers = func(string) (model.AgentDriver, error) { return delayedChannelStop{driver, release}, nil }
	userSend(t, o, id, "wait", "auto", "started")
	receive(t, driver.runs)
	userSend(t, o, id, "later", "queue", "queued")
	o.mu.Lock()
	stopped := o.threads[id].active.ctx.Done()
	done := o.threads[id].active.done
	o.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		var err error
		if id == testWorker {
			_, err = o.ResolveThread(ctx, id, "")
		} else {
			_, err = o.ResetThreadSession(ctx, id)
		}
		result <- err
	}()
	receive(t, stopped)
	cancel()
	if err := receive(t, result); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	resume()
	receive(t, done)
	assertLifecycleQueuePaused(t, o, driver, id)
}

type failInterruptedWrite struct {
	model.Store
	err error
}

func (s failInterruptedWrite) UpdateMessage(id string, patch model.MessagePatch) error {
	if patch.Status != nil && *patch.Status == "interrupted" {
		return s.err
	}
	return s.Store.UpdateMessage(id, patch)
}

func TestLifecycleResetFinalWriteFailure(t *testing.T) {
	o, store, d, c, _, _ := peerFixture(t)
	failure := errors.New("interrupted write failed")
	o.store = failInterruptedWrite{store, failure}
	userSend(t, o, c.ID, "work", "auto", "started")
	receive(t, d.runs)
	userSend(t, o, c.ID, "later", "queue", "queued")
	if _, err := o.ResetThreadSession(t.Context(), c.ID); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	assertLifecycleQueuePaused(t, o, d, c.ID)
}

func TestLifecycleReopenQueuedWorker(t *testing.T) {
	o, store, d, _ := handoffFixture(t)
	if _, err := o.ResolveThread(t.Context(), testWorker, ""); err != nil {
		t.Fatal(err)
	}
	assertLifecyclePruned(t, o, testProject, testWorker)
	if _, err := store.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: testWorker, ProjectID: testProject, Content: "later"}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.ReopenThread(t.Context(), testWorker); err != nil {
		t.Fatal(err)
	}
	assertLifecycleQueuePaused(t, o, d, testWorker)
}

type lifecycleCleanup struct {
	model.WorktreeOps
	check func()
}

func (w lifecycleCleanup) CleanupWorktree(_, _, _, _, _ string, _ ...string) model.WorktreeCleanup {
	w.check()
	return model.WorktreeCleanup{Removed: true}
}

func TestLifecycleStaleWorkerCleanup(t *testing.T) {
	for _, mode := range []string{"queued", "guarded"} {
		t.Run(mode, func(t *testing.T) {
			o, w := evidenceFixture(t)
			o.dirs.WorktreesDir = t.TempDir()
			if _, err := o.store.UpsertThreadRequest(model.ThreadRequest{ThreadID: w.ID, ProjectID: testProject, Owner: "user", Kind: "clarification", Question: "Continue?"}, model.PendingCoordinatorUpdate{}); err != nil {
				t.Fatal(err)
			}
			o.mu.Lock()
			o.stateLocked(w.ID).paused = true
			if mode == "guarded" {
				o.publishGuardLocked(model.GuardIncident{GuardTrip: model.GuardTrip{Incident: "cleanup", ScopeID: w.ID, Scope: "thread", Kind: "stall"}, ProjectID: testProject, ThreadID: w.ID})
			}
			o.mu.Unlock()
			o.worktrees = lifecycleCleanup{check: func() {
				if _, err := o.store.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: w.ID, ProjectID: testProject, Content: "later"}); err != nil {
					t.Fatal(err)
				}
				o.mu.Lock()
				if s := o.threads[w.ID]; s == nil || s.paused != (mode == "guarded") {
					t.Error("unexpected cleanup pause")
				}
				o.mu.Unlock()
				a, err := o.ProjectActivity(testProject)
				if err != nil || a.ActiveTurns != 1 || a.RunningWorkers != 1 || a.PausedThreads != 0 || a.RunnableQueuedTurns != 0 {
					t.Errorf("during cleanup: %+v, %v", a, err)
				}
			}}
			resolved, cleanup, err := o.ResolveUserThread(t.Context(), w.ID, true)
			if err != nil || resolved == nil || resolved.Status != "resolved" || !resolved.WorktreeCleaned || cleanup == nil || !cleanup.Removed {
				t.Fatal(resolved, cleanup, err)
			}
			if mode == "guarded" {
				if err := o.ResumeGuard(w.ID, "cleanup"); err != nil {
					t.Fatal(err)
				}
			}
			assertLifecyclePruned(t, o, testProject, w.ID)
		})
	}
}
