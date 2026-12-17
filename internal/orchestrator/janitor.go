package orchestrator

import (
	"context"
	"path/filepath"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func janitorReason(t *model.Thread, cutoff time.Time) string {
	if t == nil || !reviewable(t) || t.WorktreeCleaned || t.LandingHead != "" || t.PendingRequest != nil || t.IsRunning || (t.Status != "resolved" && t.Status != "done") {
		return "busy"
	}
	updated, err := time.Parse(time.RFC3339Nano, t.UpdatedAt)
	if err != nil || updated.After(cutoff) {
		return "recent"
	}
	return ""
}

// Preview does not reserve a thread or publish events. Real cleanups use the
// same exclusive reservation as branch landing and never cancel a turn.
func (o *Orchestrator) Janitor(ctx context.Context, candidate model.Thread, cutoff time.Time, plan model.JanitorPlan) string {
	if reason := janitorReason(&candidate, cutoff); reason != "" {
		return reason
	}
	id := candidate.ID
	root := o.workerWorktreeRoot(candidate.ProjectID)
	if root == "" || !validProjectComponent(id) {
		return "protected"
	}
	var t *model.Thread
	var p *model.Project
	var err error
	if plan.DryRun {
		t, err = o.store.GetThread(id)
		if err == nil && t != nil {
			p, err = o.store.GetProject(t.ProjectID)
		}
	} else {
		var release func()
		t, p, release, err = o.reserveBranch(ctx, id, false, true)
		if err == nil {
			defer release()
		}
	}
	if err != nil || t == nil || p == nil || t.ProjectID != candidate.ProjectID || t.GitDir() != candidate.GitDir() {
		return "busy"
	}
	if reason := janitorReason(t, cutoff); reason != "" {
		return reason
	}
	o.mu.Lock()
	state := o.threads[id]
	busy := o.closed || o.serverOwned[id] || state != nil && (state.active != nil || state.delivered != nil || len(state.steers) > 0 || plan.DryRun && state.settling != nil)
	o.mu.Unlock()
	queued, err := o.store.PeekNextQueuedTurn(id)
	if busy || err != nil || queued != nil || ctx.Err() != nil || o.requireThreadRepo(*t) != nil {
		return "busy"
	}
	before := plan.BeforeRemove
	plan.BeforeRemove = func() error {
		fresh, err := o.store.GetThread(id)
		queued, queueErr := o.store.PeekNextQueuedTurn(id)
		if queued != nil || queueErr != nil || ctx.Err() != nil || err != nil || janitorReason(fresh, cutoff) != "" || fresh.UpdatedAt != t.UpdatedAt || before == nil {
			return ErrBranchBusy
		}
		return before()
	}
	outcome := o.worktrees.JanitorCleanup(threadRepoPath(p, *t), root, t.GitDir(), t.BranchName, t.BaseBranch, plan)
	if outcome.Removed {
		updated, err := o.store.UpdateThread(id, model.ThreadPatch{WorktreeCleaned: &outcome.Removed})
		if err != nil || updated == nil {
			return "record"
		}
	}
	return cleanupReason(outcome)
}

// JanitorOrphan never creates a thread to reserve it. Worker IDs are random
// and never reused. Check for concurrent provisioning again after compression.
func (o *Orchestrator) JanitorOrphan(ctx context.Context, project, id string, plan model.JanitorPlan) string {
	root := o.workerWorktreeRoot(project)
	if root == "" || !validProjectComponent(id) {
		return "protected"
	}
	o.mu.Lock()
	busy := o.closed || o.deletingProjects[project] || o.threads[id] != nil || o.serverOwned[id]
	o.mu.Unlock()
	absent := func() bool {
		t, err := o.store.GetThread(id)
		if err != nil || t != nil || ctx.Err() != nil {
			return false
		}
		if o.detachedStore != nil {
			turns, err := o.detachedStore.ListDetachedTurns()
			if err != nil {
				return false
			}
			for _, turn := range turns {
				if turn.ThreadID == id {
					return false
				}
			}
		}
		return true
	}
	if busy || !absent() {
		return "busy"
	}
	before := plan.BeforeRemove
	plan.Orphan = true
	plan.BeforeRemove = func() error {
		if !absent() || before == nil {
			return ErrBranchBusy
		}
		return before()
	}
	return cleanupReason(o.worktrees.JanitorCleanup("", root, filepath.Join(root, id), "", "", plan))
}

func cleanupReason(outcome model.WorktreeCleanup) string {
	if outcome.Removed {
		if outcome.Reason == "prune" {
			return "prune"
		}
		return "removed"
	}
	switch outcome.Reason {
	case "dirty", "busy", "recent", "eligible", "archive", "protected", "oversized", "local", "changed", "audit", "missing":
		return outcome.Reason
	}
	return "unverified"
}
