package orchestrator

import (
	"context"
	"fmt"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

// ApprovalSource supplies a structured intent from an active, authenticated
// turn. Runtime adapters can submit the same intent without an MCP tool call.
type ApprovalSource interface {
	ApprovalIntent(context.Context) (model.ApprovalIntent, error)
}

type mcpApprovalSource map[string]any

func (s mcpApprovalSource) ApprovalIntent(_ context.Context) (model.ApprovalIntent, error) {
	return model.ApprovalIntent{
		Category: toolString(s, "category", ""), Action: toolString(s, "action", ""),
		Target: toolString(s, "target", ""), Scope: toolString(s, "scope", "once"),
		Risk: toolString(s, "risk", ""), Alternative: toolString(s, "alternative", ""),
	}, nil
}

func (o *Orchestrator) RequestApproval(ctx context.Context, id mcp.Identity, source ApprovalSource) (*model.Approval, error) {
	intent, err := source.ApprovalIntent(ctx)
	if err != nil {
		return nil, err
	}
	if err := intent.Normalize(); err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.closed {
		return nil, ErrClosed
	}
	thread, err := o.requireThreadLocked(id.ThreadID)
	if err != nil {
		return nil, err
	}
	state := o.threads[id.ThreadID]
	if thread.ProjectID != id.ProjectID || thread.Role != id.Role || thread.Status == "resolved" ||
		state == nil || state.active == nil || state.active.live == nil || state.active.reason != "" || state.settling != nil {
		return nil, model.ErrApprovalUnavailable
	}
	turn := state.active
	var update model.PendingCoordinatorUpdate
	if thread.Role == "worker" {
		update, err = o.workerUpdateLocked(thread, "needs_user", fmt.Sprintf(
			"Approval card awaiting a direct user decision. Action: %s. Target: %s. Requested scope: %s. Risk: %s.",
			intent.Action, intent.Target, intent.Scope, intent.Risk))
		if err != nil {
			return nil, err
		}
	}
	var previous *model.PendingCoordinatorUpdate
	if turn.input.approvalReply && !turn.requestReopened {
		item := model.PendingCoordinatorUpdate{}
		if thread.Role == "worker" {
			item, err = o.workerUpdateLocked(thread, "completed",
				"I handled the previous approval decision and requested another approval.")
			if err != nil {
				return nil, err
			}
		}
		item.RequestID = turn.input.requestID
		previous = &item
	}
	approval, fresh, err := o.store.RequestApproval(model.Approval{
		ApprovalIntent: intent, ProjectID: thread.ProjectID, ThreadID: thread.ID, SourceMessageID: turn.live.ID,
	}, update, previous, o.approvalCards)
	if err != nil {
		return nil, err
	}
	if approval.Decision == "" {
		if previous != nil {
			turn.requestReopened = true
		}
		turn.signal = "needs_user"
		fresh.IsRunning = true
		o.publishThread(fresh)
		if thread.Role == "worker" {
			logTurnError(thread.ID, "deliver approval handoff", o.drainCoordinatorLocked(thread.ProjectID))
		}
	}
	o.publishApproval(approval)
	return approval, nil
}

func (o *Orchestrator) DecideApproval(ctx context.Context, threadID, requestID, decision string, always bool,
	actor model.ApprovalActor) (*model.Approval, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.closed {
		return nil, ErrClosed
	}
	thread, err := o.requireThreadLocked(threadID)
	if err != nil {
		return nil, err
	}
	if state := o.threads[threadID]; state != nil && state.settling != nil {
		return nil, ErrOpenRequest
	}
	approval, fresh, changed, err := o.store.DecideApproval(thread.ID, requestID, decision, always, actor)
	if err != nil || !changed {
		return approval, err
	}

	state := o.stateLocked(threadID)
	defer o.pruneLocked(threadID, state)
	state.paused = false
	fresh.IsRunning = state.active != nil
	o.publishApproval(approval)
	o.publishThread(fresh)
	if approval.RuleID != "" {
		o.bus.Publish("approval.rules.updated", map[string]any{"project_id": approval.ProjectID})
	}
	if state.active == nil && state.settling == nil {
		started, err := o.startNextLocked(fresh, state, nil)
		logTurnError(threadID, "resume after approval decision", err)
		if started {
			return approval, nil
		}
	}
	o.publishQueueLocked(fresh)
	return approval, nil
}

func (o *Orchestrator) publishApproval(a *model.Approval) {
	o.bus.Publish("approval.updated", map[string]any{"project_id": a.ProjectID, "thread_id": a.ThreadID, "approval": a})
}
