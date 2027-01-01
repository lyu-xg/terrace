package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

var errAgyNoACP = errors.New("agy ACP unavailable")

// agyDriver is copied by the registry. Scope active subprocesses to the same
// configured driver and thread, including in a detached supervisor.
type agyKey struct {
	cliDriver
	thread string
}

var agyActive sync.Map // agyKey -> *agyACP

type agyCorrection struct {
	ctx    context.Context
	text   string
	answer chan error
}

func (agyDriver) SupportsNativeSteer() bool { return true }

func (d agyDriver) SteerActiveTurn(ctx context.Context, threadID, prompt string) (bool, error) {
	v, ok := agyActive.Load(agyKey{d.cliDriver, threadID})
	if !ok {
		return false, nil
	}
	a := v.(*agyACP)
	c := agyCorrection{ctx, prompt, make(chan error, 1)}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-a.closed:
		return false, nil
	case a.steer <- c:
	}
	// After handing off, only the stream knows whether a frame was written.
	// Returning on caller cancellation here could cause a duplicate restart.
	err := <-c.answer
	return err == nil, err
}

type agyACP struct {
	agyStream
	stdin           *os.File
	writeMu         sync.Mutex
	frames          chan object
	steer           chan agyCorrection
	closed          chan struct{}
	writeErr        chan error
	rejectedTools   []string
	rejectedCount   int
	unrestricted    bool
	promptID        int
	mediaRetryText  string // Cleared permanently on progress, steer or retry.
	pending         *agyCorrection
	previousDone    bool
	messageID       string
	stepEnded       bool
	tools           map[string]object
	buffered        []object
	usage, snapshot object
}

func (a *agyACP) write(frame object) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	if err = a.stdin.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	_, err = a.stdin.Write(append(data, '\n'))
	if err != nil {
		// Never append another frame to a partial write.
		_ = a.stdin.Close()
	}
	return err
}

