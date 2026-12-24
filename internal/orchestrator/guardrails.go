package orchestrator

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

type GuardPolicy struct {
	Enabled bool `json:"enabled"`
	model.Timing
	WindowMinutes  int     `json:"window_minutes"`
	ThreadTokens   int64   `json:"thread_tokens"`
	ProjectTokens  int64   `json:"project_tokens"`
	ThreadCostUSD  float64 `json:"thread_cost_usd"`
	ProjectCostUSD float64 `json:"project_cost_usd"`
}

func (p GuardPolicy) budgets() bool {
	return p.Enabled && (p.ThreadTokens > 0 || p.ProjectTokens > 0 || p.ThreadCostUSD > 0 || p.ProjectCostUSD > 0)
}

func (p GuardPolicy) Valid() bool {
	for _, v := range []int{p.StallMinutes, p.WallMinutes, p.WindowMinutes, p.ConsecutiveToolErrors} {
		if v < 0 || v > 525600 {
			return false
		}
	}
	for _, v := range []int64{p.ThreadTokens, p.ProjectTokens} {
		if v < 0 || v > 1<<53-1 {
			return false
		}
	}
	for _, v := range []float64{p.ThreadCostUSD, p.ProjectCostUSD} {
		if v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return false
		}
	}
	return (p.WallMinutes == 0 || p.WallMinutes >= p.StallMinutes) &&
		(!p.Enabled || p.budgets() || p.Timing != (model.Timing{})) && (!p.budgets() || p.WindowMinutes > 0)
}

var ErrGuardPaused = errors.New("guardrail paused execution; check limits in Settings and acknowledge in Tasks")

type guardStore interface {
	BudgetUsage(context.Context, string, string, time.Time, time.Time) (usage.BudgetUsage, error)
	GuardIncidents() ([]model.GuardIncident, error)
	AcknowledgeGuard(string) error
	MarkBudgetTrip(string, string, model.GuardTrip) (model.GuardIncident, error)
}

type GuardStatus struct {
	Policy         GuardPolicy           `json:"policy"`
	LastError      string                `json:"last_error"`
	LastScan       time.Time             `json:"last_scan"`
	LastAccounting time.Time             `json:"last_accounting"`
	Coverage       float64               `json:"telemetry_coverage"`
	Active         int                   `json:"active"`
	Bridge         int                   `json:"server_only_bridge"`
	Recent         []model.GuardIncident `json:"recent_trips"`
}

type projectBudget struct {
	pending    chan struct{}
	generation uint64
	at         time.Time
	totals     usage.BudgetUsage
}

type guardController struct {
	status   GuardStatus
	invalid  bool
	now      func() time.Time
	wake     chan struct{}
	done     chan struct{}
	projects map[string]*projectBudget
	open     map[string]model.GuardIncident
}

func (o *Orchestrator) guardTime() time.Time {
	if o.guards.now != nil {
		return o.guards.now()
	}
	return time.Now().UTC()
}

func (o *Orchestrator) GuardStatus() GuardStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.guards.status
	s.Recent = slices.Clone(s.Recent)
	for _, st := range o.threads {
		if t := st.active; t != nil && !t.guard.StartedAt.IsZero() && t.guard.Timing != (model.Timing{}) {
			s.Active++
			if t.detached != nil && t.detached.record.BridgeID != "" {
				s.Bridge++
			}
		}
	}
	return s
}

func (o *Orchestrator) ConfigureGuards(p GuardPolicy, problem string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	g := &o.guards
	if !p.Valid() {
		problem = "Invalid guardrail policy"
	}
	g.invalid = problem != ""
	g.status.LastError = problem
	if !g.invalid {
		g.status.Policy = p
		if !p.budgets() {
			g.status.Coverage = 0
			g.status.LastAccounting = time.Time{}
		}
	}
	for _, b := range g.projects {
		b.at = time.Time{}
		b.generation++
	}
	o.wakeGuardsLocked()
}

func (o *Orchestrator) wakeGuardsLocked() {
	select {
	case o.guards.wake <- struct{}{}:
	default:
	}
}

func (o *Orchestrator) budgetLocked(project string) *projectBudget {
	if o.guards.projects == nil {
		o.guards.projects = map[string]*projectBudget{}
	}
	b := o.guards.projects[project]
	if b == nil {
		b = &projectBudget{}
		o.guards.projects[project] = b
	}
	return b
}

