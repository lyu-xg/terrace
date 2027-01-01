package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

var (
	errDetachedShutdown = errors.New("detached turn reader is shutting down")
	errMissingExit      = errors.New("detached supervisor disappeared without a complete exit record")
)

type detachedStore interface {
	CreateDetachedMessage(model.Message, model.DetachedTurn, *model.Message, []string) (*model.Message, *model.Message, error)
	ListDetachedTurns() ([]model.DetachedTurn, error)
	ListDetachedContinuations() ([]model.DetachedContinuation, error)
	ClearDetachedContinuation(threadID, messageID string) error
	SetDetachedPID(string, int) error
	SetDetachedState(string, string) error
	UpdateDetachedThread(string, model.ThreadPatch, string, string) (*model.Thread, error)
	CheckpointDetachedTurn(model.DetachedTurn, int64, model.DetachedCheckpoint) (*model.Message, error)
}

type detachedTurn struct {
	record    model.DetachedTurn
	files     runner.Turn
	started   bool
	snapshot  detachedState
	steerWait chan struct{}
}

// Persist the context used to resume scheduling and settle the existing
// transcript. The supervisor gets its separate launch request through stdin.
type detachedState struct {
	ExecPolicy     *model.ExecutionPolicy `json:"exec_policy,omitempty"`
	RequestAnchors map[string]string      `json:"request_anchors,omitempty"`

	Scheduled                                                                           model.ScheduledKind  `json:",omitempty"`
	ScheduleRevision                                                                    int                  `json:",omitempty"`
	TaskAttempt                                                                         string               `json:",omitempty"`
	Guard                                                                               model.GuardState     `json:",omitzero"`
	SteeredMessageIDs                                                                   []string             `json:",omitempty"`
	InitialStatus                                                                       string               `json:",omitempty"`
	BridgeWorkspace                                                                     *bridge.Workspace    `json:",omitempty"`
	BridgeAttachments                                                                   []bridge.Attachment  `json:",omitempty"`
	BridgeExit                                                                          *runner.Exit         `json:",omitempty"`
	OutboundSeenSeq                                                                     int64                `json:",omitempty"`
	Clock                                                                               model.WorkClock      `json:",omitzero"`
	Cause                                                                               *model.RoutingCause  `json:",omitempty"`
	Restricted                                                                          bool                 `json:",omitempty"`
	Origin                                                                              *model.ChannelOrigin `json:",omitempty"`
	NoReply                                                                             bool                 `json:",omitempty"`
	ChannelSent                                                                         bool                 `json:",omitempty"`
	ChannelSends                                                                        int                  `json:",omitempty"`
	Peer                                                                                *model.PeerDelivery  `json:",omitempty"`
	AgentGroup                                                                          model.DetachedAgentGroup
	Prompt, SenderRole, HiddenContext, RequestID, RequestQuestion, DependencyID, Prefix string
	Driver, Model                                                                       string
	Effort                                                                              string `json:",omitempty"`
	MaxOffline                                                                          time.Duration
	Attachments                                                                         []model.Attachment
	ReplyTo                                                                             *model.ReplyRef `json:",omitempty"`
	UpdateIDs                                                                           []string
	ForwardedUserIntent                                                                 *bool `json:",omitempty"`
	Notify, ReadPastReply, RequestReopened                                              bool
	ApprovalReply, ExplicitPlan                                                         bool
	Signal, Reason                                                                      string
	Steers                                                                              []string
	NativeID                                                                            string
	SoftOnly                                                                            bool `json:",omitempty"`
	FinalReply                                                                          string
	HadError                                                                            bool
	TranscriptPrefix                                                                    []string   `json:",omitempty"`
	SteerMark                                                                           *steerMark `json:",omitempty"`
}

func (o *Orchestrator) startDetachedLocked(thread *model.Thread, state *threadState, in turnInput) error {
	heartbeat := in.scheduledKind() == model.ProjectHeartbeat
	if heartbeat {
		if !model.IsHeartbeatThread(thread.ID) || !in.cause.ScheduledRoot() || !in.preRecorded || len(in.queueIDs) > 0 {
			return model.ErrScheduleInvalid
		}
	} else if err := o.applyTurnOptionsLocked(thread, in); err != nil {
		return err
	}
	if o.runner == nil || o.detachedStore == nil {
		return errors.New("detached turn storage is unavailable")
	}
	id, err := o.runner.Allocate()
	if err != nil {
		return err
	}
	files, err := o.runner.Turn(id)
	if err != nil {
		return err
	}
	snapshot := o.detachedSnapshot(thread, state, in)
	snapshot.MaxOffline = o.runner.MaxOffline()
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	token := ""
	if !heartbeat {
		token = o.tokens.Issue(thread.ProjectID, thread.ID, thread.Role)
	}
	record := model.DetachedTurn{MessageID: id, ThreadID: thread.ID, Token: token, State: string(data),
		ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), Version: o.runner.Version()}
	if !heartbeat && o.drivers != nil {
		if driver, err := o.drivers(thread.Driver); err == nil && driver != nil {
			record.NativeSteer = driver.SupportsNativeSteer()
		}
	}
	return o.commitDetachedLocked(thread, state, in, record, files, snapshot, nil)
}

