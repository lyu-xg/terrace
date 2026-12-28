package driver

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

const claudeSteerAckTimeout = 5 * time.Second

// Package-level durations so tests can exercise settlement and post-EOF
// teardown paths deterministically without waiting seconds.
var (
	claudeShutdownGrace   = 10 * time.Second
	claudeLifecycleGrace  = 2 * time.Second
	claudeTaskNotifyGrace = 3 * time.Second
)

var errClaudeShutdownTimeout = errors.New("Claude stream-json did not shut down after stdin closed")

type claudeDriver struct {
	cliDriver
	mu     sync.Mutex
	active map[string]*claudeRPC
}

func (d *claudeDriver) SupportsNativeSteer() bool { return true }

func (d *claudeDriver) SteerActiveTurn(ctx context.Context, threadID, prompt string) (bool, error) {
	d.mu.Lock()
	rpc := d.active[threadID]
	d.mu.Unlock()
	if rpc == nil {
		return false, nil
	}
	return rpc.steer(ctx, prompt)
}

func (d *claudeDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.CtxDir == "" {
		return errors.New("Claude context directory is required")
	}
	bridge, err := bridgeConfig(req)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(req.CtxDir, 0700); err != nil {
		return err
	}
	turnDir, err := os.MkdirTemp(req.CtxDir, "claude-turn-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(turnDir)
	if req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly {
		req.Workdir, req.RemoteSessionID, req.ExtraDirs = turnDir, "", nil
		emit = briefEvents(emit)
	}
	mcpPath := filepath.Join(turnDir, "claude_mcp.json")
	if err := writeMCPConfig(mcpPath, bridge); err != nil {
		return err
	}
	initialFrame, err := claudeInitialFrame(req)
	if err != nil {
		return err
	}

	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--replay-user-messages",
	}
	args = appendModel(args, "--model", req.Model)
	if d.validEffort(req.Model, req.Effort) {
		args = append(args, "--effort", req.Effort)
	}
	if req.Role == "chat" {
		args = append(args, "--mcp-config", mcpPath, "--system-prompt", req.SystemContext)
		args = append(args, claudePermissions(req)...)
	} else {
		args = append(args, "--mcp-config", mcpPath, "--append-system-prompt", req.SystemContext)
		args = append(args, claudePermissions(req)...)
		args = appendExtraDirs(args, req, true)
	}
	if req.RemoteSessionID != "" {
		args = append(args, "--resume", req.RemoteSessionID)
	}

	input, stdin, err := os.Pipe()
	if err != nil {
		return err
	}
	defer input.Close()
	defer stdin.Close()
	runCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	stopClosing := context.AfterFunc(runCtx, func() { _ = stdin.Close() })
	defer stopClosing()

	rpc := newClaudeRPC(stdin, stop, initialFrame.UUID)
	defer rpc.close()

	if req.ThreadID != "" {
		d.mu.Lock()
		if d.active[req.ThreadID] != nil {
			d.mu.Unlock()
			return errors.New("a Claude turn is already active for this thread")
		}
		if d.active == nil {
			d.active = make(map[string]*claudeRPC)
		}
		d.active[req.ThreadID] = rpc
		d.mu.Unlock()
		defer func() {
			close(rpc.done)
			d.mu.Lock()
			delete(d.active, req.ThreadID)
			d.mu.Unlock()
		}()
	} else {
		defer close(rpc.done)
	}

	stream := claudeStream{
		turnStream: turnStream{emit: emit, token: req.MCPToken},
		resumedID:  req.RemoteSessionID,
		rpc:        rpc,
	}
	cmd := exec.Command(d.bin, args...)
	if req.Role == "chat" {
		cmd.Env = chatEnv(req, "claude")
	}
	cmd.Dir, cmd.Stdin = req.Workdir, input
	var initialWrite <-chan error
	result, runErr := runCLI(runCtx, cmd, req.StartProcessGroup, func(cmd *exec.Cmd) {
		_ = input.Close()
		initialWrite = rpc.start(initialFrame)
		if req.OnProcess != nil {
			req.OnProcess(cmd)
		}
	}, rpc.markExited, nil, func(event object) {
		if event["type"] == "rate_limit_event" {
			info := asObject(event["rate_limit_info"])
			switch info["status"] {
			case "rejected":
				stream.quotaRejected = true
				stream.quotaReset = tokens(info["resetsAt"])
			case "allowed", "allowed_warning":
				stream.quotaRejected, stream.quotaReset = false, 0
			}
			if d.cfg != nil {
				if err := usage.RecordClaudeRateLimit(d.cfg.DataDir, info, time.Now()); err != nil {
					slog.Warn("Could not store Claude quota snapshot")
				}
			}
			return
		}
		stream.consume(event)
	})
	rpc.close()
	_ = stdin.Close()
	var writeErr error
	if initialWrite != nil {
		writeErr = <-initialWrite
	}
	if err := ctx.Err(); err != nil {
		stream.emitUsage()
		return err
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		stream.emitUsage()
		return runErr
	}

	runCause := context.Cause(runCtx)
	settledAfterShutdownTimeout := errors.Is(runCause, errClaudeShutdownTimeout) &&
		(stream.complete || stream.hasSuccessResult) && stream.failure == "" && rpc.isSettled()
	if settledAfterShutdownTimeout {
		slog.Warn("Claude CLI lingered after stdin EOF following completed result; terminated process group")
	}

	// A rejected request can end without a result frame. Only surface it
	// after the CLI settles, so a successful internal retry still wins.
	switch {
	case stream.quotaRejected && !stream.hasSuccessResult:
		stream.emitUsage()
		stream.fail(firstText(stream.failure, diagnosticText(result.stderr), "Claude quota exhausted"))
	case stream.failure != "":
		stream.emitUsage()
		stream.fail(stream.failure)
	case result.exitErr != nil && runErr == nil:
		stream.emitUsage()
		stream.finish(d.Name(), result, "")
	case !stream.complete && writeErr != nil:
		stream.emitUsage()
		stream.fail(fmt.Sprintf("write Claude stream-json input: %v", writeErr))
	case runErr != nil && !settledAfterShutdownTimeout:
		stream.emitUsage()
		stream.fail(runCause.Error())
	case stream.hadSteer && !stream.complete:
		stream.emitUsage()
		stream.fail("Claude exited before completing the steered turn")
	case stream.hadContinuation && !stream.complete:
		stream.emitUsage()
		stream.fail("Claude exited before completing the follow-up turn")
	default:
		reply := stream.resolveFinalReply(stream.lastResultText)
		stream.emitUsage()
		stream.done(reply)
	}
	return nil
}

type claudeImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type claudeContentBlock struct {
	Type   string             `json:"type"`
	Text   string             `json:"text,omitempty"`
	Source *claudeImageSource `json:"source,omitempty"`
}

type claudeUserMessage struct {
	Role    string               `json:"role"`
	Content []claudeContentBlock `json:"content"`
}

type claudeInputFrame struct {
	Type    string            `json:"type"`
	UUID    string            `json:"uuid"`
	Message claudeUserMessage `json:"message"`
}

func newClaudeUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func claudeInitialFrame(req model.TurnRequest) (claudeInputFrame, error) {
	id, err := newClaudeUUID()
	if err != nil {
		return claudeInputFrame{}, fmt.Errorf("generate Claude command UUID: %w", err)
	}
	var blocks []claudeContentBlock
	for _, attachment := range req.Attachments {
		if !attachment.IsImage {
			continue
		}
		switch attachment.MimeType {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			data, err := os.ReadFile(attachment.FilePath)
			if err != nil {
				return claudeInputFrame{}, fmt.Errorf("read Claude image attachment: %w", err)
			}
			blocks = append(blocks, claudeContentBlock{
				Type: "image",
				Source: &claudeImageSource{
					Type:      "base64",
					MediaType: attachment.MimeType,
					Data:      base64.StdEncoding.EncodeToString(data),
				},
			})
		}
	}
	text := req.Instruction()
	if text != "" || len(blocks) == 0 {
		blocks = append(blocks, claudeContentBlock{Type: "text", Text: text})
	}
	return claudeInputFrame{
		Type:    "user",
		UUID:    id,
		Message: claudeUserMessage{Role: "user", Content: blocks},
	}, nil
}

func claudeTextFrame(id, text string) claudeInputFrame {
	return claudeInputFrame{
		Type: "user",
		UUID: id,
		Message: claudeUserMessage{
			Role:    "user",
			Content: []claudeContentBlock{{Type: "text", Text: text}},
		},
	}
}

type claudeSteer struct {
	uuid string
	ack  chan bool
}

type claudeRPC struct {
	stdin     *os.File
	done      chan struct{}
	stop      context.CancelCauseFunc
	cliExited atomic.Bool

	shutdownGrace   time.Duration
	lifecycleGrace  time.Duration
	taskNotifyGrace time.Duration

	writeMu sync.Mutex

	mu                 sync.Mutex
	closed             bool
	running            bool
	closing            bool
	sawLifecycle       bool
	hasSettledResult   bool
	bgTurnActive       bool
	sent               map[string]bool
	active             map[string]string
	awaitingResult     map[string]bool
	bgTasks            map[string]string // task_id -> run_id (may be empty)
	knownBgTasks       map[string]string // top-level background task_ids seen -> run_id
	runToTask          map[string]string // run_id -> task_id for top-level background tasks
	unconsumedNotifies map[string]bool   // run_id (or task_id fallback) awaiting follow-up turn
	satisfiedNotifies  map[string]bool   // notification keys already settled by a result
	pending            *claudeSteer

	lifecycleTimer  *time.Timer
	lifecycleGen    uint64
	taskNotifyTimer *time.Timer
	taskNotifyGen   uint64
	shutdownTimer   *time.Timer
	shutdownGen     uint64
}

func newClaudeRPC(stdin *os.File, stop context.CancelCauseFunc, initialUUID string) *claudeRPC {
	return &claudeRPC{
		stdin:              stdin,
		done:               make(chan struct{}),
		stop:               stop,
		shutdownGrace:      claudeShutdownGrace,
		lifecycleGrace:     claudeLifecycleGrace,
		taskNotifyGrace:    claudeTaskNotifyGrace,
		sent:               map[string]bool{initialUUID: true},
		active:             map[string]string{initialUUID: "sent"},
		awaitingResult:     map[string]bool{initialUUID: true},
		bgTasks:            make(map[string]string),
		knownBgTasks:       make(map[string]string),
		runToTask:          make(map[string]string),
		unconsumedNotifies: make(map[string]bool),
		satisfiedNotifies:  make(map[string]bool),
	}
}

func (rpc *claudeRPC) close() {
	rpc.mu.Lock()
	rpc.closed = true
	rpc.stopLifecycleTimerLocked()
	rpc.stopTaskNotifyTimerLocked()
	rpc.stopShutdownTimerLocked()
	rpc.mu.Unlock()
}

func (rpc *claudeRPC) markExited() {
	rpc.cliExited.Store(true)
	rpc.mu.Lock()
	rpc.stopLifecycleTimerLocked()
	rpc.stopTaskNotifyTimerLocked()
	rpc.stopShutdownTimerLocked()
	rpc.mu.Unlock()
}

func (rpc *claudeRPC) isSettled() bool {
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	return rpc.pending == nil &&
		len(rpc.awaitingResult) == 0 &&
		len(rpc.bgTasks) == 0 &&
		!rpc.bgTurnActive &&
		len(rpc.unconsumedNotifies) == 0
}

func (rpc *claudeRPC) stopLifecycleTimerLocked() {
	rpc.lifecycleGen++
	if rpc.lifecycleTimer != nil {
		rpc.lifecycleTimer.Stop()
		rpc.lifecycleTimer = nil
	}
}

func (rpc *claudeRPC) stopTaskNotifyTimerLocked() {
	rpc.taskNotifyGen++
	if rpc.taskNotifyTimer != nil {
		rpc.taskNotifyTimer.Stop()
		rpc.taskNotifyTimer = nil
	}
}

func (rpc *claudeRPC) stopShutdownTimerLocked() {
	rpc.shutdownGen++
	if rpc.shutdownTimer != nil {
		rpc.shutdownTimer.Stop()
		rpc.shutdownTimer = nil
	}
}

