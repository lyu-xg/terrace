package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/model"
)

// UserMessageOptions configures a direct, queued, or steered user message submission.
type UserMessageOptions struct {
	SSOSubject  string `json:"-"`
	Prompt      string
	AuthorLabel string
	Attachments []model.Attachment
	Driver      string
	Model       string
	Effort      *string
	Mode        string
	RequestID   *string
	ReplyTo     *model.ReplyRef
}

func (o *Orchestrator) SubmitUserMessage(ctx context.Context, threadID, prompt, authorLabel string, attachments []model.Attachment, driver, driverModel, mode string, requestID ...string) (map[string]any, error) {
	opts := UserMessageOptions{
		Prompt:      prompt,
		AuthorLabel: authorLabel,
		Attachments: attachments,
		Driver:      driver,
		Model:       driverModel,
		Mode:        mode,
	}
	if len(requestID) > 0 {
		id := requestID[0]
		opts.RequestID = &id
	}
	return o.SubmitUserMessageWithOptions(ctx, threadID, opts)
}

func (o *Orchestrator) SubmitUserMessageWithOptions(ctx context.Context, threadID string, opts UserMessageOptions) (map[string]any, error) {
	authorLabel := opts.AuthorLabel
	if authorLabel == "" {
		authorLabel = "You"
	}
	input := turnInput{
		direct:      true,
		cause:       model.NewRoutingCause(),
		prompt:      opts.Prompt,
		senderRole:  "user",
		authorLabel: authorLabel,
		attachments: slices.Clone(opts.Attachments),
		replyTo:     opts.ReplyTo.Clone(),
		driver:      opts.Driver,
		model:       opts.Model,
	}
	if opts.SSOSubject != "" {
		input.cause.Principal = &identity.Principal{SenderID: opts.SSOSubject}
	}
	if opts.Effort != nil {
		input.effort = strings.ToLower(strings.TrimSpace(*opts.Effort))
		input.effortSet = true
	}
	if opts.RequestID != nil {
		input.requestID, input.requestExplicit = *opts.RequestID, true
	}
	return o.submit(ctx, threadID, input, opts.Mode)
}