func (o *Orchestrator) detachedSnapshot(thread *model.Thread, state *threadState, in turnInput) detachedState {
	return detachedState{
		Scheduled: in.scheduledKind(), ScheduleRevision: in.scheduleRevision, Restricted: !o.unrestrictedAgents || in.scheduledKind() == model.ProjectHeartbeat,
		TaskAttempt: in.taskAttempt, Origin: in.origin, Cause: in.cause, Steers: slices.Clone(state.steers), Peer: in.peer, Prompt: in.prompt, SenderRole: in.senderRole, HiddenContext: in.hiddenContext, Attachments: in.attachments,
		ReplyTo:             in.replyTo.Clone(),
		ForwardedUserIntent: in.forwardedIntent,
		Driver:              thread.Driver, Model: thread.Model, Effort: thread.Effort,
		RequestID: in.requestID, RequestQuestion: in.requestQuestion, DependencyID: in.dependencyID,
		UpdateIDs: in.updateIDs, Prefix: in.prefix, Notify: in.notify, ApprovalReply: in.approvalReply,
	}

}
func (o *Orchestrator) commitDetachedLocked(thread *model.Thread, state *threadState, in turnInput, record model.DetachedTurn, files runner.Turn, snapshot detachedState, remote *bridgeTurn) error {
	id, token := record.MessageID, record.Token
	message := model.Message{ChannelOrigin: in.origin.Inherit(), Cause: in.cause, PeerOrigin: in.peer.UserOrigin(), ID: id, ThreadID: thread.ID, Role: "assistant",
		AuthorLabel: model.AssistantAuthorLabel(thread.Driver, thread.Model), Status: "streaming"}
	var input *model.Message
	if !in.preRecorded {
		value := turnInputMessage(thread, in)
		input = &value
	}
	created, recorded, err := o.detachedStore.CreateDetachedMessage(message, record, input, in.queueIDs)
	if err != nil {
		o.tokens.Revoke(token)
		return err
	}
	turn := state.active
	if remote == nil {
		ctx, cancel := context.WithCancel(context.Background())
		turn = &activeTurn{input: in, ctx: ctx, cancel: cancel, done: make(chan struct{}), token: token}
	}
	userMessageID := ""
	var userMessage *model.Message
	if recorded != nil {
		userMessageID = recorded.ID
		cloned := cloneMessage(*recorded)
		userMessage = &cloned
	}
	turn.project, turn.guard = thread.ProjectID, snapshot.Guard
	turn.userMessageID, turn.userMessage, turn.live, turn.recorded = userMessageID, userMessage, created, true
	turn.detached = &detachedTurn{record: record, files: files, snapshot: snapshot, started: remote != nil}
	state.active = turn
	thread.Status, thread.UpdatedAt = "running", created.CreatedAt
	if recorded != nil && !in.remoteMessage() {
		payload := map[string]any{
			"project_id": thread.ProjectID, "thread_id": thread.ID, "message": recorded,
		}
		if len(in.queueIDs) > 0 {
			payload["queue_ids"] = slices.Clone(in.queueIDs)
		}
		o.bus.Publish("message.created", payload)
		if recorded.Role == "user" && !recorded.ChannelOrigin.FromChat() {
			thread.LastReadMessageID, thread.ReadWatermarkSet, thread.UnreadCount = recorded.ID, true, 0
			thread.ManualReadMarker = false
			o.PublishThreadRead(thread)
		}
	}
	o.bus.Publish("message.created", map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "message": cloneMessage(*created),
	})
	o.publishThread(thread)
	if remote == nil {
		go o.runNewDetached(*thread, state, turn)
	}
	return nil
}

func (o *Orchestrator) runNewDetached(thread model.Thread, state *threadState, turn *activeTurn) {
	defer turn.cancel()
	var stream turnStream
	err := o.runWithFallback(thread, turn, &stream)
	o.completeTurn(thread, state, turn, &stream, err)
}

func (o *Orchestrator) reattachLocked() error {
	if o.detachedStore == nil {
		return errors.New("detached turn storage is unavailable")
	}
	records, err := o.detachedStore.ListDetachedTurns()
	if err != nil {
		return err
	}
	for _, record := range records {
		if state := o.threads[record.ThreadID]; state != nil && state.active != nil {
			continue
		}
		if err := o.reattachTurnLocked(record); err != nil {
			return fmt.Errorf("reattach detached turn for %s: %w", record.ThreadID, err)
		}
	}
	go o.sweepDetached()
	return nil
}