func (rpc *claudeRPC) armLifecycleTimerLocked() {
	rpc.stopLifecycleTimerLocked()
	if rpc.closed || rpc.cliExited.Load() {
		return
	}
	gen := rpc.lifecycleGen
	rpc.lifecycleTimer = time.AfterFunc(rpc.lifecycleGrace, func() {
		rpc.mu.Lock()
		if rpc.closed || rpc.lifecycleGen != gen {
			rpc.mu.Unlock()
			return
		}
		rpc.lifecycleTimer = nil
		for id := range rpc.active {
			if !rpc.awaitingResult[id] {
				delete(rpc.active, id)
			}
		}
		closeStdin := rpc.evaluateShutdownLocked()
		rpc.mu.Unlock()
		if closeStdin {
			_ = rpc.stdin.Close()
		}
	})
}

func (rpc *claudeRPC) armTaskNotifyTimerLocked() {
	rpc.stopTaskNotifyTimerLocked()
	if rpc.closed || rpc.cliExited.Load() {
		return
	}
	gen := rpc.taskNotifyGen
	rpc.taskNotifyTimer = time.AfterFunc(rpc.taskNotifyGrace, func() {
		rpc.mu.Lock()
		if rpc.closed || rpc.taskNotifyGen != gen {
			rpc.mu.Unlock()
			return
		}
		rpc.taskNotifyTimer = nil
		for key := range rpc.unconsumedNotifies {
			rpc.satisfiedNotifies[key] = true
		}
		clear(rpc.unconsumedNotifies)
		closeStdin := rpc.evaluateShutdownLocked()
		rpc.mu.Unlock()
		if closeStdin {
			_ = rpc.stdin.Close()
		}
	})
}

func (rpc *claudeRPC) armShutdownTimerLocked() {
	rpc.stopShutdownTimerLocked()
	if rpc.closed || rpc.cliExited.Load() {
		return
	}
	gen := rpc.shutdownGen
	rpc.shutdownTimer = time.AfterFunc(rpc.shutdownGrace, func() {
		rpc.mu.Lock()
		if rpc.closed || rpc.shutdownGen != gen || rpc.cliExited.Load() {
			rpc.mu.Unlock()
			return
		}
		rpc.shutdownTimer = nil
		rpc.mu.Unlock()
		rpc.stop(errClaudeShutdownTimeout)
	})
}

// evaluateShutdownLocked reconciles settlement timers and transitions to stdin
// EOF once all tracked commands, background tasks, and autonomous follow-up
// turns have settled. Caller must hold rpc.mu and close rpc.stdin after
// unlocking when closeStdin is true.
func (rpc *claudeRPC) evaluateShutdownLocked() (closeStdin bool) {
	if rpc.closed {
		return false
	}
	if rpc.pending != nil || len(rpc.awaitingResult) > 0 || len(rpc.bgTasks) > 0 || rpc.bgTurnActive {
		rpc.stopLifecycleTimerLocked()
		rpc.stopTaskNotifyTimerLocked()
		if rpc.closing {
			// Autonomous follow-up work resumed after stdin EOF; suspend teardown
			// timeout until the follow-up turn settles.
			rpc.stopShutdownTimerLocked()
		}
		return false
	}

	if rpc.closing {
		rpc.stopLifecycleTimerLocked()
		rpc.stopTaskNotifyTimerLocked()
		if !rpc.cliExited.Load() && rpc.shutdownTimer == nil {
			rpc.armShutdownTimerLocked()
		}
		return false
	}

	if len(rpc.active) > 0 {
		rpc.stopTaskNotifyTimerLocked()
		if rpc.lifecycleTimer == nil {
			rpc.armLifecycleTimerLocked()
		}
		return false
	}
	rpc.stopLifecycleTimerLocked()

	if len(rpc.unconsumedNotifies) > 0 {
		if rpc.taskNotifyTimer == nil {
			rpc.armTaskNotifyTimerLocked()
		}
		return false
	}
	rpc.stopTaskNotifyTimerLocked()

	rpc.closing = true
	rpc.running = false
	if !rpc.cliExited.Load() {
		rpc.armShutdownTimerLocked()
	}
	return true
}

func (rpc *claudeRPC) start(frame claudeInputFrame) <-chan error {
	written := make(chan error, 1)
	go func() {
		rpc.writeMu.Lock()
		err := json.NewEncoder(rpc.stdin).Encode(frame)
		rpc.writeMu.Unlock()
		written <- err
		if err != nil {
			_ = rpc.stdin.Close()
		}
	}()
	return written
}