func (o *Orchestrator) submit(ctx context.Context, threadID string, input turnInput, mode string) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch mode {
	case "", "auto", "queue", "steer":
	default:
		return nil, ErrInvalidMode
	}
	o.mu.Lock()
	thread, err := o.requireThreadLocked(threadID)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && o.closed {
		err = ErrClosed
	}
	if err == nil {
		err = o.workerAssignmentErrorLocked(thread, input.assignmentCoordinatorID)
	}
	if err == nil && o.driverDisabled(cmp.Or(input.driver, thread.Driver)) {
		err = ErrDriverUnavailable
	}
	if err == nil && thread.WorktreeCleaned {
		err = ErrWorktreeCleaned
	}
	if err == nil && thread.Status == "resolved" {
		err = o.requireThreadRepo(*thread)
	}
	if err != nil {
		o.mu.Unlock()
		return nil, err
	}
	if err := o.branchSubmissionError(thread); err != nil {
		o.mu.Unlock()
		return nil, err
	}
	policy, err := o.executionPolicy(*thread, input.origin)
	if err != nil {
		o.mu.Unlock()
		return nil, err
	}
	if thread.BridgeID != "" || policy.RequiresBridge() {
		b, e := o.executionBridge(*thread, policy)
		if e != nil {
			o.mu.Unlock()
			return nil, e
		}
		driver, name, effort := thread.Driver, thread.Model, thread.Effort
		if input.driver != "" {
			driver, name = input.driver, input.model
		} else if input.model != "" {
			name = input.model
		}
		if input.effortSet {
			effort = input.effort
		} else if driver != thread.Driver || name != thread.Model {
			effort = ""
		}
		if b == nil || !o.bridgeCapabilities(b).Supports(driver, name, effort) {
			o.mu.Unlock()
			return nil, ErrBridgeRuntime
		}
	}
	if input.effortSet {
		targetDriver := thread.Driver
		targetModel := thread.Model
		if input.driver != "" {
			targetDriver = input.driver
			targetModel = input.model
		} else if input.model != "" {
			targetModel = input.model
		}
		if !o.validThreadEffort(thread.ID, targetDriver, targetModel, input.effort) {
			o.mu.Unlock()
			return nil, ErrInvalidEffort
		}
	}
	if input.scheduledKind() == model.ScheduledBrief && (!thread.IsSVP() || thread.PendingRequest != nil || thread.Status != "idle") {
		o.mu.Unlock()
		return nil, model.ErrRequestUnavailable
	}
	request := thread.PendingRequest
	supersede := isChoiceReply(request, input)
	if supersede && input.requestID == request.ID {
		input.requestID = ""
	}
	directReply := request.NeedsUserInput() && request.Choice == nil || (thread.Role == "worker" && request.PendingCoordinatorHandoff())
	answer := !input.origin.FromChat() && input.senderRole == "user" && directReply && request.Approval == nil && thread.Status != "resolved" &&
		(!input.requestExplicit || input.requestID == request.ID)
	// A reply via the parent usually has a new routing cause. Claim the
	// exact handoff once, before considering native steer or ordinary FIFO.
	if input.senderRole == "coordinator" && request != nil && request.Status == "pending" &&
		request.Approval == nil && thread.Status != "resolved" {
		answer = input.requestID == request.ID || (input.requestID == "" &&
			request.Owner == "coordinator" && input.cause.SameCause(request.Cause))
	}
	if input.senderRole == "coordinator" && input.forwardedIntent != nil && *input.forwardedIntent &&
		input.requestID == "" && request != nil && !answer && request.Approval == nil {
		o.mu.Unlock()
		return nil, errors.New("to forward a reply, use the pending request_id from list_worker_threads")
	}
	if input.requestID != "" && !answer {
		o.mu.Unlock()
		return nil, model.ErrRequestUnavailable
	}
	if !answer && input.senderRole == "coordinator" && request != nil && request.Status == "pending" && request.Owner == "sibling" && input.cause.SameCause(request.Cause) {
		input.dependencyID = request.ID
	}
	if answer && input.cause.IsExternal() && !input.cause.SameCause(request.Cause) {
		// An external assignment cannot adopt an unrelated worker handoff's authority.
		o.mu.Unlock()
		return nil, errExternalRestricted
	}
	if answer && input.cause.SuppressesAutoApproval() && !request.Cause.SuppressesAutoApproval() {
		// Claiming a handoff restores its original cause, including on replay.
		// Never let a restricted assignment claim a more privileged request.
		o.mu.Unlock()
		return nil, model.ErrRequestUnavailable
	}
	if answer {
		input.cause, input.origin = request.Cause.WithPrincipalFrom(input.cause), request.ChannelOrigin.Inherit()
	} else if input.senderRole == "user" && thread.Role == "coordinator" {
		input.cause = input.cause.AtSender(thread.ID)
	}
	if mode == "steer" && !answer {
		o.mu.Unlock()
		return o.submitSteer(ctx, threadID, "", input, false)
	}
	blockingRequest := request.NeedsUserInput() && !supersede || (request != nil && request.Status == "answering") || workerHandoffPending(thread)
	if (mode == "" || mode == "auto") && (thread.Role == "coordinator" || thread.Role == "worker") && !blockingRequest {
		if existing := o.threads[threadID]; existing != nil && existing.active != nil {
			queue := false
			if thread.Role == "coordinator" {
				queue, err = o.queueWhileRunning(thread)
				if err != nil {
					o.mu.Unlock()
					return nil, err
				}
			}
			if !queue {
				if steerWaitLocked(existing) == nil {
					// stageSteer releases o.mu before returning, avoiding any unlock/relock race.
					return o.stageSteer(ctx, thread, existing, "", input)
				}
				o.mu.Unlock()
				return o.submitSteer(ctx, threadID, "", input, true)
			}
		}
	}
	defer o.mu.Unlock()
	state := o.stateLocked(threadID)
	defer o.pruneLocked(threadID, state)
	// Choice replies use a durable queue write too, but never claim the
	// worker handoff or copy its blocker prompt.
	if answer || supersede {
		if input.direct && state.active == nil && state.settling == nil {
			if err := o.guardAdmissionLocked(thread, state, input, nil); err != nil {
				return nil, err
			}
		}
		if state.settling != nil {
			return nil, ErrOpenRequest
		}
		if answer {
			input.requestID, input.notify = request.ID, request.NotifyCoordinator || input.senderRole == "coordinator"
		}
		item, err := o.enqueueLocked(thread, input, "queue")
		if err != nil {
			return nil, err
		}
		state.unpauseLocked()
		fresh, err := o.store.GetThread(threadID)
		if err != nil {
			logTurnError(threadID, "reload persisted handoff reply", err)
			return o.turnResultLocked(thread, "queued", item, true), nil
		}
		fresh.IsRunning = state.active != nil
		o.publishThread(fresh)
		if state.active == nil && state.settling == nil {
			if input.direct {
				state.freshWebID = item.ID
			}
			started, err := o.startNextLocked(fresh, state, nil)
			state.freshWebID = ""
			if err != nil {
				logTurnError(threadID, "start persisted handoff reply", err)
			} else if started {
				return o.turnResultLocked(fresh, "started", nil, false), nil
			}
		}
		return o.turnResultLocked(fresh, "queued", item, true), nil
	}
	if state.active == nil && state.settling == nil && !request.NeedsUserInput() &&
		(request == nil || request.Status != "answering") {
		var queued *model.QueuedTurn
		if input.assignmentCoordinatorID != "" {
			queued, err = o.enqueueLocked(thread, input, "queue")
			if err != nil {
				return nil, err
			}
			input.queueIDs = []string{queued.ID}
		}
		state.unpauseLocked()
		if err := o.startLocked(thread, state, input); err != nil {
			o.pruneLocked(threadID, state)
			if queued != nil {
				return o.assignmentStartFailureLocked(thread, queued, err), nil
			}
			return nil, err
		}
		return o.turnResultLocked(thread, "started", nil, false), nil
	}
	item, err := o.enqueueLocked(thread, input, "queue")
	if err != nil {
		return nil, err
	}
	return o.turnResultLocked(thread, "queued", item, true), nil
}

func (o *Orchestrator) ListQueuePublic(threadID string) ([]model.PublicQueuedTurn, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.listQueueLocked(threadID)
}

func (o *Orchestrator) listQueueLocked(threadID string) ([]model.PublicQueuedTurn, error) {
	items, err := o.store.ListQueuedTurns(threadID)
	if err != nil {
		return nil, err
	}
	state := o.threads[threadID]
	queue := make([]model.PublicQueuedTurn, 0, len(items))
	for _, item := range items {
		if !strings.HasPrefix(item.SenderRole, "remote_peer_") && !queueReserved(state, item.ID) {
			queue = append(queue, publicQueueItem(&item))
		}
	}
	return queue, nil
}

