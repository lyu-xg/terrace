package orchestrator

import (
	"reflect"

	"github.com/lyu-xg/terrace/internal/model"
)

func (o *Orchestrator) threadExecutionPolicy(t model.Thread) (*model.ExecutionPolicy, error) {
	return o.executionPolicy(t, nil)
}

func (o *Orchestrator) executionPolicy(t model.Thread, origin *model.ChannelOrigin) (*model.ExecutionPolicy, error) {
	return o.resolveExecutionPolicy(t, origin, "")
}

// A Coordinator can request checks on a worker owned by another thread.
// Include the caller's delivery even if its binding was disabled mid-turn.
func (o *Orchestrator) worktreeExecutionPolicy(t model.Thread, actor string) (*model.ExecutionPolicy, error) {
	o.mu.Lock()
	origin := o.activeDeliveryLocked(actor)
	o.mu.Unlock()
	return o.resolveExecutionPolicy(t, origin, actor)
}

func (o *Orchestrator) resolveExecutionPolicy(t model.Thread, origin *model.ChannelOrigin, actor string) (*model.ExecutionPolicy, error) {
	project, err := o.store.GetProject(t.ProjectID)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return nil, ErrProjectNotFound
	}
	var id string
	if origin != nil {
		id = origin.Delivery.BindingID
	}
	var related []string
	if t.ParentThreadID != nil && *t.ParentThreadID != "" {
		related = append(related, *t.ParentThreadID)
	}
	if actor != "" {
		related = append(related, actor)
	}
	binding, err := o.store.ChannelExecutionPolicy(t.ProjectID, t.ID, id, related...)
	if err != nil {
		return nil, err
	}
	policy := model.MergeExecutionPolicy(project.ExecPolicy, binding)
	return policy, policy.Validate()
}

func (o *Orchestrator) allowUnrestricted(t model.Thread, in turnInput, policy *model.ExecutionPolicy) bool {
	// Preserve legacy trusted-link behavior only for unconfigured projects.
	return o.unrestrictedAgents && !t.ReadOnly() && in.scheduledKind() == "" &&
		!in.cause.RestrictsUnrestricted() && !policy.RestrictsExecution() &&
		(policy == nil || !in.cause.IsExternal())
}

// A running process cannot adopt a different environment on native steer.
func (o *Orchestrator) compatibleExecutionPolicy(t model.Thread, turn *activeTurn, in turnInput) bool {
	policy, err := o.executionPolicy(t, in.origin)
	active := turn.execPolicy
	if turn.detached != nil {
		active = turn.detached.snapshot.ExecPolicy
	}
	return err == nil && reflect.DeepEqual(active, policy) && !(policy != nil && in.cause.IsExternal() && !turn.input.cause.IsExternal())
}