func (o *Orchestrator) reattachTurnLocked(record model.DetachedTurn) error {
	var thread *model.Thread
	var err error
	private := model.IsHeartbeatThread(record.ThreadID)
	if private {
		thread, err = o.schedules().HeartbeatThread(record.ThreadID)
	} else {
		thread, err = o.store.GetThread(record.ThreadID)
	}
	if err != nil {
		return err
	}
	message, err := o.store.GetThreadMessage(record.ThreadID, record.MessageID)
	if err != nil {
		return err
	}
	if thread == nil || message == nil || message.Status != "streaming" {
		return errors.New("detached turn has no streaming transcript")
	}
	files, err := o.runner.Turn(record.MessageID)
	if err != nil {
		return err
	}
	detached := &detachedTurn{record: record, files: files, started: true}
	if err := json.Unmarshal([]byte(record.State), &detached.snapshot); err != nil && !private {
		return err
	} else if err != nil {
		detached.snapshot = detachedState{}
	}
	s := detached.snapshot
	if private || s.Scheduled == model.ProjectHeartbeat {
		if !private || s.Scheduled != model.ProjectHeartbeat || !s.Restricted || !s.Cause.ScheduledRoot() ||
			!s.Cause.SameCause(message.Cause) || s.ScheduleRevision < 1 || record.BridgeID != "" || record.NativeSteer || record.Token != "" ||
			len(s.Steers) > 0 || s.NativeID != "" || s.Peer != nil || s.Origin != nil || s.TaskAttempt != "" ||
			s.Driver != thread.Driver || s.Model != thread.Model || driverReadOnlyHardness(s.Driver) != "strict" ||
			s.Guard.ExecutionID != message.ID || s.Guard.ThreadID != thread.ID ||
			s.Guard.WallMinutes < 1 || s.Guard.WallMinutes > 5 || s.Guard.StartedAt.IsZero() ||
			o.schedules().ValidateHeartbeat(thread.ID, message.ID, s.ScheduleRevision, s.Cause) != nil {
			// Never replay an ambiguous or revoked private execution.
			_ = files.Stop("stop")
			status := "interrupted"
			return o.store.UpdateMessage(message.ID, model.MessagePatch{Status: &status, DetachedFinish: &model.DetachedFinish{ThreadID: thread.ID, Status: "idle"}})
		}
	}
	if reason := files.StopReason(); reason != "" && (s.Reason == "" || s.Reason == "forwarded" && reason != "forwarded") {
		s.Reason, detached.snapshot.Reason = reason, reason
	}
	// A transfer may have committed before the old runner checkpointed its stop.
	var forwarded *model.PeerHop
	if p := s.Peer; p != nil && p.ReplyID == "" && !p.Notify && thread.IsDefault {
		sent, err := o.store.GetThreadMessage(p.Sender, p.ID)
		if err != nil {
			return err
		}
		if sent != nil {
			forwarded = p.ForwardReceipt(sent.Peer)
		} else {
			// A's deletion removes its sent card. B's surviving incoming
			// card can still distinguish a committed transfer from a lost asker.
			incoming, err := o.store.GetThreadMessage(thread.ID, p.RequestID)
			if err != nil {
				return err
			}
			if incoming != nil {
				forwarded = p.ForwardReceipt(incoming.Peer)
			}
		}
		// Preserve an explicit Stop that happened after the transfer.
		if s.Reason == "" {
			switch {
			case forwarded != nil:
				s.Reason = "forwarded"
			case sent == nil:
				s.Reason = "asker_deleted"
			}
			detached.snapshot.Reason = s.Reason
		}
	}
	message.WorkClock = s.Clock
	if s.NativeID != "" {
		detached.steerWait = make(chan struct{})
	}
	ctx, cancel := context.WithCancel(context.Background())
	turn := &activeTurn{
		ctx: ctx, cancel: cancel, done: make(chan struct{}), recorded: true, live: message, detached: detached,
		guard: s.Guard, project: thread.ProjectID, catchingUp: record.BridgeID == "",
		forwarded: forwarded, reason: s.Reason, signal: s.Signal, token: record.Token, requestReopened: s.RequestReopened,
		readPastReply: s.ReadPastReply, explicitPlan: s.ExplicitPlan, transcriptPrefix: slices.Clone(s.TranscriptPrefix),
		steeredMessageIDs: s.SteeredMessageIDs, requestAnchors: s.RequestAnchors,
		outboundSeenSeq: s.OutboundSeenSeq, noReply: s.NoReply, channelSent: s.ChannelSent, channelSends: s.ChannelSends,
		input: turnInput{scheduled: s.Scheduled, scheduleRevision: s.ScheduleRevision, taskAttempt: s.TaskAttempt, origin: s.Origin, cause: s.Cause, peer: s.Peer, prompt: s.Prompt, senderRole: s.SenderRole, hiddenContext: s.HiddenContext,
			forwardedIntent: s.ForwardedUserIntent, replyTo: s.ReplyTo.Clone(),
			attachments: s.Attachments, notify: s.Notify, requestID: s.RequestID, requestQuestion: s.RequestQuestion,
			dependencyID: s.DependencyID, updateIDs: s.UpdateIDs, prefix: s.Prefix, approvalReply: s.ApprovalReply},
	}
	// The handoff transaction may have committed just before power loss.
	if request := thread.PendingRequest; turnOwnsRequest(turn, request) {
		turn.signal = "blocked"
		if request.NeedsUserInput() {
			turn.signal = "needs_user"
		}
		turn.requestReopened = turn.input.requestID != ""
	}
	turn.switching = message.RuntimeNotice != nil && message.RuntimeNotice.Selected != nil
	state := o.stateLocked(thread.ID)
	state.active, state.steers = turn, s.Steers
	if s.Guard.Trip != nil {
		state.guardIncident = s.Guard.Trip.Incident
	}
	state.paused = s.Reason != "" && s.Reason != "steer" && s.Reason != "forwarded" && s.Reason != "asker_deleted"
	if record.BridgeID != "" {
		return o.restoreBridgeLocked(*thread, state, turn)
	}
	if alive, err := files.Alive(); err != nil || alive {
		if s.Reason != "" {
			turn.cancel()
			logTurnError(thread.ID, "restore detached stop request", files.Stop(s.Reason))
		} else if !private {
			o.tokens.Restore(record.Token, mcp.Identity{ProjectID: thread.ProjectID, ThreadID: thread.ID, Role: thread.Role})
			if s.NativeID != "" {
				if err := o.sendPendingSteerLocked(*thread, turn); err != nil {
					logTurnError(thread.ID, "restore detached steer request", err)
					// An earlier send may already have reached the supervisor.
					// Keep the receipt pending until acknowledgement or normal exit.
					if !s.SoftOnly {
						state.steers = []string{s.NativeID}
						o.cancelLocked(state, "steer")
					}
				}
			}
		}
	}
	go func() {
		defer turn.cancel()
		stream := turnStream{initialStatus: s.InitialStatus}
		err := o.tailDetached(*thread, turn, &stream)
		o.completeTurn(*thread, state, turn, &stream, err)
	}()
	return nil
}

