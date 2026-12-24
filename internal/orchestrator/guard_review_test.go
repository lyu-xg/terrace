package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

// Pause a usage read at the point where admission releases the scheduler.
type heldBudgetStore struct {
	*db.Database
	reading chan struct{}
	release chan struct{}
	totals  usage.BudgetUsage
}

func (b *heldBudgetStore) BudgetUsage(ctx context.Context, _, _ string, _, _ time.Time) (usage.BudgetUsage, error) {
	select {
	case b.reading <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return usage.BudgetUsage{}, ctx.Err()
	case <-b.release:
		return b.totals, nil
	}
}

func blockBudget(o *Orchestrator, d *db.Database) *heldBudgetStore {
	b := &heldBudgetStore{Database: d, reading: make(chan struct{}, 1), release: make(chan struct{})}
	o.store = b
	return b
}

func reviewPolicy() GuardPolicy {
	return GuardPolicy{Enabled: true, WindowMinutes: 60, ProjectTokens: 100}
}

func TestGuardBridgeAdmissionRace(t *testing.T) {
	for _, scenario := range []string{"duplicate", "revoked", "exhausted"} {
		t.Run(scenario, func(t *testing.T) {
			f := newBridgeFixture(t, "agent")
			b := blockBudget(f.o, f.d)
			c, _ := f.connect("test", 0)
			offer, done := f.offer(c)
			id := offer["turn_id"].(string)
			f.o.ConfigureGuards(reviewPolicy(), "")
			session := f.o.bridges.Session(f.id)
			frame := bridge.Frame{Type: "turn.accept", TurnID: id}
			accepted := make(chan error, 2)
			accept := func() { accepted <- f.o.BridgeFrame(session, frame) }
			go accept()
			receive(t, b.reading)
			switch scenario {
			case "duplicate":
				// Commit the competing accept first while the older read is blocked.
				f.o.ConfigureGuards(GuardPolicy{}, "")
				f.check(f.o.BridgeFrame(session, frame))
			case "revoked":
				f.check(f.d.RevokeBridge(f.id))
			case "exhausted":
				b.totals.Project.InputTokens = 100
			}
			close(b.release)
			err := receive(t, accepted)
			if err == nil {
				t.Fatal("stale accept succeeded")
			}
			if scenario == "duplicate" {
				f.o.mu.Lock()
				bt := f.o.bridgeTurns[id]
				live := bt != nil && !bt.ending && bt.turn.detached != nil && bt.turn.ctx.Err() == nil
				f.o.mu.Unlock()
				if !live {
					t.Fatal("duplicate killed live turn")
				}
				f.send(c, wire{"type": "turn.finished", "turn_id": id})
			}
			receive(t, done)
			if scenario == "exhausted" {
				if !errors.Is(err, ErrGuardPaused) {
					t.Fatal(err)
				}
				f.o.mu.Lock()
				_, waiting := f.o.bridgeWaiting[f.w.ID]
				f.o.mu.Unlock()
				w, err := f.d.GetThread(f.w.ID)
				f.check(err)
				if waiting || w.RuntimeNotice != nil {
					t.Fatal("budget pause shown as bridge outage")
				}
			}
		})
	}
}

func TestGuardQueueReservationAndReload(t *testing.T) {
	o, d, driver, _ := handoffFixture(t)
	b := blockBudget(o, d)
	o.ConfigureGuards(reviewPolicy(), "")
	w, err := d.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	state := o.stateLocked(w.ID)
	item, err := o.enqueueLocked(w, turnInput{senderRole: "user", prompt: "queued", cause: model.NewRoutingCause()}, "queue")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		_, err := o.startQueuedLocked(w, state, *item)
		done <- err
	}()
	receive(t, b.reading)
	if _, err = o.UpdateQueuedItem(t.Context(), testWorker, item.ID, "edited"); !errors.Is(err, ErrQueueNotFound) {
		t.Fatal(err)
	}
	if _, err = o.DeleteQueuedItem(t.Context(), testWorker, item.ID); !errors.Is(err, ErrQueueNotFound) {
		t.Fatal(err)
	}
	_, err = d.UpdateThread(testWorker, model.ThreadPatch{WorktreeCleaned: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	close(b.release)
	if err = receive(t, done); !errors.Is(err, ErrWorktreeCleaned) {
		t.Fatal(err)
	}
	assertNoRun(t, driver)
}

func TestGuardShutdownAndIdleBudget(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	b := blockBudget(o, d)
	o.ConfigureGuards(reviewPolicy(), "")
	close(b.release)
	o.scanGuards()
	receive(t, b.reading)
	o.guards.now = func() time.Time { return time.Now().Add(time.Hour) }
	o.scanGuards()
	select {
	case <-b.reading:
		t.Fatal("idle project rescanned")
	default:
	}
	o.usageCommittedLocked(testProject)
	b.release = make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); o.scanGuards() }()
	receive(t, b.reading)
	stopHandoffRunner(t, o)
	receive(t, done)
}

