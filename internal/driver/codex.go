package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/driver/chatsandbox"
	"github.com/lyu-xg/terrace/internal/model"
)

const resumeContextLimit = 6000

var errCodexShutdownTimeout = errors.New("Codex app-server did not shut down after stdin closed")

type codexDriver struct{ cliDriver }

func (d codexDriver) SupportsNativeSteer() bool { return true }

func (d codexDriver) SteerActiveTurn(ctx context.Context, threadID, prompt string) (bool, error) {
	rpc := lookupCodexRPC(codexActiveKey{driver: d.cliDriver, threadID: threadID})
	if rpc == nil {
		return false, nil
	}
	return rpc.steer(ctx, prompt)
}

func (d codexDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	if err := applyExecutionPolicy(&req); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	bridge, err := bridgeConfig(req)
	if err != nil {
		return err
	}
	var briefHome string
	if req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly || req.Compact {
		if req.Sandbox != nil {
			req.Workdir = req.CtxDir
		} else {
			briefHome, err = codexBriefHome()
			if err != nil {
				return fmt.Errorf("isolate Codex briefing: %w", err)
			}
			defer os.RemoveAll(briefHome)
			req.Workdir = filepath.Join(briefHome, "work")
		}
		if req.Compact && req.RemoteSessionID != "" {
			if err := copyCompactRollout(briefHome, req.RemoteSessionID); err != nil {
				return err
			}
		} else {
			req.RemoteSessionID = ""
		}
		emit = briefEvents(emit)
	}
	input, stdin, err := os.Pipe()
	if err != nil {
		return err
	}
	defer input.Close()
	defer stdin.Close()

	runCtx, stop := context.WithCancelCause(context.Background())
	defer stop(nil)

	var (
		cliExited      atomic.Bool
		cliExitedCh    = make(chan struct{})
		shutdownMu     sync.Mutex
		shutdownClosed bool
		shutdownTimer  *time.Timer
		rpc            *codexRPC
	)
	shutdown := func() {
		rpc.closeStdin()
		shutdownMu.Lock()
		defer shutdownMu.Unlock()
		if shutdownClosed || shutdownTimer != nil {
			return
		}
		shutdownTimer = time.AfterFunc(drainGrace, func() {
			if !cliExited.Load() {
				stop(errCodexShutdownTimeout)
			}
		})
	}
	defer func() {
		shutdownMu.Lock()
		shutdownClosed = true
		if shutdownTimer != nil {
			shutdownTimer.Stop()
		}
		shutdownMu.Unlock()
	}()

	rpc = newCodexRPC(stdin, runCtx, stop, shutdown)
	activeKey := codexActiveKey{driver: d.cliDriver, threadID: req.ThreadID}
	if err := registerCodexRPC(activeKey, rpc); err != nil {
		return err
	}
	var cleanupOnce sync.Once
	releaseRPC := func() {
		cleanupOnce.Do(func() {
			unregisterCodexRPC(activeKey, rpc)
			close(rpc.done)
		})
	}
	defer releaseRPC()

	runDone := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			if rpc.interrupt() {
				timer := time.NewTimer(codexInterruptGrace)
				select {
				case <-cliExitedCh:
				case <-rpc.turnDoneCh:
				case <-timer.C:
				}
				timer.Stop()
			}
			// Cancel runCtx before closing stdin so any in-flight stdin write
			// wakes up immediately via context.AfterFunc.
			stop(ctx.Err())
			rpc.closeStdin()
		case <-runDone:
		}
	}()

	var extra []string
	if briefHome != "" {
		extra = append(extra, "CODEX_HOME="+briefHome)
	}
	cmd := d.command(req, bridge, extra...)
	cmd.Stdin = input
	stream := newCodexStream(emit, req.MCPToken, req.RemoteSessionID, rpc)
	stream.persistent = req.Effort == "persistent" && d.validEffort(req.Model, req.Effort)

	var (
		handshakeDone <-chan struct{}
		responderStop = make(chan struct{})
		responderDone chan struct{}
	)
	result, runErr := runTurnCLI(runCtx, cmd, req, func(cmd *exec.Cmd) {
		_ = input.Close()
		responderDone = make(chan struct{})
		go func() {
			defer close(responderDone)
			rpc.runServerRequestResponder(responderStop)
		}()
		handshakeDone = rpc.startHandshake(d, req)
		if req.OnProcess != nil {
			req.OnProcess(cmd)
		}
	}, func() {
		cliExited.Store(true)
		close(cliExitedCh)
	}, nil, stream.consume)

	runCause := context.Cause(runCtx)
	close(runDone)
	<-cancelDone
	releaseRPC()
	stop(nil)
	rpc.closeStdin()
	close(responderStop)
	if handshakeDone != nil {
		<-handshakeDone
	}
	if responderDone != nil {
		<-responderDone
	}

	if err := ctx.Err(); err != nil {
		stream.emitUsage()
		return err
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		return runErr
	}

	stream.emitUsage()
	handshakeErr := rpc.getHandshakeErr()
	settledAfterShutdownTimeout := errors.Is(runCause, errCodexShutdownTimeout) &&
		stream.turnCompleted && stream.failure == "" && handshakeErr == nil
	if settledAfterShutdownTimeout {
		slog.Warn("Codex app-server lingered after stdin EOF following completed turn; terminated process group", "thread_id", req.ThreadID)
	}
	switch {
	case stream.failure != "":
		stream.fail(stream.failure)
	case result.exitErr != nil && runErr == nil:
		stream.finish(d.Name(), result, "")
	case !stream.turnCompleted && handshakeErr != nil:
		stream.fail(handshakeErr.Error())
	case runErr != nil && !settledAfterShutdownTimeout:
		if runCause != nil {
			stream.fail(runCause.Error())
		} else {
			stream.fail(runErr.Error())
		}
	case !stream.turnCompleted:
		stream.fail("Codex app-server exited before completing the turn")
	default:
		stream.done(stream.resolveFinalReply())
	}
	return nil
}