func (o *Orchestrator) saveDetachedStateLocked(turn *activeTurn, steers []string) error {
	d := turn.detached
	s := d.snapshot
	if model.IsHeartbeatThread(d.record.ThreadID) && (!s.Cause.ScheduledRoot() ||
		!s.Cause.SameCause(turn.input.cause) || s.ScheduleRevision != turn.input.scheduleRevision ||
		s.Scheduled != model.ProjectHeartbeat || !s.Restricted || len(steers) > 0) {
		return model.ErrScheduleInvalid
	}
	s.Reason, s.Signal, s.Steers = turn.reason, turn.signal, steers
	s.ReadPastReply, s.RequestReopened, s.Notify = turn.readPastReply, turn.requestReopened, turn.input.notify
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := o.detachedStore.SetDetachedState(d.record.MessageID, string(data)); err != nil {
		return err
	}
	d.snapshot, d.record.State = s, string(data)
	return nil
}

func (o *Orchestrator) updateDetachedReportLocked(threadID string, turn *activeTurn, patch model.ThreadPatch, signal string) (*model.Thread, error) {
	snapshot := turn.detached.snapshot
	snapshot.Signal = signal
	return o.updateDetachedThreadLocked(threadID, turn, patch, snapshot)
}

func (o *Orchestrator) updateDetachedThreadLocked(threadID string, turn *activeTurn, patch model.ThreadPatch, snapshot detachedState) (*model.Thread, error) {
	d := turn.detached
	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	thread, err := o.detachedStore.UpdateDetachedThread(threadID, patch, d.record.MessageID, string(data))
	if err == nil {
		d.snapshot, d.record.State = snapshot, string(data)
	}
	return thread, err
}

// On an unrestricted host a restricted snapshot may still reflect the
// current Bridge policy. Restarting cannot lift that policy.
func (o *Orchestrator) canElevateSnapshot(thread model.Thread, d *detachedTurn, in turnInput) bool {
	if d == nil || d.snapshot.Scheduled == model.ProjectHeartbeat || !d.snapshot.Restricted {
		return false
	}
	policy, err := o.executionPolicy(thread, in.origin)
	if err != nil || policy.RestrictsExecution() {
		return false
	}
	if d.record.BridgeID == "" {
		return true
	}
	if o.bridgeDB == nil {
		return false
	}
	b, err := o.bridgeDB.GetBridge(d.record.BridgeID)
	return err == nil && b != nil && b.Policy.AllowUnrestricted
}

func (o *Orchestrator) sendPendingSteerLocked(thread model.Thread, turn *activeTurn) error {
	d := turn.detached
	input, err := o.pendingSteerInputLocked(thread, turn, d.snapshot.NativeID)
	if err != nil {
		return err
	}
	if d.record.BridgeID != "" {
		return o.bridgeControlLocked(d, "steer", d.snapshot.NativeID, nativeSteerPrompt(input), "")
	}
	return d.files.Steer(d.snapshot.NativeID, nativeSteerPrompt(input))
}

func (o *Orchestrator) pendingSteerInputLocked(thread model.Thread, turn *activeTurn, id string) (turnInput, error) {
	item, err := o.store.GetQueuedTurn(thread.ID, id)
	if err != nil {
		return turnInput{}, err
	}
	if item == nil {
		return turnInput{}, ErrQueueNotFound
	}
	input, err := o.queueInput([]model.QueuedTurn{*item})
	if err != nil {
		return turnInput{}, err
	}
	// A pending remote steer must already be bound to this exact exchange.
	if !o.acceptsSteer(thread, turn, input) || input.remoteMessage() && !turn.input.cause.SameCause(input.cause) {
		return turnInput{}, errors.New("pending steer belongs to a different cause")
	}
	if !o.compatibleExecutionPolicy(thread, turn, input) {
		return turnInput{}, errors.New("pending steer execution policy changed")
	}
	return input, nil
}

func (o *Orchestrator) releaseSteerWaitLocked(turn *activeTurn) {
	d := turn.detached
	if d.steerWait != nil {
		close(d.steerWait)
		d.steerWait = nil
	}
}

