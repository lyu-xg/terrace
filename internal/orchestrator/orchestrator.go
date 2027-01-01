// Package orchestrator schedules Terrace turns and coordinates project workers.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/notes"
	"github.com/lyu-xg/terrace/internal/runner"
)

type DataDirs struct {
	CtxDir       string
	MemoryDir    string
	WorktreesDir string
	LibraryDir   string
	NotesDir     string
	UploadsDir   string
	HubSockPath  string
}

// PromptConfig customizes system prompt assembly for headless or persona runs.
type PromptConfig struct {
	HeadlessPersona   bool
	ExtraSystemPrompt string
}

// ProjectActivity summarizes active and pending work for a project under the scheduling lock.
type ProjectActivity struct {
	ActiveTurns             int  `json:"active_turns"`
	CoordinatorRunning      bool `json:"coordinator_running"`
	RunningWorkers          int  `json:"running_workers"`
	WaitingUserThreads      int  `json:"waiting_user_threads"`
	RunnableQueuedTurns     int  `json:"runnable_queued_turns"`
	DeliverableCoordUpdates int  `json:"deliverable_coord_updates"`
	PausedThreads           int  `json:"paused_threads"`
}

type Options struct {
	TurnSigner            *identity.Signer
	Standalone            bool // one-shot exec owns only the exchanges it initiates
	Store                 model.Store
	Worktrees             model.WorktreeOps
	Bus                   *EventBus
	Drivers               func(name string) (model.AgentDriver, error)
	CachedDrivers         func() []config.DriverOption
	ListedModels          func(string) []config.ModelOption
	ValidateWorkerModel   func(driver, model string) error
	IsDriverDisabled      func(string) bool
	IsDriverAvailable     func(name string) bool
	DefaultModelForDriver func(driver string) string
	ResolveDriver         func(requested string) (driver, model string)
	ValidateModelEffort   func(driver, model, effort string) bool
	EstimateContextWindow func(driver, model string) int
	DataDirs              DataDirs
	MCPBridgeCmd          []string
	UnrestrictedAgents    bool
	ApprovalCards         bool
	PromptConfig          PromptConfig
	TurnRunner            *runner.Manager
	LaunchDetachedTurns   bool
}

var (
	ErrProjectNotFound      = model.ErrProjectNotFound
	ErrInvalidWorkspaceMode = errors.New("invalid worker workspace mode")
	ErrInvalidWorkerRepo    = errors.New("invalid project repository")
	ErrInvalidWorkerSubdir  = errors.New("invalid worker subdirectory")
	ErrWorktreeCleaned      = model.ErrWorktreeCleaned
	ErrWorktreeRetained     = errors.New("worktree retained")
	ErrWorktreeCreation     = errors.New("create worker worktree")
	ErrInvalidQueueContent  = errors.New("Queued message content cannot be empty")
	ErrThreadNotFound       = errors.New("Thread not found")
	ErrQueueNotFound        = errors.New("Queued item not found")
	ErrOpenRequest          = errors.New("The thread has an open request")
	ErrInvalidMode          = errors.New("Invalid message mode")
	ErrInvalidEffort        = errors.New("Invalid reasoning effort for driver")
	ErrDriverUnavailable    = errors.New("agent driver is unavailable on this instance")
	ErrClosed               = errors.New("orchestrator is shutting down")
)

type Orchestrator struct {
	turnSigner    *identity.Signer
	chatBus       *EventBus
	chats         map[string]*chatTurn
	promoting     map[string]bool
	tasks         taskRunner
	guards        guardController
	bridges       *bridge.Server
	bridgeDB      bridgeStore
	comparisonDB  comparisonStore
	bridgeTurns   map[string]*bridgeTurn
	bridgeWaiting map[string]bridgeWait

	limits                quotaRegistry
	standalone            bool
	serverOwned           map[string]bool // detached supervisors which only serve can reattach
	store                 model.Store
	worktrees             model.WorktreeOps
	branchWorktrees       branchWorktrees
	reviewMu              sync.Mutex
	reviews               map[string]*gitReview
	bus                   *EventBus
	drivers               func(string) (model.AgentDriver, error)
	cachedDrivers         func() []config.DriverOption
	listedModels          func(string) []config.ModelOption
	validateWorkerModel   func(driver, model string) error
	isDriverDisabled      func(string) bool
	isDriverAvailable     func(string) bool
	defaultModelForDriver func(string) string
	resolveDriver         func(string) (string, string)
	validateModelEffort   func(driver, model, effort string) bool
	estimateContextWindow func(driver, model string) int
	dirs                  DataDirs
	notes                 *notes.Store
	mcpBridgeCmd          []string
	unrestrictedAgents    bool
	approvalCards         bool
	promptConfig          PromptConfig
	globalPrompt          string
	tokens                *mcp.TokenRegistry
	hub                   *mcp.HubServer
	runner                *runner.Manager
	peers                 peerStore
	federation            *federationService
	detachedStore         detachedStore
	launchDetached        bool
	shutdown              <-chan struct{}
	shutdownCtx           context.Context
	cancelShutdown        context.CancelFunc

	// mu serializes scheduling decisions, transcript mutations, and live state.
	// Driver execution, native steering, and waiting for turns happen outside it.
	mu               sync.Mutex
	threads          map[string]*threadState
	deletingProjects map[string]bool
	closed           bool

	hubMu sync.Mutex
}

