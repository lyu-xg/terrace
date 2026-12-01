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
	args = append(args, "--mcp-config", mcpPath, "--append-system-prompt", req.SystemContext)
	if req.UnrestrictedMode {
		args = append(args, "--dangerously-skip-permissions")
	} else {
		args = append(args, "--permission-mode", "acceptEdits")
	}
	args = appendExtraDirs(args, req, true)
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

	var shutdownOnce sync.Once
	var shutdownTimerMu sync.Mutex
	var shutdownTimer *time.Timer
	var cliExited atomic.Bool
	rpc := newClaudeRPC(stdin, stop, initialFrame.UUID, func() {
		shutdownOnce.Do(func() {
			_ = stdin.Close()
			shutdownTimerMu.Lock()
			if !cliExited.Load() {
				shutdownTimer = time.AfterFunc(drainGrace, func() {
					if !cliExited.Load() {
						stop(errors.New("Claude stream-json did not shut down after stdin closed"))
					}
				})
			}
			shutdownTimerMu.Unlock()
		})
	})
	defer func() {
		shutdownTimerMu.Lock()
		if shutdownTimer != nil {
			shutdownTimer.Stop()
		}
		shutdownTimerMu.Unlock()
	}()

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
	cmd.Dir, cmd.Stdin = req.Workdir, input
	var initialWrite <-chan error
	result, runErr := runCLI(runCtx, cmd, req.StartProcessGroup, func(cmd *exec.Cmd) {
		_ = input.Close()
		initialWrite = rpc.start(initialFrame)
		if req.OnProcess != nil {
			req.OnProcess(cmd)
		}
	}, func() { cliExited.Store(true) }, func(event object) {
		if event["type"] == "rate_limit_event" {
			if d.cfg != nil {
				if err := usage.RecordClaudeRateLimit(d.cfg.DataDir, asObject(event["rate_limit_info"]), time.Now()); err != nil {
					slog.Warn("Could not store Claude quota snapshot")
				}
			}
			return
		}
		stream.consume(event)
	})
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

	switch {
	case stream.failure != "":
		stream.emitUsage()
		stream.fail(stream.failure)
	case result.exitErr != nil && runErr == nil:
		stream.emitUsage()
		stream.finish(d.Name(), result, "")
	case !stream.complete && writeErr != nil:
		stream.emitUsage()
		stream.fail(fmt.Sprintf("write Claude stream-json input: %v", writeErr))
	case runErr != nil:
		stream.emitUsage()
		stream.fail(context.Cause(runCtx).Error())
	case stream.hadSteer && !stream.complete:
		stream.emitUsage()
		stream.fail("Claude exited before completing the steered turn")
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
	stdin    *os.File
	done     chan struct{}
	stop     context.CancelCauseFunc
	shutdown func()

	writeMu sync.Mutex

	mu             sync.Mutex
	running        bool
	closing        bool
	sawLifecycle   bool
	sent           map[string]bool
	active         map[string]string
	awaitingResult map[string]bool
	pending        *claudeSteer
}

