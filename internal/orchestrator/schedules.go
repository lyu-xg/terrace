package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const heartbeatInstruction = `Use only the supplied evidence. Return JSON {"evidence_ids":["id"]} selecting up to three actionable IDs, or HEARTBEAT_OK. Never use tools or request actions.`

// The existing queued SVP format carries its kind in hidden_context. Heartbeats
// have a separate private reservation and are never reconstructed from user text.
func (in turnInput) scheduledKind() model.ScheduledKind {
	if in.scheduled != "" {
		return in.scheduled
	}
	if in.hiddenContext == dailyBrief {
		return model.ScheduledBrief
	}
	return ""
}

func (o *Orchestrator) schedules() model.ScheduleStore { return o.store.(model.ScheduleStore) }

func (o *Orchestrator) MonitorSchedules(ctx context.Context) {
	if _, ok := o.store.(model.ScheduleStore); !ok || o.standalone {
		return
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	events, unsubscribe := o.bus.Subscribe()
	defer func() { unsubscribe() }()
	o.recoverSchedules()
	o.scanSchedules(ctx, "")
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			o.scanSchedules(ctx, "")
		case e, ok := <-events:
			if !ok {
				unsubscribe()
				events, unsubscribe = o.bus.Subscribe()
				o.scanSchedules(ctx, "")
				continue
			}
			switch e.Type {
			case "task.updated", "turn.guardrail", "thread.updated", "thread.deleted", "approval.updated", "choice.updated", "schedule.updated", "schedule.settled", "schedule.delta", "review.updated", "check.updated":
				p, _ := e.Data["project_id"].(string)
				o.scanSchedules(ctx, p)
			}
		}
	}
}

func (o *Orchestrator) scanSchedules(ctx context.Context, p string) {
	rows, err := o.schedules().Schedules(p)
	if err != nil {
		slog.Warn("read schedules", "error", err)
		return
	}
	now := o.guardTime()
	for _, s := range rows {
		if ctx.Err() != nil {
			return
		}
		if !s.Enabled {
			continue
		}
		if s.NextDue != "" {
			if next, err := time.Parse(time.RFC3339Nano, s.NextDue); err == nil && next.After(now) {
				continue
			}
		}
		if _, err = o.runSchedule(s, now, false); err != nil && !errors.Is(err, model.ErrScheduleConflict) && !errors.Is(err, model.ErrScheduleMissing) {
			slog.Warn("schedule scan", "schedule", s.ID, "error", err)
		}
	}
}

func (o *Orchestrator) SaveSchedule(p, id string, rev int, c model.ScheduleConfig) (*model.Schedule, error) {
	if !c.Valid() || o.driverDisabled(c.Driver) {
		return nil, model.ErrScheduleInvalid
	}
	s, err := o.schedules().SaveSchedule(p, id, rev, c, o.guardTime())
	if err == nil {
		o.scheduleChanged(p, s.ID, s.Revision)
	}
	return s, err
}
func (o *Orchestrator) DeleteSchedule(p, id string, rev int) error {
	if err := o.schedules().DeleteSchedule(p, id, rev); err != nil {
		return err
	}
	for _, done := range o.scheduleChanged(p, id, rev+1) {
		if err := waitFor(o.shutdownCtx, done); err != nil {
			return err
		}
	}
	return removeDataDir(o.dirs.CtxDir, "thr_heartbeat_"+id)
}
func (o *Orchestrator) scheduleChanged(p, id string, rev int) []<-chan struct{} {
	var done []<-chan struct{}
	o.mu.Lock()
	if st := o.threads["thr_heartbeat_"+id]; st != nil {
		if st.settling != nil {
			done = append(done, st.settling)
		}
		if st.active != nil && st.active.input.scheduleRevision < rev {
			done = append(done, st.active.done)
			logTurnError(id, "cancel heartbeat", o.cancelLocked(st, "stop"))
		}
	}
	o.mu.Unlock()
	o.bus.Publish("schedule.updated", map[string]any{"project_id": p, "schedule_id": id})
	return done
}
func (o *Orchestrator) RunSchedule(s model.Schedule) (*model.ScheduleRun, error) {
	return o.runSchedule(s, o.guardTime(), true)
}
func (o *Orchestrator) runSchedule(s model.Schedule, now time.Time, manual bool) (*model.ScheduleRun, error) {
	r, err := o.schedules().ClaimSchedule(s, now, manual)
	if err != nil || r == nil {
		return nil, err
	}
	if !r.Delta {
		r.State = "quiet"
		return r, o.finishSchedule(*r, "quiet", "", "")
	}
	problem := ""
	if s.Driver != "" {
		if err = o.startHeartbeat(s, *r); err == nil {
			r.State = "running"
			return r, nil
		}
		if errors.Is(err, ErrGuardPaused) {
			problem = "Summary paused by guardrail"
		} else if errors.Is(err, errHeartbeatBridge) {
			r.State, r.Error = "blocked", errHeartbeatBridge.Error()
			return r, o.finishSchedule(*r, r.State, "", r.Error)
		} else if errors.Is(err, ErrDriverUnavailable) {
			r.State, r.Error = "blocked", "Summary runtime unavailable"
			return r, o.finishSchedule(*r, r.State, "", r.Error)
		} else {
			problem = "Summary unavailable"
		}
	}
	r.State, r.Error = "delta", problem
	return r, o.finishSchedule(*r, "delta", "", problem)
}