func (o *Orchestrator) tailDetached(thread model.Thread, turn *activeTurn, stream *turnStream) error {
	d := turn.detached
	touch := func() { logTurnError(thread.ID, "refresh detached turn heartbeat", d.files.Touch()) }
	touch()
	o.mu.Lock()
	offset, sequence := d.record.Offset, d.record.Sequence
	maxOffline := d.snapshot.MaxOffline
	o.mu.Unlock()
	stopHeartbeat := make(chan struct{})
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		heartbeat := time.NewTicker(runner.HeartbeatInterval(maxOffline))
		defer heartbeat.Stop()
		for {
			select {
			case <-stopHeartbeat:
				return
			case <-o.shutdown:
				return
			case <-heartbeat.C:
				touch()
			}
		}
	}()
	defer func() {
		close(stopHeartbeat)
		<-heartbeatDone
	}()
	defer func() {
		o.mu.Lock()
		stream.finalReply, stream.hadError = d.snapshot.FinalReply, d.snapshot.HadError
		o.mu.Unlock()
	}()
	file, err := os.Open(d.files.SpoolPath())
	if err != nil {
		return o.stopWithSpoolError(thread.ID, d, fmt.Errorf("open spool: %w", err))
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return o.stopWithSpoolError(thread.ID, d, err)
	}
	reader := bufio.NewReader(file)
	tick := time.NewTicker(runner.PollInterval)
	defer tick.Stop()
	var dead, stopSent, caughtUp bool
	var exit *runner.Exit
	for {
		select {
		case <-o.shutdown:
			return errDetachedShutdown
		default:
		}
		line, readErr := reader.ReadBytes('\n')
		if readErr == nil {
			record, err := decodeDetachedRecord(line, sequence+1)
			if err != nil {
				return o.stopWithSpoolError(thread.ID, d, err)
			}
			if exit != nil {
				return o.stopWithSpoolError(thread.ID, d, errors.New("detached spool contains events after exit"))
			}
			if record.Exit != nil {
				exit = record.Exit
				if exit.GuardTrip != nil {
					o.mu.Lock()
					o.tripGuardrailLocked(o.threads[thread.ID], turn, exit.GuardTrip)
					o.mu.Unlock()
				}
			} else if err := o.applyDetachedRecord(thread, turn, record, offset+int64(len(line))); err != nil {
				return err
			}
			offset += int64(len(line))
			sequence++
			continue
		}
		if !errors.Is(readErr, io.EOF) {
			return o.stopWithSpoolError(thread.ID, d, readErr)
		}
		if dead {
			if exit == nil || len(line) != 0 {
				return o.waitForOrphanCleanup(thread.ID, d, errMissingExit)
			}
			if exit.FinishedAt != "" {
				if ts, err := parseMessageTime(exit.FinishedAt); err == nil {
					stream.finishedAt = ts
				}
			}
			if stream.finishedAt.IsZero() {
				if info, err := file.Stat(); err == nil {
					stream.finishedAt = info.ModTime().UTC()
				}
			}
			if exit.Error != "" {
				return errors.New(exit.Error)
			}
			return nil
		}
		if len(line) > 0 {
			if _, err := file.Seek(offset, io.SeekStart); err != nil {
				return o.stopWithSpoolError(thread.ID, d, err)
			}
			reader.Reset(file)
		}
		alive, err := d.files.Alive()
		if err != nil {
			return o.stopWithSpoolError(thread.ID, d, err)
		}
		if !alive {
			// A writer could append between ReadBytes and releasing the lease.
			dead = true
			continue
		}
		select {
		case <-o.shutdown:
			return errDetachedShutdown
		case <-tick.C:
			if !caughtUp {
				o.mu.Lock()
				turn.catchingUp = false
				o.usageCommittedLocked(thread.ProjectID)
				o.mu.Unlock()
				caughtUp = true
			}
			if !stopSent && turn.ctx.Err() != nil {
				o.mu.Lock()
				reason := turn.reason
				o.mu.Unlock()
				err := d.files.Stop(reason)
				stopSent = err == nil
				logTurnError(thread.ID, "retry detached stop", err)
			}
		}
	}
}

// A first explicit update is applied after all complete native events already
// in the spool, even if the reader is lagging or recovering from a restart.
// The captured size defines the boundary against concurrent supervisor writes.
func (o *Orchestrator) catchUpDetachedPlanLocked(ctx context.Context, thread model.Thread, turn *activeTurn) error {
	d := turn.detached
	file, err := os.Open(d.files.SpoolPath())
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	offset := d.record.Offset
	if info.Size() < offset {
		return errors.New("detached spool is shorter than its checkpoint")
	}
	reader := bufio.NewReader(io.NewSectionReader(file, offset, info.Size()-offset))
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		record, err := decodeDetachedRecord(line, d.record.Sequence+1)
		if err != nil {
			return err
		}
		if record.Exit != nil {
			return errors.New("detached turn already exited")
		}
		offset += int64(len(line))
		if err := o.checkpointDetachedLocked(thread, turn, record, offset); err != nil {
			return err
		}
	}
}

func decodeDetachedRecord(line []byte, seq int64) (runner.Record, error) {
	var record runner.Record
	if err := json.Unmarshal(line, &record); err != nil {
		return record, err
	}
	if record.Seq != seq || !validRecord(record) {
		return record, errors.New("invalid detached spool sequence or record")
	}
	return record, nil
}