func (d codexDriver) command(req model.TurnRequest, bridge mcpServer, extra ...string) *exec.Cmd {
	args := []string{"app-server", "--stdio"}
	if req.Role == "chat" {
		search := "disabled"
		if req.ChatWebSearch {
			search = "live"
		}
		args = append(args, "-c", "project_doc_max_bytes=0", "-c", `web_search="`+search+`"`, "-c", "agents.enabled=false")
		// A clean CODEX_HOME alone still exposes account connectors.
		for _, feature := range []string{"shell_tool", "unified_exec", "view_image", "goals", "multi_agent", "multi_agent_v2", "apps", "plugins", "hooks", "browser_use", "computer_use", "image_generation", "external_agent_memory_import", "shell_snapshot"} {
			args = append(args, "-c", "features."+feature+"=false")
		}
		if !req.ChatWebSearch {
			args = append(args, "-c", "features.code_mode_host=false")
		}
	} else if req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly || req.Compact {
		// Codex can still advertise collaboration tools with both multi_agent flags off.
		args = append(args, "-c", `web_search="disabled"`,
			"-c", "features.shell_tool=false", "-c", "features.unified_exec=false",
			"-c", "features.view_image=false", "-c", "features.goals=false",
			"-c", "features.multi_agent=false", "-c", "features.multi_agent_v2=false",
			"-c", "agents.enabled=false")
	}
	if req.Role != "chat" && !req.Compact && req.Scheduled != model.ProjectHeartbeat {
		args = append(args, codexMCPArgs(bridge)...)
	}
	cmd := exec.Command(d.bin, args...)
	cmd.Dir = req.Workdir
	if req.Role == "chat" {
		cmd.Env = chatEnv(req, "codex")
		return cmd
	}
	for key, value := range bridge.Env {
		extra = append(extra, key+"="+value)
	}
	if req.Sandbox != nil || req.ExecPolicy.ConfiguresEnv() {
		cmd.Env = driverExecEnv(req, extra...)
	} else {
		// Keep os/exec's directory-specific PWD in legacy mode.
		cmd.Env = req.ExecPolicy.Environment(cmd.Environ(), extra...)
	}
	return cmd
}

func codexSandboxMode(req model.TurnRequest) string {
	if req.Role == "chat" || req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly || workerReadOnly(req) {
		return "read-only"
	}
	if req.UnrestrictedMode {
		return "danger-full-access"
	}
	return "workspace-write"
}

func codexSandboxPolicy(req model.TurnRequest) object {
	if req.Role == "chat" || req.ScheduledBrief || req.Scheduled != "" || req.ExternalReadOnly || workerReadOnly(req) {
		return object{"type": "readOnly", "networkAccess": false}
	}
	if req.UnrestrictedMode {
		return object{"type": "dangerFullAccess"}
	}
	roots := make([]string, 0, 1+len(req.ExtraDirs))
	seen := make(map[string]bool, 1+len(req.ExtraDirs))
	addRoot := func(dir string) {
		if dir == "" {
			return
		}
		if !filepath.IsAbs(dir) && req.Workdir != "" {
			dir = filepath.Join(req.Workdir, dir)
		}
		clean := filepath.Clean(dir)
		if !seen[clean] {
			seen[clean] = true
			roots = append(roots, clean)
		}
	}
	addRoot(req.Workdir)
	for _, dir := range req.ExtraDirs {
		addRoot(dir)
	}
	policy := object{"type": "workspaceWrite"}
	if len(roots) > 0 {
		policy["writableRoots"] = roots
	}
	return policy
}

func codexDeveloperInstructions(req model.TurnRequest) string {
	context := req.SystemContext
	if context == "" || req.RemoteSessionID == "" {
		return context
	}
	if boundary := strings.LastIndex(context, "\n\n"+model.ProjectSnapshotHeading+"\n"); boundary >= 0 {
		// Standing rules and workspace placement are required. Bound the
		// variable snapshot and cut only between complete rows.
		snapshot := []rune(context[boundary:])
		if len(snapshot) > resumeContextLimit {
			cut := strings.LastIndex(string(snapshot[:resumeContextLimit]), "\n")
			if cut >= 0 {
				context = context[:boundary+cut]
			}
		}
	}
	return context
}

func codexUserInput(req model.TurnRequest) []object {
	inputs := make([]object, 0, 1+len(req.Attachments))
	if instruction := req.Instruction(); instruction != "" {
		inputs = append(inputs, object{"type": "text", "text": instruction})
	}
	for _, att := range req.Attachments {
		if att.IsImage && att.FilePath != "" {
			inputs = append(inputs, object{"type": "localImage", "path": att.FilePath})
		}
	}
	if len(inputs) == 0 {
		inputs = append(inputs, object{"type": "text", "text": ""})
	}
	return inputs
}

