package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

var errPiShutdownTimeout = errors.New("Pi RPC did not shut down after stdin closed")

type piDriver struct {
	cliDriver
	mu     sync.Mutex
	active map[string]*piRPC
}

func (d *piDriver) SupportsNativeSteer() bool { return true }

func (d *piDriver) SteerActiveTurn(ctx context.Context, threadID, prompt string) (bool, error) {
	d.mu.Lock()
	rpc := d.active[threadID]
	d.mu.Unlock()
	if rpc == nil {
		return false, nil
	}
	return rpc.steer(ctx, prompt)
}

func (d *piDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.CtxDir == "" {
		return errors.New("Pi context directory is required")
	}
	sessionDir := filepath.Join(req.CtxDir, "pi-sessions")
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		return err
	}
	turnDir, err := os.MkdirTemp(req.CtxDir, "pi-turn-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(turnDir)
	if req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly {
		req.Workdir, req.RemoteSessionID, sessionDir = turnDir, "", turnDir
		emit = briefEvents(emit)
	}
	args, err := d.piArgs(req, turnDir, sessionDir)
	if err != nil {
		return err
	}
	prompt, err := piPrompt(req)
	if err != nil {
		return err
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
	rpc := &piRPC{stdin: stdin, done: make(chan struct{}), stop: stop}
	var shutdownTimer *time.Timer
	var cliExited atomic.Bool
	rpc.shutdown = func() {
		if shutdownTimer != nil {
			return
		}
		_ = stdin.Close()
		shutdownTimer = time.AfterFunc(drainGrace, func() {
			if !cliExited.Load() {
				stop(errPiShutdownTimeout)
			}
		})
	}
	defer func() {
		if shutdownTimer != nil {
			shutdownTimer.Stop()
		}
	}()

	d.mu.Lock()
	if d.active[req.ThreadID] != nil {
		d.mu.Unlock()
		return errors.New("a Pi turn is already active for this thread")
	}
	if d.active == nil {
		d.active = make(map[string]*piRPC)
	}
	d.active[req.ThreadID] = rpc
	d.mu.Unlock()
	defer func() {
		close(rpc.done)
		d.mu.Lock()
		delete(d.active, req.ThreadID)
		d.mu.Unlock()
	}()

	cmd := exec.Command(d.bin, args...)
	if req.Role == "chat" {
		cmd.Env = chatEnv(req, "pi")
	}
	cmd.Dir, cmd.Stdin = req.Workdir, input
	stream := piStream{turnStream: turnStream{emit: emit, token: req.MCPToken}, rpc: rpc}
	var initialWrite <-chan error
	result, runErr := runCLI(runCtx, cmd, req.StartProcessGroup, func(cmd *exec.Cmd) {
		_ = input.Close()
		initialWrite = rpc.start(prompt)
		if req.OnProcess != nil {
			req.OnProcess(cmd)
		}
	}, func() { cliExited.Store(true) }, nil, stream.consume)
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
		return runErr
	}

	stream.emitUsage()
	failure := firstText(stream.rpcFailure, stream.messageFailure)
	runCause := context.Cause(runCtx)
	settledAfterShutdownTimeout := errors.Is(runCause, errPiShutdownTimeout) &&
		stream.complete && failure == "" && writeErr == nil
	if settledAfterShutdownTimeout {
		slog.Warn("Pi RPC lingered after stdin EOF following completed turn; terminated process group", "thread_id", req.ThreadID)
	}
	switch {
	case failure != "":
		stream.fail(failure)
	case result.exitErr != nil && runErr == nil:
		stream.finish("pi", result, "")
	case !stream.complete && writeErr != nil:
		stream.fail(fmt.Sprintf("write Pi RPC input: %v", writeErr))
	case runErr != nil && !settledAfterShutdownTimeout:
		stream.fail(runCause.Error())
	case !stream.complete:
		stream.fail("Pi exited before completing the RPC turn")
	default:
		stream.done(stream.resolveFinalReply())
	}
	return nil
}

