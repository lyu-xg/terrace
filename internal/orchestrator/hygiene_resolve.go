package orchestrator

import (
	"context"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type DoneWorkerOptions struct {
	Policy    model.HygienePolicy
	ProjectID string
	OlderThan int
	Automatic bool
	// A nil recorder means preview. Web clients can further restrict a run
	// to the thread IDs actually shown as eligible in a previous preview.
	Record   func(model.DoneWorkerDecision) error
	Selected map[string]bool
}

func (o *Orchestrator) hygieneBusyLocked(projectID, id string, reserved bool) bool {
	s := o.threads[id]
	_, waiting := o.bridgeWaiting[id]
	return waiting || o.closed || o.deletingProjects[projectID] || o.serverOwned[id] ||
		s != nil && (s.active != nil || s.deleting || s.delivered != nil || len(s.steers) != 0 ||
			s.settling != nil && !reserved)
}

func (o *Orchestrator) doneWorkerReason(project string, c model.HygieneCandidate, p model.DoneWorkerPolicy) string {
	o.mu.Lock()
	c.Busy = c.Busy || o.hygieneBusyLocked(project, c.ThreadID, false)
	o.mu.Unlock()
	if reason := c.Skip(p); reason != "" {
		return reason
	}
	if c.Workspace == "worktree" {
		return worktree.HygieneSkipReason(c.Repo, c.Checkout, c.Branch, c.Base)
	}
	return ""
}

// Never use beginLifecycle here: it can interrupt a turn that started after
// the scan. Reserve only the checkout, rerun Git, then check scheduler state
// and enter the normal resolve path under a single lock. The write transaction
// rechecks the durable conditions even for writers outside this scheduler.
func (o *Orchestrator) resolveEligible(ctx context.Context, g model.HygieneGuard) (string, error) {
	c := g.Candidate
	reserved := c.Workspace == "worktree"
	if reserved {
		t, _, release, err := o.reserveBranch(ctx, c.ThreadID, false, false)
		if err != nil {
			switch {
			case errors.Is(err, ErrOpenRequest):
				return "open_request", nil
			case errors.Is(err, ErrBranchBusy):
				return "active_turn", nil
			default:
				return "locked", ctx.Err()
			}
		}
		defer release()
		if t.ProjectID != g.ProjectID || t.Status != "done" || t.GitDir() != c.Checkout {
			return "locked", nil
		}
		if reason := worktree.HygieneSkipReason(c.Repo, c.Checkout, c.Branch, c.Base); reason != "" {
			return reason, nil
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.hygieneBusyLocked(g.ProjectID, c.ThreadID, reserved) {
		return "active_turn", nil
	}
	updated, err := o.settleWithPatchLocked(c.ThreadID, "resolve", "", model.ThreadPatch{Hygiene: &g})
	var skip model.HygieneSkip
	if errors.As(err, &skip) {
		return string(skip), nil
	}
	if errors.Is(err, ErrThreadNotFound) || err == nil && updated == nil {
		return "locked", nil
	}
	return "", err
}

// ResolveDoneWorkers is separate from immediate, user-directed ResolveDone.
// An instance run has one global budget and each project has its own limit.
func (o *Orchestrator) ResolveDoneWorkers(ctx context.Context, opts DoneWorkerOptions) (model.DoneWorkerReport, error) {
	r := model.DoneWorkerReport{Workers: []model.DoneWorkerDecision{}}
	r.DryRun = opts.Record == nil
	r.SkippedByReason = map[string]int{}
	ids, err := o.store.HygieneProjectIDs(ctx, opts.ProjectID)
	if err != nil {
		return r, err
	}
	if opts.ProjectID != "" && len(ids) == 0 {
		return r, ErrProjectNotFound
	}
	now := time.Now()
	for _, project := range ids {
		p := opts.Policy.ForProject(project)
		if opts.Automatic && !p.Auto {
			continue
		}
		if opts.OlderThan != 0 {
			p.CooldownDays = opts.OlderThan
		}
		if !p.Valid() {
			return r, errors.New("invalid done worker policy")
		}
		workers, err := o.store.DoneWorkers(ctx, project, now)
		if err != nil {
			return r, err
		}
		used := 0
		for _, c := range workers {
			if err := ctx.Err(); err != nil {
				return r, err
			}
			d := model.DoneWorkerDecision{ProjectID: project, ThreadID: c.ThreadID, Workspace: c.Workspace, ActivityAgeDays: c.ActivityAgeDays}
			if c.Workspace == "shared" {
				d.Note = "shared: no file operations"
			}
			reason := o.doneWorkerReason(project, c, p)
			err = opts.decide(&r.ResolutionCounts, &d, reason, &used, p.MaxPerRun, opts.Policy.DoneWorkers.MaxPerRun, func() (string, error) {
				return o.resolveEligible(ctx, model.HygieneGuard{ProjectID: project, Candidate: c, Policy: p})
			})
			if err != nil {
				return r, err
			}
			r.Workers = append(r.Workers, d)
		}
	}
	return r, nil
}

// Both actions enforce the preview selection and limits before entering
// the scheduler lock. Only successful resolutions consume the apply budget.
func (opts DoneWorkerOptions) decide(r *model.ResolutionCounts, d *model.DoneWorkerDecision, reason string, used *int, limit, global int, resolve func() (string, error)) error {
	if reason == "" {
		switch {
		case opts.Selected != nil && !opts.Selected[d.ThreadID]:
			reason = "not_previewed"
		case *used >= limit || opts.ProjectID == "" && r.Eligible >= global:
			reason = "max_per_run"
		case !r.DryRun:
			var err error
			reason, err = resolve()
			if err != nil {
				d.Decision, d.Reason = "failed", "resolve_error"
				return errors.Join(err, opts.Record(*d))
			}
		}
	}
	if reason != "" {
		d.Decision, d.Reason = "skipped", reason
		r.SkippedByReason[reason]++
	} else {
		d.Decision, d.Reason = "eligible", "eligible"
		(*used)++
		r.Eligible++
		if !r.DryRun {
			d.Decision = "resolved"
			r.Resolved++
		}
	}
	if !r.DryRun {
		if err := opts.Record(*d); err != nil {
			return err
		}
	}

	return nil
}

func (o *Orchestrator) topicReasonLocked(project string, c model.TopicCandidate, p model.StaleTopicPolicy) string {
	id := c.ThreadID
	c.Busy = c.Busy || o.hygieneBusyLocked(project, id, false)
	if s := o.threads[id]; s != nil {
		c.GuardIncident = s.guardIncident != ""
		c.Paused = s.paused
	}
	for _, key := range []string{"timing:" + id, id, project} {
		if _, open := o.guards.open[key]; open {
			c.GuardIncident = true
		}
	}
	return c.Skip(p)
}

func (o *Orchestrator) resolveEligibleTopic(ctx context.Context, g model.TopicHygieneGuard) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if reason := o.topicReasonLocked(g.ProjectID, g.Candidate, g.Policy); reason != "" {
		return reason, nil
	}
	id := g.Candidate.ThreadID
	updated, err := o.settleWithPatchLocked(id, "resolve", "", model.ThreadPatch{TopicHygiene: &g})
	var skip model.HygieneSkip
	switch {
	case errors.As(err, &skip):
		return string(skip), nil
	case errors.Is(err, model.ErrCoordinatorInUse), errors.Is(err, model.ErrDefaultCoordinator):
		return "in_use", nil
	case errors.Is(err, ErrThreadNotFound), err == nil && updated == nil:
		return "locked", nil
	case err != nil:
		return "", err
	}
	if state := o.threads[id]; state != nil && state.guardIncident == "" {
		o.pruneLocked(id, state)
	}
	return "", nil
}

func (o *Orchestrator) ResolveStaleTopics(ctx context.Context, opts DoneWorkerOptions) (model.StaleTopicReport, error) {
	// Quiet topics can stay in cooldown for many hourly runs. Keep their
	// decisions in the report without syncing one audit entry per skip.
	if record := opts.Record; opts.Automatic && record != nil {
		opts.Record = func(d model.DoneWorkerDecision) error {
			if d.Decision == "skipped" {
				return nil
			}
			return record(d)
		}
	}
	r := model.StaleTopicReport{Topics: []model.DoneWorkerDecision{}}
	r.DryRun = opts.Record == nil
	r.SkippedByReason = map[string]int{}
	ids, err := o.store.HygieneProjectIDs(ctx, opts.ProjectID)
	if err != nil {
		return r, err
	}
	if opts.ProjectID != "" && len(ids) == 0 {
		return r, ErrProjectNotFound
	}
	now := time.Now()
	for _, project := range ids {
		p := opts.Policy.ForProjectTopics(project)
		if opts.Automatic && !p.Auto {
			continue
		}
		if opts.OlderThan != 0 {
			p.CooldownDays = opts.OlderThan
		}
		if !p.Valid() {
			return r, errors.New("invalid stale topic policy")
		}
		topics, err := o.store.StaleTopics(ctx, project, now)
		if err != nil {
			return r, err
		}
		used := 0
		for _, c := range topics {
			if err := ctx.Err(); err != nil {
				return r, err
			}
			d := model.DoneWorkerDecision{ProjectID: project, ThreadID: c.ThreadID, ActivityAgeDays: c.ActivityAgeDays}
			o.mu.Lock()
			reason := o.topicReasonLocked(project, c, p)
			o.mu.Unlock()
			err = opts.decide(&r.ResolutionCounts, &d, reason, &used, p.MaxPerRun, opts.Policy.StaleTopics.MaxPerRun, func() (string, error) {
				return o.resolveEligibleTopic(ctx, model.TopicHygieneGuard{ProjectID: project, Candidate: c, Policy: p})
			})
			if err != nil {
				return r, err
			}
			r.Topics = append(r.Topics, d)
		}
	}
	return r, nil
}
