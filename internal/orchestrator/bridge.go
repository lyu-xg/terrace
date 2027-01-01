package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type bridgeStore interface {
	ListBridges() ([]model.AgentBridge, error)
	GetBridge(string) (*model.AgentBridge, error)
	GetBridgeWorker(string) (*model.BridgeWorker, error)
	AssignBridge(string, string) error
	ResetBridgeSessions() error
	RevokeBridge(string) error
	AddBridgeControl(model.BridgeControl) (model.BridgeControl, error)
	PendingBridgeControls(string, string) ([]model.BridgeControl, error)
	AckBridgeControl(string, string, string) error
}

var ErrBridgeRuntime = errors.New("runtime is not advertised by this bridge")
var errBridgeCapacity = errors.New("capacity reached")

type bridgeWait struct {
	owner string
	// Rejected and expired offers wait for a new connection. Only
	// capacity waiters may retry on the same session.
	afterEpoch int64
}

const offerTTL = 30 * time.Second

// All mutable turn fields are guarded by o.mu. MCP calls run outside it.
type bridgeTurn struct {
	id, owner, mode               string
	thread                        model.Thread
	state                         *threadState
	turn                          *activeTurn
	session                       *bridge.Session
	job                           *bridge.Job
	offered, ending, unrestricted bool
	initialStatus                 string
	deadline                      time.Time
	advance                       chan struct{}
	wake                          chan struct{}
	calls                         map[string]context.CancelFunc
}

func (o *Orchestrator) SetBridgeServer(s *bridge.Server) { o.bridges = s }
func (o *Orchestrator) BridgeUpdated(id string) {
	o.bus.Publish("bridge.updated", map[string]any{"bridge_id": id})
}

// Policy placement is resolved per turn. Never persist it as a worker assignment.
func (o *Orchestrator) policyRunner(project, assigned string, p *model.ExecutionPolicy) (*model.AgentBridge, error) {
	if o.bridgeDB == nil {
		return nil, model.RuntimeConfigError("runner_bridge storage unavailable")
	}
	selector := p.RunnerBridge
	if selector == "" {
		selector = assigned
	}
	if selector == "" {
		return nil, model.RuntimeConfigError("sandbox_mode requires a runner bridge")
	}
	b, err := o.bridgeDB.GetBridge(selector)
	if err != nil {
		return nil, err
	}
	if b == nil && p.RunnerBridge != "" {
		list, err := o.bridgeDB.ListBridges()
		if err != nil {
			return nil, err
		}
		for i := range list {
			if list[i].Name == selector && list[i].Status != "revoked" {
				if b != nil {
					return nil, model.RuntimeConfigError("ambiguous runner_bridge name")
				}
				b = &list[i]
			}
		}
	}
	if b == nil || b.Status == "revoked" || b.Mode != "runner" || !allowedProject(b, project) {
		return nil, model.RuntimeConfigError("runner_bridge unavailable or project not allowed")
	}
	if assigned != "" && assigned != b.ID {
		return nil, model.RuntimeConfigError("runner_bridge conflicts with assigned bridge")
	}
	if err := checkBridgeIdentity(b, p); err != nil {
		return nil, err
	}
	if !b.Capabilities.SupportsExecPolicy {
		return nil, model.RuntimeConfigError("runner_bridge lacks exec_policy capability")
	}
	if p.SandboxMode == "bwrap" && !b.Capabilities.SupportsBwrapSandbox {
		return nil, model.RuntimeConfigError("runner_bridge lacks bwrap_sandbox capability")
	}
	return b, nil
}

func checkBridgeIdentity(b *model.AgentBridge, p *model.ExecutionPolicy) error {
	if p.NeedsTurnIdentity() && (b == nil || !b.Capabilities.SupportsTurnIdentity || !b.Capabilities.SupportsExecPolicy) {
		return model.RuntimeConfigError("bridge lacks turn_identity or exec_policy capability")
	}
	return nil
}