func queueReserved(state *threadState, id string) bool {
	if strings.HasPrefix(id, "stage_") {
		return true
	}
	return state != nil && (slices.Contains(state.admitting, id) || slices.Contains(state.steers, id) ||
		(state.delivered != nil && slices.Contains(state.delivered.queueIDs, id)) ||
		(state.active != nil && (!state.active.recorded && slices.Contains(state.active.input.queueIDs, id) ||
			state.active.detached != nil && state.active.detached.snapshot.NativeID == id)))
}

func publicQueueItem(item *model.QueuedTurn) model.PublicQueuedTurn {
	attachments := item.Attachments
	if attachments == nil {
		attachments = []model.PublicAttachment{}
	}
	return model.PublicQueuedTurn{
		ID: item.ID, Content: item.Content, ReplyTo: item.ReplyTo.Clone(), Attachments: attachments,
		ChannelOrigin: item.ChannelOrigin, AuthorLabel: item.AuthorLabel, SenderRole: item.SenderRole,
		Driver: item.Driver, Model: item.Model, Effort: item.Effort, EffortSet: item.EffortSet,
		Mode: item.Mode, CreatedAt: item.CreatedAt,
		IsRequestReply: item.RequestID != "" || item.ChoiceRequestID != "", ChoiceRequestID: item.ChoiceRequestID,
	}
}

func (o *Orchestrator) publishQueueLocked(thread *model.Thread) []model.PublicQueuedTurn {
	queue, err := o.listQueueLocked(thread.ID)
	if err != nil {
		slog.Error("list thread queue", "thread_id", thread.ID, "error", err)
		return nil
	}
	o.bus.Publish("queue.updated", map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "queue": queue,
	})
	return queue
}

func (o *Orchestrator) turnResultLocked(thread *model.Thread, action string, item *model.QueuedTurn, publish bool) map[string]any {
	var queue []model.PublicQueuedTurn
	if publish {
		queue = o.publishQueueLocked(thread)
	} else {
		queue, _ = o.listQueueLocked(thread.ID)
	}
	result := map[string]any{"ok": true, "thread_id": thread.ID, "action": action, "queue": queue}
	if action == "started" {
		if state := o.threads[thread.ID]; state != nil && state.active != nil {
			if state.active.userMessageID != "" {
				result["user_message_id"] = state.active.userMessageID
			}
			if state.active.userMessage != nil {
				result["user_message"] = cloneMessage(*state.active.userMessage)
			}
			if state.active.live != nil {
				result["assistant_message"] = cloneMessage(*state.active.live)
			}
		}
	}
	if item != nil {
		if action == "steered" {
			result["steer_item"] = publicQueueItem(item)
		} else {
			result["queued_item"] = publicQueueItem(item)
		}
	}
	return result
}

// The assignment and its owner are already committed. Return its queue ID
// and the start failure so the caller can resume that item without resending it.
func (o *Orchestrator) assignmentStartFailureLocked(thread *model.Thread, item *model.QueuedTurn, err error) map[string]any {
	logTurnError(thread.ID, "start persisted worker assignment", err)
	result := o.turnResultLocked(thread, "queued", item, true)
	result["start_error"] = err.Error()
	result["queue_id"] = item.ID
	return result
}

// Check before waiting on a steer or committing an assignment. The serving
// process owns detached supervisors, even when standalone sees no local turn.
func (o *Orchestrator) workerAssignmentErrorLocked(thread *model.Thread, ownerID string) error {
	if ownerID == "" {
		return nil
	}
	if o.serverOwned[thread.ID] {
		return errServerOwnedTurn
	}
	if thread.WorktreeCleaned {
		return ErrWorktreeCleaned
	}
	if state := o.threads[thread.ID]; state != nil && state.settling != nil {
		return errors.New("worker is settling; retry the assignment when it finishes")
	}
	if owner := o.threads[ownerID]; owner != nil && owner.settling != nil {
		return model.ErrCoordinatorInUse
	}
	return nil
}

// A Worker may be waiting on its Coordinator or a sibling. Keep replies on
// the durable request path even if the handoff opened during a steer wait.
func workerHandoffPending(thread *model.Thread) bool {
	req := thread.PendingRequest
	return thread.Role == "worker" && req != nil && req.Status == "pending" && req.Choice == nil
}

func isChoiceReply(request *model.ThreadRequest, input turnInput) bool {
	return request.NeedsUserInput() && request.Choice != nil && input.senderRole == "user" && !input.origin.FromChat()
}

func turnOwnsRequest(turn *activeTurn, req *model.ThreadRequest) bool {
	return turn != nil && turn.live != nil && req != nil && req.SourceMessageID != "" &&
		(req.SourceMessageID == turn.live.ID || turn.requestAnchors[req.ID] == req.SourceMessageID)
}

// A native steer keeps the asking turn alive. Once its choice is closed,
// let the final reply replace the question in the thread summary.
func clearChoiceSignalLocked(state *threadState, req *model.ThreadRequest) {
	if state != nil && state.active != nil {
		turn := state.active
		if turn.signal == "needs_user" && turnOwnsRequest(turn, req) {
			turn.signal = ""
		}
	}
}

func (o *Orchestrator) choiceSupersededLocked(state *threadState, req *model.ThreadRequest) {
	clearChoiceSignalLocked(state, req)
	o.publishDismissedChoice(req, model.ChoiceSuperseded)
}

