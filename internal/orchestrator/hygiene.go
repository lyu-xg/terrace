package orchestrator

import (
	"context"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// HygieneReport is a preview. Release the SQLite snapshot before inspecting
// Git and never hold the scheduler lock across filesystem operations.
func (o *Orchestrator) HygieneReport(ctx context.Context, opts model.HygieneOptions) (model.HygieneReport, error) {
	report, err := o.store.HygieneReport(ctx, opts, time.Now())
	if err != nil {
		return model.HygieneReport{}, err
	}
	for i := range report.Projects {
		p := &report.Projects[i]
		done := &p.DoneWorkers
		done.Unresolved = len(p.Candidates)
		done.List = []model.HygieneWorker{}
		done.SkippedByReason = map[string]int{"open_request": 0, "cooldown": 0, "dirty_worktree": 0, "unmerged_branch": 0}
		policy := opts.Policy.ForProject(p.ProjectID)
		if !policy.Valid() {
			policy = model.DefaultDoneWorkerPolicy()
		}
		done.Auto = policy.Auto
		for _, c := range p.Candidates {
			if err := ctx.Err(); err != nil {
				return model.HygieneReport{}, err
			}
			c.SkipReason = o.doneWorkerReason(p.ProjectID, c, policy)
			if c.SkipReason == "" {
				done.Eligible++
			} else {
				done.SkippedByReason[c.SkipReason]++
			}
			if len(done.List) < model.HygieneListLimit {
				done.List = append(done.List, c.HygieneWorker)
			}
		}
		p.Candidates = nil
		topics := &p.StaleTopics
		tp := opts.Policy.ForProjectTopics(p.ProjectID)
		if !tp.Valid() {
			tp = model.DefaultStaleTopicPolicy()
		}
		topics.Auto = tp.Auto
		topics.Unresolved = len(p.TopicCandidates)
		topics.List = []model.HygieneWorker{}
		topics.SkippedByReason = map[string]int{}
		for _, c := range p.TopicCandidates {
			if err := ctx.Err(); err != nil {
				return model.HygieneReport{}, err
			}
			o.mu.Lock()
			c.SkipReason = o.topicReasonLocked(p.ProjectID, c, tp)
			o.mu.Unlock()
			if c.SkipReason == "" {
				topics.Eligible++
			} else {
				topics.SkippedByReason[c.SkipReason]++
			}
			if len(topics.List) < model.HygieneListLimit {
				topics.List = append(topics.List, c.HygieneWorker)
			}
		}
		p.TopicCandidates = nil
	}
	return report, nil
}

// WithTurnGuard excludes turn starts during one retention write batch or an
// operator VACUUM. Never call it around a scan or hot backup.
func (o *Orchestrator) WithTurnGuard(fn func(map[string]bool) error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	busy := make(map[string]bool)
	for id, state := range o.threads {
		if state != nil && (state.active != nil || state.settling != nil) {
			busy[id] = true
		}
	}
	return fn(busy)
}