func (a *agyACP) request(id int, method string, params object) error {
	return a.write(object{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
}

func (a *agyACP) recordRejection(name string) {
	a.rejectedCount++
	if len(a.rejectedTools) >= 5 {
		return
	}
	if len(name) > 96 || strings.ContainsAny(name, "\r\n") {
		name = "unknown tool"
	}
	name = a.redact(name)
	if !slices.Contains(a.rejectedTools, name) {
		a.rejectedTools = append(a.rejectedTools, name)
	}
}

// ACP requests share stdout with replies. Answer on a separate writer so
// backpressure on stdin cannot prevent the child from draining stdout.
func (a *agyACP) callback(frame object) {
	reply := object{"jsonrpc": "2.0", "id": frame["id"]}
	if frame["method"] != "session/request_permission" {
		reply["error"] = object{"code": -32601, "message": "method not found"}
	} else {
		p := asObject(frame["params"])
		a.mediaRetryText = "" // A permission request can precede tool_call.
		tool := asObject(p["toolCall"])
		args := asObject(tool["rawInput"])
		allow := a.unrestricted || (tool["name"] == "call_mcp_tool" && args["ServerName"] == "project_hub")
		outcome := object{"outcome": "cancelled"}
		if p["sessionId"] == a.sessionID && a.sessionID != "" {
			if !allow {
				a.recordRejection(firstText(tool["name"], "unknown tool"))
			}
			for _, v := range asArray(p["options"]) {
				opt := asObject(v)
				if (allow && opt["kind"] == "allow_once") || (!allow && opt["kind"] == "reject_once") {
					outcome = object{"outcome": "selected", "optionId": opt["optionId"]}
					break
				}
			}
		}
		reply["result"] = object{"outcome": outcome}
	}
	go func() {
		if err := a.write(reply); err != nil {
			select {
			case a.writeErr <- err:
			case <-a.closed:
			}
		}
	}()
}

func (d agyDriver) runACP(ctx context.Context, req model.TurnRequest, bridge mcpServer, name, effort string, emit func(model.DriverEvent), retry *agyModelRetry) error {
	input, stdin, err := os.Pipe()
	if err != nil {
		return err
	}
	defer input.Close()
	defer stdin.Close()
	a := &agyACP{
		agyStream: agyStream{turnStream: turnStream{emit: emit, token: req.MCPToken}},
		stdin:     stdin, frames: make(chan object, 16), steer: make(chan agyCorrection), closed: make(chan struct{}), writeErr: make(chan error, 1),
		unrestricted: req.UnrestrictedMode, tools: map[string]object{}, usage: object{},
	}
	// Give a real Stop a chance to cancel the server-side session before
	// runCLI tears down the process group. Also bound a child that ignores EOF.
	procCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	args := []string{"acp", "--stdio"}
	if req.UnrestrictedMode {
		args = append(args, "--dangerously-skip-permissions")
	}
	cmd := exec.Command(d.bin, args...)
	cmd.Env = driverExecEnv(req)
	cmd.Dir, cmd.Stdin = req.Workdir, input
	// ACP registers project_hub directly. Remove any previous CLI plugin
	// before agy can discover a second bridge with stale credentials.
	if err := os.RemoveAll(agyPluginDir(req.CtxDir)); err != nil {
		return fmt.Errorf("remove stale agy project-hub plugin: %w", err)
	}
	// ACP receives current instructions via systemPrompt.append.
	if err := os.Remove(filepath.Join(req.CtxDir, "AGENTS.md")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale agy AGENTS.md: %w", err)
	}
	var result processResult
	var runErr error
	exited := make(chan struct{})
	eof := sync.OnceFunc(func() { close(a.frames) })
	go func() {
		defer close(exited)
		defer eof()
		result, runErr = runTurnCLI(procCtx, cmd, req, func(cmd *exec.Cmd) {
			_ = input.Close()
			if req.OnProcess != nil {
				req.OnProcess(cmd)
			}
		}, nil, &cliTerminal{onEOF: eof}, func(frame object) {
			select {
			case a.frames <- frame:
			case <-a.closed:
			}
		})
	}()
	err = a.loop(ctx, req, bridge, name, effort, agyKey{d.cliDriver, req.ThreadID})
	close(a.closed)
	if ctx.Err() != nil && a.sessionID != "" && a.promptID != 0 {
		_ = a.write(object{"jsonrpc": "2.0", "method": "session/cancel", "params": object{"sessionId": a.sessionID}})
	}
	_ = stdin.Close()
	timer := time.AfterFunc(drainGrace, stop)
	<-exited
	timer.Stop()
	if a.pending != nil {
		a.pending.answer <- model.ErrSteerDeliveryUnknown
		err = fmt.Errorf("%w: %v", model.ErrSteerDeliveryUnknown, err)
	}
	if ctx.Err() != nil {
		a.emitUsage()
		return ctx.Err()
	}
	// Fall back only before any prompt could have been delivered.
	if a.promptID == 0 && (errors.Is(err, errAgyNoACP) || (a.sessionID == "" && strings.Contains(strings.ToLower(result.stderr), `unknown command "acp"`))) {
		return errAgyNoACP
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		return runErr
	}
	if errors.Is(err, io.EOF) && strings.TrimSpace(result.stderr) != "" {
		err = errors.New(diagnosticText(result.stderr))
	}
	if retry != nil && (a.promptID > 10 || len(a.snapshot) > 0 || len(a.usage) > 0) {
		retry.block()
	}
	a.emitUsage()
	if err != nil {
		a.fail("agy ACP: " + err.Error())
	} else {
		content := a.resolveFinalReply("")
		if a.rejectedCount > 0 && strings.TrimSpace(content) == "" {
			return fmt.Errorf("agy ACP: restricted mode blocked %d tool request(s) (%s) and the turn returned no reply. Check permissions on the isolated runner", a.rejectedCount, strings.Join(a.rejectedTools, ", "))
		}
		a.done(content)
	}
	return nil
}

func agySessionParams(req model.TurnRequest, bridge mcpServer) object {
	env := make([]object, 0, len(bridge.Env))
	for k, v := range bridge.Env {
		env = append(env, object{"name": k, "value": v})
	}
	server := object{"name": "project_hub", "command": bridge.Command, "args": bridge.Args, "env": env}
	dirs := []string{}
	for _, dir := range req.ExtraDirs {
		if dir != "" && dir != req.Workdir {
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				dirs = append(dirs, dir)
			}
		}
	}
	return object{"cwd": req.Workdir, "additionalDirectories": dirs, "mcpServers": []object{server},
		"_meta": object{"antigravity": object{"systemPrompt": object{"append": req.SystemContext}}}}
}

func agyPrompt(req model.TurnRequest) []object {
	text, images := inlineMedia(req, inlineEncodedBudget)
	blocks := []object{{"type": "text", "text": text}}
	for _, img := range images {
		blocks = append(blocks, object{"type": "image", "mimeType": img.mime, "data": img.data})
	}
	return blocks
}

// Only startup uses lockstep requests. Once a prompt is in flight the
// same event loop owns both steer admission and output ordering.
func (a *agyACP) call(ctx context.Context, id int, method string, params object) (object, error) {
	if err := a.request(id, method, params); err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-a.writeErr:
			return nil, err
		case frame, ok := <-a.frames:
			if !ok {
				return nil, io.EOF
			}
			if frame["method"] != nil {
				if frame["id"] != nil {
					a.callback(frame)
				}
				continue
			}
			if tokens(frame["id"]) != id {
				continue
			}
			if e := asObject(frame["error"]); e != nil {
				if id == 1 && tokens(e["code"]) == -32601 {
					return nil, errAgyNoACP
				}
				return nil, errors.New(firstText(e["message"], "RPC rejected"))
			}
			return asObject(frame["result"]), nil
		}
	}
}