func (o *Orchestrator) usageCommittedLocked(project string) {
	if !o.guards.status.Policy.budgets() {
		return
	}
	b := o.budgetLocked(project)
	b.generation++
	b.at = time.Time{}
	o.wakeGuardsLocked()
}

// A project has at most one in-flight read. Waiters recheck the generation
// after acquiring the lock, including writes that raced the WAL snapshot.
func (o *Orchestrator) refreshBudgetLocked(project string) error {
	store, ok := o.store.(guardStore)
	for o.guards.status.Policy.budgets() {
		if !ok || o.closed {
			return ErrGuardPaused
		}
		b := o.budgetLocked(project)
		now := o.guardTime()
		if !b.at.IsZero() && now.Sub(b.at) < 15*time.Second {
			return nil
		}
		if wait := b.pending; wait != nil {
			o.mu.Unlock()
			<-wait
			o.mu.Lock()
			continue
		}
		generation := b.generation
		b.pending = make(chan struct{})
		since := now.Add(-time.Duration(o.guards.status.Policy.WindowMinutes) * time.Minute)
		o.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		totals, err := store.BudgetUsage(ctx, project, "", since, now)
		cancel()
		o.mu.Lock()
		close(b.pending)
		b.pending = nil
		if o.closed {
			return ErrClosed
		}
		if b.generation != generation {
			continue
		}
		if err != nil {
			o.guards.status.LastError = "Usage unavailable"
			return ErrGuardPaused
		}
		b.at, b.totals = now, totals
		o.guards.status.LastAccounting = now
		if !o.guards.invalid {
			o.guards.status.LastError = ""
		}
		var all usage.Totals
		for _, item := range o.guards.projects {
			all.Add(item.totals.Project)
		}
		o.guards.status.Coverage = all.TelemetryCoverage
		o.enforceBudgetLocked(project, b.totals, now)
		return nil
	}
	return nil
}

func budgetTrip(scope, id string, t usage.Totals, tokens int64, cost float64, now time.Time) *model.GuardTrip {
	n := float64(t.InputTokens) + float64(t.OutputTokens) + float64(t.CacheReadTokens) + float64(t.CacheCreationTokens)
	trip := model.GuardTrip{Scope: scope, ScopeID: id, At: now}
	switch {
	case tokens > 0 && n >= float64(tokens):
		trip.Kind, trip.Observed, trip.Limit = scope+"_tokens", n, float64(tokens)
	case cost > 0 && t.ReportedCostUSD >= cost:
		trip.Kind, trip.Observed, trip.Limit = scope+"_cost_usd", t.ReportedCostUSD, cost
	default:
		return nil
	}
	trip.Incident = "guard_" + rand.Text()
	return &trip
}

func (p GuardPolicy) exceeded(project, thread string, b usage.BudgetUsage, now time.Time) *model.GuardTrip {
	if !p.budgets() {
		return nil
	}
	if trip := budgetTrip("project", project, b.Project, p.ProjectTokens, p.ProjectCostUSD, now); trip != nil {
		return trip
	}
	return budgetTrip("thread", thread, b.ByThread[thread], p.ThreadTokens, p.ThreadCostUSD, now)
}

// A new interactive turn can have a timing incident while an older budget
// pause still applies to automatic work. Keep both acknowledgements distinct.
func latchKey(trip model.GuardTrip) string {
	if trip.Scope == "thread" && !strings.HasPrefix(trip.Kind, "thread_") {
		return "timing:" + trip.ScopeID
	}
	return trip.ScopeID
}