func TestGuardProjectDeletion(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	coord, err := d.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	trip := model.GuardTrip{Scope: "project", ScopeID: testProject, Kind: "project_tokens", Incident: "shared"}
	for _, id := range []string{testWorker, coord.ID} {
		m, err := d.CreateMessage(model.Message{ThreadID: id, Role: "assistant", Status: "done", RuntimeNotice: &model.RuntimeNotice{Guardrail: &trip}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		o.publishGuardLocked(model.GuardIncident{GuardTrip: trip, ProjectID: testProject, ThreadID: id, MessageID: m.ID})
	}
	o.guards.open[testWorker] = model.GuardIncident{}
	o.guards.open["timing:"+testWorker] = model.GuardIncident{}
	if ok, err := o.DeleteThreadAndCleanup(t.Context(), testWorker); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(o.guards.open) != 1 || o.guards.open[testProject].ThreadID != coord.ID {
		t.Fatal(o.guards.open)
	}
	o.ConfigureGuards(reviewPolicy(), "")
	o.budgetLocked(testProject).totals.Project = usage.Totals{Turns: 1, TurnsWithUsage: 1}
	o.updateCoverageLocked()
	if o.GuardStatus().Coverage != 1 {
		t.Fatal("missing coverage")
	}
	if ok, err := o.DeleteProject(t.Context(), testProject); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(o.guards.projects) != 0 || len(o.guards.open) != 0 || o.GuardStatus().Coverage != 0 {
		t.Fatal(o.GuardStatus())
	}
}

func TestGuardLastIncidentSourceDeleted(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	coord, err := d.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	s := o.stateLocked(coord.ID)
	s.guardIncident, s.paused = "shared", true
	i := model.GuardIncident{GuardTrip: model.GuardTrip{Incident: "shared", ScopeID: testProject, Scope: "project"}, ProjectID: testProject, ThreadID: testWorker}
	o.publishGuardLocked(i)
	if ok, err := o.DeleteThreadAndCleanup(t.Context(), testWorker); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if s.guardIncident != "" || s.paused || len(o.guards.open) != 0 {
		t.Fatal(s, o.guards.open)
	}
	o.publishGuardLocked(i)
	if err = o.ackGuardLocked(i); err != nil || len(o.guards.open) != 0 {
		t.Fatal(err)
	}
}

func TestGuardDirectWebAnswer(t *testing.T) {
	o, d, driver, _ := handoffFixture(t)
	w, err := d.UpsertThreadRequest(model.ThreadRequest{ThreadID: testWorker, ProjectID: testProject, Owner: "user", Kind: "clarification", Question: "Continue?"}, model.PendingCoordinatorUpdate{})
	if err != nil {
		t.Fatal(err)
	}
	o.publishGuardLocked(model.GuardIncident{GuardTrip: model.GuardTrip{Incident: "budget", Scope: "thread", ScopeID: w.ID, Kind: "thread_tokens"}, ThreadID: w.ID, ProjectID: testProject})
	o.ConfigureGuards(reviewPolicy(), "")
	userSend(t, o, w.ID, "yes", "queue", "started")
	receive(t, driver.runs).finish <- "done"
	waitIdle(t, o, w.ID)
	if o.guards.open[w.ID].Incident != "budget" {
		t.Fatal("cleared budget without acknowledgement")
	}
}

func TestGuardReattachedIncident(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	manager, id, files := detachedFixtureFiles(t)
	o.runner = manager
	guard := model.StartGuard(model.Timing{}, id, testWorker, time.Now())
	guard.Trip = &model.GuardTrip{Incident: "shared", ScopeID: testProject, Scope: "project", Kind: "project_tokens"}
	data, _ := json.Marshal(detachedState{Guard: guard, Reason: "guardrail", MaxOffline: time.Hour})
	record := model.DetachedTurn{ThreadID: testWorker, MessageID: id, State: string(data), SpoolPath: files.SpoolPath(), ControlPath: files.ControlPath()}
	_, _, err := d.CreateDetachedMessage(model.Message{ID: id, ThreadID: testWorker, Role: "assistant", Status: "streaming"}, record, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(files.SpoolPath(), []byte("{\"seq\":1,\"start\":{\"pid\":1,\"version\":\"fixture\"}}\n{\"seq\":2,\"exit\":{}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	err = o.reattachTurnLocked(record)
	s := o.threads[testWorker]
	ok := s != nil && s.paused && s.guardIncident == "shared"
	o.mu.Unlock()
	if err != nil || !ok {
		t.Fatal(err)
	}
	waitIdle(t, o, testWorker)
}

func TestGuardPolicyColdStartAndTelemetry(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, GuardFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	o.LoadGuards(dir)
	p := o.GuardStatus()
	if p.Policy.Enabled || p.Policy.StallMinutes != 30 || p.Policy.WallMinutes != 180 || p.Policy.WindowMinutes != 1440 || p.LastError == "" {
		t.Fatal(p)
	}
	o.ConfigureGuards(GuardPolicy{Enabled: true, WindowMinutes: 60, ProjectCostUSD: 1}, "")
	w, err := d.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.stateLocked(testWorker)
	if err = o.startLocked(w, s, turnInput{}); !errors.Is(err, ErrGuardPaused) || s.paused {
		t.Fatal(s, err)
	}
	s.active = &activeTurn{reason: "guardrail"}
	s.paused = true
	s.unpauseLocked()
	s.active = nil
	if !s.paused {
		t.Fatal("teardown was unpaused")
	}
}

func TestGuardFallbackRevalidatesAndResets(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	b := blockBudget(o, d)
	w, err := d.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	m, err := d.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", Status: "streaming"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := o.stateLocked(w.ID)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := model.StartGuard(model.Timing{}, "same", w.ID, time.Now())
	g.Recent = []uint64{5}
	g.Text, g.Trace, g.Plan, g.ErrorStreak = 1, 2, 3, 2
	turn := &activeTurn{guard: g, live: m, ctx: ctx, cancel: cancel}
	s.active = turn
	defer func() { s.active = nil }()
	o.ConfigureGuards(reviewPolicy(), "")
	current := model.Runtime{Driver: w.Driver, Model: w.Model}
	note := func() *model.RuntimeNotice {
		return &model.RuntimeNotice{Limited: current, Selected: &model.Runtime{Driver: "codex", Model: "alternate"}}
	}
	first := note()
	done := make(chan error, 1)
	go func() { done <- o.setRoute(w, turn, current, first, true) }()
	receive(t, b.reading)
	o.mu.Lock()
	turn.activity = true
	o.mu.Unlock()
	close(b.release)
	if err := receive(t, done); err != nil || first.Selected != nil || turn.live.ID != m.ID {
		t.Fatal(err, first)
	}
	turn.activity = false
	if err = o.setRoute(w, turn, current, note(), true); err != nil {
		t.Fatal(err)
	}
	after := turn.guard
	if len(after.Recent) != 0 || after.Text != 0 || after.Trace != 0 || after.Plan != 0 || after.StartedAt != g.StartedAt || after.LastProgressAt != g.LastProgressAt || after.ErrorStreak != g.ErrorStreak || after.ExecutionID != g.ExecutionID {
		t.Fatal(after)
	}
}