func agyACPModel(models object, name, effort string) string {
	// Prefer the catalog's exact id. An ungrouped model may itself be
	// the prefix of another model (for example, a named variant).
	var fallback string
	for _, v := range asArray(models["availableModels"]) {
		variant := asString(asObject(v)["modelId"])
		if effort != "" && variant == name+"-"+effort {
			return variant
		}
		if variant == name {
			fallback = name
		}
		if fallback == "" && effort == "" {
			if suffix, ok := strings.CutPrefix(variant, name+"-"); ok {
				switch suffix {
				case "low", "medium", "high", "xhigh", "max", "ultra":
					fallback = variant
				}
			}
		}
	}
	return firstText(fallback, name)
}

func (a *agyACP) connect(ctx context.Context, req model.TurnRequest, bridge mcpServer, name, effort string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	init, err := a.call(ctx, 1, "initialize", object{"protocolVersion": 1, "clientCapabilities": object{}})
	if err != nil {
		return err
	}
	caps := asObject(init["agentCapabilities"])
	ag := asObject(asObject(caps["_meta"])["antigravity"])
	if asObject(ag["systemPrompt"])["append"] != true {
		return errAgyNoACP
	}
	p := agySessionParams(req, bridge)
	method := "session/new"
	if req.RemoteSessionID != "" {
		if asObject(caps["sessionCapabilities"])["resume"] == nil {
			return errAgyNoACP
		}
		method = "session/resume"
		p["sessionId"] = req.RemoteSessionID
	}
	session, err := a.call(ctx, 2, method, p)
	if err != nil {
		return err
	}
	a.sessionID = firstText(session["sessionId"], req.RemoteSessionID)
	if a.sessionID == "" || (req.RemoteSessionID != "" && req.RemoteSessionID != a.sessionID) {
		return errors.New("invalid session id")
	}
	if name != "" {
		modelID := agyACPModel(asObject(session["models"]), name, effort)
		_, err = a.call(ctx, 3, "session/set_model", object{"sessionId": a.sessionID, "modelId": modelID})
		if err != nil {
			return err
		}
	}
	return nil
}

// Only size rejections qualify. In particular, an unrelated rate limit
// must never trigger a second prompt.
var agyMediaLimit = regexp.MustCompile(`(?i)\b(media|images?|prompt)( (payload|size|data|content|bytes|length|count))* (exceeds?\b|too large\b|is too large\b|(?:[0-9.]+\s*[kmgt]?i?b )?limit\b)`)