func codexMCPArgs(bridge mcpServer) []string {
	args := make([]string, 0, len(bridge.Args))
	for _, arg := range bridge.Args {
		args = append(args, tomlString(arg))
	}
	envKeys := make([]string, 0, len(bridge.Env))
	for _, key := range slices.Sorted(maps.Keys(bridge.Env)) {
		envKeys = append(envKeys, tomlString(key))
	}
	const prefix = "mcp_servers.project_hub."
	return []string{
		"-c", prefix + "command=" + tomlString(bridge.Command),
		"-c", prefix + "args=[" + strings.Join(args, ", ") + "]",
		"-c", prefix + "env={}",
		"-c", prefix + "env_vars=[" + strings.Join(envKeys, ", ") + "]",
		"-c", prefix + "default_tools_approval_mode=" + tomlString("approve"),
	}
}

func tomlString(value string) string {
	encoded, _ := json.Marshal(value)
	return strings.ReplaceAll(string(encoded), "\x7f", `\u007f`)
}

type codexStream struct {
	turnStream
	rpc                 *codexRPC
	persistent          bool
	pendingCommentary   bool
	shortCommentary     []codexCommentary
	commentaryTail      string
	sleepID             string
	settledVisible      strings.Builder
	curVisible          strings.Builder
	streamedVisible     string
	activeVisibleID     string
	explicitFinal       bool
	pendingID           string
	pendingText         string
	lastPromotedID      string
	lastPromotedText    string
	msgSeq              int
	sessionID           string
	resumedID           string
	sessionEmitted      bool
	itemPhases          map[string]string
	streamedByItem      map[string]*strings.Builder
	reasoningIndex      map[string]int
	reasoningHasSummary map[string]bool
	cmdOutput           map[string]*strings.Builder
	turnID              string
	rolloutPath         string
	usageBaseline       object
	totalUsage          object
	lastContextTokens   int
	contextWindow       int
	usageEmitted        bool
	turnCompleted       bool
	failure             string
}

func newCodexStream(emit func(model.DriverEvent), token, resumedID string, rpc *codexRPC) *codexStream {
	return &codexStream{
		turnStream:          turnStream{emit: emit, token: token},
		rpc:                 rpc,
		sessionID:           resumedID,
		resumedID:           resumedID,
		itemPhases:          make(map[string]string),
		streamedByItem:      make(map[string]*strings.Builder),
		reasoningIndex:      make(map[string]int),
		reasoningHasSummary: make(map[string]bool),
		cmdOutput:           make(map[string]*strings.Builder),
	}
}

func (s *codexStream) emitConfirmedSession(id string) {
	if id == "" {
		return
	}
	if s.sessionEmitted && s.sessionID == id {
		return
	}
	s.sessionID = id
	s.sessionEmitted = true
	s.session(id)
}

type codexCommentary struct {
	id, text string
}

// Short commentary stays in the trace across reasoning and subsequent
// commentary. Only a tool confirms that it was a progress update.
func (s *codexStream) beforeTool() {
	s.shortCommentary = nil
	s.promotePending(true)
}

func (s *codexStream) showShortCommentary() {
	for _, c := range s.shortCommentary {
		s.removeWorkTrace(c.id)
		s.emitVisibleDelta(c.id, c.text)
		s.commitCommentary(c.text)
	}
	s.shortCommentary = nil
}

// Return the buffered prefix with the first substantive delta.
func (s *codexStream) bufferCommentary(id, text string, complete bool) string {
	if s.pendingCommentary && s.pendingID == id {
		return text
	}
	n := len(s.shortCommentary)
	var previous string
	if n > 0 && s.shortCommentary[n-1].id == id {
		previous = s.shortCommentary[n-1].text
		s.shortCommentary = s.shortCommentary[:n-1]
		if !complete {
			text = previous + text
		}
	}
	trimmed := strings.TrimSpace(text)
	if !strings.Contains(trimmed, "\n") && utf8.RuneCountInString(trimmed) <= 100 {
		if text != previous {
			s.workTrace(id, "commentary", text)
		}
		s.shortCommentary = append(s.shortCommentary, codexCommentary{id, text})
		return ""
	}
	if previous != "" {
		s.removeWorkTrace(id)
	}
	s.showShortCommentary()
	s.pendingCommentary = true
	return text
}

func (s *codexStream) settleCommentary() {
	if !s.pendingCommentary {
		return
	}
	s.pendingCommentary = false
	s.commitCommentary(s.pendingText)
	s.pendingID, s.pendingText = "", ""
}

func (s *codexStream) commitCommentary(text string) {
	if s.settledVisible.Len() > 0 {
		s.settledVisible.WriteString("\n\n")
	}
	s.settledVisible.WriteString(text)
	s.activeVisibleID = ""
	s.curVisible.Reset()
}

func (s *codexStream) promotePending(clearVisible bool) {
	s.settleCommentary()
	if strings.TrimSpace(s.pendingText) == "" {
		if s.pendingID != "" && s.activeVisibleID == s.pendingID {
			s.curVisible.Reset()
			s.activeVisibleID = ""
		}
		s.pendingID, s.pendingText = "", ""
		return
	}
	id := s.pendingID
	if id == "" {
		s.msgSeq++
		id = fmt.Sprintf("codex_c_%d", s.msgSeq)
	}
	trimmed := strings.TrimSpace(s.pendingText)
	redacted := s.workTrace(id, "commentary", trimmed)
	s.lastPromotedID = id
	s.lastPromotedText = redacted
	s.pendingID = ""
	s.pendingText = ""
	s.curVisible.Reset()
	if s.activeVisibleID == id {
		s.activeVisibleID = ""
	}
	if clearVisible {
		settled := s.settledVisible.String()
		if s.streamedVisible != settled {
			s.streamedVisible = settled
			s.send("text_replace", object{"text": settled})
		}
	}
}