// A report may rank known IDs. The alert text itself is rendered locally so
// no model prose, links or arbitrary instructions can be forwarded.
func heartbeatSummary(r model.ScheduleRun, report string) (string, bool) {
	if !r.Delta || len(r.Snapshot) == 0 {
		return "", true
	}
	report = strings.TrimSpace(report)
	var response struct {
		IDs []string `json:"evidence_ids"`
	}
	valid := report == "HEARTBEAT_OK"
	if !valid && len(report) <= 1024 {
		dec := json.NewDecoder(strings.NewReader(report))
		dec.DisallowUnknownFields()
		valid = dec.Decode(&response) == nil && dec.Decode(new(any)) == io.EOF && len(response.IDs) > 0 && len(response.IDs) <= 3
	}
	var labels []string
	if valid {
		for i, id := range response.IDs {
			j := slices.IndexFunc(r.Snapshot, func(e model.HeartbeatEvidence) bool { return e.ID == id })
			if j < 0 || slices.Contains(response.IDs[:i], id) {
				valid = false
				break
			}
			labels = append(labels, r.Snapshot[j].Kind+" "+id)
		}
	}
	if !valid || len(labels) == 0 {
		return model.HeartbeatSummary(r.Snapshot), valid
	} else {
		// Even a valid ranking cannot hide the leading new incident.
		first := r.Snapshot[0].Kind + " " + r.Snapshot[0].ID
		if !slices.Contains(labels, first) {
			labels = append([]string{first}, labels...)
		}
	}
	return truncate(strings.Join(labels, ", "), 180), valid
}
func (o *Orchestrator) finishSchedule(r model.ScheduleRun, state, reply, problem string) error {
	o.mu.Lock()
	deleting := o.deletingProjects[r.ProjectID]
	o.mu.Unlock()
	if deleting || state == "cancelled" {
		return o.schedules().FinishSchedule(r, "cancelled", "", "", o.guardTime())
	}
	summary, valid := heartbeatSummary(r, reply)
	if reply != "" && !valid {
		problem = "Invalid summary"
	}
	if err := o.schedules().FinishSchedule(r, state, summary, problem, o.guardTime()); err != nil {
		return err
	}
	event := "schedule.settled"
	if r.Delta && r.Cause.ScheduledRoot() {
		event = "schedule.delta"
	}
	o.bus.Publish(event, map[string]any{"project_id": r.ProjectID, "schedule_id": r.ScheduleID, "run_id": r.ID})
	return nil
}

func (o *Orchestrator) recoverSchedules() {
	runs, err := o.schedules().ActiveSchedules()
	if err != nil {
		slog.Warn("recover schedules", "error", err)
		return
	}
	for _, r := range runs {
		o.mu.Lock()
		st := o.threads[r.ThreadID]
		attached := st != nil && st.active != nil && st.active.input.scheduledKind() == model.ProjectHeartbeat && st.active.input.cause.SameCause(r.Cause)
		o.mu.Unlock()
		if attached {
			continue
		}
		// Never infer a successful turn from an interrupted worker's message.
		// Even an ambiguous launch retains the deterministic alert.
		logTurnError(r.ID, "recover heartbeat", o.finishSchedule(r, "blocked", "", "Interrupted observation"))
	}
}