func (d *piDriver) piArgs(req model.TurnRequest, turnDir, sessionDir string) ([]string, error) {
	args := []string{"--mode", "rpc", "--session-dir", sessionDir}
	if req.Role == "chat" {
		args = append(args, "--agent-dir", filepath.Join(req.CtxDir, "config"), "--no-approve", "--no-extensions", "--no-tools", "--no-mcp", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--system-prompt", req.SystemContext)
	} else if req.Compact || req.Scheduled == model.ProjectHeartbeat {
		args = append(args, "--no-approve", "--no-extensions", "--no-tools", "--no-mcp")
	} else {
		bridge, err := bridgeConfig(req)
		if err != nil {
			return nil, err
		}
		mcpConfig, err := json.Marshal(struct {
			mcpServer
			Exposure string `json:"exposure"`
		}{bridge, "direct"})
		if err != nil {
			return nil, err
		}
		// Pi's MCP extension API registers config at session scope. Keep the
		// capability in the private extension file and out of process arguments.
		extension := filepath.Join(turnDir, "project-hub.ts")
		source := "export default function (pi) {\n  pi.registerMcpServer(\"project_hub\", " + string(mcpConfig) + ");\n}\n"
		if err := writePrivateFile(extension, []byte(source)); err != nil {
			return nil, err
		}

		args = append(args, "--extension", extension)
		if req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly {
			args = append(args, "--no-approve", "--no-extensions", "--extension", "builtin:mcp", "--tools", strings.Join(readOnlyTools(req), ","))
		} else if !req.UnrestrictedMode || workerReadOnly(req) {
			// Pi has no per-tool approval mode. Expose read-only built-ins and
			// Terrace's capability-checked hub, with discovered extensions disabled.
			args = append(args, "--no-approve", "--no-extensions", "--extension", "builtin:mcp",
				"--tools", "read,grep,find,ls,mcp__project_hub__*")
		}
	}
	args = appendModel(args, "--model", req.Model)
	if d.validEffort(req.Model, req.Effort) {
		args = append(args, "--thinking", req.Effort)
	}
	if req.Role != "chat" && req.SystemContext != "" {
		path := filepath.Join(turnDir, "instructions.md")
		if err := writePrivateFile(path, []byte(req.SystemContext)); err != nil {
			return nil, err
		}
		args = append(args, "--append-system-prompt", path)
	}
	// Reuse the ID even if a prior turn was canceled before Pi saved its first
	// assistant message and created the session file.
	if req.RemoteSessionID != "" {
		args = append(args, "--session-id", req.RemoteSessionID)
	}
	return args, nil
}

type piImage struct {
	Type     string `json:"type"`
	Data     []byte `json:"data"` // encoding/json produces the base64 Pi expects.
	MimeType string `json:"mimeType"`
}

type piCommand struct {
	ID                string    `json:"id"`
	Type              string    `json:"type"`
	Message           string    `json:"message"`
	Images            []piImage `json:"images,omitempty"`
	StreamingBehavior string    `json:"streamingBehavior,omitempty"`
}

func piPrompt(req model.TurnRequest) (piCommand, error) {
	prompt := piCommand{ID: "prompt", Type: "prompt", Message: req.Instruction()}
	for _, attachment := range req.Attachments {
		if !attachment.IsImage {
			continue
		}
		switch attachment.MimeType {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			data, err := os.ReadFile(attachment.FilePath)
			if err != nil {
				return piCommand{}, fmt.Errorf("read Pi image attachment: %w", err)
			}
			prompt.Images = append(prompt.Images, piImage{Type: "image", Data: data, MimeType: attachment.MimeType})
		}
	}
	return prompt, nil
}

type piSteer struct {
	id  string
	ack chan bool
}

type piRPC struct {
	stdin    *os.File
	done     chan struct{}
	stop     context.CancelCauseFunc
	shutdown func()

	writeMu sync.Mutex
	mu      sync.Mutex
	running bool
	pending *piSteer
	nextID  uint64
}

func (rpc *piRPC) start(prompt piCommand) <-chan error {
	written := make(chan error, 1)
	go func() {
		encoder := json.NewEncoder(rpc.stdin)
		err := encoder.Encode(object{"id": "state", "type": "get_state"})
		if err == nil {
			err = encoder.Encode(prompt)
		}
		written <- err
		if err != nil {
			_ = rpc.stdin.Close()
		}
	}()
	return written
}

func (rpc *piRPC) steer(ctx context.Context, message string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	rpc.mu.Lock()
	if !rpc.running || rpc.pending != nil {
		rpc.mu.Unlock()
		return false, nil
	}
	rpc.nextID++
	request := &piSteer{id: fmt.Sprintf("steer-%d", rpc.nextID), ack: make(chan bool, 1)}
	rpc.pending = request
	rpc.mu.Unlock()

	rpc.writeMu.Lock()
	deadline, _ := ctx.Deadline()
	_ = rpc.stdin.SetWriteDeadline(deadline)
	interrupted := make(chan struct{})
	stopWrite := context.AfterFunc(ctx, func() {
		_ = rpc.stdin.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	// A standalone steer command can queue successfully on an already idle
	// Pi. This variant steers a running Pi or starts a run if it just went idle.
	err := json.NewEncoder(rpc.stdin).Encode(piCommand{
		ID: request.id, Type: "prompt", Message: message, StreamingBehavior: "steer",
	})
	if !stopWrite() {
		<-interrupted
	}
	rpc.writeMu.Unlock()
	if err != nil {
		rpc.stop(fmt.Errorf("write Pi RPC steer: %w", err))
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
		if err != nil && rpc.pending == request {
			// The settled event waits for the pending steering response.
			// An unresponsive child would otherwise keep stdin open forever.
			rpc.stop(fmt.Errorf("wait for Pi RPC steer acknowledgement: %w", err))
		}
		return false, err
	}
}

func (rpc *piRPC) started() {
	rpc.mu.Lock()
	rpc.running = true
	rpc.mu.Unlock()
}

func (rpc *piRPC) settled() {
	rpc.mu.Lock()
	rpc.running = false
	waiting := rpc.pending != nil
	rpc.mu.Unlock()
	if !waiting {
		rpc.shutdown()
	}
}

func (rpc *piRPC) isPendingSteer(id string) bool {
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	return rpc.pending != nil && rpc.pending.id == id
}

func (rpc *piRPC) steerResponse(id, disposition string, success bool) bool {
	rpc.mu.Lock()
	if rpc.pending == nil || rpc.pending.id != id {
		rpc.mu.Unlock()
		return false
	}
	rpc.pending.ack <- success
	rpc.pending = nil
	started := success && disposition == "started"
	if started {
		rpc.running = true
	}
	running := rpc.running
	rpc.mu.Unlock()
	if !running {
		rpc.shutdown()
	}
	return started
}

type piStream struct {
	turnStream
	rpc               *piRPC
	settledText       strings.Builder
	curText           strings.Builder
	curThinking       strings.Builder
	streamedVisible   string
	curMsgID          string
	curThinkID        string
	lastPromotedID    string
	lastPromotedText  string
	msgSeq            int
	usage             object
	cost              object
	lastContextTokens int
	contextWindow     int
	complete          bool
	rpcFailure        string
	messageFailure    string // A model retry can recover an error while the run is active.
}

func (s *piStream) consume(event object) {
	switch event["type"] {
	case "response":
		s.response(event)
	case "message_start":
		if asObject(event["message"])["role"] == "assistant" {
			s.msgSeq++
			s.curText.Reset()
			s.curThinking.Reset()
			s.curMsgID = fmt.Sprintf("pi_msg_%d", s.msgSeq)
			s.curThinkID = fmt.Sprintf("pi_think_%d", s.msgSeq)
		}
	case "message_update":
		update := asObject(event["assistantMessageEvent"])
		switch update["type"] {
		case "thinking_delta", "reasoning_delta":
			if delta := asString(update["delta"]); delta != "" {
				if s.curThinkID == "" {
					s.msgSeq++
					s.curThinkID = fmt.Sprintf("pi_think_%d", s.msgSeq)
				}
				s.curThinking.WriteString(delta)
				s.workTraceDelta(s.curThinkID, "thinking", delta)
			}
		case "text_delta":
			s.flushAllTraces()
			s.delta(asString(update["delta"]))
		}
	case "message_end":
		if message := asObject(event["message"]); message["role"] == "assistant" {
			s.endMessage(message)
		}
	case "tool_execution_start", "tool_execution_end":
		s.tool(event)
	case "agent_settled":
		s.complete = true
		if event["aborted"] == true && s.messageFailure == "" {
			s.messageFailure = "Pi aborted the turn"
		}
		s.rpc.settled()
	}
}

func (s *piStream) response(event object) {
	success := event["success"] == true
	data := asObject(event["data"])
	switch asString(event["id"]) {
	case "state":
		id := asString(data["sessionId"])
		if !success || id == "" {
			s.rpcFailure = firstText(event["error"], "Pi RPC returned no session ID")
			s.rpc.settled()
			return
		}
		if window := tokens(asObject(data["model"])["contextWindow"]); window > 0 {
			s.contextWindow = window
		}
		s.session(id)
	case "prompt":
		if !success {
			s.rpcFailure = firstText(event["error"], "Pi RPC rejected the prompt")
			s.rpc.settled()
			return
		}
		switch data["disposition"] {
		case "handled":
			s.complete = true
			s.rpc.settled()
		default:
			s.rpc.started()
		}
	default:
		id := asString(event["id"])
		// Mark the stream before the acknowledgement releases SteerActiveTurn,
		// so the orchestrator never records the steer ahead of its mark.
		if success && s.rpc.isPendingSteer(id) {
			s.send(SteerAcceptedEvent, object{})
		}
		if s.rpc.steerResponse(id, asString(data["disposition"]), success) {
			s.complete = false
		}
	}
}

func (s *piStream) delta(delta string) {
	if delta == "" {
		return
	}
	if s.curText.Len() == 0 && s.settledText.Len() > 0 {
		delta = "\n\n" + delta
	}
	s.curText.WriteString(delta)
	s.streamedVisible += delta
	s.lastPromotedID, s.lastPromotedText = "", ""
	s.send("text_delta", object{"delta": delta})
}

func (s *piStream) promoteCurrentText() {
	trimmed := strings.TrimSpace(s.curText.String())
	s.curText.Reset()
	if trimmed != "" {
		if s.curMsgID == "" {
			s.msgSeq++
			s.curMsgID = fmt.Sprintf("pi_msg_%d", s.msgSeq)
		}
		redacted := s.workTrace(s.curMsgID, "commentary", trimmed)
		s.lastPromotedID = s.curMsgID
		s.lastPromotedText = redacted
	}
	settled := s.settledText.String()
	if s.streamedVisible != settled {
		s.streamedVisible = settled
		s.send("text_replace", object{"text": settled})
	}
}

func (s *piStream) endMessage(message object) {
	s.flushAllTraces()
	if thought := strings.TrimSpace(piThinkingText(message["content"])); thought != "" &&
		thought != strings.TrimSpace(s.curThinking.String()) {
		if s.curThinkID == "" {
			s.msgSeq++
			s.curThinkID = fmt.Sprintf("pi_think_%d", s.msgSeq)
		}
		s.workTrace(s.curThinkID, "thinking", thought)
	}
	text := piContentText(message["content"], "")
	if message["stopReason"] == "toolUse" {
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			if s.curMsgID == "" {
				s.msgSeq++
				s.curMsgID = fmt.Sprintf("pi_msg_%d", s.msgSeq)
			}
			redacted := s.workTrace(s.curMsgID, "commentary", trimmed)
			s.lastPromotedID = s.curMsgID
			s.lastPromotedText = redacted
		}
		s.curText.Reset()
		settled := s.settledText.String()
		if s.streamedVisible != settled {
			s.streamedVisible = settled
			s.send("text_replace", object{"text": settled})
		}
	} else {
		if text != "" {
			if s.settledText.Len() > 0 {
				s.settledText.WriteString("\n\n")
			}
			s.settledText.WriteString(text)
			s.lastPromotedID, s.lastPromotedText = "", ""
		}
		s.curText.Reset()
		settled := s.settledText.String()
		if s.streamedVisible != settled {
			s.streamedVisible = settled
			s.send("text_replace", object{"text": settled})
		}
	}
	s.curThinking.Reset()
	s.addUsage(asObject(message["usage"]))
	switch message["stopReason"] {
	case "error", "aborted":
		s.messageFailure = firstText(message["errorMessage"], "Pi model request failed")
	default:
		if !s.complete {
			s.messageFailure = ""
		}
	}
}

func (s *piStream) resolveFinalReply() string {
	if s.curText.Len() > 0 {
		if s.settledText.Len() > 0 {
			s.settledText.WriteString("\n\n")
		}
		s.settledText.WriteString(strings.TrimLeft(s.curText.String(), "\n"))
		s.curText.Reset()
	}
	if strings.TrimSpace(s.settledText.String()) != "" {
		return s.settledText.String()
	}
	if s.lastPromotedText != "" {
		s.removeWorkTrace(s.lastPromotedID)
		s.send("text_replace", object{"text": s.lastPromotedText})
		s.settledText.WriteString(s.lastPromotedText)
		s.streamedVisible = s.lastPromotedText
		s.lastPromotedID, s.lastPromotedText = "", ""
		return s.settledText.String()
	}
	return ""
}

func piContentText(content any, sep string) string {
	var parts []string
	for _, raw := range asArray(content) {
		if block := asObject(raw); block["type"] == "text" {
			parts = append(parts, asString(block["text"]))
		}
	}
	return strings.Join(parts, sep)
}

func piThinkingText(content any) string {
	var parts []string
	for _, raw := range asArray(content) {
		block := asObject(raw)
		if block["type"] == "thinking" || block["type"] == "reasoning" {
			if text := strings.TrimSpace(firstText(block["thinking"], block["text"])); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

func (s *piStream) tool(event object) {
	data := object{
		"id":         event["toolCallId"],
		"name":       event["toolName"],
		"parameters": event["args"],
	}
	if event["type"] == "tool_execution_start" {
		if strings.TrimSpace(s.curText.String()) != "" {
			s.promoteCurrentText()
		}
		s.send("tool_start", data)
		return
	}
	result := asObject(event["result"])
	data["output"] = truncatedOutput(piContentText(result["content"], "\n"))
	if event["isError"] == true {
		data["error"] = firstText(data["output"], "Pi tool failed")
	} else if event["toolName"] == "todo" {
		details := asObject(result["details"])
		if asString(details["error"]) == "" {
			s.planSnapshot(details["todos"], "text", "done")
		}
	}
	if duration, ok := event["durationMs"].(float64); ok {
		data["duration_seconds"] = duration / 1000
	}
	data["outcome"] = toolOutcome(event["toolCallId"], event["isError"])
	s.send("tool_done", data)
}

func (s *piStream) addUsage(usage object) {
	if len(usage) == 0 {
		return
	}
	if ctxTok := tokens(usage["input"]) + tokens(usage["cacheRead"]) + tokens(usage["cacheWrite"]); ctxTok > 0 {
		s.lastContextTokens = ctxTok
	}
	if s.usage == nil {
		s.usage = object{}
	}
	for from, to := range map[string]string{
		"input": "input_tokens", "output": "output_tokens", "cacheRead": "cache_read_tokens",
		"cacheWrite": "cache_write_tokens", "cacheWrite1h": "cache_write_1h_tokens",
		"reasoning": "thinking_tokens", "totalTokens": "total_tokens",
	} {
		if value, ok := usage[from]; ok {
			prior, _ := s.usage[to].(int)
			s.usage[to] = prior + tokens(value)
		}
	}
	if cost := asObject(usage["cost"]); len(cost) > 0 {
		if s.cost == nil {
			s.cost = object{}
		}
		for _, key := range []string{"input", "output", "cacheRead", "cacheWrite", "total"} {
			if value, ok := cost[key].(float64); ok {
				prior, _ := s.cost[key].(float64)
				s.cost[key] = prior + value
			}
		}
		if value, ok := cost["total"].(float64); ok && cost["totalFromProvider"] == true {
			paid, _ := s.usage["provider_cost_usd"].(float64)
			s.usage["provider_cost_usd"] = paid + value
		}
	}
}

func (s *piStream) emitUsage() {
	if cacheWrite, ok := s.usage["cache_write_tokens"]; ok {
		s.usage["cache_creation_tokens"] = cacheWrite
	}
	if len(s.cost) > 0 {
		s.usage["cost_usd"] = s.cost["total"]
		s.usage["cost_breakdown_usd"] = s.cost
	}
	if s.lastContextTokens > 0 {
		if s.usage == nil {
			s.usage = object{}
		}
		s.usage["context_tokens"] = s.lastContextTokens
	}
	if len(s.usage) > 0 {
		if s.contextWindow > 0 {
			s.usage["context_window"] = s.contextWindow
		}
		s.send("usage", s.usage)
	}
}