func (o *Orchestrator) enforceBudgetLocked(project string, b usage.BudgetUsage, now time.Time) {
	p := o.guards.status.Policy
	projectTrip := budgetTrip("project", project, b.Project, p.ProjectTokens, p.ProjectCostUSD, now)
	enforce := func(trip *model.GuardTrip, thread string) {
		if trip == nil {
			return
		}
		key := trip.ScopeID
		existing, latched := o.guards.open[key]
		if latched {
			trip.Incident = existing.Incident
		}
		pending := false
		for id, s := range o.threads {
			t := s.active
			if t == nil || t.project != project || thread != "" && thread != id {
				continue
			}
			if t.guard.Trip != nil && latchKey(*t.guard.Trip) == key {
				trip.Incident = t.guard.Trip.Incident
				pending = true
			}
		}
		for id, s := range o.threads {
			t := s.active
			if t == nil || t.project != project || thread != "" && thread != id || t.live == nil || t.finished {
				continue
			}
			pending = true
			if !t.catchingUp {
				o.tripGuardrailLocked(s, t, trip)
			}
		}
		if !pending && !latched {
			i, err := o.store.(guardStore).MarkBudgetTrip(project, thread, *trip)
			if err == nil {
				o.publishGuardLocked(i)
			}
		}
	}
	if projectTrip != nil {
		enforce(projectTrip, "")
		return
	}
	for id, total := range b.ByThread {
		enforce(budgetTrip("thread", id, total, p.ThreadTokens, p.ThreadCostUSD, now), id)
	}
}

func (o *Orchestrator) guardAdmissionLocked(thread *model.Thread, s *threadState, in turnInput, expected *activeTurn) error {
	g := &o.guards
	if g.status.Policy.budgets() {
		if expected == nil {
			if s.settling != nil {
				return ErrGuardPaused
			}
			s.settling = make(chan struct{})
			defer func() { close(s.settling); s.settling = nil }()
		}
		if err := o.refreshBudgetLocked(thread.ProjectID); err != nil {
			return err
		}
		if o.closed || o.threads[thread.ID] != s || s.active != expected || s.deleting || o.deletingProjects[thread.ProjectID] || (expected != nil && (expected.reason != "" || expected.finished)) {
			return ErrGuardPaused
		}
	}
	p := g.status.Policy
	if p.budgets() {
		b := o.budgetLocked(thread.ProjectID).totals
		driver := in.driver
		if driver == "" {
			driver = thread.Driver
		}
		if p.exceeded(thread.ProjectID, thread.ID, b, o.guardTime()) != nil || !in.direct && p.ThreadTokens == 0 && p.ProjectTokens == 0 && !b.CostDrivers[driver] {
			return ErrGuardPaused
		}
	}
	if !in.direct && g.invalid {
		return ErrGuardPaused
	}
	if _, ok := g.open[thread.ProjectID]; ok && !in.direct {
		return ErrGuardPaused
	}
	if _, ok := g.open[thread.ID]; ok && !in.direct {
		return ErrGuardPaused
	}
	if i, ok := g.open["timing:"+thread.ID]; ok {
		if !in.direct {
			return ErrGuardPaused
		}
		return o.ackGuardLocked(i)
	}
	return nil
}

func (o *Orchestrator) ackGuardLocked(i model.GuardIncident) error {
	if store, ok := o.store.(guardStore); ok {
		if err := store.AcknowledgeGuard(i.Incident); err != nil {
			return err
		}
	}
	delete(o.guards.open, latchKey(i.GuardTrip))
	for j, item := range o.guards.status.Recent {
		if item.Incident == i.Incident {
			o.guards.status.Recent[j].Acknowledged = true
		}
	}
	o.bus.Publish("turn.guardrail", map[string]any{"project_id": i.ProjectID, "thread_id": i.ThreadID, "state": "acknowledged"})
	return nil
}