func (o *Orchestrator) heartbeatRuntime(s model.Schedule) error {
	if o.driverDisabled(s.Driver) || driverReadOnlyHardness(s.Driver) != "strict" || o.drivers == nil {
		return ErrDriverUnavailable
	}
	if o.cachedDrivers != nil {
		find := func() (config.DriverOption, bool) {
			for _, d := range o.cachedDrivers() {
				if d.ID == s.Driver && d.Available {
					return d, true
				}
			}
			return config.DriverOption{}, false
		}
		d, ok := find()
		if !ok {
			return ErrDriverUnavailable
		}
		match := func() bool {
			return s.Driver == "claude" && config.VersionedClaudeModel(s.Model) || slices.ContainsFunc(d.Models, func(m config.ModelOption) bool { return m.MatchesID(s.Model) })
		}
		if !match() && d.CatalogCold && o.listedModels != nil {
			o.listedModels(s.Driver)
			d, ok = find()
		}
		if !ok || !match() {
			return ErrDriverUnavailable
		}
	}
	if o.validateWorkerModel != nil && o.validateWorkerModel(s.Driver, s.Model) != nil {
		return ErrDriverUnavailable
	}
	return nil
}

var errHeartbeatBridge = errors.New("heartbeat summaries require a local runtime and are blocked by runner_bridge")

func (o *Orchestrator) startHeartbeat(s model.Schedule, r model.ScheduleRun) error {
	if !r.Cause.ScheduledRoot() {
		return model.ErrScheduleInvalid
	}
	for _, e := range r.Snapshot {
		if e.Kind == "guardrail.tripped" {
			return ErrGuardPaused
		}
	}
	// The heartbeat protocol has no MCP token, workspace or bridge receipt.
	if policy, err := o.threadExecutionPolicy(model.Thread{ProjectID: s.ProjectID, ID: "thr_heartbeat_" + s.ID}); err != nil {
		return err
	} else if policy.RequiresBridge() {
		return errHeartbeatBridge
	}
	if err := o.heartbeatRuntime(s); err != nil {
		return err
	}
	raw, err := json.Marshal(r.Snapshot)
	if err != nil {
		return err
	}
	input := turnInput{scheduled: model.ProjectHeartbeat, scheduleRevision: r.Revision, cause: r.Cause, prompt: string(raw), preRecorded: true}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err = o.refreshBudgetLocked(s.ProjectID); err != nil {
		return err
	}
	if o.closed || o.deletingProjects[s.ProjectID] {
		return ErrClosed
	}
	for _, inc := range o.guards.open {
		if inc.ProjectID == s.ProjectID {
			return ErrGuardPaused
		}
	}
	id := "thr_heartbeat_" + s.ID
	if err = o.guardPolicyLocked(s.ProjectID, id, s.Driver, false); err != nil {
		return err
	}
	st := o.stateLocked(id)
	defer o.pruneLocked(id, st)
	if st.active != nil || st.settling != nil || st.deleting {
		return model.ErrScheduleConflict
	}
	st.settling = make(chan struct{})
	o.mu.Unlock()
	t, err := o.schedules().AllocateHeartbeat(s, r)
	o.mu.Lock()
	close(st.settling)
	st.settling = nil
	if err != nil {
		return err
	}
	if o.closed || o.deletingProjects[s.ProjectID] || st.active != nil || st.deleting {
		return model.ErrScheduleConflict
	}
	if err = o.guardPolicyLocked(s.ProjectID, id, s.Driver, false); err != nil {
		return err
	}
	policy, err := o.threadExecutionPolicy(*t)
	if err != nil {
		return err
	}
	if policy.RequiresBridge() {
		return errHeartbeatBridge
	}
	st.paused = false
	if o.launchDetached {
		return o.startDetachedLocked(t, st, input)
	}
	msg, err := o.store.CreateMessage(model.Message{ThreadID: id, Cause: r.Cause, Role: "assistant", Status: "streaming", AuthorLabel: model.AssistantAuthorLabel(t.Driver, t.Model)}, nil)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	turn := &activeTurn{project: s.ProjectID, input: input, recorded: true, live: msg, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	st.active = turn
	go func() {
		defer cancel()
		var stream turnStream
		err := o.invokeHeartbeat(*t, turn, &stream)
		o.completeTurn(*t, st, turn, &stream, err)
	}()
	return nil
}

func (o *Orchestrator) invokeHeartbeat(t model.Thread, turn *activeTurn, stream *turnStream) error {
	if !t.ReadOnly() || !t.PinRuntime || driverReadOnlyHardness(t.Driver) != "strict" || !turn.input.cause.ScheduledRoot() {
		return model.ErrScheduleInvalid
	}
	driver, err := o.drivers(t.Driver)
	if err != nil || driver == nil || driver.Name() != t.Driver {
		return ErrDriverUnavailable
	}
	policy, err := o.threadExecutionPolicy(t)
	if err != nil {
		return err
	}
	if err := policy.ValidateLocalExecution(); err != nil {
		return err
	}
	req := model.TurnRequest{
		ExecPolicy: policy,
		Scheduled:  model.ProjectHeartbeat, ScheduledCause: turn.input.cause,
		ProjectID: t.ProjectID, ThreadID: t.ID, Role: "worker", Model: t.Model,
		ReadOnly: true, PinRuntime: true, SystemContext: heartbeatInstruction, Prompt: turn.input.prompt,
	}
	if err := o.signTurn(&req, turn.live.ID, turn.input); err != nil {
		return err
	}
	if !req.ValidHeartbeat() {
		return model.ErrScheduleInvalid
	}
	if o.dirs.CtxDir != "" {
		req.CtxDir = filepath.Join(o.dirs.CtxDir, t.ID)
	}
	o.mu.Lock()
	if turn.ctx.Err() != nil || o.closed {
		o.mu.Unlock()
		return context.Canceled
	}
	timing := model.Timing{WallMinutes: 5}
	if policy := o.guards.status.Policy; policy.Enabled {
		timing = policy.Timing
		if timing.WallMinutes <= 0 || timing.WallMinutes > 5 {
			timing.WallMinutes = 5
		}
	}
	turn.guard = model.StartGuard(timing, turn.live.ID, t.ID, o.guardTime())
	guard := turn.guard
	if turn.detached != nil {
		turn.detached.snapshot.Guard = guard
		turn.detached.snapshot.ExecPolicy = policy
		err = o.saveDetachedStateLocked(turn, nil)
	}
	o.mu.Unlock()
	if err != nil {
		return err
	}
	if err = o.schedules().ValidateHeartbeat(t.ID, turn.live.ID, turn.input.scheduleRevision, turn.input.cause); err != nil {
		return err
	}
	if turn.detached != nil {
		pid, err := o.runner.StartGuarded(turn.detached.files, t.Driver, req, guard)
		if err != nil {
			return err
		}
		o.mu.Lock()
		turn.detached.started = true
		stopped := turn.reason
		o.mu.Unlock()
		if stopped != "" {
			_ = turn.detached.files.Stop(stopped)
		}
		logTurnError(t.ID, "heartbeat supervisor", o.detachedStore.SetDetachedPID(turn.live.ID, pid))
		return o.tailDetached(t, turn, stream)
	}
	ctx, cancel := context.WithTimeout(turn.ctx, time.Duration(timing.WallMinutes)*time.Minute)
	defer cancel()
	return driver.RunTurn(ctx, req, func(e model.DriverEvent) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if turn.finished {
			return
		}
		o.driverEventLocked(t, turn, stream, e)
	})
}

