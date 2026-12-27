package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

// CancelExpectation identifies active work by its submitted message or queue item.
type CancelExpectation struct {
	MessageID string `json:"message_id,omitempty"`
	QueueID   string `json:"queue_id,omitempty"`
}

// CancelThread requests interruption and pauses automatic queue replay.
// The running transcript is finalized by the turn goroutine. All supplied
// expectations must match the active turn before changing scheduler state.
func (o *Orchestrator) CancelThread(ctx context.Context, threadID string, expected ...CancelExpectation) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	thread, err := o.requireThreadLocked(threadID)
	if errors.Is(err, ErrThreadNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	state := o.threads[threadID]
	if state == nil || state.active == nil {
		return false, nil
	}
	turn := state.active
	for _, want := range expected {
		if turn.finished || (want.MessageID == "" && want.QueueID == "") {
			return false, nil
		}
		// A native steer can leave one turn with combined inputs from
		// multiple callers. A single queue item cannot own that turn.
		if want.QueueID != "" && (len(turn.input.queueIDs) != 1 || turn.input.queueIDs[0] != want.QueueID) {
			return false, nil
		}
		if want.MessageID != "" && turn.userMessageID != want.MessageID &&
			(turn.live == nil || turn.live.ID != want.MessageID) {
			return false, nil
		}
	}
	if len(expected) != 0 && !turn.recorded && len(turn.input.queueIDs) == 1 && turn.input.requestID == "" {
		// The runner has reserved our queued input but has not claimed it.
		// Remove it now so releasing the reservation cannot replay it.
		if _, err := o.store.DeleteQueuedTurn(threadID, turn.input.queueIDs[0]); err != nil {
			return false, err
		}
	}
	if turn.live != nil && turn.live.Role == model.RoleHandoff {
		// Stopping a private summary must not answer any pending peers.
		err = o.cancelLocked(state, "stop")
		return err == nil, err
	}
	hidden := len(state.steers)
	err = errors.Join(o.cancelLocked(state, "stop"), o.failPausedPeerRequestsLocked(threadID))
	if len(state.steers) != hidden {
		o.publishQueueLocked(thread)
	}
	return err == nil, err
}

func (o *Orchestrator) cancelLocked(state *threadState, reason string) error {
	turn := state.active
	if reason != "steer" && turn != nil && turn.deferredMessageID != "" {
		if err := o.store.SettleDeferredWorkerReport(turn.deferredMessageID, false); err != nil {
			return err
		}
		turn.deferredMessageID = ""
	}
	if reason != "steer" {
		state.paused = true
		if turn == nil || turn.native == nil {
			state.steers = nil
		}
	}
	if turn != nil && (turn.detached == nil || !turn.finished) {
		// A Stop or lifecycle operation can supersede an earlier Steer.
		if turn.reason == "" || reason != "steer" && turn.reason != "guardrail" {
			turn.reason = reason
		}
		o.tokens.Revoke(turn.token)
		defer turn.cancel()
		if d := turn.detached; d != nil {
			persistErr := o.saveDetachedStateLocked(turn, state.steers)
			logTurnError(d.record.ThreadID, "persist detached interruption", persistErr)
			if d.record.BridgeID != "" {
				return errors.Join(persistErr, o.bridgeControlLocked(d, "stop", "", "", turn.reason))
			}
			if d.started {
				stopErr := d.files.Stop(turn.reason)
				logTurnError(d.record.ThreadID, "send detached stop", stopErr)
				if stopErr == nil {
					return nil
				}
			}
			return persistErr
		}
		if turn.reason != "shutdown" && turn.input.origin != nil && turn.live != nil {
			next := model.DetachedContinuation{ThreadID: turn.live.ThreadID}
			if turn.reason == "steer" {
				next.Steers = state.steers
				next.Prefix = interruptedContext(turn.input, turn.live)
			}
			return o.store.UpdateMessage(turn.live.ID, model.MessagePatch{ChannelInterruption: &next})
		}
	}
	return nil
}