func (s *codexStream) resolveFinalReply() string {
	s.settleCommentary()
	s.showShortCommentary()
	if strings.TrimSpace(s.pendingText) != "" {
		if s.settledVisible.Len() > 0 {
			s.settledVisible.WriteString("\n\n")
		}
		s.settledVisible.WriteString(s.pendingText)
		s.pendingID, s.pendingText = "", ""
		s.curVisible.Reset()
	} else if strings.TrimSpace(s.curVisible.String()) != "" {
		if s.settledVisible.Len() > 0 {
			s.settledVisible.WriteString("\n\n")
		}
		s.settledVisible.WriteString(strings.TrimLeft(s.curVisible.String(), "\n"))
		s.curVisible.Reset()
	}
	if reply := s.settledVisible.String(); strings.TrimSpace(reply) != "" {
		if s.streamedVisible != reply {
			s.streamedVisible = reply
			s.send("text_replace", object{"text": reply})
		}
		return reply
	}
	if !s.explicitFinal && strings.TrimSpace(s.lastPromotedText) != "" {
		s.removeWorkTrace(s.lastPromotedID)
		s.send("text_replace", object{"text": s.lastPromotedText})
		s.settledVisible.WriteString(s.lastPromotedText)
		s.streamedVisible = s.lastPromotedText
		s.lastPromotedID, s.lastPromotedText = "", ""
		return s.settledVisible.String()
	}
	return ""
}

func codexReasoningText(item object) string {
	if text := strings.TrimSpace(asString(item["text"])); text != "" {
		return text
	}
	if text := codexReasoningParts(item["summary"]); text != "" {
		return text
	}
	return codexReasoningParts(item["content"])
}