func (o *Orchestrator) executionBridge(t model.Thread, p *model.ExecutionPolicy) (*model.AgentBridge, error) {
	if !p.RequiresBridge() {
		if t.BridgeID == "" {
			return nil, nil
		}
		if t.Role != "worker" || o.bridgeDB == nil {
			return nil, errServerOwnedTurn
		}
		b, err := o.bridgeDB.GetBridge(t.BridgeID)
		if err != nil {
			return nil, err
		}
		return b, checkBridgeIdentity(b, p)
	}
	b, err := o.policyRunner(t.ProjectID, t.BridgeID, p)
	if err != nil {
		return nil, err
	}
	if t.Role != "worker" && (t.Role != "coordinator" || !b.Capabilities.SupportsCoordinator) {
		return nil, model.RuntimeConfigError("runner_bridge lacks coordinator capability")
	}
	return b, nil
}

func (o *Orchestrator) ThreadBridge(thread string) (*model.AgentBridge, error) {
	t, err := o.store.GetThread(thread)
	if err != nil || t == nil {
		return nil, err
	}
	policy, err := o.threadExecutionPolicy(*t)
	if err != nil {
		return nil, err
	}
	return o.executionBridge(*t, policy)
}

// Older runners advertise only canonical IDs. Consult the server cache
// without launching a catalog probe under the scheduler lock.
func (o *Orchestrator) bridgeCapabilities(b *model.AgentBridge) model.BridgeCapabilities {
	caps := b.Capabilities
	for i, d := range caps.Drivers {
		if d.Name != "agy" || len(d.EffortModels) > 0 || o.cachedDrivers == nil {
			continue
		}
		for _, local := range o.cachedDrivers() {
			if local.ID == "agy" {
				caps.Drivers = slices.Clone(caps.Drivers)
				caps.Drivers[i].EffortModels = config.BridgeEffortModels(local.Models)
				break
			}
		}
	}
	return caps
}

func (o *Orchestrator) validThreadEffort(id, driver, name, effort string) bool {
	b, err := o.ThreadBridge(id)
	if err != nil {
		return false
	}
	if b != nil {
		return o.bridgeCapabilities(b).Supports(driver, name, effort)
	}
	return o.isValidEffort(driver, name, effort)
}
func (o *Orchestrator) AssignBridge(thread, id string) (*model.BridgeWorker, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, err := o.requireThreadLocked(thread)
	if err != nil {
		return nil, err
	}
	if t.Role != "worker" || o.bridgeDB == nil {
		return nil, errors.New("bridge requires a worker")
	}
	if st := o.threads[thread]; st != nil && (st.active != nil || st.settling != nil) {
		return nil, ErrBranchBusy
	}
	if id != "" {
		if o.driverDisabled(t.Driver) {
			return nil, ErrDriverUnavailable
		}
		if strings.HasPrefix(t.ID, "thr_stage_") {
			return nil, fmt.Errorf("%w: project task workers require a server worktree", model.ErrTaskConflict)
		}
		b, e := o.bridgeDB.GetBridge(id)
		if e != nil {
			return nil, e
		}
		if b == nil || b.Status == "revoked" || !allowedProject(b, t.ProjectID) || !supportsWorkspace(b, *t) {
			return nil, errors.New("bridge is unavailable for this worker")
		}
		p, err := o.threadExecutionPolicy(*t)
		if err != nil {
			return nil, err
		}
		if err := checkBridgeIdentity(b, p); err != nil {
			return nil, err
		}
		if p.RequiresBridge() {
			if _, err = o.policyRunner(t.ProjectID, id, p); err != nil {
				return nil, err
			}
		}
	}
	if err = o.bridgeDB.AssignBridge(thread, id); err != nil {
		return nil, err
	}
	delete(o.bridgeWaiting, thread)
	o.BridgeUpdated(id)
	return o.bridgeDB.GetBridgeWorker(thread)
}
func supportsWorkspace(b *model.AgentBridge, t model.Thread) bool {
	if b.Mode != "runner" {
		return true
	}
	return b.Capabilities.SupportsLocalWorkspace && !(t.ReadOnly() && t.PinRuntime && t.BaseSHA != "")
}
func allowedProject(b *model.AgentBridge, project string) bool {
	return len(b.Policy.ProjectAllowlist) == 0 || slices.Contains(b.Policy.ProjectAllowlist, project)
}
func (o *Orchestrator) RevokeBridge(id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	var err error
	if o.bridges != nil {
		err = o.bridges.Revoke(id)
	} else {
		err = o.bridgeDB.RevokeBridge(id)
	}
	if err != nil {
		return err
	}
	o.tokens.RevokeBridge(id)
	for _, bt := range o.bridgeTurns {
		if bt.owner == id {
			o.endBridgeLocked(bt, errors.New("bridge revoked"))
		}
	}
	for thread, wait := range o.bridgeWaiting {
		if wait.owner != id {
			continue
		}
		delete(o.bridgeWaiting, thread)
		o.bridgeNoticeLocked(thread, "Bridge revoked. Turn remains queued.")
	}
	o.BridgeUpdated(id)
	return nil
}