func (o *Orchestrator) ResolveThread(ctx context.Context, threadID, summary string) (*model.Thread, error) {
	thread, _, err := o.ResolveThreadWithCleanup(ctx, threadID, summary, false)
	return thread, err
}

func canDismissOnUserResolve(req *model.ThreadRequest) bool {
	return req != nil && req.Approval == nil && (req.Status == "pending" || req.Status == "answering")
}

// ResolveUserThread is the explicit HTTP action. A Coordinator must instead
// supply the exact request ID. Both paths revalidate it in the write transaction.
func (o *Orchestrator) ResolveUserThread(ctx context.Context, threadID string, cleanup bool) (*model.Thread, *model.WorktreeCleanup, error) {
	thread, err := o.store.GetThread(threadID)
	if err != nil || thread == nil {
		return nil, nil, err
	}
	if thread.Role == "worker" && !thread.IsDefault && canDismissOnUserResolve(thread.PendingRequest) {
		return o.resolveStaleWorker(ctx, threadID, "", model.ThreadPatch{DismissRequestID: thread.PendingRequest.ID, DismissByUser: true}, cleanup)
	}
	return o.ResolveThreadWithCleanup(ctx, threadID, "", cleanup)
}

func (o *Orchestrator) ResolveThreadWithCleanup(ctx context.Context, threadID, summary string, cleanup bool) (*model.Thread, *model.WorktreeCleanup, error) {
	thread, release, err := o.beginLifecycle(ctx, threadID, "resolve")
	if err != nil || thread == nil {
		return nil, nil, err
	}
	resolved, err := o.updateSettledThread(threadID, "resolve", summary)
	defer release(err == nil && resolved != nil)
	if err != nil || !cleanup {
		return resolved, nil, err
	}
	return o.cleanupResolvedWorker(resolved)
}

// The caller holds the thread's lifecycle reservation through Git cleanup.
func (o *Orchestrator) cleanupResolvedWorker(resolved *model.Thread) (*model.Thread, *model.WorktreeCleanup, error) {
	if resolved == nil || resolved.WorkspaceMode != "worktree" {
		return resolved, nil, nil
	}
	project, err := o.store.GetProject(resolved.ProjectID)
	if err != nil || project == nil {
		return resolved, nil, err
	}
	outcome := o.cleanupWorkerCheckout(project, *resolved)
	if outcome.Removed && !resolved.WorktreeCleaned {
		updated, err := o.store.UpdateThread(resolved.ID, model.ThreadPatch{WorktreeCleaned: &outcome.Removed})
		if err != nil {
			return resolved, &outcome, err
		}
		if updated != nil {
			o.publishThread(updated)
			resolved = updated
		}
	}
	return resolved, &outcome, nil
}

func (o *Orchestrator) ResetThreadSession(ctx context.Context, threadID string) (*model.Thread, error) {
	return o.settleThread(ctx, threadID, "reset", "")
}

func (o *Orchestrator) settleThread(ctx context.Context, threadID, reason, summary string) (*model.Thread, error) {
	thread, release, err := o.beginLifecycle(ctx, threadID, reason)
	if err != nil || thread == nil {
		return nil, err
	}
	if thread.WorktreeCleaned {
		release(false)
		return nil, ErrWorktreeCleaned
	}
	updated, err := o.updateSettledThread(threadID, reason, summary)
	release(err == nil && updated != nil)
	return updated, err
}

func (o *Orchestrator) updateSettledThread(threadID, reason, summary string) (*model.Thread, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.updateSettledThreadLocked(threadID, reason, summary)
}