func validRecord(record runner.Record) bool {
	items := 0
	for _, present := range []bool{record.Start != nil, record.Event != nil,
		record.GuardTrip != nil, record.Steer != nil, record.Exit != nil} {
		if present {
			items++
		}
	}
	if items != 1 {
		return false
	}
	if record.Seq == 1 {
		return record.Start != nil && record.Start.PID > 0 && record.Start.Version != ""
	}
	if record.Event != nil && record.Event.Type == "agent_group" {
		return groupFromEvent(*record.Event).Valid()
	}
	return record.Start == nil
}

func groupFromEvent(event model.DriverEvent) model.DetachedAgentGroup {
	return model.DetachedAgentGroup{PGID: eventCount(event.Data["pgid"]), Identity: eventString(event.Data, "identity")}
}

func (o *Orchestrator) waitForOrphanCleanup(threadID string, turn *detachedTurn, cause error) error {
	o.mu.Lock()
	group := turn.snapshot.AgentGroup
	o.mu.Unlock()
	tick := time.NewTicker(runner.PollInterval)
	defer tick.Stop()
	var hadProbeError bool
	for {
		alive, err := turn.files.AgentGroupAlive(group)
		if err == nil && !alive {
			return cause
		}
		if err != nil && !hadProbeError {
			logTurnError(threadID, "verify agent group cleanup", err)
			hadProbeError = true
		}
		select {
		case <-o.shutdown:
			return errDetachedShutdown
		case <-tick.C:
		}
	}
}

func (o *Orchestrator) stopWithSpoolError(threadID string, turn *detachedTurn, cause error) error {
	tick := time.NewTicker(runner.PollInterval)
	defer tick.Stop()
	var stopSent, hadProbeError, hadStopError bool
	for {
		alive, err := turn.files.Alive()
		if err == nil && !alive {
			return o.waitForOrphanCleanup(threadID, turn, fmt.Errorf("%w: %v", errMissingExit, cause))
		}
		if err != nil && !hadProbeError {
			logTurnError(threadID, "verify supervisor lease after spool error", err)
			hadProbeError = true
		}
		if !stopSent {
			err := turn.files.Stop("spool_error")
			stopSent = err == nil
			if err != nil && !hadStopError {
				logTurnError(threadID, "stop supervisor after spool error", err)
				hadStopError = true
			}
		}
		select {
		case <-o.shutdown:
			return errDetachedShutdown
		case <-tick.C:
		}
	}
}

func (o *Orchestrator) applyDetachedRecord(thread model.Thread, turn *activeTurn, record runner.Record, offset int64) error {
	for {
		o.mu.Lock()
		err := o.checkpointDetachedLocked(thread, turn, record, offset)
		o.mu.Unlock()
		if err == nil {
			return nil
		}
		if model.IsHeartbeatThread(thread.ID) && (errors.Is(err, model.ErrScheduleConflict) || errors.Is(err, model.ErrScheduleInvalid)) {
			return o.stopWithSpoolError(thread.ID, turn.detached, err)
		}
		logTurnError(thread.ID, "commit detached turn event", err)
		select {
		case <-o.shutdown:
			return errDetachedShutdown
		case <-time.After(runner.PollInterval):
		}
	}
}

