package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestGuardTimingLatch(t *testing.T) {
	o, d, driver, _ := handoffFixture(t)
	now := time.Now().UTC()
	o.guards.now = func() time.Time { return now }
	o.ConfigureGuards(GuardPolicy{Enabled: true, Timing: model.Timing{StallMinutes: 1}}, "")
	userSend(t, o, testWorker, "first", "auto", "started")
	receive(t, driver.runs)
	userSend(t, o, testWorker, "later", "queue", "queued")
	o.mu.Lock()
	now = now.Add(time.Minute)
	o.mu.Unlock()
	o.scanGuards()
	waitIdle(t, o, testWorker)
	assertNoRun(t, driver)
	items, err := d.GuardIncidents()
	if err != nil || len(items) != 1 || items[0].Kind != "stall" {
		t.Fatalf("incidents: %+v %v", items, err)
	}
	overview, err := d.TasksOverview(0, nil)
	if err != nil || len(overview.NeedsYou) != 1 || overview.NeedsYou[0].Kind != "guardrail" {
		t.Fatal(overview, err)
	}
	o2, second := handoffRunner(t, d)
	if err := o2.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	assertNoRun(t, second)
	userSend(t, o2, testWorker, "fresh", "auto", "started")
	run := receive(t, second.runs)
	items, err = d.GuardIncidents()
	if err != nil || !items[0].Acknowledged {
		t.Fatal(items, err)
	}
	run.finish <- "ok"
	receive(t, second.runs).finish <- "queued"
	waitIdle(t, o2, testWorker)
}

func TestGuardManualRace(t *testing.T) {
	o, _, driver := testOrchestrator(t, nil)
	o.ConfigureGuards(GuardPolicy{Enabled: true, Timing: model.Timing{WallMinutes: 1}}, "")
	userSend(t, o, testWorker, "race", "auto", "started")
	receive(t, driver.runs)
	o.mu.Lock()
	turn := o.threads[testWorker].active
	turn.guard.StartedAt = time.Now().Add(-time.Hour)
	o.mu.Unlock()
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = o.CancelThread(t.Context(), testWorker) })
	wg.Go(o.scanGuards)
	wg.Wait()
	receive(t, turn.done)
	if !turn.finished || (turn.reason == "guardrail") != (turn.guard.Trip != nil) || turn.reason == "" {
		t.Fatalf("terminal reason: %s", turn.reason)
	}
}

func TestGuardProjectAdmission(t *testing.T) {
	o, d, driver, _ := handoffFixture(t)
	o.ConfigureGuards(GuardPolicy{Enabled: true, WindowMinutes: 60, ProjectTokens: 7}, "")
	userSend(t, o, testWorker, "first", "auto", "started")
	run := receive(t, driver.runs)
	run.emit(model.DriverEvent{Type: "usage", Data: map[string]any{"input_tokens": 5, "cache_read_tokens": 2}})
	coord, err := d.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := o.SubmitUserMessage(t.Context(), coord.ID, "blocked", "", nil, "", "", "auto")
			if !errors.Is(err, ErrGuardPaused) && err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	o.scanGuards()
	waitIdle(t, o, testWorker)
	assertNoRun(t, driver)
	items, err := d.GuardIncidents()
	if err != nil || len(items) != 1 || items[0].Kind != "project_tokens" {
		t.Fatal(items, err)
	}
	if o.ResumeGuard(testWorker, items[0].Incident) == nil {
		t.Fatal("resumed over budget")
	}
	o.ConfigureGuards(GuardPolicy{}, "")
	if err := o.ResumeGuard(testWorker, items[0].Incident); err != nil {
		t.Fatal(err)
	}
}

func TestGuardDetachedRecovery(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	manager, id, files := detachedFixtureFiles(t)
	started := time.Now().Add(-2 * time.Minute)
	g := model.StartGuard(model.Timing{WallMinutes: 1}, id, testWorker, started)
	snapshot, _ := json.Marshal(detachedState{Guard: g})
	trip, _ := json.Marshal(g.Check(time.Now()))
	spool := "{\"seq\":1,\"start\":{\"pid\":1,\"version\":\"test\"}}\n{\"seq\":2,\"guard_trip\":" + string(trip) + "}\n"
	if err := os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
		t.Fatal(err)
	}
	record := model.DetachedTurn{MessageID: id, ThreadID: testWorker, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: string(snapshot)}
	if _, _, err := d.CreateDetachedMessage(model.Message{ID: id, ThreadID: testWorker, Role: "assistant", Status: "streaming"}, record, nil, nil); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.runner = manager
	err := o.reattachTurnLocked(record)
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, testWorker)
	msg, err := d.GetThreadMessage(testWorker, id)
	if err != nil || msg.Status != "interrupted" || msg.RuntimeNotice == nil || msg.RuntimeNotice.Guardrail.Kind != "wall_timeout" {
		t.Fatal(msg, err)
	}
}

func TestGuardLegacyBridge(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	c, _ := f.connect("legacy", 0)
	f.o.ConfigureGuards(GuardPolicy{Enabled: true, Timing: model.Timing{WallMinutes: 1}}, "")
	offer, done := f.offer(c)
	f.accept(c, offer)
	f.o.mu.Lock()
	turn := f.o.threads[f.w.ID].active
	now := turn.guard.StartedAt.Add(time.Minute)
	f.o.guards.now = func() time.Time { return now }
	f.o.mu.Unlock()
	f.o.scanGuards()
	ctl := f.read(c, "turn.control")
	if ctl["kind"] != "stop" || ctl["reason"] != "guardrail" {
		t.Fatal(ctl)
	}
	f.send(c, wire{"type": "turn.control_ack", "turn_id": offer["turn_id"], "control_id": ctl["control_id"], "accepted": true})
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	f.wait(done, "synced")
	if turn.reason != "guardrail" {
		t.Fatal(turn.reason)
	}
}

