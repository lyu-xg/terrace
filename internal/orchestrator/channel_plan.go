package orchestrator

import "github.com/lyu-xg/terrace/internal/model"

func (o *Orchestrator) channelBindReadyLocked(project, thread string) error {
	if o.closed || o.deletingProjects[project] {
		return ErrClosed
	}
	if s := o.threads[thread]; s != nil && (s.active != nil || s.settling != nil) {
		return model.ErrChannelConflict
	}
	return nil
}

func (o *Orchestrator) ApplyChannelBindings(entries []model.ChannelBindEntry, dryRun bool) ([]model.ChannelPlanResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil, ErrClosed
	}
	for _, e := range entries {
		if o.deletingProjects[e.ProjectID] {
			return nil, ErrClosed
		}
	}
	results, err := o.store.ApplyChannelBindings(entries, dryRun, o.channelBindReadyLocked)
	if err != nil || dryRun {
		return results, err
	}
	for _, r := range results {
		if r.Status == "created" {
			if t, e := o.store.GetThread(r.Binding.ThreadID); e == nil && t != nil {
				o.publishChannelThreadLocked(t)
			}
		}
	}
	return results, nil
}
