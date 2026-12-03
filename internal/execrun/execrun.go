// Package execrun implements Terrace's headless CLI execution engine (`terrace exec`).
package execrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/driver"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/worktree"
	"golang.org/x/sys/unix"
)

const (
	OutputText       = "text"
	OutputJSON       = "json"
	OutputStreamJSON = "stream-json"

	defaultTimeout      = 15 * time.Minute
	defaultSettleWindow = 120 * time.Millisecond
	shutdownGrace       = 5 * time.Second
	maxUnixSocketBytes  = 96
)

var validDrivers = []string{"claude", "codex", "pi", "agy"}

// Options configures a single headless `terrace exec` run.
type Options struct {
	Prompt             string
	Server             string
	Cwd                string
	DataDir            string
	KeepData           bool
	ProjectKey         string
	ThreadKey          string
	WorkspaceMode      string
	Driver             string
	Model              string
	WorkerDriver       string
	WorkerModel        string
	Effort             string
	Persona            bool
	SystemPrompt       string
	ApprovalMode       string
	UnrestrictedAgents bool
	FileScope          string
	WaitWorkers        bool
	Timeout            time.Duration
	OutputFormat       string
	Quiet              bool
	Verbose            bool

	// Explicit flags track which CLI flags were explicitly supplied so persistent
	// `--project` runs preserve existing settings when omitted on follow-up turns.
	ExplicitCwd           bool
	ExplicitDriver        bool
	ExplicitModel         bool
	ExplicitWorkerDriver  bool
	ExplicitWorkerModel   bool
	ExplicitEffort        bool
	ExplicitSystemPrompt  bool
	ExplicitApprovalMode  bool
	ExplicitUnrestricted  bool
	ExplicitFileScope     bool
	ExplicitWorkspaceMode bool
	ExplicitWaitWorkers   bool

	Stdout io.Writer
	Stderr io.Writer

	// Optional test/embedding hooks. When nil, defaults to config.Load() + driver.NewRegistry().
	Config       *config.Config
	Drivers      func(name string) (model.AgentDriver, error)
	IsAvailable  func(name string) bool
	DefaultModel func(name string) string
	ModelCatalog func() config.ModelCatalog
	Worktrees    model.WorktreeOps
	SettleWindow time.Duration
	MCPBridgeCmd []string
}

