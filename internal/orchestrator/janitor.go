package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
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
func (o *Orchestrator) Janitor(ctx context.Context, candidate model.Thread, cutoff, resolvedCutoff time.Time, plan model.JanitorPlan) string {
	if candidate.Status == "resolved" {
		cutoff = resolvedCutoff
	}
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
	if err != nil || t == nil || p == nil || t.ProjectID != candidate.ProjectID || t.GitDir() != candidate.GitDir() || t.Status != candidate.Status {
		return "busy"
	}
	if reason := janitorReason(t, cutoff); reason != "" {
		return reason
	}
	o.mu.Lock()
	busy := o.hygieneBusyLocked(t.ProjectID, id, !plan.DryRun)
	o.mu.Unlock()
	queued, err := o.store.PeekNextQueuedTurn(id)
	if busy || err != nil || queued != nil || ctx.Err() != nil || o.requireThreadRepo(*t) != nil {
		return "busy"
	}
	plan.AllowResolvedLocal = t.Status == "resolved"
	plan.CopyPaths = p.WorktreeCopyPaths
	before := plan.BeforeRemove
	plan.BeforeRemove = func() error {
		fresh, err := o.store.GetThread(id)
		queued, queueErr := o.store.PeekNextQueuedTurn(id)
		if queued != nil || queueErr != nil || ctx.Err() != nil || err != nil || before == nil ||
			janitorReason(fresh, cutoff) != "" || fresh.Status != t.Status ||
			fresh.GitDir() != t.GitDir() || fresh.UpdatedAt != t.UpdatedAt {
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

// JanitorMissing repairs only the record. Never invoke removal if a checkout
// reappears between the disk scan and the exclusive branch reservation.
func (o *Orchestrator) JanitorMissing(ctx context.Context, candidate model.Thread) (bool, error) {
	root := o.workerWorktreeRoot(candidate.ProjectID)
	if root == "" || !validProjectComponent(candidate.ID) || candidate.GitDir() != filepath.Join(root, candidate.ID) {
		return false, nil
	}
	t, p, release, err := o.reserveBranch(ctx, candidate.ID, false, true)
	if err != nil {
		return false, ctx.Err()
	}
	defer release()
	if t.Status != "resolved" || t.IsRunning || t.LandingHead != "" || t.ProjectID != candidate.ProjectID ||
		t.GitDir() != candidate.GitDir() || t.UpdatedAt != candidate.UpdatedAt || !worktree.CheckoutAbsent(threadRepoPath(p, *t), t.GitDir(), t.BranchName) {
		return false, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, err := os.Lstat(t.GitDir()); !errors.Is(err, os.ErrNotExist) || o.hygieneBusyLocked(t.ProjectID, t.ID, true) || ctx.Err() != nil {
		return false, ctx.Err()
	}
	return o.store.MarkMissingWorktreeCleaned(*t)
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