func newClaudeRPC(stdin *os.File, stop context.CancelCauseFunc, initialUUID string, shutdown func()) *claudeRPC {
	return &claudeRPC{
		stdin:          stdin,
		done:           make(chan struct{}),
		stop:           stop,
		shutdown:       shutdown,
		sent:           map[string]bool{initialUUID: true},
		active:         map[string]string{initialUUID: "sent"},
		awaitingResult: map[string]bool{initialUUID: true},
	}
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

func (rpc *claudeRPC) markRunning() {
	rpc.mu.Lock()
	if !rpc.closing {
		rpc.running = true
	}
	rpc.mu.Unlock()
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

func (rpc *claudeRPC) canShutdownLocked() bool {
	if rpc.closing || rpc.pending != nil || len(rpc.active) > 0 || len(rpc.awaitingResult) > 0 {
		return false
	}
	rpc.closing = true
	rpc.running = false
	return true
}

func (rpc *claudeRPC) onLifecycle(cmdUUID, state string) (acceptedSteer bool) {
	if cmdUUID == "" {
		return false
	}
	var shouldShutdown bool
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
	case "completed":
		if rpc.pending != nil && rpc.pending.uuid == cmdUUID {
			rpc.pending.ack <- true
			rpc.pending = nil
			acceptedSteer = true
		}
		delete(rpc.active, cmdUUID)
		shouldShutdown = rpc.canShutdownLocked()
	case "cancelled", "canceled", "failed", "rejected":
		if rpc.pending != nil && rpc.pending.uuid == cmdUUID {
			rpc.pending.ack <- false
			rpc.pending = nil
		}
		delete(rpc.active, cmdUUID)
		delete(rpc.awaitingResult, cmdUUID)
		shouldShutdown = rpc.canShutdownLocked()
	}
	rpc.mu.Unlock()
	if shouldShutdown {
		rpc.shutdown()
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
	rpc.mu.Unlock()
	return acceptedSteer
}

func (rpc *claudeRPC) onResult(resultUUIDs []string, isError bool) (hasMoreWork bool) {
	var shouldShutdown bool
	rpc.mu.Lock()
	if len(resultUUIDs) > 0 {
		for _, id := range resultUUIDs {
			delete(rpc.awaitingResult, id)
			if !rpc.sawLifecycle || isError {
				delete(rpc.active, id)
			}
		}
	} else if !rpc.sawLifecycle {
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
	hasMoreWork = rpc.pending != nil || len(rpc.awaitingResult) > 0
	if !hasMoreWork {
		shouldShutdown = rpc.canShutdownLocked()
	}
	rpc.mu.Unlock()
	if shouldShutdown {
		rpc.shutdown()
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
	lastContextTokens      int
	lastModel              string

	usage               object
	modelUsage          object
	modelUsageSinceLast object
	hasTotalCost        bool
	totalCostUSD        float64
	hasTurnCost         bool
	turnCostUSD         float64

	resultCount      int
	lastResultText   string
	unpromotedResult bool
	complete         bool
	hadSteer         bool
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

func (s *claudeStream) onSteerAccepted() {
	s.hadSteer = true
	s.complete = false
	if s.unpromotedResult {
		s.unpromotedResult = false
		s.promoteResultText(s.lastResultText)
		s.lastResultText = ""
	}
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
			if s.rpc.onLifecycle(asString(event["command_uuid"]), asString(event["state"])) {
				s.onSteerAccepted()
			}
		}
	case "system":
		if s.rpc != nil {
			s.rpc.markRunning()
		}
		if event["subtype"] == "init" {
			s.cumulativeCost = claudeSessionCost(asString(event["claude_code_version"]))
		}
	case "assistant":
		if s.rpc != nil {
			s.rpc.markRunning()
		}
		apiError, _ := event["is_api_error_message"].(bool)
		if apiError {
			text := strings.TrimSpace(claudeBlocksText(blocks, " "))
			if s.failure == "" {
				s.failure = firstText(text, "Claude API error")
			}
			return
		}
		// Only track main-conversation assistant messages; subagent calls carry
		// parent_tool_use_id and run in their own separate context window.
		if asString(event["parent_tool_use_id"]) == "" {
			if u := asObject(msg["usage"]); len(u) > 0 {
				ctxTok := tokens(u["input_tokens"]) + tokens(u["cache_read_input_tokens"]) + tokens(u["cache_creation_input_tokens"])
				if ctxTok > 0 {
					s.lastContextTokens = ctxTok
				}
			}
			if m := asString(msg["model"]); m != "" {
				s.lastModel = m
			}
		}
		msgID := asString(msg["id"])
		hasToolUse := slices.ContainsFunc(blocks, func(raw any) bool {
			return asObject(raw)["type"] == "tool_use"
		})
		for _, raw := range blocks {
			s.assistantBlock(asObject(raw), msgID, hasToolUse)
		}
	case "user":
		if s.rpc != nil {
			if event["isReplay"] == true {
				if s.rpc.onReplay(asString(event["uuid"])) {
					s.onSteerAccepted()
				}
			} else {
				s.rpc.markRunning()
			}
		}
		for _, raw := range blocks {
			block := asObject(raw)
			if block["type"] != "tool_result" {
				continue
			}
			if strings.TrimSpace(s.pendingText) != "" {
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
			id := asString(block["tool_use_id"])
			todos, isTodo := s.todoCalls[id]
			delete(s.todoCalls, id)
			if block["is_error"] == true {
				data["error"] = "Tool error"
			} else if isTodo {
				s.planSnapshot(todos, "content", "")
			}
			s.send("tool_done", data)
		}
	case "result":
		s.addResultUsage(event)
		s.resultCount++
		final := displayText(event["result"])
		isErr := event["is_error"] == true
		var hasMoreWork bool
		if s.rpc != nil {
			hasMoreWork = s.rpc.onResult(claudeResultUUIDs(event), isErr)
		}
		if isErr {
			if final != "" || s.failure == "" {
				s.failure = firstText(final, "Claude execution error")
			}
			if hasMoreWork {
				s.complete = false
			}
			return
		}
		s.failure = ""
		if hasMoreWork {
			s.promoteResultText(final)
			s.lastResultText = ""
			s.unpromotedResult = false
			s.complete = false
			return
		}
		s.lastResultText = final
		s.unpromotedResult = true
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
		params := block["input"]
		if params == nil {
			params = object{}
		}
		if block["name"] == "TodoWrite" {
			if todos, ok := asObject(params)["todos"].([]any); ok {
				if s.todoCalls == nil {
					s.todoCalls = make(map[string][]any)
				}
				s.todoCalls[asString(block["id"])] = todos
			}
		}
		s.send("tool_start", object{
			"id":         firstText(block["id"], "tool"),
			"name":       firstText(block["name"], "tool"),
			"parameters": params,
		})
	}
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