// WorkerSummary reports a worker thread involved in the headless run.
type WorkerSummary struct {
	ThreadID       string `json:"thread_id"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	Driver         string `json:"driver"`
	Model          string `json:"model"`
	WorkspaceMode  string `json:"workspace_mode"`
	BranchName     string `json:"branch_name,omitempty"`
	LastSummary    string `json:"last_summary,omitempty"`
	PendingRequest string `json:"pending_request,omitempty"`
	CreatedInRun   bool   `json:"created_in_run"`
}

// Result is the structured outcome of a headless `terrace exec` run.
type Result struct {
	ProjectID   string          `json:"project_id"`
	ProjectName string          `json:"project_name"`
	ThreadID    string          `json:"thread_id"`
	ThreadTitle string          `json:"thread_title,omitempty"`
	Driver      string          `json:"driver"`
	Model       string          `json:"model"`
	Reply       string          `json:"reply"`
	Workers     []WorkerSummary `json:"workers"`
	Turns       int             `json:"turns"`
	ElapsedMS   int64           `json:"elapsed_ms"`
	Status      string          `json:"status"`
	Error       string          `json:"error,omitempty"`
	DataDir     string          `json:"-"`
}

// InferDriverFromModel infers a Terrace agent driver from a model name.
// Returns "" when the model does not match a known prefix or pattern.
func InferDriverFromModel(modelName string) string {
	m := strings.ToLower(strings.TrimSpace(modelName))
	if m == "" {
		return ""
	}
	// provider/model (e.g. openrouter/anthropic/claude-sonnet-4.6, openai/gpt-5.4) -> pi
	if strings.Contains(m, "/") {
		return "pi"
	}
	switch {
	case m == "gemini" || strings.HasPrefix(m, "gemini-"):
		return "agy"
	case strings.HasPrefix(m, "gpt-") ||
		strings.HasPrefix(m, "codex") ||
		strings.HasPrefix(m, "o3") ||
		strings.HasPrefix(m, "o4") ||
		m == "o1" || strings.HasPrefix(m, "o1-") || strings.HasPrefix(m, "o1."):
		return "codex"
	case m == "claude" || strings.HasPrefix(m, "claude-") ||
		m == "opus" || strings.HasPrefix(m, "opus-") ||
		m == "sonnet" || strings.HasPrefix(m, "sonnet-") ||
		m == "haiku" || strings.HasPrefix(m, "haiku-"):
		return "claude"
	default:
		return ""
	}
}

// LockDataDir acquires an exclusive non-blocking lock matching `terrace serve`.
func LockDataDir(path string) (*os.File, error) {
	name := filepath.Join(path, ".terrace.lock")
	fd, err := unix.Open(name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, fmt.Errorf("open data directory lock: %w", err)
	}
	lock := os.NewFile(uintptr(fd), name)
	info, statErr := lock.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		lock.Close()
		return nil, fmt.Errorf("data directory lock is not a regular file: %s", name)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("data directory %q is already locked by another Terrace instance (stop the other process or pass a different --data-dir)", path)
		}
		return nil, fmt.Errorf("data directory %q lock unavailable: %w", path, err)
	}
	return lock, nil
}

// Run executes a headless Terrace turn (and optional parallel worker convergence)
// and writes formatted output to opts.Stdout and progress logs to opts.Stderr.
func Run(ctx context.Context, opts Options) (*Result, error) {
	startedAt := time.Now()
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	if strings.TrimSpace(opts.Prompt) == "" {
		return nil, errors.New("prompt is required (pass positional arguments or pipe via stdin)")
	}
	outputFormat := strings.ToLower(strings.TrimSpace(opts.OutputFormat))
	if outputFormat == "" {
		outputFormat = OutputText
	}
	switch outputFormat {
	case OutputText, OutputJSON, OutputStreamJSON:
	default:
		return nil, fmt.Errorf("invalid --output %q (expected text, json, or stream-json)", opts.OutputFormat)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	if timeout < 0 {
		return nil, fmt.Errorf("invalid --timeout %s (must be positive)", timeout)
	}
	settleWindow := opts.SettleWindow
	if settleWindow <= 0 {
		settleWindow = defaultSettleWindow
	}

	approvalMode := strings.ToLower(strings.TrimSpace(opts.ApprovalMode))
	if approvalMode != "" {
		switch approvalMode {
		case model.ApprovalModeStandard, model.ApprovalModeAutoLocal, model.ApprovalModeAutoAll:
		default:
			return nil, fmt.Errorf("invalid --approval-mode %q (expected standard, auto_local, or auto_all)", opts.ApprovalMode)
		}
	}
	workspaceMode := strings.ToLower(strings.TrimSpace(opts.WorkspaceMode))
	if workspaceMode != "" && workspaceMode != "shared" && workspaceMode != "worktree" {
		return nil, fmt.Errorf("invalid --workspace-mode %q (expected shared or worktree)", opts.WorkspaceMode)
	}

	if strings.TrimSpace(opts.Server) != "" {
		return runRemote(ctx, opts, startedAt, stdout, stderr, outputFormat, timeout, settleWindow, approvalMode, workspaceMode)
	}

	cfg := opts.Config
	if cfg == nil {
		cfg = config.Load()
	}
	fileScope := strings.ToLower(strings.TrimSpace(opts.FileScope))
	if fileScope == "" {
		fileScope = cfg.FileScope
	}
	switch fileScope {
	case "host", "home", "workspace":
	default:
		return nil, fmt.Errorf("invalid --file-scope %q (expected host, home, or workspace)", opts.FileScope)
	}
	cfg.FileScope = fileScope
	if opts.ExplicitUnrestricted || opts.UnrestrictedAgents {
		cfg.UnrestrictedAgents = opts.UnrestrictedAgents
	}

	cwd := strings.TrimSpace(opts.Cwd)
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("determine working directory: %w", err)
		}
	}
	cwd, err := resolvePath(cwd)
	if err != nil {
		return nil, fmt.Errorf("resolve --cwd: %w", err)
	}
	if info, err := os.Stat(cwd); err != nil {
		return nil, fmt.Errorf("inspect --cwd %q: %w", cwd, err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("--cwd %q is not a directory", cwd)
	}

	// Prepare data directory (persistent or ephemeral temp dir).
	ephemeral := strings.TrimSpace(opts.DataDir) == ""
	dataDir := strings.TrimSpace(opts.DataDir)
	if ephemeral {
		dataDir, err = createEphemeralDataDir()
		if err != nil {
			return nil, fmt.Errorf("create ephemeral data directory: %w", err)
		}
		defer func() {
			if opts.KeepData {
				if !opts.Quiet {
					fmt.Fprintf(stderr, "terrace exec: kept data directory: %s\n", dataDir)
				}
				return
			}
			_ = os.RemoveAll(dataDir)
		}()
	} else {
		dataDir, err = resolvePath(dataDir)
		if err != nil {
			return nil, fmt.Errorf("resolve --data-dir: %w", err)
		}
	}

	cfg.SetDataDir(dataDir)
	if err := cfg.EnsureDataDirs(); err != nil {
		return nil, err
	}

	lock, err := LockDataDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	// Wire driver availability, catalog, and registry.
	isAvailable := opts.IsAvailable
	if isAvailable == nil {
		isAvailable = cfg.IsDriverAvailable
	}
	defaultModel := opts.DefaultModel
	if defaultModel == nil {
		defaultModel = cfg.DefaultModelForDriver
	}
	getCatalog := opts.ModelCatalog
	if getCatalog == nil {
		getCatalog = func() config.ModelCatalog { return cfg.GetModelCatalog(false) }
	}
	driverGetter := opts.Drivers
	if driverGetter == nil {
		registry := driver.NewRegistry(cfg)
		driverGetter = func(name string) (model.AgentDriver, error) {
			if !isAvailable(name) {
				return nil, fmt.Errorf("agent driver is unavailable: %s", name)
			}
			return registry.Get(name)
		}
	}

	// Validate explicit driver flags up front.
	flagDriver := strings.ToLower(strings.TrimSpace(opts.Driver))
	if flagDriver != "" && !slices.Contains(validDrivers, flagDriver) {
		return nil, fmt.Errorf("invalid --driver %q (expected claude, codex, pi, or agy)", opts.Driver)
	}
	flagWorkerDriver := strings.ToLower(strings.TrimSpace(opts.WorkerDriver))
	if flagWorkerDriver != "" && !slices.Contains(validDrivers, flagWorkerDriver) {
		return nil, fmt.Errorf("invalid --worker-driver %q (expected claude, codex, pi, or agy)", opts.WorkerDriver)
	}
	flagEffort := strings.ToLower(strings.TrimSpace(opts.Effort))

	store, err := db.Open(cfg.DBPath, cfg.MemoryDir)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	defer store.Close()
	if err := store.ResetRunningThreadsOnBoot(); err != nil {
		return nil, fmt.Errorf("reset stale running threads: %w", err)
	}

	bus := orchestrator.NewEventBus()
	wt := opts.Worktrees
	if wt == nil {
		wt = &worktree.Manager{}
	}
	var catalogOnce sync.Once
	var cachedCatalog config.ModelCatalog
	loadCatalog := func() config.ModelCatalog {
		catalogOnce.Do(func() {
			cachedCatalog = getCatalog()
		})
		return cachedCatalog
	}

	orch := orchestrator.New(orchestrator.Options{
		Store:               store,
		Worktrees:           wt,
		Bus:                 bus,
		UnrestrictedAgents:  cfg.UnrestrictedAgents,
		ApprovalCards:       false,
		LaunchDetachedTurns: false,
		Standalone:          true,
		TurnRunner:          nil,
		MCPBridgeCmd:        opts.MCPBridgeCmd,
		PromptConfig: orchestrator.PromptConfig{
			HeadlessPersona: opts.Persona,
		},
		Drivers:               driverGetter,
		DefaultModelForDriver: defaultModel,
		ValidateModelEffort:   cfg.IsValidModelEffort,
		ResolveDriver: func(requested string) (string, string) {
			if requested != "" && isAvailable(requested) {
				return requested, defaultModel(requested)
			}
			defaults := loadCatalog().Defaults
			return defaults.WorkerDriver, defaults.WorkerModel
		},
		DataDirs: orchestrator.DataDirs{
			CtxDir:       cfg.CtxDir,
			WorktreesDir: cfg.WorktreesDir,
			LibraryDir:   cfg.LibraryDir,
			MemoryDir:    cfg.MemoryDir,
			UploadsDir:   cfg.UploadsDir,
			HubSockPath:  cfg.HubSockPath,
		},
	})

	if err := orch.StartHubServer(); err != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		return nil, errors.Join(fmt.Errorf("start MCP hub: %w", err), orch.StopHubServer(stopCtx))
	}
	hubStopped := false
	stopHub := func() error {
		if hubStopped {
			return nil
		}
		hubStopped = true
		stopCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		return orch.StopHubServer(stopCtx)
	}
	defer func() { _ = stopHub() }()

	// Find or create the target project and Coordinator thread.
	threadKey := strings.TrimSpace(opts.ThreadKey)
	setup := projectSetup{
		projectKey:           strings.TrimSpace(opts.ProjectKey),
		cwd:                  cwd,
		driver:               flagDriver,
		modelName:            strings.TrimSpace(opts.Model),
		workerDriver:         flagWorkerDriver,
		workerModel:          strings.TrimSpace(opts.WorkerModel),
		effort:               flagEffort,
		systemPrompt:         opts.SystemPrompt,
		approvalMode:         approvalMode,
		targetingCoordinator: threadKey == "",
		explicitCwd:          opts.ExplicitCwd,
		explicitDriver:       opts.ExplicitDriver || flagDriver != "",
		explicitModel:        opts.ExplicitModel || strings.TrimSpace(opts.Model) != "",
		explicitWorkerDriver: opts.ExplicitWorkerDriver || flagWorkerDriver != "",
		explicitWorkerModel:  opts.ExplicitWorkerModel || strings.TrimSpace(opts.WorkerModel) != "",
		explicitEffort:       opts.ExplicitEffort || flagEffort != "",
		explicitSystemPrompt: opts.ExplicitSystemPrompt || opts.SystemPrompt != "",
		explicitApprovalMode: opts.ExplicitApprovalMode || approvalMode != "",
		isAvailable:          isAvailable,
		defaultModel:         defaultModel,
		loadCatalog:          loadCatalog,
	}
	proj, coord, err := ensureProject(store, orch, setup)
	if err != nil {
		return nil, err
	}

	target := coord
	if threadKey != "" {
		target, err = ensureStandaloneThread(ctx, store, orch, proj, threadKey, workspaceMode, setup)
		if err != nil {
			return nil, err
		}
	}
	isCoordinator := target.Role == "coordinator"
	waitProjectWorkers := isCoordinator && opts.WaitWorkers

	// Snapshot pre-run messages and worker threads so we cleanly isolate this run's output.
	lastBeforeMsgID := ""
	if existing, err := store.ListMessagesSummary(target.ID, 1); err != nil {
		return nil, fmt.Errorf("read thread messages: %w", err)
	} else if len(existing) > 0 {
		lastBeforeMsgID = existing[len(existing)-1].ID
	}

	beforeWorkers := map[string]bool{}
	threadRoles := map[string]string{target.ID: target.Role}
	if threads, err := store.ListThreads(proj.ID); err == nil {
		for _, t := range threads {
			threadRoles[t.ID] = t.Role
			if t.Role == "worker" {
				beforeWorkers[t.ID] = true
			}
		}
	}

	// Subscribe to EventBus BEFORE submitting the user message so zero events are missed.
	status, _, events, cancelSub := bus.SubscribeAfter("", 0)
	epoch := status.Epoch
	lastSeq := status.LatestSeq
	defer func() { cancelSub() }()

	var streamEnc *json.Encoder
	if outputFormat == OutputStreamJSON {
		streamEnc = json.NewEncoder(stdout)
		streamEnc.SetEscapeHTML(false)
		startEv := map[string]any{
			"type":         "start",
			"project_id":   proj.ID,
			"project_name": proj.Name,
			"thread_id":    target.ID,
			"driver":       target.Driver,
			"model":        target.Model,
		}
		if target.Title != "" {
			startEv["thread_title"] = target.Title
		}
		_ = streamEnc.Encode(startEv)
	}
	if opts.Verbose && !opts.Quiet {
		fmt.Fprintf(stderr, "terrace exec: project=%s (%s) thread=%s (%s) driver=%s model=%s persona=%v wait_workers=%v\n",
			proj.Name, proj.ID, target.Title, target.ID, target.Driver, target.Model, opts.Persona, waitProjectWorkers)
	}

	runCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()

	submitRes, err := orch.SubmitUserMessageWithOptions(runCtx, target.ID, orchestrator.UserMessageOptions{
		Prompt:      opts.Prompt,
		AuthorLabel: "User",
		Mode:        "queue",
	})
	if err != nil {
		return nil, fmt.Errorf("submit user message: %w", err)
	}
	submitAction, _ := submitRes["action"].(string)
	userID, _ := submitRes["user_message_id"].(string)
	queued, _ := submitRes["queued_item"].(model.PublicQueuedTurn)

	touchedWorkers := map[string]bool{}
	privateTurn := false
	handleEvent := func(ev model.Event) {
		if projectID, _ := ev.Data["project_id"].(string); projectID != "" && projectID != proj.ID {
			return
		}
		if ev.Data["thread_id"] == target.ID {
			if m, ok := extractMessage(ev.Data["message"]); ok && m.Role == "assistant" {
				privateTurn = m.PeerOrigin != nil && (userID == "" || *m.PeerOrigin != userID)
			}
			if privateTurn && ev.Type != "message.created" {
				return
			}
		}
		switch ev.Type {
		case "message.created":
			if userID == "" && ev.Data["thread_id"] == target.ID && eventContainsQueueID(ev.Data["queue_ids"], queued.ID) {
				if m, ok := extractMessage(ev.Data["message"]); ok && m.Role == "user" {
					userID = m.ID
				}
			}
		case "thread.created":
			if thread, ok := extractThread(ev.Data["thread"]); ok {
				threadRoles[thread.ID] = thread.Role
				if waitProjectWorkers && thread.Role == "worker" {
					touchedWorkers[thread.ID] = true
					if opts.Verbose && !opts.Quiet {
						fmt.Fprintf(stderr, "terrace exec: worker spawned: %s (%s, %s:%s)\n",
							thread.Title, thread.ID, thread.Driver, thread.Model)
					}
					if streamEnc != nil {
						_ = streamEnc.Encode(map[string]any{
							"type":           "worker.created",
							"thread_id":      thread.ID,
							"title":          thread.Title,
							"driver":         thread.Driver,
							"model":          thread.Model,
							"workspace_mode": thread.WorkspaceMode,
							"status":         thread.Status,
						})
					}
				}
			}
		case "thread.updated":
			if thread, ok := extractThread(ev.Data["thread"]); ok {
				threadRoles[thread.ID] = thread.Role
				if thread.ID == target.ID && privateTurn {
					return
				}
				if !waitProjectWorkers && thread.ID != target.ID {
					return
				}
				if waitProjectWorkers && thread.Role == "worker" {
					touchedWorkers[thread.ID] = true
					if opts.Verbose && !opts.Quiet && (thread.Status == "done" || thread.Status == "error" || thread.Status == "waiting_user") {
						fmt.Fprintf(stderr, "terrace exec: worker %s: %s (%s)\n", thread.Status, thread.Title, thread.ID)
					}
				}
				if streamEnc != nil {
					_ = streamEnc.Encode(map[string]any{
						"type":         "thread.updated",
						"thread_id":    thread.ID,
						"role":         thread.Role,
						"title":        thread.Title,
						"status":       thread.Status,
						"last_summary": thread.LastSummary,
					})
				}
			}
		case "message.delta":
			threadID, _ := ev.Data["thread_id"].(string)
			if !waitProjectWorkers && threadID != target.ID {
				return
			}
			if streamEnc != nil {
				_ = streamEnc.Encode(map[string]any{
					"type":       "message.delta",
					"thread_id":  threadID,
					"role":       threadRoles[threadID],
					"message_id": ev.Data["message_id"],
					"delta":      ev.Data["delta"],
				})
			}
		case "message.tool":
			threadID, _ := ev.Data["thread_id"].(string)
			if !waitProjectWorkers && threadID != target.ID {
				return
			}
			if waitProjectWorkers && threadRoles[threadID] == "worker" {
				touchedWorkers[threadID] = true
			}
			if streamEnc != nil {
				_ = streamEnc.Encode(map[string]any{
					"type":       "message.tool",
					"thread_id":  threadID,
					"role":       threadRoles[threadID],
					"message_id": ev.Data["message_id"],
					"tool_calls": ev.Data["tool_calls"],
				})
			}
		case "message.done":
			threadID, _ := ev.Data["thread_id"].(string)
			if !waitProjectWorkers && threadID != target.ID {
				return
			}
			if waitProjectWorkers && threadRoles[threadID] == "worker" {
				touchedWorkers[threadID] = true
			}
			if msg, ok := extractMessage(ev.Data["message"]); ok {
				if opts.Verbose && !opts.Quiet && threadID == target.ID && msg.Role == "assistant" {
					fmt.Fprintf(stderr, "terrace exec: turn %s (%d bytes)\n", msg.Status, len(msg.Content))
				}
				if streamEnc != nil {
					_ = streamEnc.Encode(map[string]any{
						"type":       "message.done",
						"thread_id":  threadID,
						"role":       threadRoles[threadID],
						"message_id": msg.ID,
						"status":     msg.Status,
						"content":    msg.Content,
					})
				}
			}
		}
	}

	checkQuiescence := func() (eligible bool, immediate bool, err error) {
		msgs, err := coordinatorRunAssistantMessages(store, target.ID, lastBeforeMsgID, userID)
		if err != nil {
			return false, false, err
		}
		finishedTurns := 0
		for _, m := range msgs {
			if m.Status != "streaming" {
				finishedTurns++
			}
		}
		pending, err := orch.PendingPeerCount(target.ID, userID)
		if err != nil || pending > 0 {
			return false, false, err
		}
		if !isCoordinator {
			return finishedTurns >= 1, finishedTurns >= 1, nil
		}
		act, err := orch.ProjectActivity(proj.ID)
		if err != nil {
			return false, false, err
		}
		if !waitProjectWorkers {
			if finishedTurns >= 1 {
				return true, true, nil
			}
			if !act.CoordinatorRunning && act.RunnableQueuedTurns == 0 && act.PausedThreads > 0 {
				return true, true, nil
			}
			return false, false, nil
		}
		if act.ActiveTurns > 0 || act.RunnableQueuedTurns > 0 || act.DeliverableCoordUpdates > 0 {
			return false, false, nil
		}
		if finishedTurns >= 1 || act.PausedThreads > 0 || submitAction != "started" {
			return true, false, nil
		}
		return false, false, nil
	}

	pollTicker := time.NewTicker(100 * time.Millisecond)
	defer pollTicker.Stop()

	var settleTimer *time.Timer
	var settleCh <-chan time.Time
	stopSettle := func() {
		if settleTimer != nil {
			if !settleTimer.Stop() {
				select {
				case <-settleTimer.C:
				default:
				}
			}
			settleTimer = nil
			settleCh = nil
		}
	}
	defer stopSettle()

	var waitErr error
WaitLoop:
	for {
		select {
		case <-runCtx.Done():
			stopSettle()
			if ctx.Err() != nil {
				waitErr = fmt.Errorf("interrupted: %w", ctx.Err())
			} else {
				waitErr = fmt.Errorf("timed out after %s", timeout)
			}
			break WaitLoop
		case ev, ok := <-events:
			if !ok {
				cancelSub()
				var replay []model.Event
				status, replay, events, cancelSub = bus.SubscribeAfter(epoch, lastSeq)
				epoch = status.Epoch
				if status.ResyncRequired {
					lastSeq = status.LatestSeq
				}
				for _, rev := range replay {
					lastSeq = rev.Seq
					handleEvent(rev)
				}
			} else {
				lastSeq = ev.Seq
				handleEvent(ev)
			}
			eligible, immediate, err := checkQuiescence()
			if err != nil {
				waitErr = err
				break WaitLoop
			}
			if immediate {
				stopSettle()
				break WaitLoop
			}
			if eligible {
				if settleTimer == nil {
					settleTimer = time.NewTimer(settleWindow)
					settleCh = settleTimer.C
				}
			} else {
				stopSettle()
			}
		case <-pollTicker.C:
			eligible, immediate, err := checkQuiescence()
			if err != nil {
				waitErr = err
				break WaitLoop
			}
			if immediate {
				stopSettle()
				break WaitLoop
			}
			if eligible {
				if settleTimer == nil {
					settleTimer = time.NewTimer(settleWindow)
					settleCh = settleTimer.C
				}
			} else {
				stopSettle()
			}
		case <-settleCh:
			settleTimer = nil
			settleCh = nil
			eligible, _, err := checkQuiescence()
			if err != nil {
				waitErr = err
				break WaitLoop
			}
			if eligible {
				break WaitLoop
			}
		}
	}

	// Shut down MCP hub and cancel/drain any remaining turns (important on timeout,
	// SIGINT/SIGTERM, or --wait-workers=false) before reading final persisted state.
	stopErr := stopHub()

	// Drain any already-buffered events so stream-json does not drop trailing updates.
DrainEvents:
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				break DrainEvents
			}
			lastSeq = ev.Seq
			handleEvent(ev)
		default:
			break DrainEvents
		}
	}

	// Collect final thread messages and worker summaries.
	runMsgs, msgErr := coordinatorRunAssistantMessages(store, target.ID, lastBeforeMsgID, userID)
	workers := []WorkerSummary{}
	var workerErr error
	if isCoordinator {
		workers, workerErr = collectWorkerSummaries(store, proj.ID, beforeWorkers, touchedWorkers)
	}
	elapsedMS := time.Since(startedAt).Milliseconds()

	result := &Result{
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		ThreadID:    target.ID,
		ThreadTitle: target.Title,
		Driver:      target.Driver,
		Model:       target.Model,
		Workers:     workers,
		Turns:       len(runMsgs),
		ElapsedMS:   elapsedMS,
		Status:      "done",
		DataDir:     cfg.DataDir,
	}

	var runErr error
	switch {
	case waitErr != nil:
		runErr = waitErr
		if ctx.Err() != nil {
			result.Status = "interrupted"
		} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			result.Status = "timeout"
		} else {
			result.Status = "error"
		}
		result.Error = runErr.Error()
		if len(runMsgs) > 0 {
			result.Reply = selectFinalReply(runMsgs)
		}
	case msgErr != nil:
		runErr = fmt.Errorf("read final coordinator reply: %w", msgErr)
		result.Status = "error"
		result.Error = runErr.Error()
	case len(runMsgs) == 0:
		runErr = errors.New("coordinator finished without producing an assistant message")
		result.Status = "error"
		result.Error = runErr.Error()
	default:
		last := runMsgs[len(runMsgs)-1]
		switch last.Status {
		case "error":
			errText := strings.TrimSpace(last.Content)
			if errText == "" {
				errText = "coordinator turn failed"
			}
			runErr = errors.New(errText)
			result.Status = "error"
			result.Error = errText
		case "interrupted":
			runErr = errors.New("coordinator turn was interrupted")
			result.Status = "interrupted"
			result.Error = runErr.Error()
		default:
			result.Reply = selectFinalReply(runMsgs)
		}
	}

	if workerErr != nil && runErr == nil {
		slog.Warn("list worker summaries", "error", workerErr)
	}
	if stopErr != nil && runErr == nil && waitErr == nil {
		slog.Warn("shutdown MCP hub", "error", stopErr)
	}

	if emitErr := writeResult(stdout, outputFormat, streamEnc, result, runErr); emitErr != nil && runErr == nil {
		return result, emitErr
	}
	return result, runErr
}

type projectSetup struct {
	projectKey           string
	cwd                  string
	driver               string
	modelName            string
	workerDriver         string
	workerModel          string
	effort               string
	systemPrompt         string
	approvalMode         string
	targetingCoordinator bool
	explicitCwd          bool
	explicitDriver       bool
	explicitModel        bool
	explicitWorkerDriver bool
	explicitWorkerModel  bool
	explicitEffort       bool
	explicitSystemPrompt bool
	explicitApprovalMode bool
	isAvailable          func(string) bool
	defaultModel         func(string) string
	loadCatalog          func() config.ModelCatalog
}

func ensureProject(store model.Store, orch *orchestrator.Orchestrator, setup projectSetup) (*model.Project, *model.Thread, error) {
	var existing *model.Project
	if setup.projectKey != "" {
		var err error
		existing, err = findProject(store, setup.projectKey)
		if err != nil {
			return nil, nil, fmt.Errorf("lookup project %q: %w", setup.projectKey, err)
		}
	}

	if existing != nil {
		return updateExistingProject(store, orch, existing, setup)
	}
	return createNewProject(store, setup)
}

func findProject(store model.Store, key string) (*model.Project, error) {
	if proj, err := store.GetProject(key); err != nil {
		return nil, err
	} else if proj != nil {
		return proj, nil
	}
	projects, err := store.ListProjects()
	if err != nil {
		return nil, err
	}
	for i := range projects {
		if projects[i].Name == key {
			return &projects[i], nil
		}
	}
	return nil, nil
}

func resolveDriverAndModel(requestedDriver, requestedModel string, isCoordinator bool, setup projectSetup) (string, string, error) {
	d := requestedDriver
	m := requestedModel
	if d == "" && m != "" {
		d = inferOrMatchDriver(m, setup)
	}
	if d == "" {
		defaults := setup.loadCatalog().Defaults
		if isCoordinator {
			d = defaults.CoordinatorDriver
			if m == "" {
				m = defaults.CoordinatorModel
			}
		} else {
			d = defaults.WorkerDriver
			if m == "" {
				m = defaults.WorkerModel
			}
		}
	}
	if d == "" {
		return "", "", errors.New("no supported agent CLI found (install and authenticate a supported CLI: claude, codex, or pi, or pass --driver)")
	}
	if !setup.isAvailable(d) {
		return "", "", fmt.Errorf("agent driver is unavailable: %s", d)
	}
	if m == "" {
		defaults := setup.loadCatalog().Defaults
		if isCoordinator && d == defaults.CoordinatorDriver && defaults.CoordinatorModel != "" {
			m = defaults.CoordinatorModel
		} else if !isCoordinator && d == defaults.WorkerDriver && defaults.WorkerModel != "" {
			m = defaults.WorkerModel
		} else {
			m = setup.defaultModel(d)
		}
	}
	return d, m, nil
}

func inferOrMatchDriver(modelName string, setup projectSetup) string {
	inferred := InferDriverFromModel(modelName)
	if inferred != "" {
		if setup.isAvailable(inferred) {
			return inferred
		}
		if matched := findModelInAvailableCatalog(modelName, setup.loadCatalog()); matched != "" {
			return matched
		}
		return inferred
	}
	catalog := setup.loadCatalog()
	if matched := findModelInAvailableCatalog(modelName, catalog); matched != "" {
		return matched
	}
	lower := strings.ToLower(strings.TrimSpace(modelName))
	for _, drv := range catalog.Drivers {
		for _, opt := range drv.Models {
			if opt.ID != "" && opt.MatchesID(lower) {
				return drv.ID
			}
		}
	}
	return ""
}

func findModelInAvailableCatalog(modelName string, catalog config.ModelCatalog) string {
	target := strings.TrimSpace(modelName)
	if target == "" {
		return ""
	}
	for _, drv := range catalog.Drivers {
		if !drv.Available {
			continue
		}
		for _, opt := range drv.Models {
			if opt.ID != "" && opt.MatchesID(target) {
				return drv.ID
			}
		}
	}
	return ""
}

func createNewProject(store model.Store, setup projectSetup) (*model.Project, *model.Thread, error) {
	coordDriver, coordModel, err := resolveDriverAndModel(setup.driver, setup.modelName, true, setup)
	if err != nil {
		return nil, nil, err
	}
	if setup.effort != "" && !config.IsValidModelEffort(coordDriver, coordModel, setup.effort) {
		return nil, nil, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
			setup.effort, coordDriver, formatSupportedModelEfforts(coordDriver, coordModel))
	}

	workerDriver := setup.workerDriver
	workerModel := setup.workerModel
	if workerDriver == "" && workerModel != "" {
		workerDriver = inferOrMatchDriver(workerModel, setup)
	}
	if workerDriver == "" {
		workerDriver = coordDriver
	}
	if !setup.isAvailable(workerDriver) {
		return nil, nil, fmt.Errorf("worker agent driver is unavailable: %s", workerDriver)
	}
	if workerModel == "" {
		if workerDriver == coordDriver && setup.explicitModel {
			workerModel = coordModel
		} else {
			defaults := setup.loadCatalog().Defaults
			if workerDriver == defaults.WorkerDriver && defaults.WorkerModel != "" {
				workerModel = defaults.WorkerModel
			} else {
				workerModel = setup.defaultModel(workerDriver)
			}
			if workerModel == "" && workerDriver == coordDriver {
				workerModel = coordModel
			}
		}
	}

	name := setup.projectKey
	if name == "" {
		name = filepath.Base(setup.cwd)
		if name == "" || name == "." || name == string(filepath.Separator) {
			name = "terrace-exec"
		}
	}

	proj, coord, err := store.CreateProject(model.Project{
		Name:               name,
		WorkspacePath:      setup.cwd,
		CustomInstructions: setup.systemPrompt,
		CoordinatorDriver:  coordDriver,
		CoordinatorModel:   coordModel,
		WorkerDriver:       workerDriver,
		WorkerModel:        workerModel,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create project: %w", err)
	}
	if setup.approvalMode != "" && setup.approvalMode != proj.ApprovalMode {
		updated, err := store.UpdateProject(proj.ID, model.ProjectPatch{ApprovalMode: &setup.approvalMode})
		if err != nil {
			return nil, nil, fmt.Errorf("set project approval mode: %w", err)
		}
		if updated != nil {
			proj = updated
		}
	}
	if setup.effort != "" {
		updated, err := store.UpdateThread(coord.ID, model.ThreadPatch{Effort: &setup.effort})
		if err != nil {
			return nil, nil, fmt.Errorf("set coordinator effort: %w", err)
		}
		if updated != nil {
			coord = updated
		}
	}
	return proj, coord, nil
}

func updateExistingProject(store model.Store, orch *orchestrator.Orchestrator, proj *model.Project, setup projectSetup) (*model.Project, *model.Thread, error) {
	coord, err := store.GetCoordinatorThread(proj.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("get coordinator thread: %w", err)
	}
	if coord == nil {
		return nil, nil, fmt.Errorf("project %q has no coordinator thread", proj.ID)
	}

	var patch model.ProjectPatch
	needsPatch := false

	if setup.explicitCwd && setup.cwd != proj.WorkspacePath {
		cwd := setup.cwd
		patch.WorkspacePath = &cwd
		needsPatch = true
	}
	if setup.explicitSystemPrompt && setup.systemPrompt != proj.CustomInstructions {
		prompt := setup.systemPrompt
		patch.CustomInstructions = &prompt
		needsPatch = true
	}
	if setup.explicitApprovalMode && setup.approvalMode != "" && setup.approvalMode != proj.ApprovalMode {
		mode := setup.approvalMode
		patch.ApprovalMode = &mode
		needsPatch = true
	}

	targetCoordDriver := coord.Driver
	targetCoordModel := coord.Model
	if setup.targetingCoordinator && (setup.explicitDriver || setup.explicitModel) {
		reqDriver := setup.driver
		if !setup.explicitDriver && setup.explicitModel {
			if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
				reqDriver = inferred
			} else {
				reqDriver = coord.Driver
			}
		}
		reqModel := setup.modelName
		if !setup.explicitModel && setup.explicitDriver && reqDriver == coord.Driver {
			reqModel = coord.Model
		}
		d, m, err := resolveDriverAndModel(reqDriver, reqModel, true, setup)
		if err != nil {
			return nil, nil, err
		}
		targetCoordDriver, targetCoordModel = d, m
		if d != proj.CoordinatorDriver || d != coord.Driver {
			patch.CoordinatorDriver = &d
			needsPatch = true
		}
		if m != proj.CoordinatorModel || m != coord.Model {
			patch.CoordinatorModel = &m
			needsPatch = true
		}
	} else if setup.targetingCoordinator && !setup.isAvailable(targetCoordDriver) {
		return nil, nil, fmt.Errorf("agent driver is unavailable: %s", targetCoordDriver)
	}

	if setup.explicitWorkerDriver || setup.explicitWorkerModel {
		reqWDriver := setup.workerDriver
		if !setup.explicitWorkerDriver && setup.explicitWorkerModel {
			if inferred := inferOrMatchDriver(setup.workerModel, setup); inferred != "" {
				reqWDriver = inferred
			} else {
				reqWDriver = proj.WorkerDriver
			}
		}
		if reqWDriver == "" {
			reqWDriver = targetCoordDriver
		}
		reqWModel := setup.workerModel
		if !setup.explicitWorkerModel && reqWDriver == proj.WorkerDriver {
			reqWModel = proj.WorkerModel
		}
		wd, wm, err := resolveDriverAndModel(reqWDriver, reqWModel, false, setup)
		if err != nil {
			return nil, nil, err
		}
		if wd != proj.WorkerDriver {
			patch.WorkerDriver = &wd
			needsPatch = true
		}
		if wm != proj.WorkerModel {
			patch.WorkerModel = &wm
			needsPatch = true
		}
	}

	if setup.targetingCoordinator && setup.explicitEffort && !config.IsValidModelEffort(targetCoordDriver, targetCoordModel, setup.effort) {
		return nil, nil, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
			setup.effort, targetCoordDriver, formatSupportedModelEfforts(targetCoordDriver, targetCoordModel))
	}

	if needsPatch {
		updated, err := orch.UpdateProjectSettings(proj.ID, patch)
		if err != nil {
			return nil, nil, fmt.Errorf("update project %q: %w", proj.ID, err)
		}
		if updated != nil {
			proj = updated
		}
		coord, err = store.GetCoordinatorThread(proj.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("reload coordinator thread: %w", err)
		}
	}
	if setup.targetingCoordinator && setup.explicitEffort && setup.effort != coord.Effort {
		effort := setup.effort
		updated, err := orch.PatchThreadSettings(coord.ID, model.ThreadPatch{Effort: &effort})
		if err != nil {
			return nil, nil, fmt.Errorf("update coordinator effort: %w", err)
		}
		if updated != nil {
			coord = updated
		}
	}
	_ = targetCoordModel
	return proj, coord, nil
}

func ensureStandaloneThread(ctx context.Context, store model.Store, orch *orchestrator.Orchestrator, proj *model.Project, threadKey, workspaceMode string, setup projectSetup) (*model.Thread, error) {
	threads, err := store.ListThreads(proj.ID)
	if err != nil {
		return nil, fmt.Errorf("list project threads: %w", err)
	}
	if existing := matchThreadByKey(threads, threadKey); existing != nil {
		return patchStandaloneThread(orch, existing, setup)
	}
	wsMode := workspaceMode
	if wsMode == "" {
		wsMode = "shared"
	}
	reqDriver, reqModel := setup.driver, setup.modelName
	if !setup.explicitDriver && !setup.explicitModel {
		reqDriver, reqModel = proj.WorkerDriver, proj.WorkerModel
	}
	drv, mod, err := resolveDriverAndModel(reqDriver, reqModel, false, setup)
	if err != nil {
		return nil, err
	}
	if setup.explicitEffort && !config.IsValidModelEffort(drv, mod, setup.effort) {
		return nil, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
			setup.effort, drv, formatSupportedModelEfforts(drv, mod))
	}
	modCopy := mod
	created, err := orch.SpawnWorker(ctx, proj.ID, threadKey, "", wsMode, drv, &modCopy, "", false, orchestrator.WorkerPlacement{})
	if err != nil {
		return nil, fmt.Errorf("create thread %q: %w", threadKey, err)
	}
	if setup.explicitEffort && setup.effort != created.Effort {
		effort := setup.effort
		if updated, err := orch.PatchThreadSettings(created.ID, model.ThreadPatch{Effort: &effort}); err != nil {
			return nil, fmt.Errorf("set thread effort: %w", err)
		} else if updated != nil {
			created = updated
		}
	}
	return created, nil
}

func patchStandaloneThread(orch *orchestrator.Orchestrator, target *model.Thread, setup projectSetup) (*model.Thread, error) {
	var patch model.ThreadPatch
	needsPatch := false
	targetDriver := target.Driver
	targetModel := target.Model
	if setup.explicitDriver || setup.explicitModel {
		reqDriver := setup.driver
		if !setup.explicitDriver && setup.explicitModel {
			if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
				reqDriver = inferred
			} else {
				reqDriver = target.Driver
			}
		}
		reqModel := setup.modelName
		if !setup.explicitModel && setup.explicitDriver && reqDriver == target.Driver {
			reqModel = target.Model
		}
		d, m, err := resolveDriverAndModel(reqDriver, reqModel, target.Role == "coordinator", setup)
		if err != nil {
			return nil, err
		}
		targetDriver = d
		targetModel = m
		if d != target.Driver {
			patch.Driver = &d
			needsPatch = true
		}
		if m != target.Model {
			patch.Model = &m
			needsPatch = true
		}
	}
	if setup.explicitEffort {
		if !config.IsValidModelEffort(targetDriver, targetModel, setup.effort) {
			return nil, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
				setup.effort, targetDriver, formatSupportedModelEfforts(targetDriver, targetModel))
		}
		if setup.effort != target.Effort {
			effort := setup.effort
			patch.Effort = &effort
			needsPatch = true
		}
	}
	if !needsPatch {
		return target, nil
	}
	updated, err := orch.PatchThreadSettings(target.ID, patch)
	if err != nil {
		return nil, fmt.Errorf("update thread %q: %w", target.ID, err)
	}
	if updated != nil {
		return updated, nil
	}
	return target, nil
}

func matchThreadByKey(threads []model.Thread, key string) *model.Thread {
	for i := range threads {
		if threads[i].ID == key {
			return &threads[i]
		}
	}
	var fallback *model.Thread
	for i := range threads {
		t := &threads[i]
		if t.Title != key || t.WorktreeCleaned {
			continue
		}
		if t.Status != "resolved" {
			return t
		}
		if fallback == nil {
			fallback = t
		}
	}
	return fallback
}

func formatSupportedModelEfforts(driverName, modelName string) string {
	efforts := config.SupportedModelEfforts(driverName, modelName)
	if len(efforts) == 0 {
		return "none"
	}
	return strings.Join(efforts, ", ")
}

func coordinatorRunAssistantMessages(store model.Store, coordThreadID, lastBeforeMsgID, userID string) ([]model.Message, error) {
	messages, err := store.ListMessages(coordThreadID, 500)
	if err != nil {
		return nil, err
	}
	start := 0
	if lastBeforeMsgID != "" {
		for i, m := range messages {
			if m.ID == lastBeforeMsgID {
				start = i + 1
				break
			}
		}
	}
	var out []model.Message
	for _, m := range messages[start:] {
		if m.PeerOrigin != nil && (userID == "" || *m.PeerOrigin != userID) {
			continue
		}
		if m.Role == "assistant" {
			out = append(out, m)
		}
	}
	return out, nil
}

func selectFinalReply(assistantMessages []model.Message) string {
	if len(assistantMessages) == 0 {
		return ""
	}
	last := assistantMessages[len(assistantMessages)-1]
	if strings.TrimSpace(last.Content) != "" {
		return last.Content
	}
	for i := len(assistantMessages) - 2; i >= 0; i-- {
		if assistantMessages[i].Status == "done" && strings.TrimSpace(assistantMessages[i].Content) != "" {
			return assistantMessages[i].Content
		}
	}
	return last.Content
}

func collectWorkerSummaries(store model.Store, projectID string, beforeWorkers, touchedWorkers map[string]bool) ([]WorkerSummary, error) {
	threads, err := store.ListThreads(projectID)
	if err != nil {
		return []WorkerSummary{}, err
	}
	return buildWorkerSummaries(threads, beforeWorkers, touchedWorkers), nil
}

func writeResult(stdout io.Writer, outputFormat string, streamEnc *json.Encoder, result *Result, runErr error) error {
	switch outputFormat {
	case OutputText:
		if runErr != nil {
			return nil
		}
		if result.Reply == "" {
			return nil
		}
		if strings.HasSuffix(result.Reply, "\n") {
			_, err := io.WriteString(stdout, result.Reply)
			return err
		}
		_, err := io.WriteString(stdout, result.Reply+"\n")
		return err
	case OutputJSON:
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	case OutputStreamJSON:
		if streamEnc == nil {
			streamEnc = json.NewEncoder(stdout)
			streamEnc.SetEscapeHTML(false)
		}
		return streamEnc.Encode(struct {
			Type string `json:"type"`
			*Result
		}{
			Type:   "result",
			Result: result,
		})
	default:
		return nil
	}
}

func extractThread(raw any) (model.Thread, bool) {
	switch v := raw.(type) {
	case model.Thread:
		return v, true
	case *model.Thread:
		if v != nil {
			return *v, true
		}
	}
	return model.Thread{}, false
}

func extractMessage(raw any) (model.Message, bool) {
	switch v := raw.(type) {
	case model.Message:
		return v, true
	case *model.Message:
		if v != nil {
			return *v, true
		}
	}
	return model.Message{}, false
}

func createEphemeralDataDir() (string, error) {
	dir, err := os.MkdirTemp("", "terrace-exec-*")
	if err != nil {
		return "", err
	}
	if len(filepath.Join(dir, "hub.sock")) <= maxUnixSocketBytes {
		return dir, nil
	}
	_ = os.RemoveAll(dir)
	return os.MkdirTemp("/tmp", "terrace-exec-*")
}

func resolvePath(path string) (string, error) {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if path == "~" {
			path = home
		} else if suffix, ok := strings.CutPrefix(path, "~/"); ok {
			path = filepath.Join(home, suffix)
		}
	}
	return filepath.Abs(path)
}