func (o *Orchestrator) bridgeNoticeLocked(thread, reason string) {
	n := &model.RuntimeNotice{Reason: reason}
	if updated, err := o.store.UpdateThread(thread, model.ThreadPatch{RuntimeNotice: &n}); err == nil && updated != nil {
		o.publishThread(updated)
	}
}

func (o *Orchestrator) availableBridgeLocked(bt *bridgeTurn) (*model.AgentBridge, error) {
	b, err := o.bridgeDB.GetBridge(bt.owner)
	if err != nil {
		return nil, err
	}
	if b == nil || b.Status != "online" || bt.session == nil || o.bridges.Session(bt.owner) != bt.session {
		return nil, errors.New("offline")
	}
	target, err := o.executionBridge(bt.thread, bt.turn.execPolicy)
	if err != nil {
		return nil, err
	}
	if target == nil || target.ID != bt.owner || !allowedProject(b, bt.thread.ProjectID) {
		return nil, errors.New("project not allowed")
	}
	if o.driverDisabled(bt.thread.Driver) || !o.bridgeCapabilities(b).Supports(bt.thread.Driver, bt.thread.Model, bt.thread.Effort) || !supportsWorkspace(b, bt.thread) {
		return nil, ErrBridgeRuntime
	}
	if o.bridgeAtCapacityLocked(b, bt) {
		return nil, errBridgeCapacity
	}
	return b, nil
}

func (o *Orchestrator) bridgeAtCapacityLocked(b *model.AgentBridge, except *bridgeTurn) bool {
	n := 0
	for _, other := range o.bridgeTurns {
		if other.owner == b.ID && other != except {
			n++
		}
	}
	return n >= max(1, b.Capabilities.MaxConcurrentTurns) || b.Policy.MaxTurns > 0 && n >= b.Policy.MaxTurns
}

func (o *Orchestrator) BridgeCapacityChanged(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.resumeBridgeWaitingLocked(id)
}
func (o *Orchestrator) resumeBridgeWaitingLocked(bridgeID string) {
	if o.closed || o.bridges == nil || len(o.bridgeWaiting) == 0 {
		return
	}
	session := o.bridges.Session(bridgeID)
	if session == nil {
		return
	}
	b, err := o.bridgeDB.GetBridge(bridgeID)
	if err != nil || b == nil || b.Status != "online" {
		logTurnError(bridgeID, "read bridge capacity", err)
		return
	}
	for thread, wait := range o.bridgeWaiting {
		if wait.owner != bridgeID {
			continue
		}
		t, err := o.requireThreadLocked(thread)
		if errors.Is(err, ErrThreadNotFound) || err == nil && (t.Status == "resolved" || t.BridgeID != "" && t.BridgeID != bridgeID) {
			delete(o.bridgeWaiting, thread)
			continue
		}
		if err != nil {
			logTurnError(thread, "read waiting bridge worker", err)
			continue
		}
		if o.deletingProjects[t.ProjectID] || session.Epoch <= wait.afterEpoch || o.bridgeAtCapacityLocked(b, nil) {
			continue
		}
		state := o.stateLocked(thread)
		if state.active != nil || state.settling != nil {
			continue
		}
		delete(o.bridgeWaiting, thread)
		state.paused = false
		// Stage queues are claimed only after the task scheduler rechecks evidence.
		if strings.HasPrefix(t.ID, "thr_stage_") {
			o.wakeTasks()
			continue
		}
		_, err = o.startNextLocked(t, state, nil)
		if err != nil {
			o.bridgeNoticeLocked(thread, "Bridge launch refused: "+err.Error())
		}
		logTurnError(thread, "resume bridge queue", err)
		o.pruneLocked(thread, state)
	}
}