func TestGuardOwnerChannel(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	bindTestChannel(t, o, c, "queue")
	o.ConfigureGuards(GuardPolicy{Enabled: true, Timing: model.Timing{ConsecutiveToolErrors: 1}}, "")
	channelSend(t, o, c, "original")
	run := receive(t, driver.runs)
	run.emit(model.DriverEvent{Type: "tool_done", Data: map[string]any{"id": "failure", "outcome": "failure", "output": "private diagnostic"}})
	waitIdle(t, o, c.ID)
	items := drainOutbox(t, d)
	if len(items) != 1 || items[0].Content != (model.GuardTrip{Kind: "consecutive_tool_errors"}).Alert(false) {
		t.Fatalf("unexpected guard alert: %+v", items)
	}
	channelSend(t, o, c, "fresh")
	receive(t, driver.runs).finish <- "ok"
	waitIdle(t, o, c.ID)
}

func TestGuardQuotaRetryAndFinalUsage(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	c, _ := coordinatorPair(t, d)
	p := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "codex", Model: "alternate"}}}
	if _, err := d.UpdateProject(testProject, model.ProjectPatch{CoordinatorFallback: &p}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	drv := &quotaDriver{run: func(req model.TurnRequest, emit func(model.DriverEvent)) {
		calls++
		emit(model.DriverEvent{Type: "usage", Data: map[string]any{"input_tokens": 7}})
		emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "Request declined", "quota_exhausted": true}})
	}}
	o.drivers = func(string) (model.AgentDriver, error) { return drv, nil }
	o.ConfigureGuards(GuardPolicy{Enabled: true, ProjectTokens: 7, WindowMinutes: 60}, "")
	userSend(t, o, c.ID, "quota", "auto", "started")
	waitIdle(t, o, c.ID)
	o.scanGuards()
	if calls != 1 {
		t.Fatalf("unexpected fallback, got %d calls", calls)
	}
	items, err := d.GuardIncidents()
	if err != nil || len(items) != 1 || items[0].Kind != "project_tokens" {
		t.Fatal(items, err)
	}
}

func TestGuardCostOnlyAndInvalidPolicy(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	w, err := d.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	o.ConfigureGuards(GuardPolicy{Enabled: true, ThreadCostUSD: 1, WindowMinutes: 60}, "")
	admit := func() error {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.guardAdmissionLocked(w, o.stateLocked(testWorker), turnInput{}, nil)
	}
	if !errors.Is(admit(), ErrGuardPaused) {
		t.Fatal("autonomous launch without cost telemetry")
	}
	o.ConfigureGuards(GuardPolicy{}, "bad policy")
	if !errors.Is(admit(), ErrGuardPaused) {
		t.Fatal("autonomous launch after bad settings")
	}
}

func TestGuardNativeSteerClock(t *testing.T) {
	o, _, driver := testOrchestrator(t, func(context.Context, string, string) (bool, error) { return true, nil })
	o.ConfigureGuards(GuardPolicy{Enabled: true, Timing: model.Timing{WallMinutes: 3, ConsecutiveToolErrors: 2}}, "")
	userSend(t, o, testWorker, "first", "auto", "started")
	run := receive(t, driver.runs)
	fail := func(id string) {
		run.emit(model.DriverEvent{Type: "tool_done", Data: map[string]any{"id": id, "outcome": "failure"}})
	}
	fail("one")
	o.mu.Lock()
	before := o.threads[testWorker].active.guard
	o.mu.Unlock()
	if _, err := o.SubmitUserMessage(t.Context(), testWorker, "continue", "", nil, "", "", "steer"); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	after := o.threads[testWorker].active.guard
	o.mu.Unlock()
	if after.ExecutionID != before.ExecutionID || after.StartedAt != before.StartedAt || after.ErrorStreak != 1 {
		t.Fatal("execution history reset")
	}
	fail("two")
	waitIdle(t, o, testWorker)
	if got := o.GuardStatus().Recent; len(got) != 1 || got[0].Kind != "consecutive_tool_errors" {
		t.Fatal(got)
	}
}

func TestGuardFinalUsageAndBudgetRecovery(t *testing.T) {
	o, d, driver, _ := handoffFixture(t)
	o.ConfigureGuards(GuardPolicy{Enabled: true, WindowMinutes: 1, ThreadTokens: 7}, "")
	if err := o.StartIdleCompact(t.Context(), testWorker, model.IdleCompactGuard{}, nil); !errors.Is(err, ErrGuardPaused) {
		t.Fatal(err)
	}
	userSend(t, o, testWorker, "finish", "auto", "started")
	receive(t, driver.runs).finish <- "completed"
	waitIdle(t, o, testWorker)
	o.scanGuards()
	items, err := d.GuardIncidents()
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	m, err := d.GetThreadMessage(testWorker, items[0].MessageID)
	if err != nil || m.Status != "done" {
		t.Fatal(m, err)
	}
	if _, err = o.SubmitUserMessage(t.Context(), testWorker, "more", "", nil, "", "", "auto"); !errors.Is(err, ErrGuardPaused) {
		t.Fatal(err)
	}
	now := time.Now().Add(2 * time.Minute)
	o.guards.now = func() time.Time { return now }
	if err = o.ResumeGuard(testWorker, items[0].Incident); err != nil {
		t.Fatal(err)
	}
	assertNoRun(t, driver)
}