func (a *agyACP) loop(ctx context.Context, req model.TurnRequest, bridge mcpServer, name, effort string, key agyKey) error {
	if err := a.connect(ctx, req, bridge, name, effort); err != nil {
		return err
	}
	blocks := agyPrompt(req)
	if req.ThreadID != "" {
		if _, busy := agyActive.LoadOrStore(key, a); busy {
			return errors.New("agy turn already active")
		}
		defer agyActive.Delete(key)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Only the initial request carries images. Retain its text alone and
	// disarm the fallback as soon as any work might have started.
	if len(blocks) > 1 {
		a.mediaRetryText = asString(blocks[0]["text"]) + "\n[Inline images omitted because the prompt exceeded the media size limit.]"
	}
	a.promptID = 10
	if err := a.request(a.promptID, "session/prompt", object{"sessionId": a.sessionID, "prompt": blocks}); err != nil {
		return err
	}
	a.session(a.sessionID)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-a.writeErr:
			return err
		case c := <-a.steer:
			if err := c.ctx.Err(); err != nil {
				c.answer <- err
				continue
			}
			if a.pending != nil {
				c.answer <- errors.New("steer already pending")
				continue
			}
			a.mediaRetryText = ""
			blocks := []object{{"type": "text", "text": c.text}}
			if err := a.request(a.promptID+1, "session/prompt", object{"sessionId": a.sessionID, "prompt": blocks}); err != nil {
				c.answer <- err
				return err
			}
			a.pending = &c
			a.previousDone = false
			a.promptID++
		case frame, ok := <-a.frames:
			if !ok {
				return io.EOF
			}
			if frame["method"] != nil {
				if frame["id"] != nil {
					a.callback(frame)
					continue
				}
				p := asObject(frame["params"])
				if frame["method"] == "session/update" && p["sessionId"] == a.sessionID {
					a.update(asObject(p["update"]))
				}
				continue
			}
			id := tokens(frame["id"])
			if id != a.promptID && (a.pending == nil || id != a.promptID-1) {
				continue
			}
			if e := asObject(frame["error"]); e != nil {
				message := a.redact(firstText(e["message"], "RPC rejected"))
				activity := bridge.Env[mcp.ToolActivityPathEnv]
				if a.mediaRetryText != "" && id == a.promptID && ctx.Err() == nil &&
					agyMediaLimit.MatchString(message) && (activity == "" || agyNoMCPCalls(activity)) {
					textOnly := []object{{"type": "text", "text": a.mediaRetryText}}
					a.mediaRetryText = ""
					a.promptID++
					if err := a.request(a.promptID, "session/prompt", object{"sessionId": a.sessionID, "prompt": textOnly}); err != nil {
						return err
					}
					continue
				}
				err := errors.New(message)
				if a.pending != nil && id == a.promptID {
					a.pending.answer <- err
					a.pending = nil
				}
				return err
			}
			r := asObject(frame["result"])
			if usage := asObject(r["usage"]); len(usage) > 0 {
				a.commitUsage(usage)
			}
			superseded := id != a.promptID
			if reason := r["stopReason"]; reason != "end_turn" && !(superseded && reason == "cancelled") {
				return fmt.Errorf("unexpected stop reason %q", reason)
			}
			if superseded {
				a.previousDone = true
				continue
			}
			if a.pending != nil {
				a.accept()
			}
			return nil
		}
	}
}