func (o *Orchestrator) enqueueLocked(thread *model.Thread, input turnInput, mode string) (*model.QueuedTurn, error) {
	ids := make([]string, 0, len(input.attachments))
	for _, attachment := range input.attachments {
		ids = append(ids, attachment.ID)
	}
	state := o.threads[thread.ID]
	var supersedeID string
	if isChoiceReply(thread.PendingRequest, input) {
		supersedeID = thread.PendingRequest.ID
	}
	item, err := o.store.EnqueueQueuedTurn(model.QueuedTurn{
		SupersedeChoiceID: supersedeID,
		ChannelOrigin:     input.origin, Cause: input.cause, AssignmentCoordinatorID: input.assignmentCoordinatorID, Adopt: input.adopt,
		ThreadID: thread.ID, ProjectID: thread.ProjectID, SenderRole: input.senderRole,
		AuthorLabel: input.authorLabel, Content: input.prompt, ReplyTo: input.replyTo.Clone(), AttachmentIDs: ids,
		Driver: input.driver, Model: input.model, Effort: input.effort, EffortSet: input.effortSet,
		Mode: mode, NotifyCoordinatorOnDone: input.notify,
		HiddenContext: input.hiddenContext, RequestID: input.requestID, DependencyID: input.dependencyID, ForwardedUserIntent: input.forwardedIntent,
	})
	// Yield to durable input immediately, even in queue mode. runCompact
	// resumes the queue on the original session after discarding its draft.
	if err == nil && state != nil && state.active != nil && state.active.idleCompact {
		state.active.cancel()
	}
	if err == nil && supersedeID != "" {
		o.choiceSupersededLocked(state, thread.PendingRequest)
		thread.PendingRequest = nil
		if thread.Status == "waiting_user" {
			thread.Status = "idle"
		}
		if mode == "steer" {
			o.publishThreadWithRunningStateLocked(thread)
		}
	}
	if err != nil || input.assignmentCoordinatorID == "" {
		return item, err
	}
	if thread.ParentThreadID == nil || *thread.ParentThreadID != input.assignmentCoordinatorID {
		thread.ParentThreadID = &input.assignmentCoordinatorID
		if state != nil && state.active != nil {
			thread.IsRunning = true
			activity := workerActivity(state.active.live)
			if tool, ok := activity["current_tool"].(string); ok {
				thread.CurrentTool = &tool
			}
			thread.LivePreview, _ = activity["live_preview"].(string)
		}
		o.publishThread(thread)
	}
	// A previous attempt to start delivery may have failed after the assignment
	// committed. The same owner can retry delivery on its next assignment.
	logTurnError(thread.ID, "deliver pending worker reports", o.deliverCoordinatorReportLocked(input.assignmentCoordinatorID, false))
	return item, nil
}

func (o *Orchestrator) queueInput(items []model.QueuedTurn) (turnInput, error) {
	first := items[0]
	input := turnInput{
		origin: first.ChannelOrigin, cause: first.Cause, senderRole: first.SenderRole, authorLabel: first.AuthorLabel,
		replyTo: first.ReplyTo.Clone(),
		driver:  first.Driver, model: first.Model, effort: first.Effort, effortSet: first.EffortSet,
		hiddenContext: first.HiddenContext, requestID: first.RequestID, dependencyID: first.DependencyID, forwardedIntent: first.ForwardedUserIntent,
	}
	var texts, ids []string
	seen := make(map[string]bool)
	for _, item := range items {
		input.queueIDs = append(input.queueIDs, item.ID)
		input.notify = input.notify || item.NotifyCoordinatorOnDone
		if item.Content != "" {
			texts = append(texts, item.Content)
		}
		for _, id := range item.AttachmentIDs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	input.prompt = strings.Join(texts, "\n\n")
	if len(ids) > 0 {
		var err error
		input.attachments, err = o.store.GetAttachmentsByIDs(first.ProjectID, ids)
		if err != nil {
			return turnInput{}, err
		}
	}
	return input, nil
}

func (o *Orchestrator) queuedItemLocked(threadID, queueID string) (*model.QueuedTurn, error) {
	if queueReserved(o.threads[threadID], queueID) {
		return nil, ErrQueueNotFound
	}
	item, err := o.store.GetQueuedTurn(threadID, queueID)
	if err == nil && (item == nil || item.RequestID != "") {
		err = ErrQueueNotFound
	}
	return item, err
}

// Signed inputs may be promoted intact, but never edited or deleted here.
func (o *Orchestrator) mutableQueueItemLocked(threadID, queueID string) (*model.QueuedTurn, error) {
	item, err := o.queuedItemLocked(threadID, queueID)
	if err == nil && (item.ChoiceRequestID != "" || item.Cause.IsExternal()) {
		err = ErrQueueNotFound
	}
	return item, err
}

func (o *Orchestrator) UpdateQueuedItem(ctx context.Context, threadID, queueID, content string) (map[string]any, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	thread, err := o.requireThreadLocked(threadID)
	if err != nil {
		return nil, err
	}
	original, err := o.mutableQueueItemLocked(threadID, queueID)
	if err != nil {
		return nil, err
	}
	if original.ChannelOrigin.FromChat() {
		return nil, model.ErrChannelMessageImmutable
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, ErrInvalidQueueContent
	}
	item, err := o.store.UpdateQueuedTurn(threadID, queueID, content)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, ErrQueueNotFound
	}
	return map[string]any{"item": publicQueueItem(item), "queue": o.publishQueueLocked(thread)}, nil
}

func (o *Orchestrator) DeleteQueuedItem(ctx context.Context, threadID, queueID string) (map[string]any, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	thread, err := o.requireThreadLocked(threadID)
	if err != nil {
		return nil, err
	}
	if _, err := o.mutableQueueItemLocked(threadID, queueID); err != nil {
		return nil, err
	}
	if _, err := o.store.DeleteQueuedTurn(threadID, queueID); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "queue": o.publishQueueLocked(thread)}, nil
}