type threadState struct {
	freshChannelID string
	freshWebID     string
	admitting      []string
	guardIncident  string // only this incident may resume a blocked queue
	// Only a settled turn can leave a baseline for the next resume.
	snapshotSessionID     string
	snapshotSectionHashes map[string][32]byte

	active       *activeTurn
	paused       bool
	steers       []string
	delivered    *turnInput
	settling     chan struct{}
	deleting     bool
	branchAction bool
}

type turnInput struct {
	scheduled               model.ScheduledKind
	scheduleRevision        int
	taskSource              *Task // only held during admission, never persisted in the transcript
	taskAttempt             string
	direct                  bool
	snapshot                *turnSnapshotAttempt
	cause                   *model.RoutingCause
	origin                  *model.ChannelOrigin
	assignmentCoordinatorID string
	adopt                   bool
	peer                    *model.PeerDelivery
	prompt                  string
	senderRole              string
	authorLabel             string
	attachments             []model.Attachment
	replyTo                 *model.ReplyRef
	driver                  string
	model                   string
	effort                  string
	effortSet               bool
	notify                  bool
	queueIDs                []string
	prefix                  string
	hiddenContext           string
	forwardedIntent         *bool
	requestID               string
	requestExplicit         bool
	approvalReply           bool
	requestQuestion         string
	dependencyID            string
	preRecorded             bool
	updateIDs               []string
}

type activeTurn struct {
	execPolicy *model.ExecutionPolicy
	// While replaying an offline local spool, the supervisor owns deadlines.
	catchingUp        bool
	guard             model.GuardState
	project           string
	replayThrough     int64
	idleCompact       bool
	steeredMessageIDs []string
	requestAnchors    map[string]string // request ID to completed segment after native steer
	activity          bool
	quotaError        map[string]any
	switching         bool
	history           string
	historyIDs        map[string]bool
	outboundSeenSeq   int64
	peerTools         sync.RWMutex // a forward waits for admitted tools and excludes later work
	forwarded         *model.PeerHop
	noReply           bool
	channelSent       bool // Current segment only.
	channelSends      int  // Queued sends across the entire turn.
	input             turnInput
	ctx               context.Context
	cancel            context.CancelFunc
	done              chan struct{}
	reason            string
	driver            model.AgentDriver
	native            chan struct{}
	nativeQueueID     string
	deferredMessageID string
	token             string
	live              *model.Message
	transcriptPrefix  []string // live output each native steer moved to an earlier row, in order
	steerMark         *steerMark
	signal            string
	finished          bool
	recorded          bool
	userMessageID     string
	userMessage       *model.Message
	finalErr          error
	readPastReply     bool
	requestReopened   bool
	explicitPlan      bool
	detached          *detachedTurn
	detachedParked    bool // the reader stopped while the supervisor may still be running
}