func (o *Orchestrator) checkpointDetachedLocked(thread model.Thread, turn *activeTurn, event runner.Record, offset int64) error {
	d := turn.detached
	if event.Seq <= d.record.Sequence {
		return nil // An explicit update already checkpointed this record.
	}
	s := d.snapshot
	state := o.threads[thread.ID]
	message := *turn.live
	nextStream := turnStream{finalReply: s.FinalReply, hadError: s.HadError, transcriptPrefix: s.TranscriptPrefix}
	patch := model.DetachedCheckpoint{Driver: s.Driver}
	var trip *model.GuardTrip
	if event.GuardTrip != nil && d.record.BridgeID == "" {
		trip = event.GuardTrip
	} else if event.Event != nil && !s.Guard.StartedAt.IsZero() {
		at := s.Guard.LastProgressAt
		if d.record.BridgeID != "" {
			if event.Seq > turn.replayThrough {
				at = o.guardTime()
			}
		} else if event.At != nil {
			at = *event.At
		}
		s.Guard = s.Guard.Observe(*event.Event, event.Seq, at)
		trip = s.Guard.Check(at)
	}
	if trip != nil && turn.reason == "" {
		s.Guard.Trip = trip
		s.Reason = "guardrail"
	}
	var splitState detachedState
	var splitJSON string
	var name string
	var payload map[string]any
	var stopAfterSteer, settledSteer, marked bool
	switch {
	case event.Exit != nil:
		s.BridgeExit = event.Exit
	case event.Event != nil && event.Event.Type == model.SteerAcceptedEvent:
		// The supervisor records delivery separately, possibly after output
		// that already answers the steer. Remember where the steer landed.
		if s.NativeID != "" && s.SteerMark == nil {
			s.SteerMark, marked = markLive(&message, time.Now()), true
		}
	case event.Start != nil:
		patch.SupervisorPID, patch.SupervisorVersion = event.Start.PID, event.Start.Version
	case event.Event != nil && event.Event.Type == "agent_group":
		s.AgentGroup = groupFromEvent(*event.Event)
	case event.Event != nil:
		turn.observeActivity(*event.Event)
		if event.Event.Type == "tool_start" || event.Event.Type == "tool_done" {
			message.ToolCalls = cloneTools(message.ToolCalls)
			message.WorkTrace = cloneWorkTrace(message.WorkTrace)
		} else if event.Event.Type == "work_trace" {
			message.WorkTrace = cloneWorkTrace(message.WorkTrace)
		}
		name, payload = applyDriverEvent(thread, &message, &nextStream, turn.reason, *event.Event)
		switch event.Event.Type {
		case "plan":
			if steps := o.nativePlanSteps(thread, turn, *event.Event); steps != nil {
				current, err := o.store.GetThread(thread.ID)
				if err != nil {
					return err
				}
				if current != nil && current.Status != "resolved" && (current.Plan == nil || !slices.Equal(current.Plan.Steps, steps)) {
					patch.Plan = &model.ThreadPlan{Steps: steps}
				}
			}
		case "session_id":
			if turn.input.scheduledKind() != model.ProjectHeartbeat && !turn.switching && !turn.input.externalReadOnly() {
				patch.SessionID = eventString(event.Event.Data, "session_id")
			}
		case "usage":
			patch.ContextTokens, patch.ContextWindow = o.extractContextUsage(s.Driver, s.Model, event.Event.Data)
			patch.Message.Usage = &message.Usage
		case "work_trace":
			if !slices.Equal(message.WorkTrace, turn.live.WorkTrace) {
				patch.Message.WorkTrace = &message.WorkTrace
			}
		case "tool_start", "tool_done":
			patch.Message.ToolCalls = &message.ToolCalls
			if !slices.Equal(message.WorkTrace, turn.live.WorkTrace) {
				patch.Message.WorkTrace = &message.WorkTrace
			}
		default:
			if message.Content != turn.live.Content {
				patch.Message.Content = &message.Content
			}
		}
	case event.Steer != nil && event.Steer.ID == s.NativeID:
		softOnly := s.SoftOnly
		settledSteer, s.NativeID, s.SoftOnly = true, "", false
		mark := s.SteerMark
		s.SteerMark = nil
		if event.Steer.Delivered || event.Steer.Indeterminate {
			item, err := o.store.GetQueuedTurn(thread.ID, event.Steer.ID)
			if err != nil {
				return err
			}
			if item == nil {
				if strings.HasPrefix(event.Steer.ID, "msg_") {
					// Pause, revocation or expiry removed this remote queue row.
					break
				}
				return ErrQueueNotFound
			}
			patch.DeliveredSteerID = item.ID
			var streamed string
			patch.Split, streamed = turn.splitSteer(s.Driver, &message, mark, item.ChannelOrigin, item.Cause)
			// Always retire the receipt. Only a committed split can change
			// the active row's clock, repeated output and reply metadata.
			splitState = s
			if item.ChannelOrigin.FromChat() {
				splitState.SteeredMessageIDs = turn.pendingMessageIDs(patch.Split, item.ChannelOrigin)
				splitState.SenderRole = item.SenderRole
				splitState.Origin, splitState.Cause = item.ChannelOrigin, item.Cause
				splitState.NoReply, splitState.ChannelSent = false, false
			}
			splitState.Clock = patch.Split.Live.WorkClock
			splitState.TranscriptPrefix = append(slices.Clone(s.TranscriptPrefix), streamed)
			splitState.Notify = item.NotifyCoordinatorOnDone
			splitState.ReadPastReply = s.ReadPastReply || (item.SenderRole == "user" && !item.ChannelOrigin.FromChat())
			patch.SplitState = func() (string, error) {
				splitState.RequestAnchors = turn.splitRequestAnchors(patch.Split)
				data, err := json.Marshal(splitState)
				splitJSON = string(data)
				return splitJSON, err
			}
		} else if !softOnly && s.Reason == "" {
			s.Reason, s.Steers, stopAfterSteer = "steer", []string{event.Steer.ID}, true
		}
	}
	next := d.record
	next.Sequence, next.Offset = event.Seq, offset
	s.Clock = message.WorkClock
	if !s.Guard.StartedAt.IsZero() || event.Exit != nil || s.Clock != d.snapshot.Clock || s.AgentGroup != d.snapshot.AgentGroup || settledSteer || marked || s.FinalReply != nextStream.finalReply || s.HadError != nextStream.hadError {
		s.FinalReply, s.HadError = nextStream.finalReply, nextStream.hadError
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		next.State = string(data)
	}
	delivered, err := o.detachedStore.CheckpointDetachedTurn(next, d.record.Sequence, patch)
	if err != nil {
		return err
	}
	if delivered != nil && patch.Split.Applied() {
		s, next.State = splitState, splitJSON
	}
	d.record, d.snapshot = next, s
	turn.live = &message
	turn.guard = s.Guard
	if trip != nil && turn.reason == "" {
		turn.guard.Trip = nil
		o.tripGuardrailLocked(state, turn, trip)
	}
	if patch.Message.Usage != nil {
		o.usageCommittedLocked(thread.ProjectID)
	}
	turn.transcriptPrefix = slices.Clone(s.TranscriptPrefix)
	if turn.input.scheduledKind() == model.ProjectHeartbeat {
		return nil
	}
	if name != "" {
		o.bus.Publish(name, payload)
	}
	if patch.Plan != nil {
		if updated, err := o.store.GetThread(thread.ID); err == nil && updated != nil {
			o.publishWorkerPlan(updated, updated.Plan)
		} else {
			logTurnError(thread.ID, "read committed worker plan", err)
		}
	}
	if patch.ContextTokens > 0 || patch.ContextWindow > 0 {
		if updated, err := o.store.GetThread(thread.ID); err == nil && updated != nil {
			o.publishThreadWithRunningStateLocked(updated)
		} else {
			logTurnError(thread.ID, "read committed thread context usage", err)
		}
	}
	if settledSteer {
		if d.record.BridgeID != "" {
			logTurnError(thread.ID, "forget bridge steer", o.bridgeControlLocked(d, "forget_steer", event.Steer.ID, "", ""))
		} else {
			logTurnError(thread.ID, "remove detached steer prompt", d.files.ForgetSteer(event.Steer.ID))
		}
		o.releaseSteerWaitLocked(turn)
		turn.input.notify, turn.readPastReply = s.Notify, s.ReadPastReply
		if stopAfterSteer {
			state.steers = s.Steers
			o.cancelLocked(state, "steer")
		}
		if delivered != nil {
			if delivered.RemotePeer == nil {
				o.bus.Publish("message.created", map[string]any{
					"project_id": thread.ProjectID, "thread_id": thread.ID, "message": delivered,
					"queue_ids": []string{event.Steer.ID},
				})
			}
			o.applySteerSplitLocked(thread, turn, patch.Split, delivered)
			if delivered.Role == "user" && !delivered.ChannelOrigin.FromChat() {
				if updated, err := o.store.GetThread(thread.ID); err == nil && updated != nil {
					o.PublishThreadRead(updated)
				}
			}
		}
		o.publishQueueLocked(&thread)
	}
	return nil
}