func (o *Orchestrator) PromoteQueuedItemToSteer(ctx context.Context, threadID, queueID string) (map[string]any, error) {
	if queueID == "" {
		return nil, ErrQueueNotFound
	}
	result, err := o.submitSteer(ctx, threadID, queueID, turnInput{}, false)
	delete(result, "thread_id")
	return result, err
}

func (o *Orchestrator) RunNextQueuedItem(ctx context.Context, threadID string) (map[string]any, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil, ErrClosed
	}
	thread, err := o.requireThreadLocked(threadID)
	if err != nil {
		return nil, err
	}
	state := o.stateLocked(threadID)
	started := false
	if state.settling == nil {
		state.unpauseLocked()
		if state.active == nil {
			started, err = o.startNextLocked(thread, state, nil)
		}
	}
	o.pruneLocked(threadID, state)
	if err != nil {
		return nil, err
	}
	queue, err := o.listQueueLocked(threadID)
	return map[string]any{"ok": true, "started": started, "queue": queue}, err
}

func steerWaitLocked(state *threadState) chan struct{} {
	if state == nil {
		return nil
	}
	if state.settling != nil {
		return state.settling
	}
	if state.active != nil {
		if detached := state.active.detached; detached != nil {
			return detached.steerWait
		}
		return state.active.native
	}
	return nil
}