// A stale handoff must not drain queued assignments between dismissal and
// resolution. Keep the scheduler locked and commit both changes together.
func (o *Orchestrator) resolveStaleWorker(ctx context.Context, threadID, summary string, patch model.ThreadPatch, cleanup bool) (*model.Thread, *model.WorktreeCleanup, error) {
	o.mu.Lock()
	resolved, err := o.resolveStaleWorkerLocked(ctx, threadID, summary, patch)
	if err != nil || resolved == nil || !cleanup || resolved.WorkspaceMode != "worktree" {
		o.mu.Unlock()
		return resolved, nil, err
	}
	// Reserve before unlocking so a reopen or new turn cannot race cleanup.
	release := o.reserveLifecycleLocked(resolved, o.stateLocked(threadID), "resolve")
	o.mu.Unlock()
	defer release(true)
	return o.cleanupResolvedWorker(resolved)
}

func (o *Orchestrator) resolveStaleWorkerLocked(ctx context.Context, threadID, summary string, patch model.ThreadPatch) (*model.Thread, error) {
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
	if err := o.branchSubmissionError(thread); err != nil {
		return nil, err
	}
	if err := o.workerAssignmentErrorLocked(thread, patch.DismissCoordinatorID); err != nil {
		return nil, err
	}
	if !o.idleWorkerLocked(thread) {
		return nil, ErrOpenRequest
	}
	updated, err := o.settleWithPatchLocked(threadID, "resolve", summary, patch)
	if err == nil && updated != nil && patch.DismissByUser {
		o.publishQueueLocked(updated)
	}
	return updated, err
}

func (o *Orchestrator) idleWorkerLocked(thread *model.Thread) bool {
	state := o.threads[thread.ID]
	_, waiting := o.bridgeWaiting[thread.ID]
	return thread.Role == "worker" && !thread.IsDefault && !waiting && !o.serverOwned[thread.ID] &&
		(thread.Status == "idle" || thread.Status == "done" || thread.Status == "waiting_user" || thread.Status == "error") &&
		(state == nil || (state.active == nil && state.settling == nil && !state.branchAction))
}

func (o *Orchestrator) updateSettledThreadLocked(threadID, reason, summary string) (*model.Thread, error) {
	return o.settleWithPatchLocked(threadID, reason, summary, model.ThreadPatch{})
}

func (o *Orchestrator) settleWithPatchLocked(threadID, reason, summary string, patch model.ThreadPatch) (*model.Thread, error) {
	// Housekeeping revalidates the worker and reads the watermark inside
	// the same project-scoped write transaction, without loading a transcript.
	if patch.Hygiene != nil {
		return o.finishResolveLocked(threadID, summary, patch, "")
	}
	thread, err := o.requireThreadLocked(threadID)
	if err != nil {
		return nil, err
	}
	status, session := "idle", ""
	if thread.PendingRequest.NeedsUserInput() {
		status = "waiting_user"
	}
	patch.Status, patch.RemoteSessionID = &status, &session
	if reason == "reset" {
		last, err := o.store.ListMessages(threadID, 1)
		if err != nil {
			return nil, err
		}
		if len(last) > 0 {
			patch.HistoryAfter = &last[0].ID
		}
		patch.RuntimeNotice = new(*model.RuntimeNotice)
		zero := 0
		patch.ContextTokens = &zero
	}
	if reason == "resolve" {
		if thread.Role == "coordinator" {
			if err := o.checkCoordinatorLifecycleLocked(thread); err != nil {
				return nil, err
			}
		}
		// Persist both the watermark and unread count with the resolved status.
		messages, err := o.store.ListMessages(threadID, 1)
		if err != nil {
			return nil, err
		}
		lastRead := ""
		if len(messages) > 0 {
			lastRead = messages[len(messages)-1].ID
		}
		return o.finishResolveLocked(threadID, summary, patch, lastRead)
	}
	return o.writeSettlementLocked(threadID, patch)
}

