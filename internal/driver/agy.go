package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type agyDriver struct {
	cliDriver
	retryWait     func(context.Context) error
	terminalGrace time.Duration
}

// PrepareTurn runs in the server before every agy turn. It resolves the model
// against agy's listing, probing agy first if this process has none yet, so
// RunTurn never probes, in process or in a detached supervisor.
func (d agyDriver) PrepareTurn(req *model.TurnRequest) {
	resolved, effort, known := d.cfg.AgyTurnModel(req.Model, req.Effort)
	if known {
		req.Model, req.Effort = resolved, effort
		req.AgyCatalogModel = resolved
	}
}

func (d agyDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	if err := applyExecutionPolicy(&req); err != nil {
		return err
	}
	if req.ExternalReadOnly {
		return errors.New("agy cannot enforce read-only federation turns")
	}
	if req.ScheduledBrief || req.Scheduled != "" {
		return errors.New("scheduled turn refused: agy has no read-only mode")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.Role == "chat" {
		args := []string{"--no-server", "--mode", "plan", "--disable-slash-commands", "--settings", agyChatSettings, "--input-format", "stream-json", "--output-format", "stream-json", "-p", ""}
		name, effort := d.cfg.ResolveAgyModelVariant(req.Model, req.Effort)
		args = appendModel(args, "--model", name)
		if d.validEffort(name, effort) {
			args = append(args, "--effort", effort)
		}
		if req.RemoteSessionID != "" {
			args = append(args, "--conversation", req.RemoteSessionID)
		}
		return d.runAttempt(ctx, req, args, emit, nil)
	}
	if req.Compact {
		// Do not load the project-hub plugin or attach to a shared server.
		modelName, effort := d.cfg.ResolveAgyModelVariant(req.Model, req.Effort)
		args := []string{"-p", req.Instruction(), "--output-format", "stream-json", "--no-server", "--mode", "plan", "--disable-slash-commands", "--settings", agyChatSettings}
		args = appendModel(args, "--model", modelName)
		if d.validEffort(modelName, effort) {
			args = append(args, "--effort", effort)
		}
		if req.RemoteSessionID != "" {
			args = append(args, "--conversation", req.RemoteSessionID)
		}
		return d.runAttempt(ctx, req, args, emit, nil)
	}
	if req.CtxDir == "" {
		return errors.New("agy context directory is required")
	}
	bridge, err := bridgeConfig(req)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(req.CtxDir, 0700); err != nil {
		return err
	}
	resolvedModel, resolvedEffort := d.cfg.ResolveAgyModelVariant(req.Model, req.Effort)
	var activityPath string
	knownModel := (resolvedModel != "" && resolvedModel == req.AgyCatalogModel) || d.cfg.IsKnownAgyModel(resolvedModel)
	// Only the built-in bridge implements the activity protocol.
	if knownModel && len(req.MCPBridgeCmd) == 0 {
		if dir, err := os.MkdirTemp(req.CtxDir, ".agy-mcp-activity-"); err == nil {
			defer os.RemoveAll(dir)
			activityPath = filepath.Join(dir, "tool-call")
			bridge.Env[mcp.ToolActivityPathEnv] = activityPath
		}
	}
	run := func(out func(model.DriverEvent), retry *agyModelRetry) error {
		if !workerReadOnly(req) {
			err := d.runACP(ctx, req, bridge, resolvedModel, resolvedEffort, out, retry)
			if !errors.Is(err, errAgyNoACP) {
				return err
			}
		}
		return d.runWorkspaceCLI(ctx, req, bridge, resolvedModel, resolvedEffort, out, retry)
	}
	if activityPath == "" {
		return run(emit, nil)
	}
	retry := agyModelRetry{emit: emit}
	err = run(retry.forward, &retry)
	if retry.modelError && ctx.Err() != nil && agyNoMCPCalls(activityPath) {
		return ctx.Err() // The startup error belongs to a canceled, unused attempt.
	}
	if err != nil || retry.blocked || !retry.modelError || !agyNoMCPCalls(activityPath) {
		retry.flush()
		return err
	}
	// runCLI has reaped attempt 1 and cleaned its group. A new command opens
	// a fresh group, using the same prompt, conversation and plugin config.
	wait := d.retryWait
	if wait == nil {
		wait = waitForAgyRetry
	}
	if err := wait(ctx); err != nil {
		if !agyNoMCPCalls(activityPath) {
			retry.flush()
		}
		return err
	}
	// Creating a file and recording a call (mkdir) compete for the same
	// path. If we win, even a late call from the old bridge is rejected.
	seal, err := os.OpenFile(activityPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		retry.flush()
		return nil
	}
	if err := seal.Close(); err != nil {
		return err
	}
	delete(bridge.Env, mcp.ToolActivityPathEnv)
	return run(emit, nil)
}

func agyPluginDir(ctxDir string) string {
	return filepath.Join(ctxDir, ".agents", "plugins", "project-hub")
}

func (d agyDriver) runWorkspaceCLI(ctx context.Context, req model.TurnRequest, bridge mcpServer, resolvedModel, resolvedEffort string, emit func(model.DriverEvent), retry *agyModelRetry) error {
	pluginDir := agyPluginDir(req.CtxDir)
	if err := os.MkdirAll(pluginDir, 0700); err != nil {
		return err
	}
	if err := writePrivateFile(filepath.Join(req.CtxDir, "AGENTS.md"), []byte(req.SystemContext)); err != nil {
		return err
	}
	if err := writePrivateFile(filepath.Join(pluginDir, "plugin.json"), []byte(`{"name":"project-hub"}`)); err != nil {
		return err
	}

	mcpConfig := filepath.Join(pluginDir, "mcp_config.json")
	if err := writeMCPConfig(mcpConfig, bridge); err != nil {
		return err
	}

	args := []string{"-p", req.Instruction(), "--output-format", "stream-json"}
	if req.Sandbox != nil || req.ExecPolicy.ConfiguresEnv() {
		args = append(args, "--no-server")
	}
	args = appendModel(args, "--model", resolvedModel)
	if d.validEffort(resolvedModel, resolvedEffort) {
		args = append(args, "--effort", resolvedEffort)
	}
	if workerReadOnly(req) {
		args = append(args, "--mode", "plan")
	} else if req.UnrestrictedMode {
		args = append(args, "--dangerously-skip-permissions")
	} else {
		// agy prefixes plugin MCP servers with the plugin name. Scope this
		// session grant to the Terrace bridge and leave host tools unchanged.
		args = append(args, "--settings", `{"permissions":{"allow":["mcp(project-hub_project_hub/*)"]}}`)
	}
	args = append(args, "--add-dir", req.CtxDir)
	args = appendExtraDirs(args, req, true)
	if req.RemoteSessionID != "" {
		args = append(args, "--conversation", req.RemoteSessionID)
	}

	return d.runAttempt(ctx, req, args, emit, retry)
}

func waitForAgyRetry(ctx context.Context) error {
	timer := time.NewTimer(1500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func agyNoMCPCalls(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func (d agyDriver) runAttempt(ctx context.Context, req model.TurnRequest, args []string, emit func(model.DriverEvent), retry *agyModelRetry) error {
	stream := agyStream{
		turnStream: turnStream{emit: emit, token: req.MCPToken},
		sessionID:  req.RemoteSessionID,
		resumedID:  req.RemoteSessionID,
	}
	cmd := exec.Command(d.bin, args...)
	if req.Role == "chat" {
		cmd.Env = chatEnv(req, "agy")
		var input bytes.Buffer
		if err := json.NewEncoder(&input).Encode(object{"event": "user", "message": object{"role": "user", "content": req.SystemContext + "\n\n" + req.Instruction()}}); err != nil {
			return err
		}
		cmd.Stdin = &input
	} else {
		cmd.Env = driverExecEnv(req)
	}
	cmd.Dir = req.Workdir
	result, err := runTurnCLI(ctx, cmd, req, req.OnProcess, nil, &cliTerminal{stream: &stream.turnStream, grace: d.terminalGrace}, func(event object) {
		if retry != nil {
			retry.observe(event)
		}
		stream.consume(event)
	})
	if err == nil {
		if result.exitErr == nil && !stream.terminal {
			stream.finish(d.Name(), result, stream.resolveFinalReply(""))
		} else {
			if retry != nil && !stream.terminal && !agyStderrModelError(result.stderr) {
				retry.block()
			}
			stream.finish(d.Name(), result, "")
		}
	}
	return err
}

// Hold startup metadata and a matching error while deciding whether this
// attempt can be retried. Forward progress immediately and disable retry.
type agyModelRetry struct {
	emit       func(model.DriverEvent)
	pending    []model.DriverEvent
	blocked    bool
	modelError bool
}

func (r *agyModelRetry) observe(event object) {
	if r.blocked {
		return
	}
	payload := event
	switch event["event"] {
	case "init", "usage", "error":
	case "result", "done":
		if result := asObject(event["result"]); len(result) > 0 {
			payload = result
		}
		if firstText(payload["response"], event["response"]) != "" {
			r.block()
			return
		}
	default:
		// Includes step updates, thoughts, and tools even when the stream
		// decoder does not render that particular event.
		r.block()
		return
	}
	reportedUsage := asObject(payload["usage"])
	if reportedUsage == nil {
		reportedUsage = payload
	}
	usage := normalizeUsage(reportedUsage, "thinking_tokens", "cache_read_tokens")
	for _, key := range []string{"input_tokens", "output_tokens", "thinking_tokens", "cache_read_tokens", "cache_creation_tokens"} {
		if count, _ := usage[key].(int); count != 0 {
			r.block()
			return
		}
	}
	if cost, _ := usage["cost_usd"].(float64); cost > 0 {
		r.block()
	}
}

func (r *agyModelRetry) forward(event model.DriverEvent) {
	if !r.blocked {
		switch event.Type {
		case "session_id", "usage":
			r.pending = append(r.pending, event)
			return
		case "error":
			if agyKnownModelError(asString(event.Data["error"])) {
				r.modelError = true
				r.pending = append(r.pending, event)
				return
			}
		}
		r.block()
	}
	r.emit(event)
}

func agyKnownModelError(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "invalid model selection") &&
		strings.Contains(message, "is not recognized as a known model")
}

func agyStderrModelError(stderr string) bool {
	stderr = strings.TrimSpace(stderr)
	last := strings.ToLower(strings.TrimSpace(stderr[strings.LastIndexByte(stderr, '\n')+1:]))
	last = strings.TrimSpace(strings.TrimPrefix(last, "error:"))
	return strings.HasPrefix(last, "invalid model selection") && agyKnownModelError(last)
}

func (r *agyModelRetry) block() {
	r.blocked = true
	r.flush()
}

func (r *agyModelRetry) flush() {
	for _, event := range r.pending {
		r.emit(event)
	}
	r.pending = nil
}

type agyStream struct {
	turnStream
	currentStepKey    string
	currentText       strings.Builder
	settledReplies    []string
	activeTools       map[string]bool
	activeThoughtID   string
	lastPromotedID    string
	lastPromotedText  string
	commentarySeq     int
	thoughtSeq        int
	sessionID         string
	resumedID         string
	lastContextTokens int
	contextWindow     int
}

// A new model step or a background tool finishing can end a reply.
// Only text from the next step can become pre-tool commentary.
func (s *agyStream) settleCurrentText() {
	raw := s.currentText.String()
	text := strings.TrimRightFunc(raw, unicode.IsSpace)
	if text != "" {
		s.settledReplies = append(s.settledReplies, text)
	}
	if text != raw {
		s.send("text_replace", object{"text": s.visibleReply("")})
	}
	s.currentText.Reset()
	s.currentStepKey = ""
}

func (s *agyStream) visibleReply(text string) string {
	if len(s.settledReplies) == 0 {
		return text
	}
	settled := strings.Join(s.settledReplies, "\n\n")
	if text == "" {
		return settled
	}
	return settled + "\n\n" + text
}

// A full-turn CLI result can use different separators between replies.
// Require a whitespace separator or the end of the result after each reply.
func (s *agyStream) stripSettledReplies(result string) string {
	rest := strings.TrimLeftFunc(result, unicode.IsSpace)
	for _, reply := range s.settledReplies {
		tail, ok := strings.CutPrefix(rest, strings.TrimSpace(reply))
		if !ok {
			return result
		}
		rest = strings.TrimLeftFunc(tail, unicode.IsSpace)
		if tail != "" && rest == tail {
			return result
		}
	}
	// Keep streamed indentation when it is part of the last reply.
	if current := s.currentText.String(); rest != "" && strings.TrimLeftFunc(current, unicode.IsSpace) == rest {
		return current
	}
	return rest
}

func (s *agyStream) promoteCurrentText() {
	if s.currentText.Len() == 0 {
		return
	}
	trimmed := strings.TrimSpace(s.currentText.String())
	if trimmed != "" {
		s.commentarySeq++
		id := fmt.Sprintf("agy_commentary_%d", s.commentarySeq)
		s.lastPromotedID = id
		s.lastPromotedText = s.workTrace(id, "commentary", trimmed)
	}
	s.currentText.Reset()
	s.currentStepKey = ""
	s.send("text_replace", object{"text": s.visibleReply("")})
}

func (s *agyStream) thoughtID(stepKey string) string {
	if stepKey != "" {
		return "agy_thought_" + stepKey
	}
	if s.activeThoughtID == "" {
		s.thoughtSeq++
		s.activeThoughtID = fmt.Sprintf("agy_thought_%d", s.thoughtSeq)
	}
	return s.activeThoughtID
}

func (s *agyStream) resolveFinalReply(finalText string) string {
	current := s.currentText.String()
	visible := s.visibleReply(current)
	if strings.TrimSpace(finalText) == "" {
		if strings.TrimSpace(current) != "" {
			return visible
		}
		// Restore pre-tool text only when no step supplied a reply.
		finalText = ""
		if len(s.settledReplies) == 0 {
			finalText = s.lastPromotedText
		}
	} else if len(s.settledReplies) > 0 && finalText != current {
		finalText = s.stripSettledReplies(finalText)
	}
	if s.lastPromotedID != "" && strings.TrimSpace(s.redact(finalText)) == s.lastPromotedText {
		s.removeWorkTrace(s.lastPromotedID)
		s.lastPromotedID, s.lastPromotedText = "", ""
	}
	reply := s.visibleReply(finalText)
	if reply != visible {
		s.send("text_replace", object{"text": reply})
	}
	return reply
}

func (s *agyStream) consume(event object) {
	if s.terminal {
		return
	}
	switch event["event"] {
	case "init":
		if id := asString(event["conversation_id"]); id != "" {
			s.sessionID = id
			s.session(id)
		}
	case "step_update":
		step := asObject(event["step_update"])
		if id := asString(step["conversation_id"]); id != "" {
			s.sessionID = id
			s.session(id)
		}
		s.recordStepContext(step)
		stepKey := displayText(step["step_index"])
		switch step["step_type"] {
		case "thinking", "thought", "reasoning":
			s.settleCurrentText()
			id := s.thoughtID(stepKey)
			if delta := firstText(step["text_delta"], step["delta"]); delta != "" {
				s.workTraceDelta(id, "thinking", delta)
			} else if text := firstText(step["text"], step["thinking"], step["thought"]); text != "" {
				s.workTrace(id, "thinking", text)
			}
		case "agent_response":
			s.flushAllTraces()
			s.activeThoughtID = ""
			if thinking := firstText(step["thinking"], step["thought"]); strings.TrimSpace(thinking) != "" {
				s.workTrace(s.thoughtID(stepKey), "thinking", thinking)
				s.activeThoughtID = ""
			}
			if stepKey != "" && s.currentStepKey != "" && stepKey != s.currentStepKey {
				s.settleCurrentText()
			}
			if delta := asString(step["text_delta"]); delta != "" {
				if stepKey != "" {
					s.currentStepKey = stepKey
				}
				first := s.currentText.Len() == 0
				s.currentText.WriteString(delta)
				if first && len(s.settledReplies) > 0 {
					delta = "\n\n" + delta
				}
				if strings.TrimSpace(s.currentText.String()) != "" {
					s.lastPromotedID, s.lastPromotedText = "", ""
				}
				s.send("text_delta", object{"delta": delta})
			} else if text := asString(step["text"]); text != "" {
				if stepKey != "" {
					s.currentStepKey = stepKey
				}
				s.currentText.Reset()
				s.currentText.WriteString(text)
				if strings.TrimSpace(s.currentText.String()) != "" {
					s.lastPromotedID, s.lastPromotedText = "", ""
				}
				s.send("text_replace", object{"text": s.visibleReply(text)})
			}
		case "tool":
			// A CLI tool can first appear as DONE, or complete long after
			// its ACTIVE step. Only its first notification starts a tool.
			if !s.activeTools[stepKey] {
				s.flushAllTraces()
				s.activeThoughtID = ""
				s.promoteCurrentText()
			}
			if step["state"] == "ACTIVE" && stepKey != "" {
				if s.activeTools == nil {
					s.activeTools = make(map[string]bool)
				}
				s.activeTools[stepKey] = true
			} else if s.activeTools[stepKey] {
				s.settleCurrentText()
				delete(s.activeTools, stepKey)
			}
			s.tool(step)
		}
	case "result", "done":
		result := asObject(event["result"])
		if len(result) == 0 {
			result = event
		}
		if id := asString(result["conversation_id"]); id != "" {
			s.sessionID = id
			s.session(id)
		}
		s.resultUsage(result)
		if status := firstText(result["status"], "SUCCESS"); status != "SUCCESS" {
			s.fail(firstText(errorText(result["error"]), "agy exited with status "+status))
			return
		}
		s.done(s.resolveFinalReply(asString(result["response"])))
	case "error":
		s.fail(firstText(errorText(event["error"]), event["message"], "agy execution error"))
	}
}

func (s *agyStream) recordStepContext(step object) {
	if ctxTok := tokens(step["context_tokens"]); ctxTok > 0 {
		s.lastContextTokens = ctxTok
	} else if u := asObject(step["usage"]); len(u) > 0 {
		if ctxTok := tokens(u["context_tokens"]); ctxTok > 0 {
			s.lastContextTokens = ctxTok
		} else {
			cacheCreate := max(
				tokens(u["cache_creation_tokens"]),
				tokens(u["cache_creation_input_tokens"]),
				tokens(u["cache_write_tokens"]),
			)
			if ctxTok := tokens(u["input_tokens"]) + tokens(u["cache_read_tokens"]) + cacheCreate; ctxTok > 0 {
				s.lastContextTokens = ctxTok
			}
		}
		if cw := tokens(u["context_window"]); cw > 0 {
			s.contextWindow = cw
		}
	}
	if cw := tokens(step["context_window"]); cw > 0 {
		s.contextWindow = cw
	}
	if cwu := asObject(step["context_window_usage"]); len(cwu) > 0 {
		if ctxTok := tokens(cwu["estimated_tokens_used"]); ctxTok > 0 {
			s.lastContextTokens = ctxTok
		}
		if cw := tokens(cwu["max_context_tokens"]); cw > 0 {
			s.contextWindow = cw
		}
	}
}

func (s *agyStream) resultUsage(result object) {
	data := normalizeUsage(asObject(result["usage"]), "thinking_tokens", "cache_read_tokens")
	if s.lastContextTokens > 0 {
		data["context_tokens"] = s.lastContextTokens
	} else if _, hasExplicit := data["context_tokens"]; !hasExplicit && s.sessionID != "" {
		if ctxTok := readAgyTranscriptContextTokens(s.sessionID); ctxTok > 0 {
			data["context_tokens"] = ctxTok
		}
	}
	if s.contextWindow > 0 {
		if _, hasWindow := data["context_window"]; !hasWindow {
			data["context_window"] = s.contextWindow
		}
	}
	if len(data) > 0 {
		data["usage_scope"] = "session"
		if s.sessionID != "" {
			data["session_id"] = s.sessionID
			data["session_resumed"] = s.sessionID == s.resumedID
		}
		s.send("usage", data)
	}
}

func (s *agyStream) tool(step object) {
	tool := asObject(step["tool_info"])
	index := displayText(step["step_index"])
	if index == "" {
		index = "None"
	}
	params := tool["parameters"]
	if params == nil {
		params = object{}
	}
	data := object{
		"id":         fmt.Sprintf("step_%s", index),
		"name":       firstText(step["tool_name"], tool["name"], "tool"),
		"parameters": params,
	}
	switch step["state"] {
	case "ACTIVE":
		s.send("tool_start", data)
	case "DONE":
		data["output"] = truncatedOutput(tool["output"])
		data["error"] = tool["error"]
		data["outcome"] = "unknown"
		if index != "None" {
			if errText, ok := tool["error"].(string); ok {
				data["outcome"] = toolOutcome(index, strings.TrimSpace(errText) != "")
			} else if errObj := asObject(tool["error"]); len(errObj) > 0 {
				data["outcome"] = "failure"
			}
		}
		data["duration_seconds"] = step["duration_seconds"]
		s.send("tool_done", data)
	}
}