func (o *Orchestrator) submitSteer(ctx context.Context, threadID, queueID string, input turnInput, fromAuto bool) (map[string]any, error) {
	for {
		o.mu.Lock()
		if err := ctx.Err(); err != nil {
			o.mu.Unlock()
			return nil, err
		}
		if o.closed {
			o.mu.Unlock()
			return nil, ErrClosed
		}
		thread, err := o.requireThreadLocked(threadID)
		if err != nil {
			o.mu.Unlock()
			return nil, err
		}
		if err := o.workerAssignmentErrorLocked(thread, input.assignmentCoordinatorID); err != nil {
			o.mu.Unlock()
			return nil, err
		}
		if err := o.branchSubmissionError(thread); err != nil {
			o.mu.Unlock()
			return nil, err
		}
		request := thread.PendingRequest
		choiceSteer := request.NeedsUserInput() && request.Choice != nil && (queueID != "" || isChoiceReply(request, input))
		if request.NeedsUserInput() && !choiceSteer ||
			(request != nil && request.Status == "answering") {
			o.mu.Unlock()
			if queueID == "" && (input.senderRole == "user" || input.senderRole == "coordinator") {
				return o.submit(ctx, threadID, input, "queue")
			}
			return nil, ErrOpenRequest
		}
		// A fresh Web steer may have waited across a Worker handoff.
		// Recheck reply ownership in submit before inheriting the active turn.
		if queueID == "" && workerHandoffPending(thread) && (fromAuto || input.senderRole == "user") {
			o.mu.Unlock()
			return o.submit(ctx, threadID, input, "queue")
		}
		state := o.stateLocked(threadID)
		if fromAuto {
			if state.active == nil && state.settling != nil {
				o.mu.Unlock()
				return o.submit(ctx, threadID, input, "queue")
			}
			if thread.Role == "coordinator" && state.active != nil {
				queue, err := o.queueWhileRunning(thread)
				if err != nil {
					o.mu.Unlock()
					return nil, err
				}
				if queue {
					o.mu.Unlock()
					return o.submit(ctx, threadID, input, "queue")
				}
			}
		}
		wait := steerWaitLocked(state)
		if wait == nil {
			// stageSteer releases the lock before returning.
			return o.stageSteer(ctx, thread, state, queueID, input)
		}
		o.mu.Unlock()
		if err := waitFor(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (active turnInput) acceptsNativeSteer(in turnInput) bool {
	if active.peer != nil || active.externalReadOnly() || !active.origin.SameRequest(in.origin) {
		return false
	}
	if in.remoteMessage() {
		// The remote cause is bound only after the owner turn qualifies.
		return active.senderRole == "user" && active.origin == nil && !active.approvalReply &&
			active.requestID == "" && active.scheduledKind() == "" && !in.externalReadOnly() &&
			(in.senderRole == model.RoleRemotePeerReply || in.senderRole == model.RoleRemotePeerNotify)
	}
	if !active.cause.IsExternal() {
		return active.cause.SameCause(in.cause)
	}
	// A direct owner correction can guide a standard remote turn without
	// elevating the running turn or changing the correction's fallback cause.
	return in.senderRole == "user" && !in.cause.IsExternal() && !in.origin.FromChat() &&
		(active.remoteMessage() || active.senderRole == "user" && !active.approvalReply)
}

// Channel events have independent request IDs, even within one topic. Compare
// the remaining routing constraints (including the approval floor) under the
// active request identity. Never change the queued input used on fallback.
func (o *Orchestrator) acceptsSteer(thread model.Thread, turn *activeTurn, input turnInput) bool {
	// Native steer cannot refresh the process environment.
	if turn.execPolicy.NeedsTurnIdentity() || turn.detached != nil && turn.detached.snapshot.ExecPolicy.NeedsTurnIdentity() {
		return false
	}
	active := turn.input
	if thread.ChannelMode != "" {
		if thread.PendingRequest != nil || !input.origin.FromChat() ||
			!o.sameChannelTarget(thread.ID, active.origin, input.origin) ||
			active.cause == nil || input.cause == nil || active.cause.IsExternal() || input.cause.IsExternal() {
			return false
		}
		cause := *input.cause
		cause.RootID = active.cause.RootID
		input.cause, input.origin = &cause, active.origin
	}
	return active.acceptsNativeSteer(input)
}

func (o *Orchestrator) stageSteer(ctx context.Context, thread *model.Thread, state *threadState, queueID string, input turnInput) (map[string]any, error) {
	defer o.mu.Unlock()
	defer o.pruneLocked(thread.ID, state)
	var item *model.QueuedTurn
	var err error
	if queueID != "" {
		item, err = o.queuedItemLocked(thread.ID, queueID)
		if err != nil {
			return nil, err
		}
		input, err = o.queueInput([]model.QueuedTurn{*item})
		if err != nil {
			return nil, err
		}
		if input.cause.IsExternal() && (o.federation == nil || !input.remoteMessage()) {
			return nil, ErrQueueNotFound
		}
		// Promotion already has a durable input. Verify it belongs to the
		// Web user before releasing a choice, just as for a fresh steer.
		if req := thread.PendingRequest; req.NeedsUserInput() && req.Choice != nil {
			if item.ChoiceRequestID != "" || !isChoiceReply(req, input) || input.origin != nil || input.cause.IsExternal() {
				return nil, ErrOpenRequest
			}
			thread, err = o.store.FinishPendingRequest(thread.ID, req.ID, "dismissed", "idle", model.ChoiceSuperseded)
			if err != nil {
				return nil, err
			}
			o.choiceSupersededLocked(state, req)
			o.publishThreadWithRunningStateLocked(thread)
		}
	}
	result, err := o.stageSteerLocked(ctx, thread, state, item, input)
	if item != nil && item.ChannelOrigin.FromChat() && channelStartFailure(err) != "" {
		state.steers = slices.DeleteFunc(state.steers, func(id string) bool { return id == item.ID })
		err = o.failChannelStartLocked(thread, input, err)
	}
	return result, err
}

func (o *Orchestrator) stageSteerLocked(ctx context.Context, thread *model.Thread, state *threadState, item *model.QueuedTurn, input turnInput) (map[string]any, error) {
	var err error
	if _, err := o.recoverDeliveredLocked(thread, state); err != nil {
		return nil, err
	}
	// Resolve the correction's context only after all waits and queue fallbacks.
	// A previously queued item already owns its cause and return address.
	turn := state.active
	// Decide before inheriting a scheduled or channel cause. A native steer
	// cannot change the sandbox of a running process.
	directOwner := input.senderRole == "user" && !input.origin.FromChat() && !input.cause.SuppressesAutoApproval()
	restartOwner := directOwner && o.unrestrictedAgents && !thread.ReadOnly() && turn != nil &&
		(turn.input.cause.SuppressesAutoApproval() || o.canElevateSnapshot(*thread, turn.detached, input))
	if item == nil && turn != nil && !turn.idleCompact && turn.input.peer == nil && !turn.input.cause.IsExternal() && input.senderRole == "user" {
		if !restartOwner {
			input.cause, input.origin = turn.input.cause.WithPrincipalFrom(input.cause), turn.input.origin.Inherit()
		}
		if (thread.BridgeID != "" || turn.execPolicy.RequiresBridge()) && !turn.recorded && input.driver == "" && input.model == "" {
			// An implicit runtime on a correction targets the pending offer.
			original := turn.input
			input.driver, input.model = original.driver, original.model
			if !input.effortSet {
				input.effort, input.effortSet = original.effort, original.effortSet
			}
		}
	}
	if item == nil && (input.assignmentCoordinatorID != "" || isChoiceReply(thread.PendingRequest, input)) {
		item, err = o.enqueueLocked(thread, input, "steer")
		if err != nil {
			return nil, err
		}
		input.queueIDs = []string{item.ID}
	}
	state.unpauseLocked()
	if turn == nil {
		if err := o.startLocked(thread, state, input); err != nil {
			if input.assignmentCoordinatorID != "" && item != nil {
				return o.assignmentStartFailureLocked(thread, item, err), nil
			}
			return nil, err
		}
		return o.turnResultLocked(thread, "started", nil, item != nil), nil
	}
	if item == nil {
		item, err = o.enqueueLocked(thread, input, "steer")
		if err != nil {
			return nil, err
		}
	}
	// A fresh turn binds a Coordinator reply to the open dependency so its
	// completion can settle the request.
	request := thread.PendingRequest
	d := turn.detached
	allowNative := !restartOwner && (input.senderRole != "coordinator" || request == nil || request.Status != "pending") &&
		!turn.switching && !turn.finished && turn.reason == "" && len(state.steers) == 0 &&
		(input.driver == "" || input.driver == thread.Driver) &&
		((input.driver == "" && input.model == "") || input.model == thread.Model) &&
		(!input.effortSet || input.effort == thread.Effort)
	if d != nil {
		allowNative = allowNative && d.started && d.record.NativeSteer && d.snapshot.Driver == thread.Driver &&
			d.snapshot.Model == thread.Model && d.snapshot.Effort == thread.Effort
	} else {
		allowNative = allowNative && turn.driver != nil && turn.driver.SupportsNativeSteer()
	}
	allowNative = allowNative && o.acceptsSteer(*thread, turn, input) && o.compatibleExecutionPolicy(*thread, turn, input)
	if allowNative && input.remoteMessage() {
		// Bind only across compatible permissions. Never replace an approval
		// floor or elevate already running restricted work with a trusted steer.
		active := turn.input.cause
		if input.cause.RestrictsUnrestricted() {
			allowNative = (active.RestrictsUnrestricted() || !o.unrestrictedAgents && (d == nil || d.snapshot.Restricted)) &&
				(active == nil || active.ApprovalFloor == "")
		} else {
			allowNative = !active.SuppressesAutoApproval() && (d == nil || d.snapshot.Restricted == !o.unrestrictedAgents)
		}
		allowNative = allowNative && turn.live != nil && request == nil
		if allowNative {
			if err := o.bindFederationSteer(turn, item); err != nil {
				return nil, err
			}
		}
	}
	// A completed choice can be promoted intact, but a rejection must
	// leave it in FIFO order without interrupting the asking turn.
	softOnly := item.ChoiceRequestID != ""
	if allowNative && d != nil {
		d.snapshot.NativeID, d.snapshot.SoftOnly = item.ID, softOnly
		if err := o.saveDetachedStateLocked(turn, state.steers); err == nil {
			err = o.sendPendingSteerLocked(*thread, turn)
			if err == nil {
				d.steerWait = make(chan struct{})
				return o.turnResultLocked(thread, "steered", item, true), nil
			}
			logTurnError(thread.ID, "send detached native steer", err)
		} else {
			logTurnError(thread.ID, "persist detached native steer", err)
		}
		d.snapshot.NativeID, d.snapshot.SoftOnly = "", false
		if softOnly {
			logTurnError(thread.ID, "clear detached choice steer", o.saveDetachedStateLocked(turn, state.steers))
		}
	}
	if softOnly && (!allowNative || d != nil) {
		return o.turnResultLocked(thread, "queued", item, true), nil
	}
	state.steers = append(state.steers, item.ID)
	var deliveredMsg *model.Message
	if allowNative && d == nil {
		driver := turn.driver
		turn.native = make(chan struct{})
		turn.nativeQueueID = item.ID
		o.publishQueueLocked(thread)
		o.mu.Unlock()
		prompt := nativeSteerPrompt(input)
		nativeCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(turn.ctx, cancel)
		delivered, steerErr := driver.SteerActiveTurn(nativeCtx, thread.ID, prompt)
		stop()
		cancel()
		o.mu.Lock()
		close(turn.native)
		turn.native = nil
		turn.nativeQueueID = ""
		defer func() { turn.steerMark = nil }()
		// Once written, an unconfirmed input belongs to the failed turn.
		// Replaying it on a fresh turn could execute the correction twice.
		unknown := errors.Is(steerErr, model.ErrSteerDeliveryUnknown)
		if delivered || unknown || softOnly {
			// A soft rejection releases the reservation back to the normal queue.
			state.steers = state.steers[1:]
		}
		if delivered || unknown {
			input.queueIDs = []string{item.ID}
			turn.input.notify = input.notify
			state.delivered = &input
			if deliveredMsg, err = o.recoverDeliveredLocked(thread, state); err != nil {
				if deliveredMsg, err = o.recoverDeliveredLocked(thread, state); err != nil {
					state.paused = true
					o.publishQueueLocked(thread)
					return nil, err
				}
			}
		}
		if unknown {
			return nil, steerErr
		}
		if softOnly && !delivered {
			return o.turnResultLocked(thread, "queued", item, true), nil
		}
		if state.paused || state.settling != nil || o.closed || (turn.reason != "" && turn.reason != "steer") {
			state.steers = nil
			if !delivered {
				return o.turnResultLocked(thread, "queued", item, true), nil
			}
		}
	}
	if len(state.steers) > 0 && turn.native == nil {
		if err := o.cancelLocked(state, "steer"); err != nil {
			return nil, err
		}
	}
	var steerItem *model.QueuedTurn
	if deliveredMsg == nil {
		steerItem = item
	}
	result := o.turnResultLocked(thread, "steered", steerItem, true)
	if deliveredMsg != nil {
		result["user_message_id"] = deliveredMsg.ID
		result["user_message"] = cloneMessage(*deliveredMsg)
	}
	return result, nil
}

// Recover the transcript entry for a steer the driver already acknowledged.
func (o *Orchestrator) recoverDeliveredLocked(thread *model.Thread, state *threadState) (*model.Message, error) {
	if state.delivered == nil {
		return nil, nil
	}
	input := *state.delivered
	// Split the live row so the transcript shows the input where the turn
	// accepted it. A detached turn splits when its supervisor reports delivery.
	var split *model.SteerSplit
	var streamed string
	turn := state.active
	if turn != nil && turn.detached == nil && turn.live != nil && !turn.finished {
		split, streamed = turn.splitSteer(thread.Driver, turn.live, turn.steerMark, input.origin, input.cause)
	}
	msg, err := o.store.CreateSteerMessage(turnInputMessage(thread, input), input.queueIDs, split)
	if err != nil {
		return nil, fmt.Errorf("record delivered native steer: %w", err)
	}
	if !input.remoteMessage() {
		o.publishRecordedInput(thread, input, msg)
	} else if msg == nil {
		// Revocation or expiry may have discarded the queue entry in flight.
		state.delivered = nil
		return nil, nil
	}
	if o.applySteerSplitLocked(*thread, turn, split, msg) {
		turn.transcriptPrefix = append(turn.transcriptPrefix, streamed)
	}
	if state.delivered.senderRole == "user" && !state.delivered.origin.FromChat() && state.active != nil {
		state.active.readPastReply = true
	}
	state.delivered = nil
	return msg, nil
}

type interruptedInput struct {
	origin *model.ChannelOrigin
	prefix string
	cause  *model.RoutingCause
}

func (o *Orchestrator) startNextLocked(thread *model.Thread, state *threadState, previous *interruptedInput) (started bool, err error) {
	defer func() {
		if errors.Is(err, ErrGuardPaused) {
			err = nil
		}
	}()
	if _, err := o.recoverDeliveredLocked(thread, state); err != nil {
		return false, err
	}
	if thread.PendingRequest.NeedsUserInput() {
		return false, nil
	}
	if request := thread.PendingRequest; request != nil && request.Status == "answering" {
		item, err := o.store.GetQueuedRequestReply(thread.ID, request.ID)
		if err != nil || item == nil {
			return false, err
		}
		return o.startQueuedLocked(thread, state, *item)
	}
	for len(state.steers) > 0 {
		items, consumed, err := o.nextSteersLocked(thread.ID, state.steers)
		if err != nil {
			return false, err
		}
		if len(items) > 0 {
			input, err := o.queueInput(items)
			if err != nil {
				return false, err
			}
			if previous != nil && previous.prefix != "" {
				heading := "[Steered Mid-Turn]"
				if input.senderRole == "user" {
					heading = "[User Steered Mid-Turn]"
				}
				input.prefix = heading
				// Read the committed outbox result, including after restart. A
				// new channel request may share a target but not a cause, so
				// only pass the delivery notice across that boundary.
				if prior := previous.origin; prior != nil && prior.Outbound != nil &&
					prior.Outbound.Mode == "reply" && prior.Outbound.OutboxID != "" &&
					o.sameChannelTarget(thread.ID, prior, input.origin) {
					input.prefix += "\nThe previous visible reply was already sent to the channel before this new instruction. Do not repeat it.\n"
				}
				if input.remoteMessage() {
					// Keep interrupted owner work as quoted context. The new
					// input has its own external origin and authority boundary.
					input.prefix += "\n"
					if !previous.cause.IsExternal() || previous.cause.SameCause(input.cause) {
						input.prefix += strings.TrimSuffix(previous.prefix, "[New instruction]\n")
					}
				} else if previous.cause.SameCause(input.cause) {
					input.prefix += "\n" + previous.prefix
				}
				if !strings.HasSuffix(input.prefix, "\n") {
					input.prefix += "\n"
				}
			}
			allSteers := state.steers
			state.steers = allSteers[consumed:]
			if err := o.startLocked(thread, state, input); err != nil {
				if errors.Is(err, model.ErrFederationTurnDiscarded) {
					// The detached claim consumed this stale input. Continue
					// with the remaining steers, then the ordinary FIFO.
					o.publishQueueLocked(thread)
					continue
				}
				if err = o.failChannelStartLocked(thread, input, err); err == nil {
					continue
				}
				state.steers = allSteers
				return false, err
			}
			o.publishQueueLocked(thread)
			return true, nil
		}
		state.steers = nil
	}
	for {
		item, err := o.store.PeekNextQueuedTurn(thread.ID)
		if err != nil {
			return false, err
		}
		if item == nil {
			break
		}
		started, err := o.startQueuedLocked(thread, state, *item)
		if errors.Is(err, errChannelStartFailed) {
			continue
		}
		// Detached launches consume stale inputs synchronously. The DB
		// has already committed the discard, so advance to the next item.
		if !errors.Is(err, model.ErrFederationTurnDiscarded) {
			return started, err
		}
	}
	if thread.Role == "coordinator" {
		if started, err := o.startNextPeerLocked(thread, state); started || err != nil {
			return started, err
		}
		return false, o.flushWorkerUpdatesLocked(thread, state)
	}
	return false, nil
}

var errChannelStartFailed = errors.New("failed channel input retired")

func (o *Orchestrator) startQueuedLocked(thread *model.Thread, state *threadState, item model.QueuedTurn) (bool, error) {
	if strings.HasPrefix(item.ID, "stage_") {
		return false, nil
	}
	input, err := o.queueInput([]model.QueuedTurn{item})
	if err != nil {
		return false, err
	}
	input.direct = item.ID != "" && (item.ID == state.freshWebID || item.ID == state.freshChannelID &&
		item.ChannelOrigin.FromChat() && item.ChannelOrigin.Source.Sender.Role == "owner")
	if err := o.startLocked(thread, state, input); err != nil {
		if errors.Is(err, ErrGuardPaused) {
			// Stop the drain before retiring this head or advancing to the next item.
			return false, err
		}
		if err = o.failChannelStartLocked(thread, input, err); err == nil {
			return false, errChannelStartFailed
		}
		return false, err
	}
	o.publishQueueLocked(thread)
	return true, nil
}

func (o *Orchestrator) nextSteersLocked(threadID string, ids []string) ([]model.QueuedTurn, int, error) {
	var items []model.QueuedTurn
	for index, id := range ids {
		item, err := o.store.GetQueuedTurn(threadID, id)
		if err != nil {
			return nil, 0, err
		}
		if item == nil {
			continue
		}
		if len(items) > 0 {
			first := items[0]
			if first.DependencyID != item.DependencyID || !first.Cause.SameCause(item.Cause) || !reflect.DeepEqual(first.Cause.Principal, item.Cause.Principal) || !sameSteerSource(first.ChannelOrigin, item.ChannelOrigin) || first.SenderRole != item.SenderRole || first.AuthorLabel != item.AuthorLabel ||
				first.Driver != item.Driver || first.Model != item.Model ||
				first.EffortSet != item.EffortSet || first.Effort != item.Effort ||
				first.HiddenContext != "" || item.HiddenContext != "" ||
				first.ReplyTo != nil || item.ReplyTo != nil ||
				first.ForwardedUserIntent != nil && *first.ForwardedUserIntent ||
				item.ForwardedUserIntent != nil && *item.ForwardedUserIntent {
				return items, index, nil
			}
		}
		items = append(items, *item)
	}
	return items, len(ids), nil
}
