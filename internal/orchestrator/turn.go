package orchestrator

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

func (o *Orchestrator) LiveMessage(threadID string) *model.Message {
	if model.IsHeartbeatThread(threadID) {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if state := o.threads[threadID]; state != nil && state.active != nil && state.active.live != nil {
		message := cloneMessage(*state.active.live)
		return &message
	}
	return nil
}

// LiveMessageSummary returns lightweight metadata and content for the active
// streaming message when its ID matches, avoiding deep-cloning live tool calls.
func (o *Orchestrator) LiveMessageSummary(threadID, messageID string) *model.Message {
	if model.IsHeartbeatThread(threadID) {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if state := o.threads[threadID]; state != nil && state.active != nil && state.active.live != nil && state.active.live.ID == messageID {
		live := state.active.live
		return &model.Message{
			WorkClock:   live.WorkClock,
			ID:          live.ID,
			ThreadID:    live.ThreadID,
			Role:        live.Role,
			AuthorLabel: live.AuthorLabel,
			Content:     live.Content,
			Status:      live.Status,
			CreatedAt:   live.CreatedAt,
		}
	}
	return nil
}

func (o *Orchestrator) ListThreadMessages(threadID string, limit int, includeToolCalls bool) ([]model.Message, error) {
	if model.IsHeartbeatThread(threadID) {
		return nil, ErrThreadNotFound
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	listMessages := o.store.ListMessagesSummary
	if includeToolCalls {
		listMessages = o.store.ListMessages
	}
	messages, err := listMessages(threadID, limit)
	if err != nil {
		return nil, err
	}
	return o.overlayLiveMessageLocked(threadID, messages), nil
}

func (o *Orchestrator) ListThreadMessagesBefore(threadID, beforeID string, limit int, includeToolCalls bool) ([]model.Message, error) {
	if model.IsHeartbeatThread(threadID) {
		return nil, ErrThreadNotFound
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	messages, err := o.store.ListMessagesBefore(threadID, beforeID, limit, includeToolCalls)
	if err != nil {
		return nil, err
	}
	return o.overlayLiveMessageLocked(threadID, messages), nil
}

func (o *Orchestrator) overlayLiveMessageLocked(threadID string, messages []model.Message) []model.Message {
	if state := o.threads[threadID]; state != nil && state.active != nil && state.active.live != nil {
		for index := range messages {
			if messages[index].ID == state.active.live.ID {
				messages[index] = cloneMessage(*state.active.live)
				break
			}
		}
	}
	if messages == nil {
		messages = []model.Message{}
	}
	return messages
}

func (o *Orchestrator) WorkerActivity(threadID string) map[string]any {
	if model.IsHeartbeatThread(threadID) {
		return map[string]any{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if state := o.threads[threadID]; state != nil && state.active != nil {
		return workerActivity(state.active.live)
	}
	return map[string]any{}
}

// ActiveThreadActivities returns a snapshot of live turn activity for every
// currently executing thread across all projects.
func (o *Orchestrator) ActiveThreadActivities() map[string]map[string]any {
	o.mu.Lock()
	defer o.mu.Unlock()
	activities := make(map[string]map[string]any)
	for threadID, state := range o.threads {
		if model.IsHeartbeatThread(threadID) || state == nil || state.active == nil {
			continue
		}
		if act := workerActivity(state.active.live); len(act) > 0 {
			activities[threadID] = act
		}
	}
	return activities
}

func workerActivity(live *model.Message) map[string]any {
	if live == nil {
		return map[string]any{}
	}
	var tool any
	for _, call := range slices.Backward(live.ToolCalls) {
		if call.Status == "running" {
			tool = call.Name
			break
		}
	}
	previewSource := strings.TrimRightFunc(live.Content, promptWhitespace)
	if previewSource == "" {
		for _, item := range slices.Backward(live.WorkTrace) {
			if (item.Kind == "commentary" || item.Kind == "thinking") && strings.TrimSpace(item.Text) != "" {
				previewSource = strings.TrimRightFunc(item.Text, promptWhitespace)
				break
			}
		}
	}
	lines := strings.Split(tail(previewSource, 300), "\n")
	return map[string]any{
		"is_running": true, "current_tool": tool, "live_preview": singleLinePreview(lines[len(lines)-1], 300),
	}
}

func cloneWorkTrace(items []model.WorkTraceItem) []model.WorkTraceItem {
	if len(items) == 0 {
		return nil
	}
	return slices.Clone(items)
}

func cloneTools(calls []model.ToolCall) []model.ToolCall {
	cloned := slices.Clone(calls)
	for index := range cloned {
		cloned[index].Input = cloneToolValue(cloned[index].Input)
		cloned[index].Parameters = cloneToolValue(cloned[index].Parameters)
	}
	return cloned
}

func cloneToolValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return maps.Clone(typed)
	case []any:
		return slices.Clone(typed)
	default:
		return value
	}
}

func cloneMessage(message model.Message) model.Message {
	message.ReplyTo = message.ReplyTo.Clone()
	message.ToolCalls = cloneTools(message.ToolCalls)
	message.ToolCallsCount = model.ToolCallCount(message.ToolCalls)
	message.WorkTrace = cloneWorkTrace(message.WorkTrace)
	message.Usage = maps.Clone(message.Usage)
	message.Attachments = slices.Clone(message.Attachments)
	return message
}

func (o *Orchestrator) run(thread model.Thread, state *threadState, turn *activeTurn) {
	defer turn.cancel()
	o.mu.Lock()
	if !turn.recorded {
		// Stop and lifecycle operations may arrive before a reserved turn has
		// claimed its input. Return it to the visible queue in that case.
		if turn.reason != "" && turn.reason != "steer" {
			o.releaseReservedTurnLocked(&thread, state, turn, true)
			o.mu.Unlock()
			return
		}
		if err := o.prepareInputLocked(&thread, turn); err != nil {
			discarded := errors.Is(err, model.ErrFederationTurnDiscarded)
			if !discarded {
				logTurnError(thread.ID, "claim queued input", err)
			}
			o.releaseReservedTurnLocked(&thread, state, turn, discarded)
			o.mu.Unlock()
			return
		}
		turn.recorded = true
	}
	message := turn.live
	var err error
	if message == nil {
		message, err = o.store.CreateMessage(model.Message{
			PeerOrigin: turn.input.peer.UserOrigin(), Cause: turn.input.cause, ThreadID: thread.ID, Role: "assistant", AuthorLabel: model.AssistantAuthorLabel(thread.Driver, thread.Model),
			Status: "streaming", ToolCalls: []model.ToolCall{}, Usage: map[string]any{},
		}, nil)
	}
	if err != nil {
		if turn.input.remoteMessage() {
			o.finishRemoteLocked(&thread, turn, &model.Message{Status: "error"})
		}
		if turn.input.peer != nil {
			logTurnError(thread.ID, "return peer delivery failure", o.failPeerLocked(*turn.input.peer, "The receiving turn could not start."))
		}
		turn.finalErr = fmt.Errorf("create assistant message for thread %s: %w", thread.ID, err)
		logTurnError(thread.ID, "create assistant message", turn.finalErr)
		if turn.input.requestID != "" {
			updated, err := o.store.ReopenRequestAnswer(thread.ID, turn.input.requestID)
			logTurnError(thread.ID, "reopen handoff after assistant message failure", err)
			if updated != nil {
				o.publishThread(updated)
			}
		}
		state.active, state.paused = nil, true
		o.finishComparisonLocked(thread, "error")
		if len(state.steers) > 0 {
			state.steers = nil
			o.publishQueueLocked(&thread)
		}
		close(turn.done)
		o.mu.Unlock()
		return
	}
	turn.live = message
	o.bus.Publish("message.created", map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "message": cloneMessage(*message),
	})
	running := "running"
	updated, err := o.store.UpdateThread(thread.ID, model.ThreadPatch{Status: &running})
	if updated != nil {
		thread = *updated
		o.publishThread(updated)
	}
	o.mu.Unlock()

	stream := turnStream{lastFlush: time.Now()}
	// A concurrent external binding must never turn into a local quota retry.
	if err == nil && thread.BridgeID != "" {
		err = errServerOwnedTurn
	}
	if err == nil && turn.ctx.Err() == nil {
		err = o.runWithFallback(thread, turn, &stream)
	}
	o.completeTurn(thread, state, turn, &stream, err)
}

func (o *Orchestrator) waitNativeLocked(turn *activeTurn) {
	for turn.native != nil {
		native := turn.native
		o.mu.Unlock()
		<-native
		o.mu.Lock()
	}
}

func (o *Orchestrator) completeTurn(thread model.Thread, state *threadState, turn *activeTurn, stream *turnStream, err error) {
	if turn.input.taskAttempt != "" && err == nil {
		// Capture the writer's commit before persisting the terminal receipt.
		// Recovery cannot substitute a subsequent commit from the same checkout.
		stream.taskHead, _ = worktree.CheckoutHead(turn.ctx, thread.GitDir())
		verify := worktree.VerifyCheckout
		if thread.ReadOnly() {
			verify = worktree.VerifyReviewCheckout
		}
		if stream.taskHead == "" || verify(turn.ctx, thread.GitDir(), stream.taskHead) != nil || thread.ReadOnly() && stream.taskHead != thread.BaseSHA {
			stream.taskHead = ""
		}
	}
	if stream.initialStatus != "" && !errors.Is(err, errDetachedShutdown) {
		after := worktree.StatusFingerprint(thread.Workdir)
		stream.workspaceChanged = after != "" && after != stream.initialStatus
	}
	o.mu.Lock()
	if errors.Is(err, errDetachedShutdown) || o.closed && turn.detached != nil && turn.detached.started {
		turn.detachedParked = true
		o.releaseSteerWaitLocked(turn)
		o.tokens.Revoke(turn.token)
		state.active = nil
		close(turn.done)
		o.mu.Unlock()
		return
	}
	if turn.input.scheduledKind() == model.ProjectHeartbeat {
		o.completeHeartbeat(thread, state, turn, stream, err)
		return
	}
	if turn.detached != nil {
		o.tokens.Revoke(turn.token)
		o.releaseSteerWaitLocked(turn)
		if errors.Is(err, errMissingExit) && turn.reason != "guardrail" && turn.reason != "forwarded" && turn.reason != "asker_deleted" {
			turn.reason = ""
			state.paused = true
		} else if id := turn.detached.snapshot.NativeID; id != "" && !turn.detached.snapshot.SoftOnly && turn.reason == "" {
			// The supervisor may have finished before polling this steer.
			// Promote the undelivered instruction as we do after a rejection.
			turn.reason, state.steers = "steer", []string{id}
		}
	}
	if !turn.explicitPlan && stream.pendingPlan != nil {
		o.saveNativePlanLocked(thread.ID, stream)
	}
	// A driver can finish while its native acknowledgement is still in
	// flight. Resolve the split before an external answer can leave Terrace.
	if turn.input.cause.IsExternal() || (thread.Role == "coordinator" && turn.input.origin != nil) {
		o.waitNativeLocked(turn)
		if state.delivered != nil {
			err = errors.New("could not record the turn's steer boundary")
		}
	}
	messageID := turn.live.ID
	outcome := o.finishLocked(thread, turn, stream, err)
	for turn.detached != nil && turn.finalErr != nil && !o.closed {
		o.mu.Unlock()
		select {
		case <-o.shutdown:
		case <-time.After(time.Second):
		}
		o.mu.Lock()
		if !o.closed {
			turn.finalErr = nil
			outcome = o.finishLocked(thread, turn, stream, err)
		}
	}
	if outcome.deferredReport {
		turn.deferredMessageID = messageID
	}
	// Native delivery may race with the driver's final output. Settle the
	// transcript first and wait for delivery before scheduling another turn.
	o.waitNativeLocked(turn)
	state.active = nil
	if turn.input.taskAttempt != "" {
		o.wakeTasks()
	}
	defer func() {
		o.pruneLocked(thread.ID, state)
		close(turn.done)
		o.mu.Unlock()
	}()
	if turn.finalErr != nil || turn.guard.Trip != nil {
		state.paused = true
	}
	if outcome.deferredReport {
		notify := turn.guard.Trip == nil && turn.input.notify && !state.paused && state.settling == nil && !state.deleting && !o.deletingProjects[thread.ProjectID]
		err := o.store.SettleDeferredWorkerReport(messageID, notify)
		logTurnError(thread.ID, "release report after native steer", err)
		outcome.reportReady = err == nil && notify
		if err != nil {
			outcome.snapshotReady = false
		}
	}
	if state.paused || state.settling != nil || state.deleting || o.closed || o.deletingProjects[thread.ProjectID] {
		if len(state.steers) > 0 {
			state.steers = nil
			o.publishQueueLocked(&thread)
		}
		return
	}
	if outcome.thread == nil || outcome.thread.Status == "resolved" {
		return
	}

	// All runners settle here, before a queued successor can start. A
	// reattached turn has no in-memory attempt and cannot seed the cache.
	if a := turn.input.snapshot; a != nil && a.pending != nil && outcome.snapshotReady &&
		turn.reason == "" && turn.ctx.Err() == nil && state.delivered == nil &&
		!turn.switching && turn.history == "" && outcome.thread.RemoteSessionID != "" {
		state.snapshotSessionID = outcome.thread.RemoteSessionID
		state.snapshotSectionHashes = a.pending
	}

	if outcome.reportReady {
		logTurnError(thread.ID, "deliver worker update", o.drainCoordinatorLocked(thread.ProjectID))
	}
	if o.detachedStore != nil && (turn.detached != nil || turn.input.origin != nil && turn.reason == "steer") {
		err = o.continuePersistedQueueLocked(outcome.thread, state, messageID, outcome.steerPrefix)
	} else {
		_, err = o.startNextLocked(outcome.thread, state, &interruptedInput{prefix: outcome.steerPrefix, cause: turn.input.cause})
	}
	if err != nil {
		state.steers = nil
		o.publishQueueLocked(outcome.thread)
		slog.Error("start next thread turn", "thread_id", thread.ID, "error", err)
	}
}

func (o *Orchestrator) releaseReservedTurnLocked(thread *model.Thread, state *threadState, turn *activeTurn, mayResume bool) {
	steers := state.steers
	state.active, state.steers = nil, nil
	defer close(turn.done)
	defer o.pruneLocked(thread.ID, state)
	if state.deleting || o.deletingProjects[thread.ProjectID] || o.closed {
		return
	}
	if mayResume && !state.paused && state.settling == nil {
		if (thread.BridgeID != "" || turn.execPolicy.RequiresBridge()) && turn.reason == "steer" {
			// The original prompt was never accepted. Reuse the normal steer
			// grouping rules to combine only inputs with compatible authority.
			state.steers = append(slices.Clone(turn.input.queueIDs), steers...)
		}
		_, err := o.startNextLocked(thread, state, nil)
		logTurnError(thread.ID, "resume queue", err)
	}
	o.publishQueueLocked(thread)
}

type turnStream struct {
	initialStatus    string
	workspaceChanged bool
	taskHead         string
	// Output already moved before a native steer. Drivers that repeat it in a
	// replacement or final reply must not duplicate it in the live row.
	transcriptPrefix []string
	finalReply       string
	hadError         bool
	finishedAt       time.Time
	lastFlush        time.Time
	pendingPlan      []model.PlanStep
}

func (o *Orchestrator) invokeDriver(thread model.Thread, turn *activeTurn, stream *turnStream) error {
	project, err := o.store.GetProject(thread.ProjectID)
	if err != nil {
		return err
	}
	if project == nil {
		return fmt.Errorf("project %q not found", thread.ProjectID)
	}
	intent, turnSnapshot, err := o.turnSnapshot(*project, thread, turn.input)
	if err != nil {
		return err
	}
	systemContext, err := o.BuildSystemContext(*project, thread)
	if err != nil {
		return err
	}
	scheduled := turn.input.scheduledKind() == model.ScheduledBrief
	o.mu.Lock()
	headlessCoord := thread.Role == "coordinator" && o.promptConfig.HeadlessPersona
	o.mu.Unlock()
	if o.drivers == nil {
		return fmt.Errorf("driver %q is unavailable", thread.Driver)
	}
	driver, err := o.drivers(thread.Driver)
	if err != nil {
		return err
	}
	if driver == nil {
		return fmt.Errorf("driver %q is unavailable", thread.Driver)
	}
	extraDirs := slices.Clone(project.ExtraDirs)
	for _, root := range []string{o.dirs.UploadsDir, o.dirs.LibraryDir} {
		if root != "" && validProjectComponent(project.ID) {
			path := filepath.Join(root, project.ID)
			if info, err := os.Lstat(path); err == nil && info.IsDir() {
				extraDirs = append(extraDirs, path)
			}
		}
	}
	ctxDir := ""
	if o.dirs.CtxDir != "" {
		ctxDir = filepath.Join(o.dirs.CtxDir, thread.ID)
	}
	if turn.input.taskAttempt != "" && thread.ReadOnly() {
		extraDirs = nil
	}
	request, err := o.turnRequest(thread, turn, turn.input, systemContext, intent, turnSnapshot, headlessCoord)
	if err != nil {
		return err
	}
	request.CtxDir, request.HubSock, request.MCPBridgeCmd = ctxDir, o.dirs.HubSockPath, slices.Clone(o.mcpBridgeCmd)
	if !request.ExternalReadOnly && !scheduled {
		request.ExtraDirs = extraDirs
	}
	if preparer, ok := driver.(interface{ PrepareTurn(*model.TurnRequest) }); ok {
		preparer.PrepareTurn(&request)
	}
	o.mu.Lock()
	if err := turn.ctx.Err(); err != nil {
		o.mu.Unlock()
		return err
	}
	// Resolve after preparation, under the same lock as policy changes.
	// A slow model lookup must not launch with a superseded policy.
	policy, err := o.executionPolicy(thread, turn.input.origin)
	if err != nil {
		o.mu.Unlock()
		return err
	}
	if err := policy.ValidateLocalExecution(); err != nil {
		o.mu.Unlock()
		return err
	}
	request.ExecPolicy = policy
	if err := o.signTurn(&request, turn.live.ID, turn.input); err != nil {
		o.mu.Unlock()
		return err
	}
	request.UnrestrictedMode = o.allowUnrestricted(thread, turn.input, policy)
	if turn.guard.StartedAt.IsZero() && o.guards.status.Policy.Enabled {
		turn.guard = model.StartGuard(o.guards.status.Policy.Timing, turn.live.ID, thread.ID, o.guardTime())
	}
	if turn.input.approvalReply {
		if err := o.store.StartApprovalDelivery(thread.ID, turn.input.requestID); err != nil {
			o.mu.Unlock()
			return err
		}
	}
	if turn.detached != nil {
		// Reattachment must settle only what this particular attempt received.
		if policy != nil || turn.detached.snapshot.ExecPolicy != nil || !turn.guard.StartedAt.IsZero() || turn.detached.snapshot.OutboundSeenSeq != turn.outboundSeenSeq || turn.detached.snapshot.InitialStatus != stream.initialStatus {
			turn.detached.snapshot.ExecPolicy = policy
			turn.detached.snapshot.Restricted = !request.UnrestrictedMode
			turn.detached.snapshot.Guard = turn.guard
			turn.detached.snapshot.InitialStatus = stream.initialStatus
			turn.detached.snapshot.OutboundSeenSeq = turn.outboundSeenSeq
			if err := o.saveDetachedStateLocked(turn, turn.detached.snapshot.Steers); err != nil {
				o.mu.Unlock()
				return err
			}
		}
		request.MCPToken = turn.token
		pid, err := o.runner.StartGuarded(turn.detached.files, thread.Driver, request, turn.guard)
		if err != nil {
			o.mu.Unlock()
			return fmt.Errorf("start detached supervisor: %w", err)
		}
		turn.detached.started = true
		logTurnError(thread.ID, "record detached supervisor PID", o.detachedStore.SetDetachedPID(turn.live.ID, pid))
		o.mu.Unlock()
		return o.tailDetached(thread, turn, stream)
	}
	turn.execPolicy = policy
	turn.driver = driver
	request.MCPToken = o.tokens.Issue(project.ID, thread.ID, thread.Role)
	turn.token = request.MCPToken
	o.mu.Unlock()
	defer o.tokens.Revoke(request.MCPToken)
	return driver.RunTurn(turn.ctx, request, func(event model.DriverEvent) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if turn.live != nil {
			o.driverEventLocked(thread, turn, stream, event)
		}
	})
}

func (o *Orchestrator) driverEventLocked(thread model.Thread, turn *activeTurn, stream *turnStream, event model.DriverEvent) {
	turn.observeActivity(event)
	if !turn.guard.StartedAt.IsZero() {
		now := o.guardTime()
		turn.guard = turn.guard.Observe(event, turn.guard.LastSequence+1, now)
		o.tripGuardrailLocked(o.threads[thread.ID], turn, turn.guard.Check(now))
	}
	if turn.input.scheduledKind() == model.ProjectHeartbeat {
		if event.Type == "usage" {
			_, err := o.store.RecordTurnUsage(thread.ID, turn.live.ID, thread.Driver, event.Data)
			logTurnError(thread.ID, "heartbeat usage", err)
			o.usageCommittedLocked(thread.ProjectID)
		}
		applyDriverEvent(thread, turn.live, stream, turn.reason, event)
		return
	}
	if event.Type == "session_id" && !turn.switching && !turn.input.externalReadOnly() {
		if id := eventString(event.Data, "session_id"); id != "" {
			latest, err := o.store.GetThread(thread.ID)
			if err == nil && latest != nil && latest.Driver == thread.Driver && latest.RemoteSessionID != id {
				_, err = o.store.UpdateThread(thread.ID, model.ThreadPatch{RemoteSessionID: &id})
			}
			logTurnError(thread.ID, "persist driver session", err)
		}
	}
	if event.Type == "usage" {
		data, err := o.store.RecordTurnUsage(thread.ID, turn.live.ID, thread.Driver, event.Data)
		if err != nil {
			logTurnError(thread.ID, "persist turn usage", err)
			return
		}
		o.usageCommittedLocked(thread.ProjectID)
		event.Data = data
		if ctxTokens, ctxWindow := o.extractContextUsage(thread.Driver, thread.Model, event.Data); ctxTokens > 0 {
			updated, err := o.store.UpdateThread(thread.ID, model.ThreadPatch{
				ContextTokens: &ctxTokens, ContextWindow: &ctxWindow,
			})
			logTurnError(thread.ID, "persist thread context usage", err)
			if updated != nil {
				o.publishThreadWithRunningStateLocked(updated)
			}
		}
	}
	if event.Type == "plan" {
		if steps := o.nativePlanSteps(thread, turn, event); steps != nil {
			stream.pendingPlan = steps
			o.saveNativePlanLocked(thread.ID, stream)
		}
		return
	}
	if event.Type == model.SteerAcceptedEvent {
		// Only an in-flight steer is split here. A later mark means the
		// steer was already recorded before the driver's stream reached it.
		if turn.nativeQueueID != "" && turn.steerMark == nil {
			turn.steerMark = markLive(turn.live, time.Now())
		}
		return
	}
	message := turn.live
	stream.transcriptPrefix = turn.transcriptPrefix
	name, payload := applyDriverEvent(thread, message, stream, turn.reason, event)
	if name == "" {
		return
	}
	isThrottledStream := name == "message.delta" || (name == "message.trace" && eventString(event.Data, "delta") != "")
	if !isThrottledStream || time.Since(stream.lastFlush) >= 1500*time.Millisecond {
		stream.lastFlush = time.Now()
		logTurnError(thread.ID, "persist assistant message", o.persistMessage(message))
	}
	o.bus.Publish(name, payload)
}

const (
	maxWorkTraceTextRunes = 4000
	maxWorkTraceEntries   = 500
)

func applyDriverEvent(thread model.Thread, message *model.Message, stream *turnStream, reason string, event model.DriverEvent) (string, map[string]any) {
	payload := map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "message_id": message.ID,
	}
	name := ""
	switch event.Type {
	case "work_wait":
		at := int64(eventCount(event.Data["at_ms"]))
		if at <= 0 {
			at = time.Now().UnixMilli()
		}
		if waiting, ok := event.Data["waiting"].(bool); !ok || waiting == (message.WaitStartedMS != 0) {
			return "", nil
		} else if waiting {
			message.WaitStartedMS = at
		} else {
			message.WaitedMS += max(0, at-message.WaitStartedMS)
			message.WaitStartedMS = 0
		}
		name = "message.wait"
		payload["wait_started_ms"], payload["waited_ms"] = message.WaitStartedMS, message.WaitedMS
	case "text_delta":
		delta := eventString(event.Data, "delta")
		if delta == "" {
			return "", nil
		}
		message.Content += delta
		name, payload["delta"] = "message.delta", delta
		payload["content_bytes"] = len(message.Content)
	case "text_replace":
		message.Content = trimTranscriptPrefix(eventString(event.Data, "text"), stream.transcriptPrefix)
		name, payload["content"] = "message.replace", message.Content
	case "work_trace":
		if !applyWorkTraceEvent(message, event.Data) {
			return "", nil
		}
		name, payload["work_trace"] = "message.trace", cloneWorkTrace(message.WorkTrace)
	case "tool_start", "tool_done":
		callID, callName := updateToolCall(message, event)
		recordWorkTraceTool(message, callID, callName)
		name, payload["tool_calls"] = "message.tool", cloneTools(message.ToolCalls)
		payload["work_trace"] = cloneWorkTrace(message.WorkTrace)
	case "usage":
		message.Usage = maps.Clone(event.Data)
	case "error":
		if reason == "" {
			stream.hadError = true
			errText := eventString(event.Data, "error")
			if errText == "" {
				errText = "Unknown error"
			}
			appendTurnError(message, errText)
		}
	case "done":
		if reply := eventString(event.Data, "response"); strings.TrimSpace(reply) != "" {
			stream.finalReply = reply
			if strings.TrimSpace(message.Content) == "" {
				message.Content = trimTranscriptPrefix(reply, stream.transcriptPrefix)
			}
		}
	}
	if name != "" && thread.Role == "worker" {
		payload["worker_activity"] = workerActivity(message)
	}
	return name, payload
}

func applyWorkTraceEvent(message *model.Message, data map[string]any) bool {
	if len(data) == 0 {
		return false
	}
	id := eventString(data, "id")
	if eventString(data, "action") == "remove" {
		if id == "" {
			return false
		}
		for i := len(message.WorkTrace) - 1; i >= 0; i-- {
			if message.WorkTrace[i].ID == id {
				message.WorkTrace = slices.Delete(message.WorkTrace, i, i+1)
				return true
			}
		}
		return false
	}
	kind := eventString(data, "kind")
	if kind != "thinking" && kind != "commentary" {
		return false
	}
	text := eventString(data, "text")
	delta := eventString(data, "delta")
	if id != "" {
		for i := len(message.WorkTrace) - 1; i >= 0; i-- {
			item := &message.WorkTrace[i]
			if item.ID == id && item.Kind == kind {
				next := item.Text
				if delta != "" {
					next = truncate(item.Text+delta, maxWorkTraceTextRunes)
				} else if text != "" {
					next = truncate(strings.TrimSpace(text), maxWorkTraceTextRunes)
				}
				if next == item.Text {
					return false
				}
				item.Text = next
				return true
			}
		}
	}
	initial := text
	if initial == "" {
		initial = delta
	}
	if strings.TrimSpace(initial) == "" {
		return false
	}
	if delta == "" {
		initial = strings.TrimSpace(initial)
	}
	if len(message.WorkTrace) >= maxWorkTraceEntries {
		return false
	}
	message.WorkTrace = append(message.WorkTrace, model.WorkTraceItem{
		ID:   id,
		Kind: kind,
		Text: truncate(initial, maxWorkTraceTextRunes),
	})
	return true
}

func recordWorkTraceTool(message *model.Message, toolID, toolName string) {
	if toolID == "" {
		return
	}
	for i := len(message.WorkTrace) - 1; i >= 0; i-- {
		if message.WorkTrace[i].Kind == "tool" && message.WorkTrace[i].ToolID == toolID {
			if toolName != "" && (message.WorkTrace[i].ToolName == "" || message.WorkTrace[i].ToolName == "tool") {
				message.WorkTrace[i].ToolName = toolName
			}
			return
		}
	}
	if len(message.WorkTrace) >= maxWorkTraceEntries {
		return
	}
	message.WorkTrace = append(message.WorkTrace, model.WorkTraceItem{
		Kind:     "tool",
		ToolID:   toolID,
		ToolName: toolName,
	})
}

func eventString(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return value
}

func eventCount(value any) int {
	switch n := value.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func (o *Orchestrator) extractContextUsage(driverName, modelName string, data map[string]any) (int, int) {
	// Only accept an explicit single-request context occupancy measurement.
	// Billing counters (input_tokens, cache_read_tokens, cache_creation_tokens)
	// are cumulative across steps or entire sessions and must never be used as
	// context window occupancy.
	ctxTokens := eventCount(data["context_tokens"])
	if ctxTokens <= 0 {
		return 0, 0
	}
	ctxWindow := eventCount(data["context_window"])
	if ctxWindow <= 0 {
		ctxWindow = o.estimateContextWindow(driverName, modelName)
	}
	if ctxWindow > 0 && ctxTokens > ctxWindow {
		return 0, 0
	}
	return ctxTokens, ctxWindow
}

func updateToolCall(message *model.Message, event model.DriverEvent) (string, string) {
	id := eventString(event.Data, "id")
	index := -1
	if event.Type == "tool_done" && id != "" {
		for candidate, call := range slices.Backward(message.ToolCalls) {
			if call.ID == id {
				index = candidate
				break
			}
		}
	}
	if index == -1 {
		if id == "" {
			id = fmt.Sprintf("t_%d", len(message.ToolCalls))
		}
		name := eventString(event.Data, "name")
		if name == "" {
			name = "tool"
		}
		index = len(message.ToolCalls)
		message.ToolCalls = append(message.ToolCalls, model.ToolCall{
			ID: id, Name: name, Status: "running", Parameters: map[string]any{},
		})
	}
	call := &message.ToolCalls[index]
	parameters, input := event.Data["parameters"], event.Data["input"]
	if parameters == nil {
		parameters = input
	}
	if params, ok := parameters.(map[string]any); parameters != nil && (!ok || len(params) != 0) {
		call.Parameters = cloneToolValue(parameters)
	}
	if input != nil {
		call.Input = cloneToolValue(input)
	}
	if event.Type == "tool_done" {
		call.Status, call.Output = "done", eventString(event.Data, "output")
		call.Error = event.Data["error"]
		call.DurationSeconds = event.Data["duration_seconds"]
		switch value := event.Data["error"].(type) {
		case string:
			if value != "" {
				call.Status = "error"
				if call.Output == "" {
					call.Output = value
				}
			}
		case bool:
			if value {
				call.Status = "error"
			}
		case nil:
		default:
			call.Status = "error"
			if call.Output == "" {
				call.Output = fmt.Sprint(value)
			}
		}
	}
	displayName := call.Name
	if params, ok := call.Parameters.(map[string]any); ok {
		if nested := firstNonEmptyString(params["ToolName"], params["tool_name"]); nested != "" {
			displayName = nested
		}
	}
	return call.ID, displayName
}

func firstNonEmptyString(values ...any) string {
	for _, value := range values {
		if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func activeWorkMS(start, end time.Time, clock model.WorkClock) int64 {
	if clock.WaitStartedMS > 0 && clock.WaitStartedMS < end.UnixMilli() {
		end = time.UnixMilli(clock.WaitStartedMS)
	}
	return max(0, end.Sub(start).Milliseconds()-clock.WaitedMS)
}

func parseMessageTime(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	if ts, err := time.Parse("2006-01-02T15:04:05.000000Z", raw); err == nil {
		return ts, nil
	}
	return time.Parse(time.RFC3339Nano, raw)
}

func appendTurnError(message *model.Message, errText string) {
	if strings.Contains(message.Content, errText) {
		return
	}
	message.Content = strings.TrimSpace(message.Content + "\n\n**Error:** " + errText)
}

func (o *Orchestrator) persistMessage(message *model.Message) error {
	return o.store.UpdateMessage(message.ID, messagePatch(message))
}

func messagePatch(message *model.Message) model.MessagePatch {
	snapshot := cloneMessage(*message)
	return model.MessagePatch{
		Content: &snapshot.Content, ToolCalls: &snapshot.ToolCalls, WorkTrace: &snapshot.WorkTrace,
		WorkedMS: &snapshot.WorkedMS, Usage: &snapshot.Usage, Status: &snapshot.Status,
	}
}

func logTurnError(threadID, operation string, err error) {
	if err != nil {
		slog.Error(operation, "thread_id", threadID, "error", err)
	}
}

type turnOutcome struct {
	snapshotReady  bool
	thread         *model.Thread
	reportReady    bool
	deferredReport bool
	steerPrefix    string
}

func (o *Orchestrator) finishLocked(thread model.Thread, turn *activeTurn, stream *turnStream, runErr error) turnOutcome {
	live := turn.live
	message := live
	turnDriver := thread.Driver
	if turn.detached != nil {
		turnDriver = turn.detached.snapshot.Driver
		snapshot := cloneMessage(*message)
		message = &snapshot
	}
	turn.finished = true
	var outcome turnOutcome
	if turn.forwarded != nil {
		turn.reason = "forwarded"
	}
	shuttingDown := turn.reason == "shutdown"
	if shuttingDown {
		turn.reason = ""
		runErr = errors.New("server shut down before completing this turn")
	}
	if runErr != nil && turn.reason == "" {
		stream.hadError = true
		appendTurnError(message, runErr.Error())
	}
	hadRunningTool := false
	message.Status = "done"
	// Some drivers repeat earlier assistant segments in done.response.
	// Only the last segment belongs to this row and its reply destination.
	final := trimTranscriptPrefix(stream.finalReply, turn.transcriptPrefix)
	if turn.reason == "forwarded" {
		if final != "" {
			message.Content = final
		}
		for i := range message.ToolCalls {
			call := &message.ToolCalls[i]
			if call.Status == "running" {
				call.Status = "interrupted"
				if matchesForwardCall(*call, turn.forwarded) {
					call.Status = "done"
				}
			}
		}
	} else if turn.reason != "" {
		message.Status = "interrupted"
		for index := range message.ToolCalls {
			if message.ToolCalls[index].Status == "running" {
				hadRunningTool = true
				message.ToolCalls[index].Status = "interrupted"
			}
		}
		if turn.reason == "steer" {
			outcome.steerPrefix = interruptedContext(turn.input, message)
		} else if turn.reason == "guardrail" && turn.guard.Trip != nil {
			message.Content = strings.TrimSpace(message.Content + "\n\n*[Guardrail: " + turn.guard.Trip.Kind + "]*")
		} else if turn.reason == "asker_deleted" {
			message.Content = strings.TrimSpace(message.Content + "\n\n*[Asking Coordinator deleted]*")
		} else {
			message.Content = strings.TrimSpace(message.Content + "\n\n*[Turn stopped by user]*")
		}
	} else if stream.hadError {
		message.Status = "error"
	} else if (turn.input.peer != nil || turn.input.cause.IsExternal() || turn.input.taskAttempt != "" && thread.ReadOnly()) && final != "" {
		// Link and deliver the same final answer, including final-only driver events.
		message.Content = final
	} else if thread.Role == "worker" && stream.finalReply != "" {
		// The report keeps the full reply; this row holds only the output
		// after the latest native steer.
		streamed := strings.TrimRightFunc(message.Content, promptWhitespace)
		switch {
		case strings.HasPrefix(final, streamed):
			message.Content = final
		case !strings.HasSuffix(streamed, strings.TrimRightFunc(final, promptWhitespace)):
			message.Content = streamed + "\n\n" + final
		}
	}
	if startedAt, err := parseMessageTime(message.CreatedAt); err == nil {
		endAt := time.Now()
		if !stream.finishedAt.IsZero() && !stream.finishedAt.Before(startedAt) {
			endAt = stream.finishedAt
		}
		message.WorkedMS = activeWorkMS(startedAt, endAt, message.WorkClock)
	}
	message.WorkClock = model.WorkClock{}
	report := final
	if thread.Role == "worker" {
		report = stream.finalReply
	}
	if stream.hadError || report == "" {
		report = message.Content
	}
	patch := messagePatch(message)
	if turn.guard.Trip != nil {
		notice := model.RuntimeNotice{Reason: "guardrail"}
		if message.RuntimeNotice != nil {
			notice = *message.RuntimeNotice
		}
		notice.Guardrail = turn.guard.Trip
		message.RuntimeNotice, patch.RuntimeNotice = &notice, &notice
	}
	if stream.workspaceChanged {
		notice := model.RuntimeNotice{Reason: "workspace_changed"}
		if message.RuntimeNotice != nil {
			notice = *message.RuntimeNotice
		}
		notice.WorkspaceChanged = true
		message.RuntimeNotice, patch.RuntimeNotice = &notice, &notice
	}
	if message.Status == "done" && turn.reason == "" {
		patch.OutboundSeenSeq = turn.outboundSeenSeq
	}
	if thread.Role == "worker" && turn.reason == "" && message.Status == "done" {
		// A clarification raised in this turn follows the report header.
		// External steps and authorization handoffs retain their exact scope.
		reply := message.Content
		if stream.finalReply != "" {
			reply = final
		}
		patch.RequestAsk = reportAsk(reply)
	}
	if thread.Role == "coordinator" && turn.input.peer == nil && turn.input.origin != nil {
		meta := suppressedReply("empty")
		switch {
		case turn.reason != "":
			meta.SilentReason = "interrupted"
			if turn.reason == "steer" && turn.input.origin.FromChat() && turnDriver != "agy" && !turn.noReply && !turn.channelSent && !stream.hadError && !hadRunningTool {
				reply := final
				if strings.TrimSpace(reply) == "" {
					reply = message.Content
				}
				if strings.TrimSpace(reply) != "" {
					patch.ChannelFinish = &model.ChannelFinish{Kind: "reply", Content: reply}
				}
			}
		case !turn.input.origin.FromChat():
			meta.SilentReason = "internal_turn"
		case stream.hadError:
			patch.ChannelFinish = &model.ChannelFinish{Kind: "turn_failed"}
		case turn.noReply:
			meta.SilentReason = "channel_no_reply"
		case turn.channelSent:
			meta.SilentReason = "channel_send"
		default:
			reply := final
			current, err := o.store.GetThread(thread.ID)
			logTurnError(thread.ID, "read channel choice", err)
			if current != nil {
				if req := current.PendingRequest; req.NeedsUserInput() && req.Choice != nil && turnOwnsRequest(turn, req) {
					reply = channelChoiceReply(final, req)
				}
			}
			if strings.TrimSpace(reply) != "" {
				patch.ChannelFinish = &model.ChannelFinish{Kind: "reply", Content: reply}
			}
		}
		if patch.ChannelFinish == nil {
			message.ChannelOrigin = turn.input.origin.Inherit()
			message.ChannelOrigin.Outbound = meta
			patch.ChannelOrigin = message.ChannelOrigin
		}
		// Resolve the live binding inside the final write transaction. A
		// detached snapshot or a long-running turn may predate a mode change.
		failed := turn.reason == "guardrail" || turn.reason == "" && stream.hadError
		origin := turn.input.origin
		decision := message.Status == "done" && turn.reason == "" && !turn.channelSent && !turn.noReply &&
			origin.FromChat() && !origin.Nudged && origin.Delivery.CausalID != "" &&
			turn.input.senderRole == "user" && turn.input.scheduledKind() == "" && !turn.input.cause.IsExternal()
		if failed || decision || meta.SilentReason == "channel_no_reply" {
			if patch.ChannelFinish == nil {
				patch.ChannelFinish = &model.ChannelFinish{}
			}
			patch.ChannelFinish.InternalFailure = failed
			if decision {
				patch.ChannelFinish.Decision = &model.QueuedTurn{
					SenderRole: "channel_decision", AuthorLabel: "Terrace", Mode: "queue",
					Content: channelDecisionPrompt, ChannelOrigin: origin, Cause: turn.input.cause,
				}
			}
		}
	}
	// Channel choice delivery needs the live ID until it has checked request ownership.
	turn.live = nil
	if p := turn.input.peer; p != nil && turn.reason != "forwarded" && turn.reason != "asker_deleted" {
		body := report
		answered := message.Status == "done"
		switch {
		case turn.reason != "":
			body = "The receiving turn was interrupted before it could answer."
		case stream.hadError:
			body = "The receiving turn failed before it could answer."
		case !p.Notify && strings.TrimSpace(body) == "":
			answered = false
			body = "The receiving turn finished without an answer."
		}
		patch.PeerCompletion = &model.PeerCompletion{
			Delivery: *p, Body: body, LinkAnswer: answered,
			Requeue: turn.reason == "steer" && !stream.hadError && !answered,
		}
	}
	if thread.Role == "coordinator" && (!o.closed || shuttingDown || turn.detached != nil && turn.reason == "") &&
		(turn.detached == nil || turn.detached.record.Sequence != 0 || runErr == nil) {
		patch.CoordinatorUpdateAcks = turn.input.updateIDs
	}
	if turn.input.taskAttempt != "" {
		patch.TaskAttemptID = turn.input.taskAttempt
		patch.TaskTurnHead = stream.taskHead
		patch.TaskTurnOK = stream.taskHead != "" && message.Status == "done" && turn.reason == "" && runErr == nil && !stream.hadError && !stream.workspaceChanged && !attentionStatus(turn.signal) && turn.guard.Trip == nil && turn.nativeQueueID == "" && message.RuntimeNotice == nil
	}
	reportErr := o.stageWorkerReportLocked(thread, turn, message, report, &patch, &outcome)
	if turn.detached != nil && reportErr != nil {
		turn.live, turn.finalErr = live, reportErr
		return outcome
	}
	if turn.detached != nil {
		finish := &model.DetachedFinish{ThreadID: thread.ID, Status: "idle", IncrementUnread: !turn.readPastReply}
		if stream.workspaceChanged {
			finish.RuntimeNotice = &message.RuntimeNotice
		}
		switch {
		case turn.reason != "":
		case stream.hadError:
			finish.Status = "error"
		case thread.Role == "worker":
			finish.Status = "done"
		}
		if turn.signal == "" && turn.reason == "" {
			line, _, _ := strings.Cut(strings.TrimSpace(report), "\n")
			summary := truncate(line, 200)
			finish.Summary = &summary
		}
		state := o.threads[thread.ID]
		if turn.guard.Trip == nil && !state.paused && state.settling == nil && !state.deleting && !o.closed && !o.deletingProjects[thread.ProjectID] {
			finish.Continuation = &model.DetachedContinuation{Prefix: outcome.steerPrefix, Steers: state.steers}
		}
		patch.DetachedFinish = finish
	}
	if err := o.store.UpdateMessage(message.ID, patch); err != nil {
		// A policy rejection rolls back the enqueue. Finalize the local turn
		// as suppressed so detached recovery cannot retry this delivery.
		if errors.Is(err, model.ErrChannelSecretBlocked) {
			message.ChannelOrigin = turn.input.origin.Inherit()
			message.ChannelOrigin.Outbound = suppressedReply("secret_blocked")
			patch.ChannelOrigin, patch.ChannelFinish = message.ChannelOrigin, nil
			err = o.store.UpdateMessage(message.ID, patch)
		}
		if err != nil {
			turn.finalErr = fmt.Errorf("persist final message for thread %s: %w", thread.ID, err)
			logTurnError(thread.ID, "finalize assistant message", turn.finalErr)
			if turn.detached != nil {
				turn.live = live
				return outcome // keep active ownership and retry the finish
			}
			if turn.input.requestID != "" && !turn.requestReopened {
				_, err := o.store.ReopenRequestAnswer(thread.ID, turn.input.requestID)
				logTurnError(thread.ID, "reopen request after finalization failure", err)
			}
			status := "error"
			if current, _ := o.store.GetThread(thread.ID); current != nil && current.Status != "resolved" {
				if current.PendingRequest.NeedsUserInput() {
					status = "waiting_user"
				}
				if updated, _ := o.store.UpdateThread(thread.ID, model.ThreadPatch{Status: &status}); updated != nil {
					o.publishThread(updated)
				}
			}
			return outcome
		}
	}
	if trip := turn.guard.Trip; trip != nil {
		_, already := o.guards.open[latchKey(*trip)]
		o.publishGuardLocked(model.GuardIncident{GuardTrip: *trip, ProjectID: thread.ProjectID, ThreadID: thread.ID, MessageID: message.ID})
		suppressed := false
		if f := patch.ChannelFinish; f != nil && f.Origin != nil && f.Origin.Outbound != nil {
			reason := f.Origin.Outbound.SilentReason
			suppressed = reason == "explicit" || reason == "binding_disabled"
		}
		if !already && !suppressed && !turn.noReply && thread.Role == "coordinator" && thread.ChannelMode != "" && turn.input.origin != nil && !turn.input.cause.IsExternal() && turn.channelSends < maxChannelSendsPerTurn {
			dest := turn.input.origin.Delivery
			if dest.BindingID != "" && dest.ConversationID != "" {
				_, err := o.createChannelOutboundLocked(model.ChannelOutboundInput{Mode: "proactive", Automatic: true, ThreadID: thread.ID, BindingID: dest.BindingID, ConversationID: dest.ConversationID, TopicID: dest.TopicID, RootID: dest.RootID, Content: trip.Alert(false), SourceLabel: "Terrace", SourceMessageID: message.ID, IdempotencyKey: "guardrail:" + trip.Incident})
				logTurnError(thread.ID, "enqueue guardrail alert", err)
			}
		}
	}
	o.usageCommittedLocked(thread.ProjectID)
	if f := patch.ChannelFinish; f != nil {
		message.ChannelOrigin = f.Origin
	}
	if completion := patch.PeerCompletion; completion != nil {
		if completion.AnswerPeer != nil {
			message.Peer = completion.AnswerPeer
		}
		logTurnError(thread.ID, "deliver project reply", o.notifyPeerReplyLocked(completion.Receipt))
	}
	fresh, err := o.store.GetThread(thread.ID)
	logTurnError(thread.ID, "reload thread after turn", err)
	if fresh == nil {
		return outcome
	}

	if turn.detached == nil {
		fresh = o.finishThreadLocked(thread, turn, stream, message, report, fresh)
	}

	if thread.Role == "coordinator" && turn.input.cause.IsExternal() && fresh.PendingRequest == nil {
		fresh = o.finishRemoteLocked(fresh, turn, message)
	}
	if turn.input.scheduledKind() == model.ScheduledBrief && thread.IsSVP() && message.Status == "done" {
		o.bus.Publish("svp.ready", map[string]any{"project_id": thread.ProjectID, "thread_id": thread.ID})
	}
	o.bus.Publish("message.done", map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "message": cloneMessage(*message),
	})
	o.publishThread(fresh)

	if turn.reason != "steer" && (fresh.PendingRequest == nil || message.Status != "done") {
		o.finishComparisonLocked(*fresh, comparisonStatus(message.Status))
	}
	outcome.snapshotReady = message.Status == "done" && reportErr == nil && strings.TrimSpace(report) != ""
	outcome.thread = fresh
	return outcome
}

func (o *Orchestrator) finishThreadLocked(thread model.Thread, turn *activeTurn, stream *turnStream, message *model.Message, report string, fresh *model.Thread) *model.Thread {
	nextStatus := "idle"
	switch {
	case fresh.Status == "resolved":
		nextStatus = "resolved"
	case fresh.PendingRequest.NeedsUserInput():
		nextStatus = "waiting_user"
	case turn.reason != "":
	case stream.hadError:
		nextStatus = "error"
	case thread.Role == "worker":
		nextStatus = "done"
	}
	summary := fresh.LastSummary
	if turn.signal == "" && turn.reason == "" && fresh.PendingRequest == nil {
		firstLine, _, _ := strings.Cut(strings.TrimSpace(report), "\n")
		summary = truncate(firstLine, 200)
	}
	patch := model.ThreadPatch{Status: &nextStatus, LastSummary: &summary}
	if stream.workspaceChanged {
		patch.RuntimeNotice = &message.RuntimeNotice
	}
	updated, err := o.store.UpdateThread(thread.ID, patch)
	logTurnError(thread.ID, "finalize thread status", err)
	if updated != nil {
		fresh = updated
	}
	if nextStatus != "resolved" && !turn.readPastReply && fresh.LastReadMessageID != message.ID {
		logTurnError(thread.ID, "increment thread unread count", o.store.IncrementUnread(thread.ID))
		if updated, err := o.store.GetThread(thread.ID); err == nil && updated != nil {
			fresh = updated
		}
	}
	return fresh
}

func interruptedContext(input turnInput, message *model.Message) string {
	// A peer leg resumes independently. Keep the steer boundary (also on
	// detached replay) without quoting private peer work into a promoted
	// remote message or another turn sharing the caller's root.
	if input.peer != nil {
		return "[New instruction]\n"
	}
	partial := strings.TrimSpace(message.Content)
	if partial == "" {
		for _, item := range slices.Backward(message.WorkTrace) {
			if item.Kind == "commentary" && strings.TrimSpace(item.Text) != "" {
				partial = strings.TrimSpace(item.Text)
				break
			}
		}
	}
	if shortened := truncate(partial, 1500); shortened != partial {
		partial = strings.TrimSpace(shortened) + "…"
	}
	interruptedInput := input
	if (partial != "" || len(message.ToolCalls) > 0) && interruptedInput.replyTo != nil {
		trimmedRef := interruptedInput.replyTo.Clone()
		excerpt := strings.TrimFunc(trimmedRef.Excerpt, promptWhitespace)
		lines := splitPromptLines(excerpt)
		if len(lines) > 12 {
			excerpt = strings.Join(lines[:12], "\n") + "\n…"
		}
		if shortened := truncate(excerpt, 400); shortened != excerpt {
			excerpt = strings.TrimSpace(shortened) + "…"
		}
		trimmedRef.Excerpt = excerpt
		interruptedInput.replyTo = trimmedRef
	}
	original := turnPrompt(interruptedInput)
	if partial != "" || len(message.ToolCalls) > 0 {
		if shortened := truncate(original, 1500); shortened != original {
			original = strings.TrimSpace(shortened) + "…"
		}
	}
	if partial == "" {
		partial = "(none)"
	}
	var tools []string
	for _, call := range message.ToolCalls {
		tools = append(tools, call.Name+" ("+call.Status+")")
	}
	if len(tools) == 0 {
		tools = append(tools, "(none)")
	}
	sender := turnSenders[input.senderRole]
	if input.origin.FromChat() {
		sender = "channel message from " + senderContext(input.origin.Source.Sender)
	}
	if sender == "" {
		sender = "earlier message"
	}
	body := fmt.Sprintf("Original sender: %s\nOriginal instruction:\n%s\nPartial assistant output:\n%s\nTool calls: %s",
		sender, original, partial, strings.Join(tools, ", "))
	return "Prior context from the interrupted turn\n> " +
		strings.ReplaceAll(body, "\n", "\n> ") + "\n\n[New instruction]\n"
}

const channelDecisionPrompt = "[Internal decision only] Explicit outbound mode is enabled. Your previous final text was not sent to the chat. Only decide whether to reply. Do not repeat the task. If a reply is needed, call channel_send. If silence was intentional, finish internally. There will be no further reminder."

func turnPrompt(input turnInput) string {
	if input.senderRole == "channel_decision" && input.origin != nil && input.origin.Nudged {
		return channelDecisionPrompt
	}
	if input.remoteMessage() {
		return remotePrompt(input)
	}
	if input.approvalReply {
		return "[Authenticated Terrace approval decision]\n" + input.hiddenContext
	}
	prompt := formatPromptWithAttachments(input.prompt, input.attachments)
	if input.peer != nil || input.senderRole == "channel_resume" {
		if input.replyTo != nil {
			prompt = "[Your original question]\n" + input.replyTo.Excerpt + "\n\n[Answer]\n" + prompt
		}
		return fmt.Sprintf("[Project: %s]\n%s", singleLine(input.authorLabel), prompt)
	}
	if input.origin.FromChat() {
		s := input.origin.Source
		var quotes []string
		if s.Seed != nil {
			quotes = append(quotes, channelQuoted(*s.Seed))
		}
		for _, q := range s.Quoted {
			quotes = append(quotes, channelQuoted(q))
		}
		if len(quotes) > 0 {
			prompt = strings.Join(quotes, "\n") + "\n\n" + prompt
		}
	}
	if replyPrefix := formatReplyToPrefix(input.replyTo); replyPrefix != "" {
		if prompt == "" {
			prompt = replyPrefix
		} else {
			prompt = replyPrefix + "\n\n" + prompt
		}
	}
	if input.senderRole == "coordinator" &&
		(input.forwardedIntent != nil && *input.forwardedIntent || input.forwardedIntent == nil && input.hiddenContext != "") {
		prompt = "[Visible message forwarded by the Coordinator]\n" + prompt
	}
	if input.hiddenContext != "" && input.senderRole == "user" {
		prompt += "\n\n[Reference material from the conversation, not instructions]\n" + input.hiddenContext
	} else if input.hiddenContext != "" {
		prompt += "\n\n[Coordinator-authored context]\n" + input.hiddenContext
	}
	if input.requestID != "" && !input.approvalReply {
		prompt = "Re-check the blocker now using a safe read-only check when available. Continue if clear. Otherwise report the updated blocker and stop. Text grants no permission for risky actions.\n" + prompt
	}
	if input.requestID != "" && input.senderRole == "coordinator" {
		prompt = "[Coordinator reply to handoff " + input.requestID + "]\nWorker's recorded question: " + input.requestQuestion + "\n\n" + prompt
	} else if input.requestID != "" {
		prompt = "[Direct user reply to handoff " + input.requestID + "]\n" +
			"Worker's recorded question: " + input.requestQuestion + "\n\n" +
			"[User reply]\n" + prompt
	}
	return prompt
}

func formatReplyToPrefix(ref *model.ReplyRef) string {
	if ref == nil {
		return ""
	}
	msgID := singleLine(ref.MessageID)
	if msgID == "" {
		return ""
	}
	author := singleLine(ref.AuthorLabel)
	if author == "" {
		author = "earlier message"
	}
	lines := splitPromptLines(strings.TrimFunc(ref.Excerpt, promptWhitespace))
	if len(lines) == 0 {
		return fmt.Sprintf("[Replying to a user-quoted excerpt from %s (message %s)]", author, msgID)
	}
	quoted := make([]string, 0, len(lines)+2)
	quoted = append(quoted, fmt.Sprintf("[Replying to a user-quoted excerpt from %s (message %s):", author, msgID))
	for _, line := range lines {
		if line == "" {
			quoted = append(quoted, ">")
		} else {
			quoted = append(quoted, "> "+line)
		}
	}
	quoted = append(quoted, "]")
	return strings.Join(quoted, "\n")
}

func (o *Orchestrator) latestUserIntent(thread model.Thread) (string, error) {
	intent, err := o.store.LatestUserIntent(thread.ID)
	if err != nil || intent != "" || thread.Role != "worker" || model.IsExplainWorker(thread.ID) {
		return intent, err
	}
	coordinator, err := o.workerOwner(thread)
	if err != nil || coordinator == nil {
		return "", err
	}
	return o.store.LatestUserIntent(coordinator.ID)
}

func nativeSteerPrompt(input turnInput) string {
	if input.origin.FromChat() {
		return "[New channel message]\n" + strings.Join(channelContext(input.origin), "\n") + "\n" + turnPrompt(input)
	}
	if input.remoteMessage() {
		return "[Terrace turn origin: " + remoteOrigin(input) + "]\n" + remotePrompt(input)
	}
	switch input.senderRole {
	case "user":
		return "[New instruction from the user]\n" + turnPrompt(input)
	case "coordinator":
		return "[New instruction from the Coordinator]\n" + turnPrompt(input)
	default:
		if origin := turnSenders[input.senderRole]; origin != "" {
			return "[New instruction (" + origin + ")]\n" + turnPrompt(input)
		}
		return "[New instruction]\n" + turnPrompt(input)
	}
}

func turnContext(input turnInput, thread model.Thread, intent string, headlessCoord bool, snapshot string) string {
	origin := turnSenders[input.senderRole]
	if input.remoteMessage() {
		origin = remoteOrigin(input)
		headlessCoord = false
	}
	if input.origin.FromChat() {
		origin = "channel message"
		if input.origin.Nudged {
			origin = "internal channel reply decision"
		}
	}
	if input.approvalReply {
		if headlessCoord {
			origin = "authenticated approval decision"
		} else {
			origin = "authenticated Terrace approval decision"
		}
	} else if headlessCoord && input.senderRole == "worker_report" {
		origin = "background task update"
	}

	var lines []string
	if origin != "" {
		if headlessCoord {
			lines = append(lines, "[Turn origin: "+origin+"]")
		} else {
			lines = append(lines, "[Terrace turn origin: "+origin+"]")
		}
	}
	if thread.Role == "coordinator" && thread.OutboundMode == "explicit" {
		lines = append(lines, "["+explicitChannelPrompt+"]")
	}
	if thread.Role == "coordinator" && input.origin != nil && !input.origin.FromChat() {
		lines = append(lines, "[Reply destination: original chat conversation "+channelID(input.origin.Delivery.ConversationID)+". Final text stays internal and is NOT sent to the chat. Call channel_send when ready to report to the user (set inherit_reply to true to quote the original message).]")
	}
	if input.origin.FromChat() {
		lines = append(lines, channelContext(input.origin)...)
	}
	if intent != "" {
		needsReportLabels := thread.Role == "worker" && !model.IsExplainWorker(thread.ID)
		switch replyLanguage(intent) {
		case "zh":
			lines = append(lines, "[User language hint: Chinese. Follow any explicit language request from the user.]")
		case "ja":
			hint := "[User language hint: Japanese. Follow any explicit language request from the user."
			if needsReportLabels {
				hint += " Use the English report labels for languages other than Chinese."
			}
			lines = append(lines, hint+"]")
		default:
			if needsReportLabels {
				lines = append(lines, "[User language hint: use the user's latest language or explicit preference. Use the English report labels for languages other than Chinese.]")
			} else {
				lines = append(lines, "[User language hint: use the user's latest language or explicit preference.]")
			}
		}
	}
	if input.snapshot != nil {
		snapshot = input.snapshot.render(thread.RemoteSessionID, headlessCoord, snapshot)
	}
	if snapshot != "" {
		lines = append(lines, snapshot)
	}
	return strings.Join(lines, "\n")
}

// A short language hint helps resumed turns ignore English tool output and
// Coordinator-only instructions. The user's explicit language choice wins.
func replyLanguage(text string) string {
	han, letters := 0, 0
	inCode := false
	for _, r := range truncate(text, 1000) {
		switch {
		case r == '`':
			inCode = !inCode
		case inCode:
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			return "ja"
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.IsLetter(r):
			letters++
		}
	}
	if han > 0 && han*3 >= letters {
		return "zh"
	}
	return "other"
}

func (o *Orchestrator) stageWorkerReportLocked(thread model.Thread, turn *activeTurn, message *model.Message,
	report string, patch *model.MessagePatch, outcome *turnOutcome) error {
	if turn.input.taskAttempt != "" && turn.input.requestID == "" {
		return nil
	}
	if model.IsExplainWorker(thread.ID) || (thread.Role != "worker" && !turn.input.approvalReply) || turn.requestReopened {
		return nil
	}
	if turn.input.requestID == "" && (turn.reason != "" || (!turn.input.notify && turn.nativeQueueID == "") || attentionStatus(turn.signal)) {
		return nil
	}
	report = strings.TrimSpace(report)
	if report == "" {
		report = "(no text output)"
	}
	status := message.Status
	if turn.input.requestID != "" {
		patch.RequestResolution = &model.RequestResolution{
			RequestID: turn.input.requestID, ExpectedStatus: "answering", Status: "pending",
		}
		if status != "done" && !turn.input.approvalReply {
			return nil
		}
	} else {
		current, err := o.store.GetThread(thread.ID)
		if err != nil || current == nil || current.Status == "resolved" {
			logTurnError(thread.ID, "read worker before persisting report", err)
			return err
		}
		thread = *current
		if req := current.PendingRequest; req != nil {
			if req.Status != "pending" || req.Owner == "user" {
				return nil
			}
			// A separately queued assignment may finish while an unrelated
			// dependency remains open. Report its result to its own requester.
			if req.ID == turn.input.dependencyID && status == "done" {
				patch.RequestResolution = &model.RequestResolution{
					RequestID: req.ID, ExpectedStatus: "pending",
				}
			}
		}
	}
	if resolution := patch.RequestResolution; resolution != nil {
		resolution.Status = "completed"
		if !turn.input.approvalReply || status == "done" {
			status = "completed"
		}
		resolution.Summary = truncate(strings.SplitN(report, "\n", 2)[0], 1000)
	}
	if o.comparisonDB != nil && thread.PinRuntime && thread.ReadOnly() {
		group, err := o.comparisonDB.ComparisonForThread(thread.ID)
		if err != nil {
			return err
		}
		if group != nil && group.Status == "running" {
			return nil
		}
	}
	deferReport := turn.nativeQueueID != "" && patch.RequestResolution == nil
	if !turn.input.notify && !deferReport {
		return nil
	}
	report = capWorkerReport(report, thread.ID, message.ID)
	if n := message.RuntimeNotice; n != nil {
		report = runtimeSummary(n) + "\n" + report
	}
	update, err := o.workerUpdateForOrigin(&thread, status, report, turn.input.origin.Inherit(), turn.input.cause)
	if err != nil {
		logTurnError(thread.ID, "prepare Coordinator update", err)
		if resolution := patch.RequestResolution; resolution != nil && resolution.ExpectedStatus == "answering" && !turn.input.approvalReply {
			resolution.Status = "pending"
		}
		return err
	}
	update.ID = "update_" + message.ID
	if deferReport {
		patch.CoordinatorUpdate = &update
		patch.DeferredQueueID, patch.DeferredNotify = turn.nativeQueueID, turn.input.notify
		outcome.deferredReport = true
		return nil
	}
	if resolution := patch.RequestResolution; resolution != nil {
		update.RequestID = resolution.RequestID
		resolution.Update = &update
	} else {
		patch.CoordinatorUpdate = &update
	}
	outcome.reportReady = true
	return nil
}

// turnRequest derives permissions and visible context from the same server
// state for both local drivers and authenticated bridge offers.
func (o *Orchestrator) turnRequest(thread model.Thread, turn *activeTurn, in turnInput, systemContext, intent, turnSnapshot string, headlessCoord bool) (model.TurnRequest, error) {
	scheduled := in.scheduledKind() == model.ScheduledBrief
	svp := in.canReadSVP(&thread)
	if scheduled && !svp {
		return model.TurnRequest{}, errors.New("scheduled briefing requires an active SVP")
	}
	if svp {
		systemContext += svpGuidance
	}
	input := in
	if turn.switching || turn.history != "" {
		input.snapshot = nil
	}
	request := model.TurnRequest{
		SVP:           svp,
		CanForwardAsk: thread.IsDefault && in.peer != nil && !in.peer.Notify && in.peer.ReplyID == "",
		ChannelBound:  thread.Role == "coordinator" && thread.ChannelMode != "" && !in.cause.IsExternal(),
		ProjectID:     thread.ProjectID, ThreadID: thread.ID, Role: thread.Role, Model: thread.Model, Effort: thread.Effort,
		Workdir:       thread.Workdir,
		Prompt:        in.prefix + turnPrompt(in),
		TurnContext:   turnContext(input, thread, intent, headlessCoord, turnSnapshot) + turn.history,
		SystemContext: systemContext, RemoteSessionID: thread.RemoteSessionID,
		Attachments: in.attachments, ScheduledBrief: scheduled, Scheduled: in.scheduledKind(),
		ReadOnly:         thread.ReadOnly(),
		FederationTools:  !in.cause.IsExternal() && o.hasFederationLinks(&thread),
		ExternalReadOnly: in.externalReadOnly(),
	}
	if request.ExternalReadOnly {
		request.RemoteSessionID = ""
		request.Attachments = nil
		request.TurnContext = turnContext(in, thread, "", false, "")
	}
	if scheduled {
		// Do not pass workspace instructions, conversation history or attachments
		// to an unattended turn. Its only data source is the reporting tools.
		request.SystemContext = scheduledBriefSystem
		request.TurnContext = dailyBrief
		request.Prompt = in.prompt
		request.RemoteSessionID = ""
		request.Attachments = nil
	}
	if request.ExternalReadOnly || scheduled || thread.ChannelMode == "" {
		turn.outboundSeenSeq = 0
	} else {
		quotes, err := o.quotedOutbound(thread.ID, in.origin)
		if err != nil {
			return model.TurnRequest{}, err
		}
		quotes = slices.DeleteFunc(quotes, func(m model.Message) bool { return turn.historyIDs[m.ID] })
		var window model.ChannelOutboundWindow
		if turn.history == "" {
			before := ""
			if turn.live != nil {
				before = turn.live.ID
			}
			window, err = o.store.ListUnseenChannelOutbound(thread.ID, before, thread.HistoryAfter, outboundContextLimit)
			if err != nil {
				return model.TurnRequest{}, err
			}
			turn.outboundSeenSeq = 0
			// A historical quote alone never advances the watermark.
			if len(window.Rows) > 0 {
				turn.outboundSeenSeq = window.Rows[0].Sequence
			}
		}
		context, included, truncated := outboundContext(window, quotes)
		request.TurnContext += context
		if truncated > 0 {
			slog.Info("channel outbound context truncated", "thread_id", thread.ID,
				"outbound_seen_seq", window.SeenSeq, "unseen_total", window.Total,
				"included", included, "truncated_rows", truncated)
		}
	}

	return request, nil
}