// Called with o.mu held after the detached parking check. Do not execute
// worker settlement, report delivery, queue continuations or unread updates.
func (o *Orchestrator) completeHeartbeat(t model.Thread, st *threadState, turn *activeTurn, stream *turnStream, runErr error) {
	turn.finished = true
	status, problem := "done", ""
	if runErr != nil || stream.hadError || turn.reason != "" || turn.guard.Trip != nil {
		status, problem = "interrupted", "Summary interrupted"
	}
	reply := stream.finalReply
	if reply == "" {
		reply = turn.live.Content
	}
	if problem != "" {
		reply = ""
	} else if strings.TrimSpace(reply) == "" {
		problem = "Invalid summary"
	}
	empty := ""
	patch := model.MessagePatch{Content: &empty, Status: &status}
	if turn.detached != nil {
		patch.DetachedFinish = &model.DetachedFinish{ThreadID: t.ID, Status: "idle"}
	}
	msgID := turn.live.ID
	outcome := "delta"
	if turn.reason == "delete" {
		outcome = "cancelled"
	}
	o.mu.Unlock()
	err := o.store.UpdateMessage(msgID, patch)
	if err == nil {
		var runs []model.ScheduleRun
		runs, err = o.schedules().ActiveSchedules()
		for _, r := range runs {
			if r.ThreadID != t.ID || r.MessageID != msgID {
				continue
			}
			if !r.Cause.SameCause(turn.input.cause) || o.schedules().ValidateHeartbeat(t.ID, msgID, turn.input.scheduleRevision, turn.input.cause) != nil {
				problem, reply = "Invalid scheduled identity", ""
			}
			err = o.finishSchedule(r, outcome, reply, problem)
			break
		}
	}
	o.mu.Lock()
	if err != nil && !errors.Is(err, model.ErrScheduleConflict) {
		turn.finalErr = fmt.Errorf("settle heartbeat: %w", err)
		logTurnError(t.ID, "complete heartbeat", err)
	}
	o.usageCommittedLocked(t.ProjectID)
	st.active = nil
	st.paused = false
	close(turn.done)
	o.pruneLocked(t.ID, st)
	o.mu.Unlock()
}