func New(options Options) *Orchestrator {
	if options.EstimateContextWindow == nil {
		options.EstimateContextWindow = config.EstimateContextWindow
	}
	if options.Bus == nil {
		options.Bus = NewEventBus()
	}
	shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
	o := &Orchestrator{
		chatBus: &EventBus{chat: true}, chats: make(map[string]*chatTurn), promoting: make(map[string]bool),
		shutdownCtx: shutdownCtx, cancelShutdown: cancelShutdown, shutdown: shutdownCtx.Done(),
		turnSigner: options.TurnSigner,
		standalone: options.Standalone,
		store:      options.Store, worktrees: options.Worktrees, bus: options.Bus,
		isDriverDisabled:      options.IsDriverDisabled,
		drivers:               options.Drivers,
		isDriverAvailable:     options.IsDriverAvailable,
		defaultModelForDriver: options.DefaultModelForDriver,
		cachedDrivers:         options.CachedDrivers,
		listedModels:          options.ListedModels,
		validateWorkerModel:   options.ValidateWorkerModel,
		estimateContextWindow: options.EstimateContextWindow,
		resolveDriver:         options.ResolveDriver, validateModelEffort: options.ValidateModelEffort, dirs: options.DataDirs, notes: notes.New(options.DataDirs.NotesDir),
		mcpBridgeCmd:       append([]string(nil), options.MCPBridgeCmd...),
		unrestrictedAgents: options.UnrestrictedAgents, approvalCards: options.ApprovalCards, promptConfig: options.PromptConfig, tokens: mcp.NewTokenRegistry(),
		runner: options.TurnRunner, launchDetached: options.LaunchDetachedTurns,
		threads: make(map[string]*threadState), deletingProjects: make(map[string]bool),
	}
	o.tasks.store, _ = options.Store.(model.TaskStore)
	o.tasks.wake = make(chan struct{}, 1)
	o.tasks.checking = make(map[string]context.CancelFunc)
	o.bridgeDB, _ = options.Store.(bridgeStore)
	o.comparisonDB, _ = options.Store.(comparisonStore)
	o.peers, _ = options.Store.(peerStore)
	o.detachedStore, _ = options.Store.(detachedStore)
	o.branchWorktrees, _ = options.Worktrees.(branchWorktrees)
	o.reviews = make(map[string]*gitReview)
	o.hub = mcp.NewHubServer(o.dirs.HubSockPath, o.tokens, o.DispatchMCPTool)
	o.hub.AvailableDrivers = o.workerDriverChoices
	o.hub.LocalAvailableDrivers = o.availableDrivers
	return o
}

func (o *Orchestrator) driverDisabled(name string) bool {
	return o.isDriverDisabled != nil && o.isDriverDisabled(name)
}

func (o *Orchestrator) availableDrivers() []string {
	return slices.DeleteFunc(config.CatalogDriverOrder(), func(name string) bool {
		return o.driverDisabled(name) || o.isDriverAvailable != nil && !o.isDriverAvailable(name)
	})
}

// SetGlobalInstructions updates the standing instructions for subsequent turns.
func (o *Orchestrator) SetGlobalInstructions(text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.globalPrompt = TrimPromptWhitespace(text)
}

func (o *Orchestrator) globalInstructions() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.globalPrompt
}

// SetHeadlessPersona configures headless invisible-thread persona prompting on the Coordinator.
func (o *Orchestrator) SetHeadlessPersona(enabled bool, extraSystemPrompt string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.promptConfig = PromptConfig{
		HeadlessPersona:   enabled,
		ExtraSystemPrompt: extraSystemPrompt,
	}
}

// ProjectActivity returns a lock-consistent snapshot of active turns, runnable queued turns,
// and deliverable Coordinator updates for the given project.
func (o *Orchestrator) ProjectActivity(projectID string) (ProjectActivity, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.activityLocked(projectID, "")
}

// CoordinatorActivity counts only this Coordinator, its workers and the reports addressed to it.
func (o *Orchestrator) CoordinatorActivity(coordinatorID string) (ProjectActivity, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	coord, err := o.store.GetThread(coordinatorID)
	if err != nil {
		return ProjectActivity{}, err
	}
	if coord == nil || coord.Role != "coordinator" {
		return ProjectActivity{}, ErrThreadNotFound
	}
	return o.activityLocked(coord.ProjectID, coord.ID)
}