func (o *Orchestrator) finishResolveLocked(threadID, summary string, patch model.ThreadPatch, lastRead string) (*model.Thread, error) {
	status, unread := "resolved", 0
	patch.Status, patch.RemoteSessionID = &status, nil
	if summary = truncate(strings.TrimSpace(summary), 250); summary != "" {
		patch.LastSummary = &summary
	}
	patch.LastReadMessageID, patch.UnreadCount = &lastRead, &unread
	updated, err := o.writeSettlementLocked(threadID, patch)
	if err == nil && updated != nil {
		// Resolution can close a stale blocker without another worker turn.
		// The store ignores candidates already settled by their last turn.
		status := "done"
		if patch.DismissRequestID != "" {
			status = "cancelled"
		}
		o.finishComparisonLocked(*updated, status)
	}
	return updated, err
}

func (o *Orchestrator) writeSettlementLocked(threadID string, patch model.ThreadPatch) (*model.Thread, error) {
	updated, err := o.store.UpdateThread(threadID, patch)
	if err == nil && updated != nil {
		o.clearLifecyclePauseLocked(updated)
		o.publishThread(updated)
	}
	return updated, err
}

// Reset and reopen leave queued work paused until a new submission.
// Resolution can prune idle state even if the durable queue is nonempty.
func (o *Orchestrator) clearLifecyclePauseLocked(thread *model.Thread) {
	s := o.threads[thread.ID]
	if s == nil {
		if thread.Status == "resolved" {
			return
		}
		// Reopening may follow a resolution that pruned the old state.
		s = o.stateLocked(thread.ID)
	}
	s.snapshotSessionID, s.snapshotSectionHashes = "", nil
	s.paused = s.guardIncident != ""
	o.pauseForIncidentLocked(s, thread)
	if !s.paused && thread.Status != "resolved" {
		queued, err := o.store.ListQueuedTurns(thread.ID)
		s.paused = err != nil || len(queued) > 0
	}
	o.pruneLocked(thread.ID, s)
}

func (o *Orchestrator) ReopenThread(ctx context.Context, threadID string) (*model.Thread, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	thread, err := o.requireThreadLocked(threadID)
	if errors.Is(err, ErrThreadNotFound) {
		return nil, nil
	}
	if err != nil || thread.IsDefault {
		return thread, err
	}
	if thread.WorktreeCleaned {
		return nil, ErrWorktreeCleaned
	}
	if state := o.threads[threadID]; state != nil && (state.active != nil || state.settling != nil) {
		return thread, nil
	}
	status := "idle"
	if thread.PendingRequest.NeedsUserInput() {
		status = "waiting_user"
	}
	updated, err := o.store.UpdateThread(threadID, model.ThreadPatch{Status: &status})
	if err == nil && updated != nil {
		if thread.Status == "resolved" {
			o.clearLifecyclePauseLocked(updated)
		}
		o.publishThread(updated)
	}
	return updated, err
}

func (o *Orchestrator) beginLifecycle(ctx context.Context, threadID, reason string) (*model.Thread, func(bool), error) {
	for {
		o.mu.Lock()
		if o.closed {
			o.mu.Unlock()
			return nil, nil, ErrClosed
		}
		thread, err := o.requireThreadLocked(threadID)
		if errors.Is(err, ErrThreadNotFound) {
			o.mu.Unlock()
			return nil, nil, nil
		}
		if err != nil || (thread.IsDefault && (reason == "resolve" || reason == "delete")) {
			o.mu.Unlock()
			return nil, nil, err
		}
		if thread.ChannelMain && reason == "delete" {
			o.mu.Unlock()
			return nil, nil, model.ErrCoordinatorInUse
		}
		if thread.Role == "coordinator" && (reason == "resolve" || reason == "delete") {
			if err := o.checkCoordinatorLifecycleLocked(thread); err != nil {
				o.mu.Unlock()
				return nil, nil, err
			}
		}
		if reason == "resolve" && thread.PendingRequest != nil {
			o.mu.Unlock()
			return nil, nil, ErrOpenRequest
		}
		state := o.stateLocked(threadID)
		if state.settling != nil {
			settled := state.settling
			o.mu.Unlock()
			if err := waitFor(ctx, settled); err != nil {
				return nil, nil, err
			}
			continue
		}
		release := o.reserveLifecycleLocked(thread, state, reason)
		active := state.active
		hidden := len(state.steers)
		o.cancelLocked(state, reason)
		if len(state.steers) != hidden && !state.deleting {
			o.publishQueueLocked(thread)
		}
		o.mu.Unlock()
		if active != nil {
			err := waitFor(ctx, active.done)
			if err == nil && active.detachedParked {
				err = ErrClosed
			}
			if err == nil && reason != "delete" {
				err = active.finalErr
			}
			if err != nil {
				release(false)
				return nil, nil, err
			}
		}
		return thread, release, nil
	}
}