func (rpc *claudeRPC) steer(ctx context.Context, message string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, claudeSteerAckTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	id, err := newClaudeUUID()
	if err != nil {
		return false, fmt.Errorf("generate Claude steer UUID: %w", err)
	}

	rpc.mu.Lock()
	if !rpc.running || rpc.closing || rpc.pending != nil {
		rpc.mu.Unlock()
		return false, nil
	}
	request := &claudeSteer{uuid: id, ack: make(chan bool, 1)}
	rpc.pending = request
	rpc.sent[id] = true
	rpc.stopLifecycleTimerLocked()
	rpc.stopTaskNotifyTimerLocked()
	rpc.mu.Unlock()

	frame := claudeTextFrame(id, message)

	rpc.writeMu.Lock()
	deadline, _ := ctx.Deadline()
	_ = rpc.stdin.SetWriteDeadline(deadline)
	interrupted := make(chan struct{})
	stopWrite := context.AfterFunc(ctx, func() {
		_ = rpc.stdin.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	err = json.NewEncoder(rpc.stdin).Encode(frame)
	if !stopWrite() {
		<-interrupted
	}
	_ = rpc.stdin.SetWriteDeadline(time.Time{})
	rpc.writeMu.Unlock()
	if err != nil {
		rpc.mu.Lock()
		if rpc.pending == request {
			rpc.pending = nil
		}
		delete(rpc.sent, id)
		rpc.mu.Unlock()
		rpc.stop(fmt.Errorf("write Claude stream-json steer: %w", err))
		return false, err
	}

	select {
	case accepted := <-request.ack:
		return accepted, nil
	case <-rpc.done:
	case <-ctx.Done():
	}

	// The acknowledgement can arrive just as the turn or caller ends.
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	select {
	case accepted := <-request.ack:
		return accepted, nil
	default:
		err := ctx.Err()
		if rpc.pending == request {
			rpc.pending = nil
			delete(rpc.sent, id)
			if err != nil {
				// Stop the child on ACK timeout / ambiguous delivery so an
				// unresponsive process neither holds stdin open forever nor
				// executes an unacknowledged steer after fallback.
				rpc.stop(fmt.Errorf("wait for Claude stream-json steer acknowledgement: %w", err))
			}
		}
		return false, err
	}
}

// acceptsPendingSteer reports whether a lifecycle state or replayed user
// message will acknowledge the pending steer. The reader marks the stream
// before onLifecycle or onReplay releases SteerActiveTurn.
func (rpc *claudeRPC) acceptsPendingSteer(uuid, lifecycleState string, replay bool) bool {
	if uuid == "" {
		return false
	}
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	if rpc.pending == nil || rpc.pending.uuid != uuid {
		return false
	}
	if replay {
		return true
	}
	switch lifecycleState {
	case "queued", "started", "completed":
		return rpc.sent[uuid]
	}
	return false
}

func (rpc *claudeRPC) onLifecycle(cmdUUID, state string) (acceptedSteer bool) {
	if cmdUUID == "" {
		return false
	}
	var closeStdin bool
	rpc.mu.Lock()
	if !rpc.sent[cmdUUID] {
		rpc.mu.Unlock()
		return false
	}
	rpc.sawLifecycle = true
	switch state {
	case "queued", "started":
		if !rpc.closing {
			rpc.running = true
		}
		rpc.active[cmdUUID] = state
		rpc.awaitingResult[cmdUUID] = true
		if rpc.pending != nil && rpc.pending.uuid == cmdUUID {
			rpc.pending.ack <- true
			rpc.pending = nil
			acceptedSteer = true
		}
		closeStdin = rpc.evaluateShutdownLocked()
	case "completed":
		if rpc.pending != nil && rpc.pending.uuid == cmdUUID {
			rpc.pending.ack <- true
			rpc.pending = nil
			acceptedSteer = true
		}
		delete(rpc.active, cmdUUID)
		closeStdin = rpc.evaluateShutdownLocked()
	case "cancelled", "canceled", "failed", "rejected":
		if rpc.pending != nil && rpc.pending.uuid == cmdUUID {
			rpc.pending.ack <- false
			rpc.pending = nil
		}
		delete(rpc.active, cmdUUID)
		delete(rpc.awaitingResult, cmdUUID)
		closeStdin = rpc.evaluateShutdownLocked()
	}
	rpc.mu.Unlock()
	if closeStdin {
		_ = rpc.stdin.Close()
	}
	return acceptedSteer
}

func (rpc *claudeRPC) onReplay(msgUUID string) (acceptedSteer bool) {
	if msgUUID == "" {
		return false
	}
	rpc.mu.Lock()
	if !rpc.closing {
		rpc.running = true
	}
	if rpc.pending != nil && rpc.pending.uuid == msgUUID {
		rpc.active[msgUUID] = "started"
		rpc.awaitingResult[msgUUID] = true
		rpc.pending.ack <- true
		rpc.pending = nil
		acceptedSteer = true
	}
	rpc.evaluateShutdownLocked()
	rpc.mu.Unlock()
	return acceptedSteer
}

func isTerminalClaudeTaskStatus(status string) bool {
	switch status {
	case "completed", "failed", "killed", "stopped", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

// isTopLevelBlockingBgTask filters out subagent-owned tasks, child tasks with
// a parent_task_id, and ambient watchers that must not block turn settlement.
func isTopLevelBlockingBgTask(m object) bool {
	if m["owned_by_subagent"] == true || m["ambient"] == true {
		return false
	}
	return asString(m["parent_task_id"]) == ""
}

func (rpc *claudeRPC) trackBgTaskLocked(id, runID string) {
	if id == "" {
		return
	}
	prevRun, wasActive := rpc.bgTasks[id]
	if runID == "" {
		runID = firstText(prevRun, rpc.knownBgTasks[id])
	}
	if !wasActive || (runID != "" && runID != prevRun) {
		delete(rpc.satisfiedNotifies, id)
		if runID != "" {
			delete(rpc.satisfiedNotifies, runID)
		}
	}
	rpc.bgTasks[id] = runID
	rpc.knownBgTasks[id] = runID
	if runID != "" {
		rpc.runToTask[runID] = id
	}
}

func (rpc *claudeRPC) markBgTaskEndedLocked(id, runID string) {
	if id == "" && runID != "" {
		id = rpc.runToTask[runID]
	}
	storedRun, inActive := rpc.bgTasks[id]
	knownRun, wasKnown := rpc.knownBgTasks[id]
	if !inActive && !wasKnown && runID != "" {
		if mappedID := rpc.runToTask[runID]; mappedID != "" {
			id = mappedID
			storedRun, inActive = rpc.bgTasks[id]
			knownRun, wasKnown = rpc.knownBgTasks[id]
		}
	}
	if !inActive && !wasKnown {
		return
	}
	// If the same task_id has already been resumed under a newer run_id, ignore
	// stale completion events for the older run when updating active bgTasks.
	staleRunForActiveTask := inActive && runID != "" && storedRun != "" && storedRun != runID
	if !staleRunForActiveTask {
		delete(rpc.bgTasks, id)
	}
	notifyKey := firstText(runID, storedRun, knownRun, id)
	if notifyKey != "" && !rpc.satisfiedNotifies[notifyKey] {
		rpc.unconsumedNotifies[notifyKey] = true
	}
}

func (rpc *claudeRPC) onSystem(event object) (startedFollowUp bool) {
	var closeStdin bool
	rpc.mu.Lock()
	if !rpc.closing {
		rpc.running = true
	}
	switch asString(event["subtype"]) {
	case "init":
		if len(rpc.awaitingResult) == 0 && !rpc.bgTurnActive &&
			(len(rpc.bgTasks) > 0 || len(rpc.unconsumedNotifies) > 0 || rpc.hasSettledResult) {
			rpc.bgTurnActive = true
			startedFollowUp = true
		}
		closeStdin = rpc.evaluateShutdownLocked()
	case "background_tasks_changed":
		tasks := asArray(event["tasks"])
		next := make(map[string]string, len(tasks))
		for _, raw := range tasks {
			task := asObject(raw)
			if !isTopLevelBlockingBgTask(task) {
				continue
			}
			id := firstText(task["task_id"], task["run_id"])
			if id == "" {
				continue
			}
			prevRun, wasActive := rpc.bgTasks[id]
			runID := firstText(task["run_id"], prevRun, rpc.knownBgTasks[id])
			if !wasActive || (runID != "" && runID != prevRun) {
				delete(rpc.satisfiedNotifies, id)
				if runID != "" {
					delete(rpc.satisfiedNotifies, runID)
				}
			}
			next[id] = runID
			rpc.knownBgTasks[id] = runID
			if runID != "" {
				rpc.runToTask[runID] = id
			}
		}
		for oldID, oldRun := range rpc.bgTasks {
			newRun, stillRunning := next[oldID]
			if !stillRunning {
				rpc.markBgTaskEndedLocked(oldID, oldRun)
			} else if oldRun != "" && newRun != "" && oldRun != newRun {
				if !rpc.satisfiedNotifies[oldRun] {
					rpc.unconsumedNotifies[oldRun] = true
				}
			}
		}
		rpc.bgTasks = next
		closeStdin = rpc.evaluateShutdownLocked()
	case "task_started":
		if isTopLevelBlockingBgTask(event) && event["is_backgrounded"] == true {
			id := firstText(event["task_id"], event["run_id"])
			rpc.trackBgTaskLocked(id, asString(event["run_id"]))
			closeStdin = rpc.evaluateShutdownLocked()
		}
	case "task_updated":
		if isTopLevelBlockingBgTask(event) {
			patch := asObject(event["patch"])
			if isTerminalClaudeTaskStatus(asString(patch["status"])) {
				id := firstText(event["task_id"], event["run_id"])
				rpc.markBgTaskEndedLocked(id, asString(event["run_id"]))
				closeStdin = rpc.evaluateShutdownLocked()
			}
		}
	case "task_notification":
		if isTopLevelBlockingBgTask(event) {
			id := firstText(event["task_id"], event["run_id"])
			rpc.markBgTaskEndedLocked(id, asString(event["run_id"]))
			closeStdin = rpc.evaluateShutdownLocked()
		}
	}
	rpc.mu.Unlock()
	if closeStdin {
		_ = rpc.stdin.Close()
	}
	return startedFollowUp
}

func (rpc *claudeRPC) onAssistant(isSubagent bool) (startedFollowUp bool) {
	rpc.mu.Lock()
	if !rpc.closing {
		rpc.running = true
	}
	if !isSubagent && len(rpc.awaitingResult) == 0 && !rpc.bgTurnActive &&
		(len(rpc.bgTasks) > 0 || len(rpc.unconsumedNotifies) > 0 || (len(rpc.active) == 0 && rpc.hasSettledResult)) {
		rpc.bgTurnActive = true
		startedFollowUp = true
		rpc.evaluateShutdownLocked()
	}
	rpc.mu.Unlock()
	return startedFollowUp
}

func (rpc *claudeRPC) onUser(isReplay bool, msgUUID, originKind string, isSubagent bool) (acceptedSteer, startedFollowUp bool) {
	if isReplay {
		return rpc.onReplay(msgUUID), false
	}
	rpc.mu.Lock()
	if !rpc.closing {
		rpc.running = true
	}
	if !isSubagent && originKind == "task-notification" && len(rpc.awaitingResult) == 0 && !rpc.bgTurnActive {
		rpc.bgTurnActive = true
		startedFollowUp = true
		rpc.evaluateShutdownLocked()
	}
	rpc.mu.Unlock()
	return false, startedFollowUp
}

func (rpc *claudeRPC) onResult(resultUUIDs []string, originKind, originRunID string, isError bool) (hasMoreWork bool) {
	var closeStdin bool
	rpc.mu.Lock()
	rpc.hasSettledResult = true
	isTaskNotifyResult := originKind == "task-notification" || (rpc.bgTurnActive && len(resultUUIDs) == 0)
	if isTaskNotifyResult {
		rpc.bgTurnActive = false
		if originRunID != "" {
			rpc.satisfiedNotifies[originRunID] = true
			delete(rpc.unconsumedNotifies, originRunID)
			if taskID := rpc.runToTask[originRunID]; taskID != "" &&
				(rpc.knownBgTasks[taskID] == originRunID || rpc.knownBgTasks[taskID] == "") {
				delete(rpc.unconsumedNotifies, taskID)
			}
		} else if len(rpc.unconsumedNotifies) == 1 {
			for key := range rpc.unconsumedNotifies {
				rpc.satisfiedNotifies[key] = true
				delete(rpc.unconsumedNotifies, key)
			}
		}
	} else {
		rpc.bgTurnActive = false
	}

	if len(resultUUIDs) > 0 {
		for _, id := range resultUUIDs {
			delete(rpc.awaitingResult, id)
			if !rpc.sawLifecycle || isError {
				delete(rpc.active, id)
			}
		}
	} else if !isTaskNotifyResult {
		if !rpc.sawLifecycle {
			clear(rpc.active)
			clear(rpc.awaitingResult)
		} else {
			cleared := false
			for id := range rpc.awaitingResult {
				if rpc.active[id] != "queued" {
					delete(rpc.awaitingResult, id)
					if isError {
						delete(rpc.active, id)
					}
					cleared = true
				}
			}
			if !cleared && len(rpc.awaitingResult) == 1 {
				for id := range rpc.awaitingResult {
					delete(rpc.awaitingResult, id)
					if isError {
						delete(rpc.active, id)
					}
				}
			}
		}
	}

	hasMoreWork = rpc.pending != nil || len(rpc.awaitingResult) > 0 || len(rpc.bgTasks) > 0 || rpc.bgTurnActive
	closeStdin = rpc.evaluateShutdownLocked()
	rpc.mu.Unlock()
	if closeStdin {
		_ = rpc.stdin.Close()
	}
	return hasMoreWork
}

type claudeStream struct {
	turnStream
	rpc                    *claudeRPC
	pendingText            string
	lastTextBlock          string
	pendingMsgID           string
	lastPromotedID         string
	lastPromotedText       string
	sawToolResultAfterText bool
	commentarySeq          int
	thoughtSeq             int
	sessionID              string
	resumedID              string
	cumulativeCost         bool
	todoCalls              map[string][]any
	webSearchCalls         map[string]bool
	lastContextTokens      int
	lastModel              string

	usage               object
	modelUsage          object
	modelUsageSinceLast object
	hasTotalCost        bool
	totalCostUSD        float64
	hasTurnCost         bool
	turnCostUSD         float64

	lastResultText   string
	unpromotedResult bool
	complete         bool
	hasSuccessResult bool
	hadSteer         bool
	hadContinuation  bool
	failure          string
}

func (s *claudeStream) promotePending(clearVisible bool) {
	trimmed := strings.TrimSpace(s.pendingText)
	if trimmed == "" {
		s.pendingText = ""
		s.lastTextBlock = ""
		s.pendingMsgID = ""
		s.sawToolResultAfterText = false
		return
	}
	s.commentarySeq++
	id := fmt.Sprintf("claude_commentary_%d", s.commentarySeq)
	redacted := s.workTrace(id, "commentary", trimmed)
	s.lastPromotedID = id
	s.lastPromotedText = redacted
	s.pendingText = ""
	s.lastTextBlock = ""
	s.pendingMsgID = ""
	s.sawToolResultAfterText = false
	if clearVisible {
		s.send("text_replace", object{"text": ""})
	}
}

func (s *claudeStream) promoteResultText(final string) {
	if final != "" {
		if strings.TrimSpace(s.pendingText) == "" && s.lastPromotedText != "" &&
			strings.TrimSpace(s.redact(final)) == s.lastPromotedText {
			return
		}
		keepMultiBlock := strings.TrimSpace(s.pendingText) != "" &&
			s.lastTextBlock != "" &&
			strings.TrimSpace(final) == strings.TrimSpace(s.lastTextBlock) &&
			strings.HasSuffix(s.pendingText, s.lastTextBlock) &&
			len(s.pendingText) > len(s.lastTextBlock)
		if !keepMultiBlock {
			s.pendingText = final
			s.lastTextBlock = final
		}
	}
	s.promotePending(true)
}

func (s *claudeStream) beginContinuation(isSteer bool) {
	if isSteer {
		s.hadSteer = true
	} else {
		s.hadContinuation = true
	}
	s.complete = false
	s.hasSuccessResult = false
	if s.unpromotedResult {
		s.unpromotedResult = false
		s.promoteResultText(s.lastResultText)
		s.lastResultText = ""
	}
}

func (s *claudeStream) onSteerAccepted() {
	s.beginContinuation(true)
	s.send(SteerAcceptedEvent, object{})
}

func (s *claudeStream) resolveFinalReply(final string) string {
	if final != "" {
		if strings.TrimSpace(s.pendingText) != "" &&
			s.lastTextBlock != "" &&
			strings.TrimSpace(final) == strings.TrimSpace(s.lastTextBlock) &&
			strings.HasSuffix(s.pendingText, s.lastTextBlock) &&
			len(s.pendingText) > len(s.lastTextBlock) {
			return s.pendingText
		}
		if strings.TrimSpace(s.pendingText) == "" && strings.TrimSpace(s.redact(final)) == s.lastPromotedText && s.lastPromotedID != "" {
			s.removeWorkTrace(s.lastPromotedID)
			s.lastPromotedID, s.lastPromotedText = "", ""
		}
		if final != s.pendingText {
			s.send("text_replace", object{"text": final})
			s.pendingText = final
		}
		return final
	}
	if strings.TrimSpace(s.pendingText) != "" {
		return s.pendingText
	}
	if s.lastPromotedText != "" {
		s.removeWorkTrace(s.lastPromotedID)
		s.send("text_replace", object{"text": s.lastPromotedText})
		s.pendingText = s.lastPromotedText
		s.lastPromotedID, s.lastPromotedText = "", ""
		return s.pendingText
	}
	return ""
}

func (s *claudeStream) consume(event object) {
	if s.terminal {
		return
	}
	if id := asString(event["session_id"]); id != "" {
		s.sessionID = id
		s.session(id)
	}
	msg := asObject(event["message"])
	blocks := asArray(msg["content"])
	switch event["type"] {
	case "command_lifecycle":
		if s.rpc != nil {
			uuid, state := asString(event["command_uuid"]), asString(event["state"])
			if s.rpc.acceptsPendingSteer(uuid, state, false) {
				s.onSteerAccepted()
			}
			s.rpc.onLifecycle(uuid, state)
		}
	case "system":
		if event["subtype"] == "init" {
			s.cumulativeCost = claudeSessionCost(asString(event["claude_code_version"]))
		}
		if s.rpc != nil && s.rpc.onSystem(event) {
			s.beginContinuation(false)
		}
	case "assistant":
		isSubagent := asString(event["parent_tool_use_id"]) != ""
		if s.rpc != nil && s.rpc.onAssistant(isSubagent) {
			s.beginContinuation(false)
		}
		apiError, _ := event["is_api_error_message"].(bool)
		if apiError {
			if !isSubagent {
				text := strings.TrimSpace(claudeBlocksText(blocks, " "))
				if s.failure == "" {
					s.failure = firstText(text, "Claude API error")
				}
			}
			return
		}
		// Subagent messages carry parent_tool_use_id and run in their own
		// context window. Surface only their tool_start activity so subagent
		// replies and TodoWrite calls do not clobber the main conversation.
		if isSubagent {
			for _, raw := range blocks {
				block := asObject(raw)
				if block["type"] == "tool_use" {
					s.emitToolStart(block)
				}
			}
			return
		}
		if u := asObject(msg["usage"]); len(u) > 0 {
			ctxTok := tokens(u["input_tokens"]) + tokens(u["cache_read_input_tokens"]) + tokens(u["cache_creation_input_tokens"])
			if ctxTok > 0 {
				s.lastContextTokens = ctxTok
			}
		}
		if m := asString(msg["model"]); m != "" {
			s.lastModel = m
		}
		msgID := asString(msg["id"])
		hasToolUse := slices.ContainsFunc(blocks, func(raw any) bool {
			return asObject(raw)["type"] == "tool_use"
		})
		for _, raw := range blocks {
			s.assistantBlock(asObject(raw), msgID, hasToolUse)
		}
	case "user":
		isSubagent := asString(event["parent_tool_use_id"]) != ""
		if s.rpc != nil {
			originKind := asString(asObject(event["origin"])["kind"])
			isReplay, uuid := event["isReplay"] == true, asString(event["uuid"])
			marked := isReplay && s.rpc.acceptsPendingSteer(uuid, "", true)
			if marked {
				s.onSteerAccepted()
			}
			acceptedSteer, startedFollowUp := s.rpc.onUser(isReplay, uuid, originKind, isSubagent)
			if acceptedSteer && !marked {
				s.onSteerAccepted()
			} else if !acceptedSteer && startedFollowUp {
				s.beginContinuation(false)
			}
		}
		for _, raw := range blocks {
			block := asObject(raw)
			if block["type"] != "tool_result" {
				continue
			}
			if !isSubagent && strings.TrimSpace(s.pendingText) != "" {
				s.sawToolResultAfterText = true
			}
			content := block["content"]
			if parts, ok := content.([]any); ok {
				content = claudeBlocksText(parts, "\n")
			}
			data := object{
				"id":     firstText(block["tool_use_id"], "tool"),
				"name":   "tool",
				"output": truncatedOutput(content),
				"error":  nil,
			}
			if id := asString(block["tool_use_id"]); s.webSearchCalls[id] {
				data["name"] = "WebSearch"
				delete(s.webSearchCalls, id)
			}
			var todos []any
			var isTodo bool
			if !isSubagent {
				id := asString(block["tool_use_id"])
				todos, isTodo = s.todoCalls[id]
				delete(s.todoCalls, id)
			}
			if block["is_error"] == true {
				data["error"] = "Tool error"
			} else if isTodo {
				s.planSnapshot(todos, "content", "")
			}
			data["outcome"] = toolOutcome(block["tool_use_id"], block["is_error"])
			s.send("tool_done", data)
		}
	case "result":
		s.addResultUsage(event)
		final := displayText(event["result"])
		isErr := event["is_error"] == true
		var hasMoreWork bool
		if s.rpc != nil {
			origin := asObject(event["origin"])
			hasMoreWork = s.rpc.onResult(claudeResultUUIDs(event), asString(origin["kind"]), asString(origin["runId"]), isErr)
		}
		if isErr {
			if final != "" || s.failure == "" {
				s.failure = firstText(final, "Claude execution error")
			}
			s.complete = false
			s.hasSuccessResult = false
			return
		}
		s.failure = ""
		s.quotaRejected, s.quotaReset = false, 0
		s.hasSuccessResult = true
		if hasMoreWork {
			s.promoteResultText(final)
			s.lastResultText = ""
			s.unpromotedResult = false
			s.complete = false
			return
		}
		s.lastResultText = final
		s.unpromotedResult = final != ""
		s.complete = true
	}
}

func claudeResultUUIDs(event object) []string {
	var ids []string
	for _, raw := range asArray(event["user_message_uuids"]) {
		if id := asString(raw); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		if id := asString(event["user_message_uuid"]); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// Claude Code 2.1.277 began carrying total_cost_usd and modelUsage across
// resumed sessions. The result's usage object has its own scope.
func claudeSessionCost(version string) bool {
	var major, minor, patch int
	n, _ := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch)
	return n == 3 && (major > 2 || major == 2 && (minor > 1 || minor == 1 && patch >= 277))
}

func (s *claudeStream) addResultUsage(event object) {
	rawUsage := asObject(event["usage"])
	step := normalizeUsage(rawUsage, "thinking_tokens", "cache_read_input_tokens")
	if _, hasThinking := step["thinking_tokens"]; !hasThinking {
		if details := asObject(rawUsage["output_tokens_details"]); len(details) > 0 {
			copyUsageTokens(step, "thinking_tokens", details["thinking_tokens"])
		}
	}
	for _, key := range []string{
		"input_tokens", "output_tokens", "cache_read_tokens",
		"cache_creation_tokens", "thinking_tokens",
	} {
		if val, ok := step[key].(int); ok {
			if s.usage == nil {
				s.usage = object{}
			}
			prior, _ := s.usage[key].(int)
			s.usage[key] = prior + val
		}
	}
	if cost, ok := event["total_cost_usd"].(float64); ok && cost >= 0 && !math.IsInf(cost, 0) {
		s.totalCostUSD = cost
		s.hasTotalCost = true
	}
	if models := claudeModelUsage(asObject(event["modelUsage"])); len(models) > 0 {
		if s.modelUsage == nil {
			s.modelUsage = object{}
		}
		for name, entry := range models {
			s.modelUsage[name] = entry
		}
	}
	if models := claudeModelUsage(asObject(event["model_usage_since_last_result"])); len(models) > 0 {
		if s.modelUsageSinceLast == nil {
			s.modelUsageSinceLast = object{}
		}
		for name, raw := range models {
			incoming := asObject(raw)
			if reported, ok := incoming["costUSD"].(float64); ok {
				s.turnCostUSD += reported
				s.hasTurnCost = true
			}
			existing := asObject(s.modelUsageSinceLast[name])
			if existing == nil {
				s.modelUsageSinceLast[name] = incoming
				continue
			}
			for _, key := range []string{
				"inputTokens", "outputTokens", "cacheReadInputTokens",
				"cacheCreationInputTokens", "thinkingTokens", "webSearchRequests",
			} {
				if val, ok := incoming[key].(int); ok {
					prior, _ := existing[key].(int)
					existing[key] = prior + val
				}
			}
			for _, key := range []string{"contextWindow", "maxOutputTokens"} {
				if val, ok := incoming[key].(int); ok && val > 0 {
					existing[key] = val
				}
			}
			if val, ok := incoming["costUSD"].(float64); ok {
				prior, _ := existing["costUSD"].(float64)
				existing["costUSD"] = prior + val
			}
		}
	}
}

func (s *claudeStream) emitUsage() {
	data := object{}
	for key, val := range s.usage {
		data[key] = val
	}
	if s.hasTotalCost {
		copyUsageCost(data, "cost_usd", s.totalCostUSD)
	}
	if len(s.modelUsage) > 0 {
		data["modelUsage"] = s.modelUsage
		var contextWindow int
		if s.lastModel != "" {
			if cw, ok := asObject(s.modelUsage[s.lastModel])["contextWindow"].(int); ok && cw > 0 {
				contextWindow = cw
			}
		}
		if contextWindow <= 0 {
			for _, raw := range s.modelUsage {
				if cw, ok := asObject(raw)["contextWindow"].(int); ok && cw > contextWindow {
					contextWindow = cw
				}
			}
		}
		if contextWindow > 0 {
			data["context_window"] = contextWindow
		}
	}
	if s.lastContextTokens > 0 {
		data["context_tokens"] = s.lastContextTokens
	}
	if len(s.modelUsageSinceLast) > 0 {
		data["model_usage_since_last_result"] = s.modelUsageSinceLast
	}
	if s.hasTurnCost {
		copyUsageCost(data, "turn_cost_usd", s.turnCostUSD)
	}
	if len(data) == 0 {
		return
	}
	if s.cumulativeCost && s.sessionID != "" {
		data["cost_scope"] = "session"
		data["session_id"] = s.sessionID
		data["session_resumed"] = s.sessionID == s.resumedID
	}
	s.send("usage", data)
}

func claudeModelUsage(usage object) object {
	models := object{}
	for model, raw := range usage {
		modelUsage := asObject(raw)
		entry := object{}
		for _, key := range []string{"inputTokens", "outputTokens", "cacheReadInputTokens", "cacheCreationInputTokens", "thinkingTokens", "webSearchRequests", "contextWindow", "maxOutputTokens"} {
			copyUsageTokens(entry, key, modelUsage[key])
		}
		copyUsageCost(entry, "costUSD", modelUsage["costUSD"])
		if len(entry) > 0 {
			models[model] = entry
		}
	}
	return models
}

func (s *claudeStream) assistantBlock(block object, msgID string, hasToolUse bool) {
	switch block["type"] {
	case "thinking":
		if thought := firstText(block["thinking"], block["text"]); strings.TrimSpace(thought) != "" {
			if s.pendingText != "" && (s.sawToolResultAfterText || (msgID != "" && s.pendingMsgID != "" && msgID != s.pendingMsgID)) {
				s.promotePending(true)
			}
			s.thoughtSeq++
			s.workTrace(fmt.Sprintf("claude_thought_%d", s.thoughtSeq), "thinking", thought)
		}
	case "text":
		text := asString(block["text"])
		if strings.TrimSpace(text) == "" {
			return
		}
		if hasToolUse {
			s.promotePending(true)
			s.commentarySeq++
			id := fmt.Sprintf("claude_commentary_%d", s.commentarySeq)
			redacted := s.workTrace(id, "commentary", text)
			s.lastPromotedID = id
			s.lastPromotedText = redacted
			return
		}
		if s.pendingText != "" {
			if s.sawToolResultAfterText || (msgID != "" && s.pendingMsgID != "" && msgID != s.pendingMsgID) {
				s.promotePending(false)
				s.pendingText = text
				s.lastTextBlock = text
				s.pendingMsgID = msgID
				s.sawToolResultAfterText = false
				s.lastPromotedID, s.lastPromotedText = "", ""
				s.send("text_replace", object{"text": text})
			} else {
				delta := "\n\n" + text
				s.pendingText += delta
				s.lastTextBlock = text
				s.lastPromotedID, s.lastPromotedText = "", ""
				s.send("text_delta", object{"delta": delta})
			}
		} else {
			s.pendingText = text
			s.lastTextBlock = text
			s.pendingMsgID = msgID
			s.sawToolResultAfterText = false
			s.lastPromotedID, s.lastPromotedText = "", ""
			s.send("text_replace", object{"text": text})
		}
	case "tool_use":
		s.promotePending(true)
		if block["name"] == "TodoWrite" {
			if todos, ok := asObject(block["input"])["todos"].([]any); ok {
				if s.todoCalls == nil {
					s.todoCalls = make(map[string][]any)
				}
				s.todoCalls[asString(block["id"])] = todos
			}
		}
		s.emitToolStart(block)
	}
}

func (s *claudeStream) emitToolStart(block object) {
	if id := asString(block["id"]); id != "" && block["name"] == "WebSearch" {
		if s.webSearchCalls == nil {
			s.webSearchCalls = make(map[string]bool)
		}
		s.webSearchCalls[id] = true
	}
	params := block["input"]
	if params == nil {
		params = object{}
	}
	s.send("tool_start", object{
		"id":         firstText(block["id"], "tool"),
		"name":       firstText(block["name"], "tool"),
		"parameters": params,
	})
}

func claudeBlocksText(blocks []any, sep string) string {
	parts := make([]string, 0, len(blocks))
	for _, raw := range blocks {
		if block := asObject(raw); block != nil {
			parts = append(parts, asString(block["text"]))
		} else {
			parts = append(parts, displayText(raw))
		}
	}
	return strings.Join(parts, sep)
}

// Disable native tools and ambient MCP servers for unattended briefings.
func claudePermissions(req model.TurnRequest) []string {
	if req.Role == "chat" {
		args := []string{"--strict-mcp-config", "--permission-mode", "plan", "--disable-slash-commands", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--tools"}
		if req.ChatWebSearch {
			return append(args, "WebSearch", "--allowedTools", "WebSearch")
		}
		return append(args, "")
	}
	if req.Scheduled == model.ProjectHeartbeat {
		return []string{"--strict-mcp-config", "--tools", "", "--permission-mode", "plan", "--disable-slash-commands", "--setting-sources", "", "--no-session-persistence", "--settings", `{"disableAllHooks":true}`}
	}
	if req.Compact {
		return []string{"--strict-mcp-config", "--tools", "", "--permission-mode", "plan", "--disable-slash-commands", "--settings", `{"disableAllHooks":true}`}
	}
	if req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly {
		return append([]string{"--strict-mcp-config", "--tools", "", "--permission-mode", "plan", "--allowedTools"}, readOnlyTools(req)...)
	}
	if workerReadOnly(req) {
		return []string{"--strict-mcp-config", "--tools", "Read,Grep,Glob", "--permission-mode", "plan", "--allowedTools", "Read,Grep,Glob,mcp__project_hub"}
	}
	if req.UnrestrictedMode {
		return []string{"--dangerously-skip-permissions"}
	}
	return []string{"--allowedTools", "mcp__project_hub", "--permission-mode", "acceptEdits"}
}