func (o *Orchestrator) activityLocked(projectID, coordinatorID string) (ProjectActivity, error) {
	threads, err := o.store.ListThreads(projectID)
	if err != nil {
		return ProjectActivity{}, err
	}
	var activity ProjectActivity
	owners := model.IndexCoordinators(threads)
	for i := range threads {
		thread := &threads[i]
		if coordinatorID != "" && thread.ID != coordinatorID {
			owner := owners.Owner(*thread)
			if thread.Role != "worker" || model.IsExplainWorker(thread.ID) || owner == nil || owner.ID != coordinatorID {
				continue
			}
		}
		state := o.threads[thread.ID]
		inMemoryActive := state != nil && (state.active != nil || state.settling != nil || len(state.steers) > 0 || state.delivered != nil)
		resolved := thread.Status == "resolved"
		if resolved && !inMemoryActive {
			continue
		}
		paused := state != nil && state.paused
		if paused && !resolved {
			activity.PausedThreads++
		}
		if inMemoryActive || thread.Status == "running" {
			activity.ActiveTurns++
			if thread.Role == "coordinator" {
				activity.CoordinatorRunning = true
			} else {
				activity.RunningWorkers++
			}
		}
		if thread.Status == "waiting_user" || thread.PendingRequest.NeedsUserInput() {
			activity.WaitingUserThreads++
		}
		if !resolved && !paused && !thread.PendingRequest.NeedsUserInput() {
			queued, err := o.store.ListQueuedTurns(thread.ID)
			if err != nil {
				return ProjectActivity{}, err
			}
			activity.RunnableQueuedTurns += len(queued)
		}
		if !resolved && thread.Role == "coordinator" && !paused && thread.PendingRequest == nil {
			updates, err := o.store.ListCoordinatorUpdates(thread.ID)
			if err != nil {
				return ProjectActivity{}, err
			}
			activity.DeliverableCoordUpdates += len(updates)
		}
	}
	return activity, nil
}

func (o *Orchestrator) StartHubServer() error {
	o.hubMu.Lock()
	defer o.hubMu.Unlock()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return ErrClosed
	}
	if err := o.startGuardsLocked(); err != nil {
		return err
	}
	if o.standalone && o.detachedStore != nil {
		records, err := o.detachedStore.ListDetachedTurns()
		if err != nil {
			return err
		}
		o.serverOwned = make(map[string]bool, len(records))
		for _, r := range records {
			o.serverOwned[r.ThreadID] = true
		}
	}
	if o.bridgeDB != nil && !o.standalone {
		if err := o.bridgeDB.ResetBridgeSessions(); err != nil {
			return err
		}
	}
	if o.runner != nil {
		if err := o.reattachLocked(); err != nil {
			return err
		}
	}
	if o.federation != nil && !o.standalone {
		active := make(map[string]*model.RoutingCause)
		for id, state := range o.threads {
			if state.active != nil {
				active[id] = state.active.input.cause
			}
		}
		if err := o.federation.store.RecoverFederationTurns(active); err != nil {
			return err
		}
	}
	if err := o.hub.Start(); err != nil {
		return err
	}
	if !o.standalone && o.detachedStore != nil {
		if err := o.replayDetachedQueuesLocked(); err != nil {
			return err
		}
	}
	if err := o.recoverPeerDeliveriesLocked(); err != nil {
		return err
	}
	if err := o.replayHandoffsLocked(); err != nil {
		return err
	}
	o.startTasksLocked()
	return nil
}

// StopHubServer prevents new turns, stops detached readers, and waits for
// in-process turns to finish their cancellation.
func (o *Orchestrator) StopHubServer(ctx context.Context) error {
	o.hubMu.Lock()
	defer o.hubMu.Unlock()
	o.mu.Lock()
	if !o.closed {
		o.closed = true
		o.cancelShutdown()
	}
	var chatDone []chan struct{}
	for _, turn := range o.chats {
		chatDone = append(chatDone, turn.done)
	}
	var active []*activeTurn
	for _, state := range o.threads {
		if state.active != nil {
			if state.active.detached == nil {
				reason := "stop"
				if state.active.input.origin != nil && state.active.reason == "" {
					reason = "shutdown"
				}
				if state.active.reason == "" || state.active.input.origin == nil {
					o.cancelLocked(state, reason)
				}
			}
			active = append(active, state.active)
		}
	}
	o.mu.Unlock()
	stopErr := errors.Join(o.StopFederation(ctx), o.hub.Shutdown(ctx))
	for _, done := range chatDone {
		stopErr = errors.Join(stopErr, waitFor(ctx, done))
	}
	if o.tasks.done != nil {
		stopErr = errors.Join(stopErr, waitFor(ctx, o.tasks.done))
	}
	if o.guards.done != nil {
		stopErr = errors.Join(stopErr, waitFor(ctx, o.guards.done))
	}
	for _, turn := range active {
		if err := waitFor(ctx, turn.done); err != nil {
			return errors.Join(stopErr, err)
		}
		stopErr = errors.Join(stopErr, turn.finalErr)
	}
	return stopErr
}