// Acknowledge never replays the interrupted input. Only distinct queued work
// may proceed. Raising or disabling a cap is required while still over budget.
func (o *Orchestrator) ResumeGuard(threadID, incident string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	thread, err := o.requireThreadLocked(threadID)
	if err != nil {
		return err
	}
	// An operator may be resuming at the exact rolling-window boundary.
	o.budgetLocked(thread.ProjectID).at = time.Time{}
	if err = o.refreshBudgetLocked(thread.ProjectID); err != nil {
		return err
	}
	i, ok := o.guards.open["timing:"+threadID]
	if !ok || i.Incident != incident {
		i, ok = o.guards.open[threadID]
	}
	if !ok || i.Incident != incident {
		i, ok = o.guards.open[thread.ProjectID]
	}
	if !ok || i.Incident != incident || o.guards.invalid || o.closed {
		return ErrGuardPaused
	}
	if o.guards.status.Policy.exceeded(thread.ProjectID, threadID, o.budgetLocked(thread.ProjectID).totals, o.guardTime()) != nil {
		return ErrGuardPaused
	}
	for id, s := range o.threads {
		if s.settling != nil && (id == threadID || s.guardIncident == incident) {
			return ErrGuardPaused
		}
		if t := s.active; t != nil && (id == threadID || t.guard.Trip != nil && t.guard.Trip.Incident == incident) {
			return ErrGuardPaused
		}
	}
	if err := o.ackGuardLocked(i); err != nil {
		return err
	}
	// A project alert is shared by its interrupted workers. Resume only
	// their queues, leaving unrelated manual pauses in place.
	ids := []string{threadID}
	for id, state := range o.threads {
		if id != threadID && state.guardIncident == incident {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		current, readErr := o.requireThreadLocked(id)
		if readErr != nil || current.ProjectID != thread.ProjectID || current.Status == "resolved" {
			continue
		}
		s := o.stateLocked(id)
		if s.active != nil || s.settling != nil || s.deleting || o.closed {
			continue
		}
		s.paused, s.guardIncident = false, ""
		_, startErr := o.startNextLocked(current, s, nil)
		err = errors.Join(err, startErr)
		o.pruneLocked(id, s)
	}
	return err
}

func (o *Orchestrator) publishGuardLocked(i model.GuardIncident) {
	g := &o.guards
	if g.open == nil {
		g.open = map[string]model.GuardIncident{}
	}
	key := latchKey(i.GuardTrip)
	if prior, ok := g.open[key]; ok && prior.Incident == i.Incident {
		return
	}
	g.open[key] = i
	g.status.Recent = append([]model.GuardIncident{i}, g.status.Recent...)
	g.status.Recent = g.status.Recent[:min(len(g.status.Recent), 20)]
	o.bus.Publish("turn.guardrail", map[string]any{"project_id": i.ProjectID, "thread_id": i.ThreadID, "message_id": i.MessageID, "kind": i.Kind, "observed": i.Observed, "limit": i.Limit, "scope": i.Scope, "state": "paused"})
}

func (o *Orchestrator) tripGuardrailLocked(s *threadState, t *activeTurn, trip *model.GuardTrip) {
	if trip == nil || s == nil || t == nil || s.active != t || t.live == nil || t.finished || t.reason != "" || t.guard.Final || t.forwarded != nil || t.guard.Trip != nil {
		return
	}
	s.guardIncident = trip.Incident
	t.guard.Trip = trip
	if t.detached != nil {
		t.detached.snapshot.Guard = t.guard
	}
	id := t.live.ThreadID
	logTurnError(id, "guardrail cancellation", o.cancelLocked(s, "guardrail"))
	logTurnError(id, "guardrail peer cleanup", o.failPausedPeerRequestsLocked(id))
}

func (o *Orchestrator) startGuardsLocked() error {
	if o.guards.wake != nil {
		return nil
	}
	if store, ok := o.store.(guardStore); ok {
		o.mu.Unlock()
		items, err := store.GuardIncidents()
		o.mu.Lock()
		if err != nil {
			return err
		}
		o.guards.open = map[string]model.GuardIncident{}
		for _, i := range items {
			if !i.Acknowledged {
				s := o.stateLocked(i.ThreadID)
				s.guardIncident, s.paused = i.Incident, true
				key := latchKey(i.GuardTrip)
				if _, ok := o.guards.open[key]; !ok {
					o.guards.open[key] = i
				}
			}
		}
		o.guards.status.Recent = items[:min(len(items), 20)]
	}
	o.guards.wake = make(chan struct{}, 1)
	o.guards.done = make(chan struct{})
	go o.watchGuards()
	return nil
}

func (o *Orchestrator) watchGuards() {
	defer close(o.guards.done)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		o.scanGuards()
		select {
		case <-o.shutdown:
			return
		case <-ticker.C:
		case <-o.guards.wake:
		}
	}
}

func (o *Orchestrator) scanGuards() {
	o.mu.Lock()
	now := o.guardTime()
	o.guards.status.LastScan = now
	for _, s := range o.threads {
		if t := s.active; t != nil && !t.catchingUp {
			o.tripGuardrailLocked(s, t, t.guard.Check(now))
		}
	}
	budgets := o.guards.status.Policy.budgets()
	o.mu.Unlock()
	if !budgets {
		return
	}
	projects, err := o.store.ListProjects()
	if err != nil {
		return
	}
	for _, p := range projects {
		o.mu.Lock()
		if !o.closed {
			_ = o.refreshBudgetLocked(p.ID)
		}
		o.mu.Unlock()
	}
}