func codexReasoningParts(raw any) string {
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case []any:
		parts := make([]string, 0, len(value))
		for _, entry := range value {
			var text string
			if s := asString(entry); s != "" {
				text = s
			} else if obj := asObject(entry); obj != nil {
				text = firstText(obj["text"], obj["summary"])
			}
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				parts = append(parts, trimmed)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func (s *codexStream) consume(event object) {
	if event == nil {
		return
	}
	hasID := event["id"] != nil
	method := asString(event["method"])

	// JSON-RPC response to one of our requests.
	if hasID && method == "" {
		if s.rpc != nil {
			s.rpc.dispatchResponse(event, s.confirmThread, func(turnID string) {
				s.turnID = turnID
			}, func() {
				s.settleCommentary()
				s.showShortCommentary()
				s.endSleep(time.Now().UnixMilli())
				s.send(SteerAcceptedEvent, object{})
			})
		}
		return
	}

	// Unexpected ServerRequest from Codex app-server: auto-decline so child never deadlocks.
	if hasID && method != "" {
		if s.rpc != nil {
			s.rpc.enqueueServerRequest(event["id"], method, asObject(event["params"]))
		}
		return
	}

	if method == "" {
		return
	}
	params := asObject(event["params"])
	if method != "thread/started" {
		if tid := asString(params["threadId"]); tid != "" && s.sessionID != "" && tid != s.sessionID {
			return
		}
	}
	if (method == "item/started" || method == "item/completed") && asObject(params["item"])["type"] == "sleep" {
		if s.persistent && (s.turnID == "" || asString(params["turnId"]) == s.turnID) {
			s.sleepEvent(method, params)
		}
		return
	}
	switch method {
	case "thread/started":
		if id := asString(asObject(params["thread"])["id"]); id != "" && (s.sessionID == "" || id == s.sessionID) {
			s.emitConfirmedSession(id)
		}
	case "turn/started":
		if s.rpc != nil {
			turnID := asString(asObject(params["turn"])["id"])
			s.rpc.noteTurnStarted(asString(params["threadId"]), turnID)
			if s.turnID == "" {
				s.turnID = s.rpc.activeTurn()
			}
		}
	case "item/started":
		s.itemStarted(asObject(params["item"]))
	case "item/completed":
		s.itemCompleted(asObject(params["item"]))
	case "item/agentMessage/delta":
		s.agentMessageDelta(asString(params["itemId"]), asString(params["delta"]))
	case "item/reasoning/summaryTextDelta":
		s.reasoningDelta(asString(params["itemId"]), asString(params["delta"]), tokens(params["summaryIndex"]), true)
	case "item/reasoning/textDelta":
		s.reasoningDelta(asString(params["itemId"]), asString(params["delta"]), tokens(params["contentIndex"]), false)
	case "item/commandExecution/outputDelta":
		s.commandOutputDelta(asString(params["itemId"]), asString(params["delta"]))
	case "turn/plan/updated":
		s.planSnapshot(params["plan"], "step", "")
	case "thread/tokenUsage/updated":
		usage := asObject(params["tokenUsage"])
		if s.turnID != "" && asString(params["turnId"]) == s.turnID {
			s.recordTokenUsage(usage)
		} else if s.turnID == "" && s.sessionID != "" && s.sessionID == s.resumedID &&
			asString(params["threadId"]) == s.sessionID && len(s.usageBaseline) == 0 {
			// Some app-server versions replay the historical total on resume.
			s.usageBaseline = normalizeCodexTokenBreakdown(asObject(usage["total"]), false)
		}
	case "error":
		if id := asString(params["turnId"]); s.turnID != "" && id != "" && id != s.turnID {
			return
		}
		if params["willRetry"] != true {
			s.failure = firstText(s.codexFailure(params["error"]), params["message"], "Codex turn failed")
		}
	case "turn/completed":
		s.handleTurnCompleted(asObject(params["turn"]))
	}
}

// Sleep is an interruptible item within a live turn. durationMs is the
// requested delay, not the elapsed time (a steer can wake it immediately).
func (s *codexStream) sleepEvent(method string, params object) {
	item := asObject(params["item"])
	id := asString(item["id"])
	if id == "" {
		return
	}
	at := params["completedAtMs"]
	if method == "item/started" {
		at = params["startedAtMs"]
	}
	if at == nil {
		at = time.Now().UnixMilli()
	}
	if method == "item/started" {
		if s.sleepID != "" {
			return
		}
		s.settleCommentary()
		s.showShortCommentary()
		s.sleepID = id
		s.send("work_wait", object{"waiting": true, "at_ms": at})
	} else if s.sleepID == id {
		s.endSleep(at)
	}
}

func (s *codexStream) endSleep(at any) {
	if s.sleepID == "" {
		return
	}
	s.sleepID = ""
	s.send("work_wait", object{"waiting": false, "at_ms": at})
}

// Keep the structured limit code when a localized display string omits it.
func (s *codexStream) codexFailure(value any) string {
	e := asObject(value)
	text := errorText(value)
	if e["codexErrorInfo"] == "usageLimitExceeded" || e["code"] == "usage_limit_reached" {
		s.quotaReset = max(tokens(e["resetsAt"]), tokens(e["resets_at"]))
		return "usage_limit_reached: " + text
	}
	return text
}

func (s *codexStream) handleTurnCompleted(turn object) {
	if len(turn) == 0 {
		return
	}
	if s.rpc != nil {
		if active := s.rpc.activeTurn(); active != "" {
			if completedID := asString(turn["id"]); completedID != "" && completedID != active {
				return
			}
		}
	}
	s.turnCompleted = true
	switch status := asString(turn["status"]); status {
	case "completed":
		// The completed status supersedes earlier error notifications for this turn.
		s.failure = ""
		if len(s.shortCommentary) == 0 && strings.TrimSpace(s.settledVisible.String()) == "" &&
			strings.TrimSpace(s.pendingText) == "" &&
			strings.TrimSpace(s.curVisible.String()) == "" {
			for _, raw := range asArray(turn["items"]) {
				item := asObject(raw)
				switch asString(item["type"]) {
				case "agentMessage":
					s.itemCompleted(item)
				case "commandExecution", "mcpToolCall", "fileChange", "webSearch", "imageView", "imageGeneration":
					s.shortCommentary = nil
				case "sleep":
					s.showShortCommentary()
				}
			}
		}
	case "failed":
		s.failure = firstText(s.codexFailure(turn["error"]), s.failure, "Codex turn failed")
	case "interrupted":
		if s.failure == "" {
			s.failure = firstText(errorText(turn["error"]), "Codex turn interrupted")
		}
	default:
		if s.failure == "" {
			s.failure = firstText(errorText(turn["error"]), fmt.Sprintf("Codex turn ended with unexpected status %q", status))
		}
	}
	if s.rpc != nil {
		s.rpc.markTurnCompleted()
	}
}

func (s *codexStream) ensureItemID(itemID, prefix string) string {
	if itemID != "" {
		return itemID
	}
	s.msgSeq++
	return fmt.Sprintf("%s_%d", prefix, s.msgSeq)
}

func (s *codexStream) appendItemBuffer(itemID, delta string) {
	if itemID == "" || delta == "" {
		return
	}
	if s.streamedByItem == nil {
		s.streamedByItem = make(map[string]*strings.Builder)
	}
	buf := s.streamedByItem[itemID]
	if buf == nil {
		buf = &strings.Builder{}
		s.streamedByItem[itemID] = buf
	}
	buf.WriteString(delta)
}

func (s *codexStream) itemStarted(item object) {
	if len(item) == 0 {
		return
	}
	itemType := asString(item["type"])
	itemID := asString(item["id"])
	switch itemType {
	case "agentMessage":
		phase := strings.ToLower(strings.TrimSpace(asString(item["phase"])))
		if itemID != "" {
			if s.itemPhases == nil {
				s.itemPhases = make(map[string]string)
			}
			s.itemPhases[itemID] = phase
		}
		switch phase {
		case "commentary":
			s.promotePending(true)
		case "final_answer":
			s.showShortCommentary()
			if itemID == "" || itemID != s.pendingID {
				s.promotePending(false)
			}
		default:
			if itemID != "" && s.pendingID != "" && itemID != s.pendingID {
				s.promotePending(false)
			}
		}
	case "reasoning":
		s.promotePending(true)
		if text := codexReasoningText(item); text != "" {
			id := s.ensureItemID(itemID, "codex_r")
			s.workTrace(id, "thinking", text)
		}
	case "commandExecution", "mcpToolCall", "fileChange", "webSearch", "imageView", "imageGeneration":
		s.beforeTool()
		s.send("tool_start", codexToolPayload(itemType, item, false, ""))
	}
}

func (s *codexStream) agentMessageDelta(itemID, delta string) {
	if delta == "" {
		return
	}
	phase := s.itemPhases[itemID]
	s.appendItemBuffer(itemID, delta)
	if s.persistent && phase == "commentary" {
		// Keep the existing token redaction boundary across split deltas.
		combined := s.redact(s.commentaryTail + delta)
		cut := len(combined) - partialTokenSuffixLen(combined, s.token)
		delta, s.commentaryTail = combined[:cut], combined[cut:]
		if delta == "" {
			return
		}
		delta = s.bufferCommentary(itemID, delta, false)
		if delta == "" {
			return
		}
		phase = ""
	}
	switch phase {
	case "commentary":
		id := s.ensureItemID(itemID, "codex_c")
		s.workTraceDelta(id, "commentary", delta)
	case "final_answer":
		s.showShortCommentary()
		s.flushAllTraces()
		if itemID == "" || itemID != s.pendingID {
			s.promotePending(false)
		} else {
			s.pendingID, s.pendingText = "", ""
		}
		s.explicitFinal = true
		s.emitVisibleDelta(itemID, delta)
	default:
		s.flushAllTraces()
		if itemID != "" && s.pendingID != "" && itemID != s.pendingID {
			s.promotePending(false)
		}
		if s.pendingID == "" {
			s.pendingID = s.ensureItemID(itemID, "codex_m")
		}
		s.pendingText += delta
		s.emitVisibleDelta(s.pendingID, delta)
	}
}

func (s *codexStream) emitVisibleDelta(itemID, delta string) {
	emitDelta := delta
	if s.curVisible.Len() == 0 && s.settledVisible.Len() > 0 {
		emitDelta = "\n\n" + delta
	}
	s.activeVisibleID = itemID
	s.curVisible.WriteString(delta)
	s.streamedVisible += emitDelta
	s.lastPromotedID, s.lastPromotedText = "", ""
	s.send("text_delta", object{"delta": emitDelta})
}

func (s *codexStream) reasoningDelta(itemID, delta string, idx int, isSummary bool) {
	if delta == "" {
		return
	}
	s.promotePending(true)
	id := s.ensureItemID(itemID, "codex_r")
	if s.reasoningIndex == nil {
		s.reasoningIndex = make(map[string]int)
	}
	if s.reasoningHasSummary == nil {
		s.reasoningHasSummary = make(map[string]bool)
	}
	if isSummary {
		s.reasoningHasSummary[id] = true
	} else if s.reasoningHasSummary[id] {
		// Summary deltas already represent this reasoning item; do not mash raw textDelta into summary.
		return
	}
	idxKey := id + "#content"
	if isSummary {
		idxKey = id + "#summary"
	}
	if prev, has := s.reasoningIndex[idxKey]; has && idx != prev {
		if buf := s.streamedByItem[id]; buf != nil && buf.Len() > 0 {
			delta = "\n" + delta
		}
	}
	s.reasoningIndex[idxKey] = idx
	s.appendItemBuffer(id, delta)
	s.workTraceDelta(id, "thinking", delta)
}

func (s *codexStream) commandOutputDelta(itemID, delta string) {
	if itemID == "" || delta == "" {
		return
	}
	if s.cmdOutput == nil {
		s.cmdOutput = make(map[string]*strings.Builder)
	}
	buf := s.cmdOutput[itemID]
	if buf == nil {
		buf = &strings.Builder{}
		s.cmdOutput[itemID] = buf
	}
	// Bound buffered output to avoid unbounded memory for noisy commands.
	const maxBufferedBytes = 32 * 1024
	if buf.Len() < maxBufferedBytes {
		remaining := maxBufferedBytes - buf.Len()
		if len(delta) > remaining {
			delta = delta[:remaining]
		}
		buf.WriteString(delta)
	}
}

func (s *codexStream) itemCompleted(item object) {
	if len(item) == 0 {
		return
	}
	itemType := asString(item["type"])
	itemID := asString(item["id"])
	switch itemType {
	case "reasoning":
		id := s.ensureItemID(itemID, "codex_r")
		s.flushTrace(id)
		text := codexReasoningText(item)
		streamed := ""
		if buf := s.streamedByItem[id]; buf != nil {
			streamed = strings.TrimSpace(buf.String())
		}
		if text != "" && text != streamed {
			s.promotePending(true)
			s.workTrace(id, "thinking", text)
		}
		delete(s.streamedByItem, id)
	case "agentMessage":
		text := asString(item["text"])
		if s.persistent && item["delivery"] == "async" && strings.TrimSpace(text) == "" {
			var parts []string
			for _, q := range asArray(item["questions"]) {
				question := asObject(q)
				part := asString(question["title"])
				for _, opt := range asArray(question["options"]) {
					part += "\n- " + asString(opt)
				}
				parts = append(parts, part)
			}
			text = strings.Join(parts, "\n\n")
		}
		if strings.TrimSpace(text) == "" {
			if itemID != "" {
				delete(s.itemPhases, itemID)
				delete(s.streamedByItem, itemID)
			}
			return
		}
		phase := strings.ToLower(strings.TrimSpace(asString(item["phase"])))
		if phase == "" && itemID != "" {
			phase = s.itemPhases[itemID]
		}
		if s.persistent && phase == "commentary" {
			s.commentaryTail = ""
			if s.pendingID != itemID {
				s.settleCommentary()
			} else if itemID != "" {
				// Deltas may already be visible if the phase arrived late.
				s.pendingCommentary = true
			}
			text = s.bufferCommentary(s.ensureItemID(itemID, "codex_c"), s.redact(text), true)
			if text == "" {
				delete(s.itemPhases, itemID)
				delete(s.streamedByItem, itemID)
				return
			}
			phase = ""
		}
		streamed := ""
		if buf := s.streamedByItem[itemID]; buf != nil {
			streamed = buf.String()
		}
		switch phase {
		case "commentary":
			id := s.ensureItemID(itemID, "codex_c")
			s.flushTrace(id)
			if itemID != "" && itemID == s.pendingID {
				// Commentary was streamed before phase became known.
				s.pendingID, s.pendingText = "", ""
				s.curVisible.Reset()
				settled := s.settledVisible.String()
				if s.streamedVisible != settled {
					s.streamedVisible = settled
					s.send("text_replace", object{"text": settled})
				}
				s.workTrace(id, "commentary", text)
			} else {
				s.promotePending(true)
				if strings.TrimSpace(streamed) == "" || strings.TrimSpace(streamed) != strings.TrimSpace(text) {
					s.workTrace(id, "commentary", text)
				}
			}
		case "final_answer":
			s.showShortCommentary()
			s.flushAllTraces()
			if itemID == "" || itemID != s.pendingID {
				s.promotePending(false)
			} else {
				s.pendingID, s.pendingText = "", ""
			}
			s.explicitFinal = true
			if s.settledVisible.Len() > 0 {
				s.settledVisible.WriteString("\n\n")
			}
			s.settledVisible.WriteString(text)
			s.curVisible.Reset()
			s.activeVisibleID = ""
			s.lastPromotedID, s.lastPromotedText = "", ""
			settled := s.settledVisible.String()
			if s.streamedVisible != settled {
				s.streamedVisible = settled
				s.send("text_replace", object{"text": settled})
			}
		default:
			s.flushAllTraces()
			if itemID != "" && s.pendingID != "" && itemID != s.pendingID {
				s.promotePending(false)
			} else if itemID == "" && s.pendingText != "" {
				s.promotePending(false)
			}
			id := s.ensureItemID(itemID, "codex_m")
			s.pendingID = id
			s.pendingText = text
			s.curVisible.Reset()
			s.curVisible.WriteString(text)
			s.activeVisibleID = id
			s.lastPromotedID, s.lastPromotedText = "", ""
			target := text
			if s.settledVisible.Len() > 0 {
				target = s.settledVisible.String() + "\n\n" + text
			}
			if s.streamedVisible != target {
				s.streamedVisible = target
				s.send("text_replace", object{"text": target})
			}
		}
		if itemID != "" {
			delete(s.itemPhases, itemID)
			delete(s.streamedByItem, itemID)
		}
	case "commandExecution", "mcpToolCall", "fileChange", "webSearch", "imageView", "imageGeneration":
		s.beforeTool()
		buffered := ""
		if buf := s.cmdOutput[itemID]; buf != nil {
			buffered = buf.String()
			delete(s.cmdOutput, itemID)
		}
		s.send("tool_done", codexToolPayload(itemType, item, true, buffered))
	}
}

func codexToolPayload(itemType string, item object, done bool, bufferedOutput string) object {
	var params any = object{}
	switch itemType {
	case "commandExecution":
		params = object{"command": item["command"]}
	case "webSearch":
		query := firstText(item["query"], asObject(item["action"])["query"])
		if query != "" {
			params = object{"query": query}
		}
	case "mcpToolCall":
		if item["arguments"] != nil {
			params = item["arguments"]
		}
	case "fileChange":
		if item["changes"] != nil {
			params = item["changes"]
		}
	case "imageView":
		if item["path"] != nil {
			params = object{"path": item["path"]}
		}
	case "imageGeneration":
		if item["revisedPrompt"] != nil {
			params = object{"prompt": item["revisedPrompt"]}
		}
	}

	fallbackName := itemType
	switch itemType {
	case "commandExecution":
		fallbackName = "run_command"
	case "mcpToolCall":
		fallbackName = "mcp_tool_call"
	case "fileChange":
		fallbackName = "file_change"
	case "webSearch":
		fallbackName = "web_search"
	case "imageView":
		fallbackName = "image_view"
	case "imageGeneration":
		fallbackName = "image_generation"
	}

	data := object{
		"id":         firstText(item["id"], "item"),
		"name":       firstText(item["tool"], item["name"], fallbackName),
		"parameters": params,
	}
	if !done {
		return data
	}

	var output string
	switch itemType {
	case "commandExecution":
		for _, candidate := range []any{item["aggregatedOutput"], item["aggregated_output"], item["output"]} {
			if out := truncatedOutput(candidate); out != "" {
				output = out
				break
			}
		}
		if output == "" && bufferedOutput != "" {
			output = truncatedOutput(bufferedOutput)
		}
	case "mcpToolCall":
		output = codexMCPOutput(item["result"])
	case "webSearch":
		for _, candidate := range []any{item["results"], item["output"]} {
			if out := truncatedOutput(candidate); out != "" {
				output = out
				break
			}
		}
	default:
		for _, key := range []string{"output", "result", "savedPath"} {
			if out := truncatedOutput(item[key]); out != "" {
				output = out
				break
			}
		}
	}
	data["output"] = output

	var errVal any
	if msg := errorText(item["error"]); msg != "" && msg != "{}" {
		errVal = msg
	} else {
		switch status := asString(item["status"]); status {
		case "failed":
			if exitCode, ok := item["exitCode"].(float64); ok {
				errVal = fmt.Sprintf("command failed (exit %d)", int(exitCode))
			} else {
				errVal = fallbackName + " failed"
			}
		case "declined":
			errVal = fallbackName + " declined"
		}
	}
	data["error"] = errVal
	data["outcome"] = "unknown"
	if asString(item["id"]) != "" {
		switch {
		case item["status"] == "declined":
			data["outcome"] = "declined"
		case errVal != nil || asObject(item["result"])["isError"] == true:
			data["outcome"] = "failure"
		case item["status"] == "completed" || item["status"] == "success":
			data["outcome"] = "success"
		}
	}

	if duration, ok := item["durationMs"].(float64); ok {
		data["duration_seconds"] = duration / 1000
	}
	return data
}

func codexMCPOutput(result any) string {
	if obj := asObject(result); obj != nil {
		if content, ok := obj["content"].([]any); ok {
			if text := piContentText(content, "\n"); text != "" {
				return truncatedOutput(text)
			}
		}
	}
	return truncatedOutput(result)
}

func (s *codexStream) confirmThread(thread object) {
	id := asString(thread["id"])
	s.emitConfirmedSession(id)
	if path := asString(thread["path"]); filepath.IsAbs(path) && strings.HasSuffix(filepath.Base(path), "-"+id+".jsonl") {
		s.rolloutPath = path
	}
	if id != s.resumedID {
		return
	}
	// The lightweight thread/resume response excludes historical token replay.
	// Read the persisted total before unblocking the RPC that starts the turn.
	if s.rolloutPath == "" {
		s.rolloutPath = codexRolloutPath(id)
	}
	readCodexRolloutUsage(s.rolloutPath, func(info *codexTokenCountInfo) bool {
		s.usageBaseline = normalizeCodexTokenBreakdown(info.TotalTokenUsage, true)
		return len(s.usageBaseline) > 0
	})
}

func (s *codexStream) recordTokenUsage(tu object) {
	total := normalizeCodexTokenBreakdown(asObject(tu["total"]), false)
	last := normalizeCodexTokenBreakdown(asObject(tu["last"]), false)
	if s.sessionID != "" && s.sessionID == s.resumedID && len(total) > 0 {
		if s.usageBaseline == nil {
			s.usageBaseline = object{}
		}
		for key, value := range total {
			if s.totalUsage[key] != nil {
				continue
			}
			count := value.(int)
			baseline, known := s.usageBaseline[key].(int)
			lastCount, hasLast := last[key].(int)
			switch {
			case !known:
				// Rate-limit updates can replay the previous call under
				// the current turn ID. Only later increases are proven.
				s.usageBaseline[key] = count
			case count != baseline && hasLast && count-lastCount < baseline:
				// The CLI restarted this cumulative counter on resume.
				s.usageBaseline[key] = max(0, count-lastCount)
			}
		}
	}
	if len(total) > 0 {
		if s.totalUsage == nil {
			s.totalUsage = total
		} else {
			maps.Copy(s.totalUsage, total)
		}
	}
	input, _ := last["input_tokens"].(int)
	cached, _ := last["cache_read_tokens"].(int)
	if ctxTok := max(input, cached); ctxTok > 0 {
		s.lastContextTokens = ctxTok
	}
	if cw := tokens(tu["modelContextWindow"]); cw > 0 {
		s.contextWindow = cw
	}
}

func normalizeCodexTokenBreakdown(raw object, rollout bool) object {
	data := object{}
	for _, field := range []struct{ output, appServer, rollout string }{
		{"input_tokens", "inputTokens", "input_tokens"},
		{"output_tokens", "outputTokens", "output_tokens"},
		{"cache_read_tokens", "cachedInputTokens", "cached_input_tokens"},
		{"cache_creation_tokens", "cacheWriteInputTokens", "cache_write_input_tokens"},
		{"thinking_tokens", "reasoningOutputTokens", "reasoning_output_tokens"},
	} {
		key := field.appServer
		if rollout {
			key = field.rollout
		}
		copyUsageTokens(data, field.output, raw[key])
	}
	return data
}

func (s *codexStream) emitUsage() {
	if s.usageEmitted {
		return
	}
	s.usageEmitted = true
	data := object{}
	for key, total := range s.totalUsage {
		baseline, _ := s.usageBaseline[key].(int)
		data[key] = max(0, total.(int)-baseline)
	}
	if s.lastContextTokens == 0 && s.sessionID != "" {
		path := s.rolloutPath
		if path == "" {
			path = codexRolloutPath(s.sessionID)
		}
		ctxTok, ctxWin := readCodexRolloutContextUsage(path)
		s.lastContextTokens = ctxTok
		if s.contextWindow == 0 && ctxTok > 0 {
			s.contextWindow = ctxWin
		}
	}
	if s.lastContextTokens > 0 {
		data["context_tokens"] = s.lastContextTokens
	}
	if s.contextWindow > 0 {
		data["context_window"] = s.contextWindow
	}
	if len(data) == 0 {
		return
	}
	data["usage_scope"] = "turn"
	if s.sessionID != "" {
		data["session_id"] = s.sessionID
		data["session_resumed"] = s.sessionID == s.resumedID
	}
	s.send("usage", data)
}

func errorText(value any) string {
	return firstText(asObject(value)["message"], displayText(value))
}

// Codex merges MCP tables even with -c mcp_servers={}. Start with an empty
// config and working directory. Keep only the existing file-based login.
func codexBriefHome() (string, error) {
	auth, err := chatsandbox.CodexAuthPath()
	if err != nil {
		return "", err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(cache, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(cache, "terrace-codex-brief-")
	if err != nil {
		return "", err
	}
	if err = os.Mkdir(filepath.Join(dir, "work"), 0700); err == nil {
		if _, err = os.Stat(auth); err == nil {
			err = os.Symlink(auth, filepath.Join(dir, "auth.json"))
		} else if os.IsNotExist(err) {
			err = nil
		}
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// Resume from a private copy so the isolated app-server has the session but
// neither the original rollout for writing nor the user's MCP configuration.
func copyCompactRollout(home, id string) error {
	path := codexRolloutPath(id)
	if path == "" {
		return errors.New("session rollout unavailable for compaction")
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	for _, root := range codexSessionRoots() {
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		target := filepath.Join(home, "sessions", rel)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		return errors.Join(err, dst.Close())
	}
	return errors.New("session rollout outside sessions directory")
}