func (o *Orchestrator) sweepDetached() {
	tick := time.NewTicker(runner.Retention / 4)
	defer tick.Stop()
	for {
		o.mu.Lock()
		if o.closed {
			o.mu.Unlock()
			return
		}
		records, err := o.detachedStore.ListDetachedTurns()
		o.mu.Unlock()
		if err == nil {
			active := make(map[string]bool, len(records))
			for _, record := range records {
				active[record.MessageID] = true
			}
			err = o.runner.Sweep(active, time.Now().Add(-runner.Retention))
		}
		logTurnError("", "sweep detached turn spools", err)
		select {
		case <-o.shutdown:
			return
		case <-tick.C:
		}
	}
}

func (o *Orchestrator) replayDetachedQueuesLocked() error {
	continuations, err := o.detachedStore.ListDetachedContinuations()
	if err != nil {
		return err
	}
	for _, next := range continuations {
		thread, err := o.store.GetThread(next.ThreadID)
		if err != nil {
			return err
		}
		if thread == nil || thread.Status == "resolved" {
			if err := o.detachedStore.ClearDetachedContinuation(next.ThreadID, next.MessageID); err != nil {
				return err
			}
			continue
		}
		state := o.stateLocked(thread.ID)
		if state.active != nil {
			continue
		}
		// A Web steer inherits its interrupted turn's destination. The completion
		// marker outlives the deleted detached supervisor record.
		if len(next.Steers) > 0 {
			m, err := o.store.GetThreadMessage(thread.ID, next.MessageID)
			if err != nil {
				return err
			}
			if m != nil && m.ChannelOrigin != nil {
				for _, id := range next.Steers {
					item, err := o.store.GetQueuedTurn(thread.ID, id)
					if err != nil {
						return err
					}
					if item != nil && item.SenderRole == "user" && item.ChannelOrigin == nil && (item.Cause.SameCause(m.Cause) || item.Cause == nil && m.Cause == nil) {
						if err := o.store.SetQueuedOrigin(thread.ID, id, m.ChannelOrigin.Inherit()); err != nil {
							return err
						}
					}
				}
			}
		}
		state.steers = next.Steers
		if err := o.continuePersistedQueueLocked(thread, state, next.MessageID, next.Prefix); err != nil && !errors.Is(err, ErrDriverUnavailable) {
			return err
		}
		o.pruneLocked(thread.ID, state)
	}
	return nil
}

func (o *Orchestrator) continuePersistedQueueLocked(thread *model.Thread, state *threadState, messageID, prefix string) error {
	var previous *interruptedInput
	if prefix != "" {
		m, err := o.store.GetThreadMessage(thread.ID, messageID)
		if err != nil {
			return err
		}
		if m != nil {
			previous = &interruptedInput{prefix: prefix, cause: m.Cause, origin: m.ChannelOrigin}
		}
	}
	started, err := o.startNextLocked(thread, state, previous)
	if state.paused {
		return err
	}
	if err != nil || (started && len(state.active.input.queueIDs) > 0) {
		// A queued successor consumes the marker in the transaction that claims its input.
		return err
	}
	return o.detachedStore.ClearDetachedContinuation(thread.ID, messageID)
}