// 1.6.4 answers the superseded request before it drains the old model
// step. Its end_turn alone says nothing about the next chunk's owner.
func (a *agyACP) update(u object) {
	kind := asString(u["sessionUpdate"])
	if kind == "usage_update" {
		a.lastContextTokens = tokens(u["used"])
		a.contextWindow = tokens(u["size"])
		if usage := asObject(asObject(asObject(u["_meta"])["antigravity"])["turnUsage"]); len(usage) > 0 {
			a.snapshot = usage
			a.stepEnded = true
		}
		return
	}
	msg := asString(u["messageId"])
	toolID := asString(u["toolCallId"])
	switch kind {
	case "tool_call", "tool_call_update":
		a.mediaRetryText = ""
	case "agent_message_chunk", "agent_thought_chunk":
		if toolID != "" || asString(asObject(u["content"])["text"]) != "" {
			a.mediaRetryText = ""
		}
	default:
		return
	}
	if a.pending != nil {
		// A new step may arrive before the old tool's terminal notification.
		// Hold that step until all previous tool completions have been emitted.
		if toolID != "" && a.tools[toolID] != nil {
			a.toolUpdate(u)
			if len(a.tools) == 0 && a.previousDone && len(a.buffered) > 0 {
				a.accept()
			}
			return
		}
		// Before the old prompt resolves, new tool IDs can still be parallel
		// calls from that prompt. Afterwards, keep draining anonymous thoughts.
		fresh := toolID != "" || (msg != "" && msg != a.messageID) || a.stepEnded ||
			(kind == "agent_thought_chunk" && a.currentText.Len() > 0) ||
			(a.messageID == "" && a.currentText.Len() == 0 && a.activeThoughtID == "")
		if len(a.buffered) > 0 || (a.previousDone && fresh) {
			a.buffered = append(a.buffered, u)
			if len(a.tools) == 0 && a.previousDone {
				a.accept()
			}
			return
		}
	}
	a.stepEnded = false
	if toolID != "" {
		a.toolUpdate(u)
		return
	}
	a.messageID = msg
	step := "agent_response"
	if kind == "agent_thought_chunk" {
		step = "thinking"
	}
	a.consume(object{"event": "step_update", "step_update": object{"step_type": step, "step_index": msg, "text_delta": asObject(u["content"])["text"]}})
}

func (a *agyACP) accept() {
	a.flushAllTraces()
	a.currentText.Reset()
	a.settledReplies = nil
	a.rejectedTools, a.rejectedCount = nil, 0
	a.currentStepKey, a.messageID, a.activeThoughtID = "", "", ""
	a.lastPromotedID, a.lastPromotedText = "", ""
	a.stepEnded = false
	a.send(SteerAcceptedEvent, object{})
	a.pending.answer <- nil
	a.pending = nil
	for _, u := range a.buffered {
		a.update(u)
	}
	a.buffered = nil
}

func (a *agyACP) toolUpdate(u object) {
	id := asString(u["toolCallId"])
	data := a.tools[id]
	if data == nil {
		a.flushAllTraces()
		a.promoteCurrentText()
		a.activeThoughtID = ""
		args := asObject(u["rawInput"])
		if args == nil {
			args = asObject(u["args"])
		}
		data = object{"id": id, "name": firstText(u["name"], u["title"], "tool"), "parameters": args}
		a.tools[id] = data
		a.send("tool_start", data)
	}
	switch u["status"] {
	case "completed", "failed", "cancelled":
		a.settleCurrentText()
		delete(a.tools, id)
		output := u["rawOutput"]
		if output == nil {
			output = u["content"]
		}
		done := object{"id": id, "name": data["name"], "parameters": data["parameters"], "output": a.redact(truncatedOutput(output)), "outcome": "success"}
		if u["status"] != "completed" {
			done["outcome"] = "failure"
			done["error"] = firstText(done["output"], u["status"])
		}
		a.send("tool_done", done)
	}
}

// turnUsage is a rolling snapshot, often spanning several soft prompts.
// Superseded prompts can resolve without usage. Only an actual result
// closes a counter interval. Keep the last snapshot for interrupted turns.
func (a *agyACP) commitUsage(raw object) {
	for dst, src := range map[string]string{"input_tokens": "inputTokens", "output_tokens": "outputTokens", "thinking_tokens": "thoughtTokens", "cache_read_tokens": "cachedReadTokens", "cache_creation_tokens": "cachedWriteTokens"} {
		if raw[src] != nil {
			n, _ := a.usage[dst].(int)
			a.usage[dst] = n + max(0, tokens(raw[src]))
		}
	}
	a.snapshot = nil
}

func (a *agyACP) emitUsage() {
	a.commitUsage(a.snapshot)
	if a.lastContextTokens > 0 {
		a.usage["context_tokens"] = a.lastContextTokens
	}
	if a.contextWindow > 0 {
		a.usage["context_window"] = a.contextWindow
	}
	if len(a.usage) > 0 {
		a.usage["usage_scope"] = "turn"
		a.send("usage", a.usage)
	}
}