func (o *Orchestrator) requireThreadLocked(threadID string) (*model.Thread, error) {
	thread, err := o.store.GetThread(threadID)
	if err == nil && (thread == nil || o.deletingProjects[thread.ProjectID] ||
		(o.threads[threadID] != nil && o.threads[threadID].deleting)) {
		err = ErrThreadNotFound
	}
	return thread, err
}

func (o *Orchestrator) stateLocked(threadID string) *threadState {
	state := o.threads[threadID]
	if state == nil {
		state = &threadState{}
		o.threads[threadID] = state
	}
	return state
}

func (o *Orchestrator) pruneLocked(threadID string, state *threadState) {
	if state.deleting {
		state.snapshotSessionID, state.snapshotSectionHashes = "", nil
	}
	if state.snapshotSessionID == "" && state.active == nil && state.settling == nil && !state.paused && len(state.steers) == 0 && state.delivered == nil {
		delete(o.threads, threadID)
	}
}

var errServerOwnedTurn = errors.New("thread has a detached turn; resume its Terrace server and use --server")

func (o *Orchestrator) startLocked(thread *model.Thread, state *threadState, input turnInput) error {
	if o.serverOwned[thread.ID] {
		return errServerOwnedTurn
	}
	if thread.WorktreeCleaned {
		return ErrWorktreeCleaned
	}
	if err := o.guardAdmissionLocked(thread, state, input, nil); err != nil {
		if errors.Is(err, ErrGuardPaused) {
			o.pauseForIncidentLocked(state, thread)
		}
		return err
	}
	if input.taskAttempt != "" {
		if input.taskSource == nil {
			return model.ErrTaskConflict
		}
		if err := o.liveTaskLocked(*input.taskSource); err != nil {
			return err
		}
		var spec pipelineSpec
		if json.Unmarshal(input.taskSource.Spec, &spec) != nil || o.currentSettingsLocked(*input.taskSource, spec, thread) != nil {
			return errTaskEvidence
		}
		input.taskSource = nil
		item, err := o.store.GetQueuedTurn(thread.ID, input.taskAttempt)
		if err != nil || item == nil || o.closed || state.deleting || o.deletingProjects[thread.ProjectID] {
			return model.ErrTaskConflict
		}
	}
	state.guardIncident = ""
	// Move the baseline into this attempt. Even a rejected Bridge offer or
	// failed queue claim must leave the next attempt with a cold cache.
	if !input.externalReadOnly() && input.scheduledKind() == "" {
		input.snapshot = &turnSnapshotAttempt{sessionID: state.snapshotSessionID, previous: state.snapshotSectionHashes}
	}
	state.snapshotSessionID, state.snapshotSectionHashes = "", nil
	if _, err := o.recoverDeliveredLocked(thread, state); err != nil {
		return err
	}
	// Record direct submissions immediately. Keep persisted items reserved until
	// the runner claims them in the same transaction as the transcript insert.
	if input.dependencyID != "" && (thread.PendingRequest == nil || thread.PendingRequest.Status != "pending" || thread.PendingRequest.ID != input.dependencyID) {
		input.dependencyID = ""
	}
	if request := thread.PendingRequest; request != nil {
		if input.requestID == request.ID {
			input.origin, input.cause = request.ChannelOrigin.Inherit(), request.Cause.WithPrincipalFrom(input.cause)
			input.requestQuestion = request.Question
			input.approvalReply = request.Approval != nil
		} else if request.Status == "pending" && request.Owner != "user" && input.senderRole == "coordinator" && input.dependencyID == request.ID {
			input.cause, input.origin = request.Cause.WithPrincipalFrom(input.cause), request.ChannelOrigin.Inherit()
		}
	}
	policy, err := o.executionPolicy(*thread, input.origin)
	if err != nil {
		return err
	}
	if policy.RequiresBridge() || thread.BridgeID != "" {
		target, err := o.executionBridge(*thread, policy)
		if err != nil {
			return err
		}
		return o.offerBridgeLocked(thread, state, input, target, policy)
	}
	if o.launchDetached {
		return o.startDetachedLocked(thread, state, input)
	}
	recorded := len(input.queueIDs) == 0 || input.origin != nil
	var assistant *model.Message
	var userMessageID string
	var userMessage *model.Message
	if recorded {
		if err := o.applyTurnOptionsLocked(thread, input); err != nil {
			return err
		}
		if input.origin != nil {
			var m *model.Message
			if !input.preRecorded {
				v := turnInputMessage(thread, input)
				m = &v
			}
			var err error
			assistant, userMessage, err = o.store.CreateChannelTurn(model.Message{ThreadID: thread.ID, Role: "assistant", Status: "streaming", AuthorLabel: model.AssistantAuthorLabel(thread.Driver, thread.Model), ChannelOrigin: input.origin.Inherit(), Cause: input.cause}, m, input.queueIDs, input.updateIDs)
			if err != nil {
				return err
			}
			if userMessage != nil {
				userMessageID = userMessage.ID
				o.publishRecordedInput(thread, input, userMessage)
			}
		} else if !input.preRecorded {
			msg, err := o.recordInputLocked(thread, input)
			if err != nil {
				return err
			}
			if msg != nil {
				userMessageID = msg.ID
				cloned := cloneMessage(*msg)
				userMessage = &cloned
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	turn := &activeTurn{project: thread.ProjectID, live: assistant, input: input, ctx: ctx, cancel: cancel, done: make(chan struct{}), recorded: recorded, userMessageID: userMessageID, userMessage: userMessage}
	state.active = turn
	go o.run(*thread, state, turn)
	return nil
}

func (o *Orchestrator) prepareInputLocked(thread *model.Thread, turn *activeTurn) error {
	if err := o.applyTurnOptionsLocked(thread, turn.input); err != nil {
		return err
	}
	msg, err := o.recordInputLocked(thread, turn.input)
	if err == nil && msg != nil {
		turn.userMessageID = msg.ID
	}
	return err
}

func (o *Orchestrator) isValidEffort(driver, modelName, effort string) bool {
	if effort == "" {
		return true
	}
	if o.validateModelEffort != nil {
		return o.validateModelEffort(driver, modelName, effort)
	}
	return config.IsValidModelEffort(driver, modelName, effort)
}

func (o *Orchestrator) applyTurnOptionsLocked(thread *model.Thread, input turnInput) error {
	var patch model.ThreadPatch
	if thread.Role == "coordinator" {
		project, err := o.store.GetProject(thread.ProjectID)
		if err != nil {
			return err
		}
		if project != nil && project.WorkspacePath != thread.Workdir {
			empty := ""
			patch.Workdir, patch.RemoteSessionID = &project.WorkspacePath, &empty
		}
	}
	targetDriver := thread.Driver
	targetModel := thread.Model
	if input.driver != "" {
		targetDriver = input.driver
		targetModel = input.model
	} else if input.model != "" {
		targetModel = input.model
	}
	if input.effortSet {
		normalized := strings.ToLower(strings.TrimSpace(input.effort))
		if !o.validThreadEffort(thread.ID, targetDriver, targetModel, normalized) {
			// A previously queued turn may have switched models before this queued
			// item ran; degrade incompatible queued effort to default instead of
			// wedging the thread queue at head-of-line.
			if len(input.queueIDs) > 0 {
				normalized = ""
			} else {
				return ErrInvalidEffort
			}
		}
		if normalized != thread.Effort {
			patch.Effort = &normalized
		}
	}
	if input.driver != "" && input.driver != thread.Driver {
		empty := ""
		zero := 0
		patch.Driver, patch.RemoteSessionID, patch.ContextTokens = &input.driver, &empty, &zero
		if !input.effortSet && !o.validThreadEffort(thread.ID, targetDriver, targetModel, thread.Effort) {
			patch.Effort = &empty
		}
	}
	if (input.driver != "" || input.model != "") && input.model != thread.Model {
		patch.Model = &input.model
		if !input.effortSet && patch.Effort == nil && !o.validThreadEffort(thread.ID, targetDriver, targetModel, thread.Effort) {
			empty := ""
			patch.Effort = &empty
		}
	}
	if patch.Driver != nil {
		targetModel := thread.Model
		if patch.Model != nil {
			targetModel = *patch.Model
		}
		window := o.estimateContextWindow(*patch.Driver, targetModel)
		patch.ContextWindow = &window
	} else if patch.Model != nil && thread.ContextWindow > 0 {
		window := o.estimateContextWindow(targetDriver, *patch.Model)
		patch.ContextWindow = &window
		if thread.ContextTokens > window {
			zero := 0
			patch.ContextTokens = &zero
		}
	}
	if patch.Driver == nil && patch.Model == nil && patch.Effort == nil && patch.Workdir == nil {
		return nil
	}
	updated, err := o.store.UpdateThread(thread.ID, patch)
	if err != nil {
		return err
	}
	if updated == nil {
		return ErrThreadNotFound
	}
	*thread = *updated
	return nil
}

func turnInputMessage(thread *model.Thread, input turnInput) model.Message {
	attachments := make([]model.PublicAttachment, 0, len(input.attachments))
	for _, attachment := range input.attachments {
		attachments = append(attachments, attachment.Public())
	}
	return model.Message{
		ThreadID: thread.ID, Role: input.senderRole, AuthorLabel: input.authorLabel,
		Content: input.prompt, HiddenContext: input.hiddenContext, ReplyTo: input.replyTo.Clone(),
		Attachments: attachments, Status: "done",
		ChannelOrigin: input.origin, Cause: input.cause, CoordinatorUpdateIDs: input.updateIDs, ForwardedUserIntent: input.forwardedIntent,
	}
}

func (o *Orchestrator) recordInputLocked(thread *model.Thread, input turnInput) (*model.Message, error) {
	message, err := o.store.CreateMessage(turnInputMessage(thread, input), input.queueIDs)
	if err != nil {
		return nil, err
	}
	if !input.remoteMessage() {
		o.publishRecordedInput(thread, input, message)
	}
	return message, nil
}
func (o *Orchestrator) publishRecordedInput(thread *model.Thread, input turnInput, message *model.Message) {
	var err error
	var readThread *model.Thread
	if input.senderRole == "user" && input.scheduledKind() == "" && !input.origin.FromChat() {
		readThread, err = o.store.MarkThreadRead(thread.ID, &message.ID, false)
	}
	payload := map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "message": message,
	}
	if len(input.queueIDs) > 0 {
		payload["queue_ids"] = slices.Clone(input.queueIDs)
	}
	o.bus.Publish("message.created", payload)
	if readThread != nil {
		*thread = *readThread
		o.PublishThreadRead(readThread)
	}
	// The transcript insert already committed, so a read error must not cause
	// the caller to resubmit the same input.
	if err != nil {
		slog.Error("mark turn input as read", "thread_id", thread.ID, "error", err)
	}
}

// PublishThreadRead broadcasts the current read boundary to other viewers.
func (o *Orchestrator) PublishThreadRead(thread *model.Thread) {
	o.bus.Publish("thread.read", map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID,
		"last_read_message_id": thread.LastReadMessageID, "unread_count": thread.UnreadCount,
		"read_watermark_set": thread.ReadWatermarkSet, "read_watermark_manual": thread.ManualReadMarker,
	})
}

// Mid-turn updates can read waiting_user from storage while the driver is
// still streaming the question. Keep the live state until message.done.
func (o *Orchestrator) publishThreadWithRunningStateLocked(thread *model.Thread) {
	s := o.threads[thread.ID]
	thread.IsRunning = s != nil && s.active != nil
	o.publishThread(thread)
}

func (o *Orchestrator) publishThread(thread *model.Thread) {
	o.forgetReview(thread.ID)
	published := *thread
	published.SanitizeContext()
	o.bus.Publish("thread.updated", map[string]any{"project_id": published.ProjectID, "thread": published})
}

func waitFor(ctx context.Context, ch <-chan struct{}) error {
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func truncate(value string, limit int) string {
	count := 0
	for index := range value {
		if count == limit {
			return value[:index]
		}
		count++
	}
	return value
}

func tail(value string, limit int) string {
	chars := []rune(value)
	if len(chars) > limit {
		return string(chars[len(chars)-limit:])
	}
	return value
}

func threadLink(thread model.Thread) string {
	title := strings.TrimSpace(strings.Join(splitPromptLines(thread.Title), " "))
	if title == "" {
		title = thread.ID
	}
	title = strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]").Replace(title)
	return fmt.Sprintf("[%s](thread://%s)", title, thread.ID)
}

// NotesStore returns the project notes store, shared with the HTTP server so
// every writer goes through one lock.
func (o *Orchestrator) NotesStore() *notes.Store { return o.notes }