func (o *Orchestrator) offerBridgeLocked(t *model.Thread, state *threadState, in turnInput, target *model.AgentBridge, policy *model.ExecutionPolicy) error {
	if o.standalone || o.detachedStore == nil || target == nil {
		return errServerOwnedTurn
	}
	if err := o.requireThreadRepo(*t); err != nil {
		return err
	}
	if err := o.applyTurnOptionsLocked(t, in); err != nil {
		return err
	}
	name, effort, ok := o.bridgeCapabilities(target).Runtime(t.Driver, t.Model, t.Effort)
	if !ok || policy.RequiresBridge() && !supportsWorkspace(target, *t) {
		return ErrBridgeRuntime
	}
	if in.scheduledKind() == model.ScheduledBrief && !in.canReadSVP(t) {
		return errors.New("scheduled briefing requires an active SVP")
	}
	if len(in.queueIDs) == 0 && !in.preRecorded {
		item, err := o.enqueueLocked(t, in, "queue")
		if err != nil {
			return err
		}
		in.queueIDs = []string{item.ID}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var secret [32]byte
	rand.Read(secret[:])
	turn := &activeTurn{project: t.ProjectID, execPolicy: policy, input: in, ctx: ctx, cancel: cancel, done: make(chan struct{}), token: hex.EncodeToString(secret[:])}
	rand.Read(secret[:16])
	bt := &bridgeTurn{id: "msg_" + hex.EncodeToString(secret[:16]), owner: target.ID, thread: *t, state: state, turn: turn, advance: make(chan struct{}), calls: make(map[string]context.CancelFunc)}
	bt.thread.Model, bt.thread.Effort = name, effort
	if o.bridges != nil {
		bt.session = o.bridges.Session(target.ID)
	}
	state.active = turn
	o.trackBridgeLocked(bt)
	o.publishQueueLocked(t)
	b, err := o.availableBridgeLocked(bt)
	if err != nil {
		o.endBridgeLocked(bt, err)
		return nil
	}
	bt.mode = b.Mode
	go o.prepareBridge(bt)
	return nil
}

func (bt *bridgeTurn) setDeadlineLocked(ttl time.Duration) {
	previous := bt.deadline
	bt.deadline = time.Now().Add(ttl)
	// Extensions are picked up when the old timer fires. Only an earlier
	// deadline needs a wakeup, and one pending wakeup covers all changes.
	if bt.deadline.Before(previous) {
		select {
		case bt.wake <- struct{}{}:
		default:
		}
	}
}

func (bt *bridgeTurn) renewLocked() {
	if bt.turn.reason == "" {
		bt.setDeadlineLocked(bridge.TurnGrace)
	}
}

func (o *Orchestrator) trackBridgeLocked(bt *bridgeTurn) {
	if o.bridgeTurns == nil {
		o.bridgeTurns = make(map[string]*bridgeTurn)
	}
	bt.wake = make(chan struct{}, 1)
	o.bridgeTurns[bt.id] = bt
	delete(o.bridgeWaiting, bt.thread.ID)
	ttl := offerTTL
	if bt.turn.detached != nil {
		ttl = bridge.TurnGrace
		if bt.turn.reason != "" {
			// A restored stop has a fresh context and no cancellation signal.
			ttl = bridge.Lease
		}
	}
	bt.setDeadlineLocked(ttl)
	timer := time.NewTimer(time.Until(bt.deadline))
	go func() {
		defer timer.Stop()
		cancel := bt.turn.ctx.Done()
		for {
			canceled := false
			select {
			case <-bt.turn.done:
				return
			case <-o.shutdown:
				o.mu.Lock()
				o.endBridgeLocked(bt, errDetachedShutdown)
				o.mu.Unlock()
				return
			case <-cancel:
				cancel = nil
				canceled = true
			case <-timer.C:
			case <-bt.wake:
			}
			o.mu.Lock()
			if bt.ending {
				o.mu.Unlock()
				return
			}
			now := time.Now()
			left := bt.deadline.Sub(now)
			if canceled && bt.turn.detached != nil && left > bridge.Lease {
				// Allow one lease for a final exit, without extending a shorter deadline.
				left = bridge.Lease
				bt.deadline = now.Add(left)
			}
			if bt.turn.detached == nil && (canceled || left <= 0) {
				o.endBridgeLocked(bt, errors.New("offer canceled or timed out"))
			} else if left <= 0 {
				o.endBridgeLocked(bt, errMissingExit)
			} else {
				timer.Reset(left)
			}
			o.mu.Unlock()
		}
	}()
}

func (o *Orchestrator) prepareBridge(bt *bridgeTurn) {
	t, in := bt.thread, bt.turn.input
	project, err := o.store.GetProject(t.ProjectID)
	var job *bridge.Job
	var system, intent, snapshot, initialStatus string
	if t.ReadOnly() && bt.mode != "runner" {
		initialStatus = worktree.StatusFingerprint(t.Workdir)
	}
	if err == nil && project == nil {
		err = ErrProjectNotFound
	}
	if err == nil {
		remoteProject, remoteThread := *project, t
		remoteProject.WorkspacePath = "{{workspace}}"
		remoteThread.Workdir = "{{workdir}}"
		if bt.mode == "runner" {
			// A pre-upgrade thread may still own a server checkout.
			remoteThread.CheckoutPath, remoteThread.BranchName, remoteThread.BaseBranch, remoteThread.BaseSHA = "", "", "", ""
			remoteThread.WorkspaceMode = "shared"
		} else if remoteThread.CheckoutPath != "" {
			remoteThread.CheckoutPath = "{{workspace}}"
		}
		system, err = o.BuildSystemContext(remoteProject, remoteThread)
	}
	if err == nil {
		intent, snapshot, err = o.turnSnapshot(*project, t, in)
	}
	scheduled := in.scheduledKind() == model.ScheduledBrief
	if scheduled || in.externalReadOnly() {
		in.attachments = nil
		t.RemoteSessionID = ""
	}
	if err == nil && bt.mode == "runner" {
		if t.RepoPath == "" {
			t.RepoPath = project.WorkspacePath
		}
		job, err = bridge.Prepare(bt.turn.ctx, bt.owner, bt.id, t, in.attachments)
		if err == nil {
			job.ProjectName = project.Name
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if bt.ending {
		return
	}
	b, e := o.availableBridgeLocked(bt)
	if err == nil {
		err = e
	}
	if err != nil {
		o.endBridgeLocked(bt, err)
		return
	}
	policy := bt.turn.execPolicy
	if policy.ConfiguresEnv() && !b.Capabilities.SupportsExecPolicy {
		err = errors.New("bridge does not advertise exec_policy support; upgrade the runner before dispatch")
	}
	if err != nil {
		o.endBridgeLocked(bt, err)
		return
	}
	if !o.compatibleExecutionPolicy(t, bt.turn, in) {
		o.endBridgeLocked(bt, errors.New("execution policy changed before offer"))
		return
	}
	bt.job = job
	bt.initialStatus = initialStatus
	bt.offered = true
	bt.setDeadlineLocked(offerTTL)
	bt.unrestricted = b.Policy.AllowUnrestricted && o.allowUnrestricted(t, in, policy)
	if job != nil {
		in.attachments = slices.Clone(in.attachments)
		for i, a := range in.attachments {
			in.attachments[i].FilePath = "{{attachment:" + a.ID + "}}"
		}
	}
	// An ephemeral CLI home cannot resume sessions from another namespace.
	// Replay bounded, quoted history just as for a transcript-only fork.
	if !b.Capabilities.CanResume(t.Driver) {
		t.RemoteSessionID = ""
	}
	if !scheduled && !in.cause.IsExternal() && !in.externalReadOnly() && t.RemoteSessionID == "" && (b.Capabilities.SupportsBwrapSandbox || t.HistoryAfter == model.HistoryFromStart) {
		rows, err := o.store.ListMessagesSummary(t.ID, 26)
		if err != nil {
			o.endBridgeLocked(bt, err)
			return
		}
		history, seen := quotedHistory(t, rows, "")
		bt.turn.history, bt.turn.historyIDs, bt.turn.outboundSeenSeq = history, seen.ids, seen.outboundSeenSeq
		in.snapshot = nil
	}
	req, err := o.turnRequest(t, bt.turn, in, system, intent, snapshot, t.Role == "coordinator" && o.promptConfig.HeadlessPersona)
	if err != nil {
		o.endBridgeLocked(bt, err)
		return
	}
	frame := map[string]any{
		"type": "turn.offer", "turn_id": bt.id, "thread_id": t.ID, "project_id": t.ProjectID,
		"role": req.Role, "forward_ask": req.CanForwardAsk, "channel_bound": req.ChannelBound,
		"svp_read": req.SVP, "svp_scheduled": req.ScheduledBrief, "federation_tools": req.FederationTools,
		"explain_worker": model.IsExplainWorker(t.ID), "external_read_only": req.ExternalReadOnly,
		"driver": t.Driver, "model": t.Model, "effort": t.Effort, "offer_ttl_ms": offerTTL.Milliseconds(),
		"prompt": req.Prompt, "turn_context": req.TurnContext, "system_context_template": req.SystemContext,
		"remote_session_id": req.RemoteSessionID, "mcp_token": bt.turn.token, "access_mode": t.AccessMode,
		"pin_runtime": t.PinRuntime, "unrestricted_mode": bt.unrestricted,
	}
	if job != nil {
		frame["workspace"] = job.Workspace
		frame["attachments"] = job.Attachments
	}
	if policy != nil && b.Capabilities.SupportsExecPolicy {
		frame["exec_policy"] = policy
	}
	req.ExecPolicy = policy
	if err := o.signTurn(&req, bt.id, in); err != nil {
		o.endBridgeLocked(bt, err)
		return
	}
	if req.TurnIdentityToken != "" {
		frame["turn_identity_token"] = req.TurnIdentityToken
	}
	if !bt.session.Send(frame) {
		o.endBridgeLocked(bt, errors.New("connection closed"))
	}
}
func (o *Orchestrator) acceptBridgeLocked(bt *bridgeTurn) error {
	if time.Now().After(bt.deadline) || !bt.offered || bt.turn.ctx.Err() != nil {
		return errors.New("expired offer")
	}
	t, in := bt.thread, bt.turn.input
	if err := o.guardAdmissionLocked(&t, bt.state, in, bt.turn); err != nil {
		return err
	}
	if bt.turn.detached != nil {
		return errors.New("bridge offer already accepted")
	}
	b, err := o.availableBridgeLocked(bt)
	if err != nil {
		return err
	}
	if bt.ending || bt.turn.ctx.Err() != nil || time.Now().After(bt.deadline) {
		return errors.New("expired offer")
	}
	s := o.detachedSnapshot(&t, bt.state, in)
	if p := o.guards.status.Policy; p.Enabled {
		s.Guard = model.StartGuard(p.Timing, bt.id, t.ID, o.guardTime())
	}
	s.InitialStatus = bt.initialStatus
	s.OutboundSeenSeq = bt.turn.outboundSeenSeq
	if bt.job != nil {
		s.BridgeWorkspace = &bt.job.Workspace
		s.BridgeAttachments = bt.job.Attachments
	}
	if bt.unrestricted && !b.Policy.AllowUnrestricted {
		return errors.New("bridge policy changed during offer")
	}
	if !o.compatibleExecutionPolicy(t, bt.turn, in) {
		return errors.New("execution policy changed during offer")
	}
	s.ExecPolicy = bt.turn.execPolicy
	s.Restricted = !bt.unrestricted
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	r := model.DetachedTurn{BridgeID: b.ID, BridgeState: b.Mode, MessageID: bt.id, ThreadID: t.ID, Token: bt.turn.token, State: string(data), Version: b.ClientVersion, NativeSteer: b.Capabilities.SupportsNativeSteer}
	if err = o.commitDetachedLocked(&t, bt.state, in, r, runner.Turn{}, s, bt); err != nil {
		return err
	}
	bt.thread = t
	bt.renewLocked()
	o.tokens.Restore(r.Token, mcp.Identity{BridgeID: b.ID, ProjectID: t.ProjectID, ThreadID: t.ID, Role: t.Role})
	return nil
}

func (o *Orchestrator) restoreBridgeLocked(t model.Thread, state *threadState, turn *activeTurn) error {
	r := turn.detached.record
	bt := &bridgeTurn{id: r.MessageID, owner: r.BridgeID, mode: r.BridgeState, state: state, thread: t, turn: turn, advance: make(chan struct{}), calls: make(map[string]context.CancelFunc)}
	o.trackBridgeLocked(bt)
	b, err := o.bridgeDB.GetBridge(bt.owner)
	if err != nil {
		return err
	}
	s := turn.detached.snapshot
	target, routeErr := o.executionBridge(t, s.ExecPolicy)
	if routeErr != nil || target == nil || target.ID != bt.owner || b == nil || b.Status == "revoked" || o.bridges == nil || bt.mode != b.Mode || bt.mode == "runner" && (s.BridgeWorkspace == nil || s.BridgeWorkspace.Mode != "local") || !allowedProject(b, t.ProjectID) {
		o.endBridgeLocked(bt, errMissingExit)
		return nil
	}
	if bt.mode == "runner" {
		bt.job = bridge.Restore(turn.ctx, t, *s.BridgeWorkspace, s.BridgeAttachments, s.Attachments)
	}
	if turn.reason == "" {
		o.tokens.Restore(r.Token, mcp.Identity{BridgeID: b.ID, ProjectID: t.ProjectID, ThreadID: t.ID, Role: t.Role})
	}
	return nil
}

func (o *Orchestrator) endBridgeLocked(bt *bridgeTurn, cause error) {
	if bt.ending {
		return
	}
	bt.ending = true
	delete(o.bridgeTurns, bt.id)
	// Only an admitted turn held a slot. An admission failure must not
	// recursively wake the same queue while it is still full.
	if bt.mode != "" {
		defer o.resumeBridgeWaitingLocked(bt.owner)
	}
	turn, t := bt.turn, bt.thread
	o.tokens.Revoke(turn.token)
	if turn.detached == nil {
		turn.cancel()
		b, _ := o.bridgeDB.GetBridge(bt.owner)
		name := bt.owner
		if b != nil {
			name = b.Name
		}
		if turn.reason == "steer" {
			o.releaseReservedTurnLocked(&t, bt.state, turn, true)
			return
		}
		if o.endComparisonOfferLocked(bt, cause) {
			return
		}
		if errors.Is(cause, ErrGuardPaused) {
			o.pauseForIncidentLocked(bt.state, &t)
			delete(o.bridgeWaiting, t.ID)
			o.releaseReservedTurnLocked(&t, bt.state, turn, false)
			return
		}
		bt.state.paused = true
		if turn.reason == "" {
			if o.bridgeWaiting == nil {
				o.bridgeWaiting = map[string]bridgeWait{}
			}
			wait := bridgeWait{owner: bt.owner}
			if bt.session != nil && !errors.Is(cause, errBridgeCapacity) {
				wait.afterEpoch = bt.session.Epoch
			}
			o.bridgeWaiting[t.ID] = wait
			notice := fmt.Sprintf("Waiting for bridge %s: %v", name, cause)
			o.bridgeNoticeLocked(t.ID, notice)
		}
		o.releaseReservedTurnLocked(&t, bt.state, turn, false)
		return
	}
	for _, cancel := range bt.calls {
		cancel()
	}
	s := turn.detached.snapshot
	if cause != nil {
		bt.state.paused = true
	}
	go func() {
		defer turn.cancel()
		if bt.job != nil {
			bt.job.Close()
		}
		if cause == nil && s.BridgeExit != nil && s.BridgeExit.Error != "" {
			cause = errors.New(s.BridgeExit.Error)
		}
		stream := turnStream{initialStatus: s.InitialStatus, finalReply: s.FinalReply, hadError: s.HadError, transcriptPrefix: s.TranscriptPrefix}
		o.completeTurn(t, bt.state, turn, &stream, cause)
	}()
}
