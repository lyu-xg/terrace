package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

// ApprovalSource supplies a structured intent from an active, authenticated
// turn. Runtime adapters can submit the same intent without an MCP tool call.
type ApprovalSource interface {
	ApprovalIntent(context.Context) (model.ApprovalIntent, error)
}

type mcpApprovalSource map[string]any

func parseApprovalPreview(raw any) (*model.ApprovalPreview, error) {
	if raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid approval preview: %w", err)
	}
	if len(encoded) == 0 || encoded[0] != '{' {
		return nil, errors.New("Approval preview must be an object")
	}
	var preview model.ApprovalPreview
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&preview); err != nil {
		return nil, fmt.Errorf("invalid approval preview: %w", err)
	}
	return &preview, nil
}

func (s mcpApprovalSource) ApprovalIntent(_ context.Context) (model.ApprovalIntent, error) {
	preview, err := parseApprovalPreview(s["preview"])
	if err != nil {
		return model.ApprovalIntent{}, err
	}
	return model.ApprovalIntent{
		Category: toolString(s, "category", ""), Action: toolString(s, "action", ""),
		Target: toolString(s, "target", ""), Scope: toolString(s, "scope", "once"),
		Risk: toolString(s, "risk", ""), Alternative: toolString(s, "alternative", ""),
		Preview: preview,
	}, nil
}