func (o *Orchestrator) reserveLifecycleLocked(thread *model.Thread, state *threadState, reason string) func(bool) {
	threadID := thread.ID
	state.settling = make(chan struct{})
	state.deleting = reason == "delete"
	wasPaused := state.paused
	interrupted := state.active != nil
	return func(committed bool) {
		o.mu.Lock()
		defer o.mu.Unlock()
		state.deleting = false
		close(state.settling)
		state.settling = nil
		if !committed {
			// Preserve Stop semantics even if the interrupted turn finished
			// before cancellation or a failed final write reached us.
			state.paused = interrupted || state.active != nil || wasPaused || state.guardIncident != ""
			o.pauseForIncidentLocked(state, thread)
		}
		// A report may arrive during reset or prevent resolution/deletion.
		// Reset clears a prior turn or Stop pause only with an empty queue.
		// A paused queue blocks both reports and duplicate channel replay.
		if thread.Role == "coordinator" && ((reason == "reset" && committed) || (reason != "reset" && !committed)) {
			logTurnError(thread.ID, "deliver reports after Coordinator lifecycle change", o.deliverCoordinatorReportLocked(thread.ID, false))
		}
		o.pruneLocked(threadID, state)
	}
}

// ResolveDone resolves eligible idle workers while holding the scheduling lock.
func (o *Orchestrator) ResolveDone(projectID string) ([]model.Thread, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	project, err := o.availableProjectLocked(projectID)
	if err != nil {
		return nil, err
	}
	threads, err := o.store.ListThreads(projectID)
	if err != nil {
		return nil, err
	}
	resolved := []model.Thread{}
	for _, thread := range threads {
		state := o.threads[thread.ID]
		if thread.Role != "worker" || thread.Status != "done" || thread.PendingRequest != nil ||
			(state != nil && (state.active != nil || state.settling != nil)) {
			continue
		}
		if reviewable(&thread) && !thread.WorktreeCleaned {
			if o.branchWorktrees == nil {
				continue
			}
			ahead, err := o.branchWorktrees.BranchCommitsAhead(reviewRepository(project, &thread), thread.BranchName, thread.BaseBranch)
			if err != nil || ahead {
				continue
			}
		}
		updated, err := o.updateSettledThreadLocked(thread.ID, "resolve", "")
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, *updated)
	}
	return resolved, nil
}

func (o *Orchestrator) DismissRequest(ctx context.Context, threadID, requestID string) (*model.Thread, error) {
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
	if thread.Role == "worker" && !o.idleWorkerLocked(thread) {
		return nil, model.ErrRequestUnavailable
	}
	state := o.stateLocked(threadID)
	defer o.pruneLocked(threadID, state)
	status := "idle"
	if state.active != nil {
		status = "running"
	}
	updated, err := o.store.FinishPendingRequest(thread.ID, requestID, "dismissed", status, "")
	if err != nil {
		return nil, err
	}
	o.publishDismissedChoice(thread.PendingRequest, "")
	updated.IsRunning = state.active != nil
	o.publishThread(updated)
	if state.active == nil && !state.paused && state.settling == nil {
		started, err := o.startNextLocked(updated, state, nil)
		logTurnError(threadID, "resume queue after request dismissal", err)
		if started {
			if fresh, getErr := o.store.GetThread(threadID); getErr == nil && fresh != nil {
				updated = fresh
			}
			updated.IsRunning = state.active != nil
			if updated.IsRunning {
				updated.Status = "running"
			}
		}
	}
	// An active or newly resumed turn will settle the candidate on exit.
	if _, waiting := o.bridgeWaiting[threadID]; state.active == nil && !waiting {
		o.finishComparisonLocked(*updated, "cancelled")
	}
	return updated, nil
}