func (o *Orchestrator) RequestApproval(ctx context.Context, id mcp.Identity, source ApprovalSource) (*model.Approval, *model.ThreadRequest, error) {
	intent, err := source.ApprovalIntent(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := intent.Normalize(); err != nil {
		return nil, nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if o.closed {
		return nil, nil, ErrClosed
	}
	thread, err := o.requireThreadLocked(id.ThreadID)
	if err != nil {
		return nil, nil, err
	}
	state := o.threads[id.ThreadID]
	if thread.ProjectID != id.ProjectID || thread.Role != id.Role || thread.Status == "resolved" ||
		state == nil || state.active == nil || state.active.live == nil || state.active.reason != "" || state.settling != nil {
		return nil, nil, model.ErrApprovalUnavailable
	}
	turn := state.active
	request := model.Approval{
		ApprovalIntent: intent, ProjectID: thread.ProjectID, ThreadID: thread.ID, SourceMessageID: turn.live.ID,
	}
	if (intent.Category == "git_push" || intent.Category == "history_rewrite") &&
		(thread.Role != "worker" || turn.input.cause.IsExternal()) {
		if err := o.bindApprovalHeadLocked(ctx, thread, &request); err != nil {
			return nil, nil, err
		}
		// Git ran without the scheduler lock. Never bind a previous turn's
		// tool call to a replacement turn or a changed handoff.
		thread, err = o.requireThreadLocked(id.ThreadID)
		if err != nil {
			return nil, nil, err
		}
		if o.threads[id.ThreadID] != state || state.active != turn || turn.reason != "" || state.settling != nil ||
			turn.live == nil || turn.live.ID != request.SourceMessageID || thread.ProjectID != id.ProjectID || thread.Role != id.Role {
			return nil, nil, model.ErrApprovalUnavailable
		}
	}
	var update model.PendingCoordinatorUpdate
	if thread.Role == "worker" {
		update, err = o.workerUpdateLocked(thread, "blocked", intent.Handoff())
		if err != nil {
			return nil, nil, err
		}
	}
	var previous *model.PendingCoordinatorUpdate
	if turn.input.requestID != "" && !turn.requestReopened {
		item := model.PendingCoordinatorUpdate{}
		if thread.Role == "worker" && turn.input.approvalReply {
			item, err = o.workerUpdateLocked(thread, "completed",
				"I handled the previous approval decision and requested another approval.")
			if err != nil {
				return nil, nil, err
			}
		}
		item.RequestID = turn.input.requestID
		previous = &item
	}
	approval, fresh, err := o.store.RequestApproval(request, update, previous, o.approvalCards)
	if err != nil {
		return nil, nil, err
	}
	if approval != nil && approval.Decision == "approved" && thread.PendingRequest.PendingCoordinatorHandoff() && fresh.PendingRequest == nil {
		fresh.IsRunning = true
		o.publishThread(fresh)
	}
	if approval == nil || approval.Decision == "" {
		if previous != nil {
			turn.requestReopened = true
		}
		turn.signal = "needs_user"
		if approval == nil {
			turn.signal = "blocked"
			if turn.detached != nil {
				logTurnError(thread.ID, "persist detached approval handoff", o.saveDetachedStateLocked(turn, state.steers))
			}
		}
		fresh.IsRunning = true
		o.publishThread(fresh)
		if approval == nil {
			logTurnError(thread.ID, "deliver approval handoff", o.drainCoordinatorLocked(thread.ProjectID))
			return nil, fresh.PendingRequest, nil
		}
	}
	o.publishApproval(approval)
	return approval, nil, nil
}

func approvalTargetsCheckout(target string, t *model.Thread) bool {
	path := filepath.Clean(target)
	if target == t.ID || (t.GitDir() != "" && path == filepath.Clean(t.GitDir())) ||
		(t.Workdir != "" && path == filepath.Clean(t.Workdir)) {
		return true
	}
	// Match [remote] [+]src[:dst]. The local source identifies the checkout
	// unless HEAD is implicit, in which case use the named destination.
	fields := strings.Fields(target)
	if t.BranchName == "" || len(fields) == 0 || len(fields) > 2 {
		return false
	}
	src, dst, hasDst := strings.Cut(strings.TrimPrefix(fields[len(fields)-1], "+"), ":")
	if hasDst && (src == "" || src == "HEAD") {
		src = dst
	}
	if strings.TrimPrefix(src, "refs/heads/") == t.BranchName {
		return true
	}
	remote, branch, ok := strings.Cut(src, "/")
	return len(fields) == 1 && ok && remote != "" && remote != "refs" && branch == t.BranchName
}

// A Coordinator may be requesting approval for a worker checkout. Resolve
// targets only against this project's records, never as arbitrary paths.
func (o *Orchestrator) bindApprovalHeadLocked(ctx context.Context, thread *model.Thread, a *model.Approval) error {
	checkout := thread
	if thread.WorkspaceMode != "worktree" && thread.CheckoutPath == "" {
		threads, err := o.store.ListThreads(thread.ProjectID)
		if err != nil {
			return err
		}
		for i := range threads {
			t := &threads[i]
			if t.WorkspaceMode != "worktree" || t.WorktreeCleaned {
				continue
			}
			if approvalTargetsCheckout(a.Target, t) {
				if checkout != thread {
					return errors.New("Ambiguous approval target. Specify the worker checkout path.")
				}
				checkout = t
			}
		}
	}
	head, err := o.approvalHeadLocked(ctx, checkout)
	if err != nil {
		return err
	}
	if head != "" {
		a.HeadSHA, a.HeadThreadID = head, checkout.ID
	}
	return nil
}

// Git may block on the filesystem. Revalidate the server-selected checkout
// after reacquiring the lock before using its observed HEAD.
func (o *Orchestrator) approvalHeadLocked(ctx context.Context, checkout *model.Thread) (string, error) {
	dir := checkout.GitDir()
	o.mu.Unlock()
	head, gitErr := worktree.CheckoutHead(ctx, dir)
	o.mu.Lock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.closed {
		return "", ErrClosed
	}
	fresh, err := o.requireThreadLocked(checkout.ID)
	if err != nil || fresh.WorktreeCleaned || fresh.ProjectID != checkout.ProjectID || fresh.GitDir() != dir {
		return "", model.ErrApprovalUnavailable
	}
	if gitErr != nil || head == "" {
		if checkout.WorkspaceMode == "worktree" || checkout.CheckoutPath != "" {
			return "", errors.New("Cannot read the checkout HEAD for this approval")
		}
		// Shared workspaces do not have to be Git repositories.
		return "", nil
	}
	return head, nil
}

func (o *Orchestrator) checkApprovalHeadLocked(ctx context.Context, a *model.Approval) error {
	if a == nil || a.Decision != "" || (a.HeadSHA == "" && a.HeadThreadID == "") {
		return nil
	}
	var current string
	t, err := o.requireThreadLocked(a.HeadThreadID)
	if err == nil && t.ProjectID == a.ProjectID && !t.WorktreeCleaned {
		current, err = o.approvalHeadLocked(ctx, t)
		if err != nil && (ctx.Err() != nil || errors.Is(err, ErrClosed)) {
			return err
		}
	}
	if err != nil || current == "" || current != a.HeadSHA {
		return &model.ApprovalStaleError{Reason: "branch_head_changed", ExpectedHead: a.HeadSHA, CurrentHead: current}
	}
	return nil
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
	if req := thread.PendingRequest; decision == "approved" && req != nil && req.ID == requestID {
		if err := o.checkApprovalHeadLocked(ctx, req.Approval); err != nil {
			return nil, err
		}
	}
	if state := o.threads[threadID]; state != nil && state.settling != nil {
		return nil, ErrOpenRequest
	}
	approval, fresh, changed, err := o.store.DecideApproval(thread.ID, requestID, decision, always, actor)
	if err != nil || !changed {
		return approval, err
	}

	if model.ValidFederationApprovalTarget(approval.Target) {
		o.wakeOutbox()
	}
	state := o.stateLocked(threadID)
	defer o.pruneLocked(threadID, state)
	state.unpauseLocked()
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