func (o *Orchestrator) DeleteThreadAndCleanup(ctx context.Context, threadID string) (deleted bool, err error) {
	thread, release, err := o.beginLifecycle(ctx, threadID, "delete")
	if err != nil || thread == nil {
		return false, err
	}
	defer func() { release(deleted) }()
	if thread.Role == "coordinator" {
		o.mu.Lock()
		defer o.mu.Unlock()
		if err := o.checkCoordinatorLifecycleLocked(thread); err != nil {
			return false, err
		}
		deleted, err = o.deleteThreadRecordLocked(*thread)
		if !deleted || err != nil {
			return deleted, err
		}
		return true, removeDataDir(o.dirs.CtxDir, thread.ID)
	}
	project, err := o.store.GetProject(thread.ProjectID)
	if err != nil {
		return false, err
	}
	if err := o.cleanupThread(project, *thread); err != nil {
		return false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.deleteThreadRecordLocked(*thread)
}

// The database checks durable requests and exchanges. A worker can also have
// reserved its first turn before persisting its running status.
func (o *Orchestrator) checkCoordinatorLifecycleLocked(thread *model.Thread) error {
	if err := o.store.CheckCoordinatorLifecycle(thread.ID); err != nil {
		return err
	}
	for id, state := range o.threads {
		if id == thread.ID || state.active == nil {
			continue
		}
		worker, err := o.store.GetThread(id)
		if err != nil {
			return err
		}
		if worker != nil && worker.ProjectID == thread.ProjectID && worker.ParentThreadID != nil && *worker.ParentThreadID == thread.ID {
			return model.ErrCoordinatorInUse
		}
	}
	return nil
}

func (o *Orchestrator) deleteThreadRecordLocked(thread model.Thread) (bool, error) {
	// The candidate row cascades with the thread. Only test for completion
	// after the delete commits, using the group ID saved before the cascade.
	group, err := o.workerComparison(thread)
	if err != nil {
		return false, err
	}
	deleted, err := o.store.DeleteThread(thread.ID)
	if deleted {
		o.forgetReview(thread.ID)
		o.forgetThreadGuardsLocked(thread)
		if state := o.threads[thread.ID]; state != nil {
			state.paused = false
			o.pruneLocked(thread.ID, state)
		}
		o.bus.Publish("thread.deleted", map[string]any{"project_id": thread.ProjectID, "thread_id": thread.ID})
		if group != nil && group.Status == "running" {
			logTurnError(thread.ID, "settle comparison after deletion", o.settleComparisonLocked(group.ID, "", ""))
		}
	}
	return deleted, err
}

func (o *Orchestrator) DeleteProject(ctx context.Context, projectID string) (bool, error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return false, ErrClosed
	}
	project, err := o.store.GetProject(projectID)
	if err != nil || project == nil || o.deletingProjects[projectID] {
		o.mu.Unlock()
		return false, err
	}
	threads, err := o.store.ListThreads(projectID)
	if err != nil {
		o.mu.Unlock()
		return false, err
	}
	// ListThreads intentionally hides private threads. The schedule owns
	// its context directory even while allocation is still settling.
	if store, ok := o.store.(model.ScheduleStore); ok {
		schedules, err := store.Schedules(projectID)
		if err != nil {
			o.mu.Unlock()
			return false, err
		}
		for _, schedule := range schedules {
			threads = append(threads, model.Thread{ID: "thr_heartbeat_" + schedule.ID, ProjectID: projectID})
		}
	}
	o.deletingProjects[projectID] = true
	var done []<-chan struct{}
	for _, thread := range threads {
		state := o.threads[thread.ID]
		if state == nil {
			continue
		}
		if state.settling != nil {
			done = append(done, state.settling)
		}
		if state.active != nil {
			done = append(done, state.active.done)
			o.cancelLocked(state, "delete")
		}
	}
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.deletingProjects, projectID)
		o.mu.Unlock()
	}()
	for _, ch := range done {
		if err := waitFor(ctx, ch); err != nil {
			return false, err
		}
	}
	o.mu.Lock()
	closed := o.closed
	o.mu.Unlock()
	if closed {
		return false, ErrClosed
	}
	for _, thread := range threads {
		if model.IsHeartbeatThread(thread.ID) {
			if err := removeDataDir(o.dirs.CtxDir, thread.ID); err != nil {
				return false, err
			}
			continue
		}
		current, err := o.store.GetThread(thread.ID)
		if err != nil {
			return false, err
		}
		// A thread deletion already under way may have finished while we waited.
		if current == nil {
			continue
		}
		if current.WorkspaceMode == "worktree" && !current.WorktreeCleaned {
			outcome := o.cleanupWorkerCheckout(project, *current)
			if !outcome.Removed {
				return false, fmt.Errorf("%w: %s", ErrWorktreeRetained, outcome.Reason)
			}
			// Keep transcripts until the entire project deletion succeeds.
			status := "resolved"
			updated, err := o.store.UpdateThread(current.ID, model.ThreadPatch{
				Status: &status, WorktreeCleaned: &outcome.Removed,
			})
			if err != nil {
				return false, err
			}
			if updated != nil {
				o.publishThread(updated)
			}
		}
		if err := removeDataDir(o.dirs.CtxDir, current.ID); err != nil {
			return false, err
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	deleted, err := o.store.DeleteProject(projectID)
	if !deleted {
		return false, err
	}
	delete(o.guards.projects, projectID)
	for key, i := range o.guards.open {
		if i.ProjectID == projectID {
			delete(o.guards.open, key)
		}
	}
	o.guards.status.Recent = slices.DeleteFunc(o.guards.status.Recent, func(i model.GuardIncident) bool { return i.ProjectID == projectID })
	o.updateCoverageLocked()
	for _, thread := range threads {
		delete(o.threads, thread.ID)
	}
	cleanupErr := errors.Join(
		removeDataDir(o.dirs.UploadsDir, projectID),
		removeDataDir(o.dirs.LibraryDir, projectID),
		removeDataDir(o.dirs.NotesDir, projectID),
		removeDataDir(o.dirs.MemoryDir, projectID),
	)
	cleanupErr = errors.Join(cleanupErr, o.recoverPeerDeliveriesLocked())
	o.bus.Publish("project.deleted", map[string]any{"project_id": projectID})
	return true, errors.Join(err, cleanupErr)
}

func (o *Orchestrator) cleanupThread(project *model.Project, thread model.Thread) error {
	if project != nil && thread.WorkspaceMode == "worktree" {
		outcome := o.cleanupWorkerCheckout(project, thread)
		if !outcome.Removed {
			return fmt.Errorf("%w: %s", ErrWorktreeRetained, outcome.Reason)
		}
	}
	return removeDataDir(o.dirs.CtxDir, thread.ID)
}

func removeDataDir(rootDir, component string) error {
	if rootDir == "" {
		return nil
	}
	if !filepath.IsLocal(component) || filepath.Base(component) != component || component == "." {
		return fmt.Errorf("invalid data directory name %q", component)
	}
	root, err := os.OpenRoot(rootDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(component)
}
