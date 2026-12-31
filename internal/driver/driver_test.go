package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

const recordingCLI = `
printf '%s\000' "$@" > argv
for last do :; done
if [ "$last" = "-" ]; then
	cat > prompt.stdin
fi
cat events.jsonl
`

func writeFixture(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFixture(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mockCLI(t *testing.T, req model.TurnRequest, name, script string) model.AgentDriver {
	t.Helper()
	if name == "agy" {
		// These fixtures implement only the legacy print interface.
		script = `if [ "${1:-}" = acp ]; then echo 'unknown command "acp"' >&2; exit 1; fi
` + script
	}
	bin := filepath.Join(req.Workdir, "mock-"+name)
	// Catalog probes run the CLI from the package directory; keep every
	// relative write in the fixture directory instead.
	writeFixture(t, bin, "#!/bin/sh\nset -eu\ncd \"$(dirname \"$0\")\"\n"+script+"\n", 0700)
	cfg := &config.Config{}
	switch name {
	case "agy":
		cfg.AgyBin = bin
	case "codex":
		cfg.CodexBin = bin
	case "claude":
		cfg.ClaudeBin = bin
	case "pi":
		cfg.PiBin = bin
	}
	registry := NewRegistry(cfg)
	driver, err := registry.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return driver
}

func fixtureRequest(t *testing.T) model.TurnRequest {
	t.Helper()
	dir := t.TempDir()
	return model.TurnRequest{
		ProjectID:     "project-fixture",
		ThreadID:      "thread-fixture",
		Role:          "coordinator",
		Workdir:       dir,
		CtxDir:        filepath.Join(dir, "context"),
		Prompt:        "Read the fixture.",
		TurnContext:   "[Terrace turn origin: direct user message]",
		SystemContext: "# Standing instructions\nUse the fixture.",
		HubSock:       filepath.Join(dir, "hub.sock"),
		MCPToken:      "capability-fixture",
		MCPBridgeCmd:  []string{"bridge command", "arg with \"quotes\"", "second arg"},
	}
}

func runTurn(t *testing.T, driver model.AgentDriver, req model.TurnRequest) []model.DriverEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var events []model.DriverEvent
	if err := driver.RunTurn(ctx, req, func(event model.DriverEvent) {
		events = append(events, event)
	}); err != nil {
		t.Fatal(err)
	}
	return events
}

func recordedArgs(t *testing.T, req model.TurnRequest) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(readFixture(t, filepath.Join(req.Workdir, "argv")), "\x00"), "\x00")
}

func eventData(t *testing.T, events []model.DriverEvent, kind string) object {
	t.Helper()
	for _, event := range events {
		if event.Type == kind {
			return event.Data
		}
	}
	t.Fatalf("missing %s in %v", kind, eventTypes(events))
	return nil
}

func eventTypes(events []model.DriverEvent) []string {
	types := make([]string, 0, len(events))
	for _, event := range events {
		types = append(types, event.Type)
	}
	return types
}

func joinedDeltas(events []model.DriverEvent) string {
	var text strings.Builder
	for _, event := range events {
		if event.Type == "text_delta" {
			text.WriteString(asString(event.Data["delta"]))
		}
	}
	return text.String()
}

func requireArg(t *testing.T, args []string, flag, value string) {
	t.Helper()
	for i, arg := range args {
		if arg == flag && i+1 < len(args) && args[i+1] == value {
			return
		}
	}
	t.Errorf("missing %q %q in %v", flag, value, args)
}

func testBridgeFile(t *testing.T, path string, req model.TurnRequest) {
	t.Helper()
	var cfg struct {
		MCPServers map[string]mcpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(readFixture(t, path)), &cfg); err != nil {
		t.Fatal(err)
	}
	server, exists := cfg.MCPServers["project_hub"]
	if !exists || len(cfg.MCPServers) != 1 {
		t.Fatalf("unexpected MCP servers: %v", cfg.MCPServers)
	}
	if server.Command != req.MCPBridgeCmd[0] || !slices.Equal(server.Args, req.MCPBridgeCmd[1:]) {
		t.Errorf("wrong MCP bridge command: %+v", server)
	}
	wantEnv := map[string]string{
		"TERRACE_HUB_SOCK": req.HubSock, "TERRACE_MCP_TOKEN": req.MCPToken,
		"TERRACE_THREAD_ROLE": req.Role, "TERRACE_FORWARD_ASK": strconv.FormatBool(req.CanForwardAsk),
	}
	if req.ChannelBound {
		wantEnv["TERRACE_CHANNEL_BOUND"] = "true"
	}
	if !maps.Equal(server.Env, wantEnv) {
		t.Errorf("wrong MCP environment: %+v", server.Env)
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0600 {
		t.Errorf("MCP config permissions = %v, want 0600", stat.Mode().Perm())
	}
}

func TestRegistryAndDefaultBridge(t *testing.T) {
	registry := NewRegistry(&config.Config{})
	for _, name := range []string{"agy", "codex", "claude", "pi"} {
		driver, err := registry.Get(name)
		if err != nil || driver.Name() != name || !driver.SupportsNativeSteer() {
			t.Fatalf("expected native steer driver for %q: %v, %v", name, driver, err)
		}
		if steered, err := driver.SteerActiveTurn(context.Background(), "thread", "steer"); steered || err != nil {
			t.Fatalf("unexpected inactive native steer for %q: %v, %v", name, steered, err)
		}
	}
	if _, err := registry.Get("unknown"); err == nil {
		t.Fatal("unknown driver accepted")
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := bridgeConfig(model.TurnRequest{})
	if err != nil || bridge.Command != executable || !slices.Equal(bridge.Args, []string{"mcp-bridge"}) {
		t.Fatalf("unexpected default bridge: %+v, %v", bridge, err)
	}
}

func TestAgyStreamContextAndLargeLine(t *testing.T) {
	req := fixtureRequest(t)
	req.Model = "gemini-2.5-pro-high"
	req.RemoteSessionID = "conv-prev"
	extra := t.TempDir()
	req.ExtraDirs = []string{req.Workdir, filepath.Join(extra, "missing"), extra}

	// The tool completion record is larger than two megabytes. Its output
	// stays within the wire contract's 4,000-character display limit.
	fixture := `not json
{"event":"init","conversation_id":"conv-123"}
{"event":"step_update","step_update":{"conversation_id":"conv-123","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"echo hi"}}}}
{"event":"step_update","step_update":{"conversation_id":"conv-123","step_index":1,"state":"DONE","step_type":"tool","duration_seconds":0.4,"tool_info":{"name":"run_command","output":"` + strings.Repeat("字", 750000) + `"}}}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"Hello "}}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"world!"}}
{"event":"result","result":{"conversation_id":"conv-123","status":"SUCCESS","response":"Hello world!","usage":{"input_tokens":100,"output_tokens":20,"thinking_tokens":5,"cache_read_tokens":8}}}`
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
	driver := mockCLI(t, req, "agy", recordingCLI)
	events := runTurn(t, driver, req)
	wantTypes := []string{"session_id", "session_id", "tool_start", "session_id", "tool_done", "text_delta", "text_delta", "session_id", "usage", "done"}
	if got := eventTypes(events); !slices.Equal(got, wantTypes) {
		t.Fatalf("agy event types = %v, want %v", got, wantTypes)
	}
	if joinedDeltas(events) != "Hello world!" || eventData(t, events, "done")["response"] != "Hello world!" {
		t.Fatal("agy reply did not round-trip")
	}
	if metadata := eventData(t, events, "tool_start"); metadata["id"] != "step_1" ||
		asObject(metadata["parameters"])["CommandLine"] != "echo hi" {
		t.Errorf("wrong tool start: %v", metadata)
	}
	if tool := eventData(t, events, "tool_done"); tool["output"] != strings.Repeat("字", 4000) ||
		tool["duration_seconds"] != 0.4 || tool["name"] != "run_command" {
		t.Error("agy tool completion did not preserve metadata and bounded Unicode output")
	}
	if usage := eventData(t, events, "usage"); usage["input_tokens"] != 100 ||
		usage["output_tokens"] != 20 || usage["thinking_tokens"] != 5 || usage["cache_read_tokens"] != 8 {
		t.Errorf("wrong agy usage: %v", usage)
	}
	if got := readFixture(t, filepath.Join(req.CtxDir, "AGENTS.md")); got != req.SystemContext {
		t.Errorf("AGENTS.md = %q, want %q", got, req.SystemContext)
	}
	plugin := filepath.Join(req.CtxDir, ".agents", "plugins", "project-hub")
	var metadata map[string]string
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(plugin, "plugin.json"))), &metadata); err != nil ||
		metadata["name"] != "project-hub" {
		t.Fatalf("bad agy plugin metadata: %v, %v", metadata, err)
	}
	testBridgeFile(t, filepath.Join(plugin, "mcp_config.json"), req)
	args := recordedArgs(t, req)
	requireArg(t, args, "--settings", `{"permissions":{"allow":["mcp(project-hub_project_hub/*)"]}}`)
	requireArg(t, args, "-p", req.Instruction())
	requireArg(t, args, "--model", req.Model)
	requireArg(t, args, "--conversation", req.RemoteSessionID)
	requireArg(t, args, "--add-dir", req.CtxDir)
	requireArg(t, args, "--add-dir", extra)
	if slices.Contains(args, "--dangerously-skip-permissions") || slices.Contains(args, req.Workdir) ||
		slices.Contains(args, req.ExtraDirs[1]) {
		t.Errorf("unexpected agy flags: %v", args)
	}

	req.Model = ""
	req.UnrestrictedMode = true
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"done","response":"Final fallback"}`, 0600)
	events = runTurn(t, driver, req)
	if got := eventTypes(events); !slices.Equal(got, []string{"text_replace", "done"}) ||
		events[0].Data["text"] != "Final fallback" {
		t.Fatalf("wrong agy fallback: %v", events)
	}
	if args := recordedArgs(t, req); !slices.Contains(args, "--dangerously-skip-permissions") || slices.Contains(args, "--settings") || slices.Contains(args, "--model") {
		t.Errorf("unexpected agy opt-in and CLI-default flags: %v", args)
	}

	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"step_update","step_update":{"step_type":"agent_response","text":"Full reply"}}
{"event":"result","result":{"response":"Full reply"}}`, 0600)
	events = runTurn(t, driver, req)
	if got := eventTypes(events); !slices.Equal(got, []string{"text_replace", "done"}) ||
		events[0].Data["text"] != "Full reply" {
		t.Fatalf("agy full step text did not replace once: %v", events)
	}
}

func TestAgyReadOnlyPermissions(t *testing.T) {
	req := fixtureRequest(t)
	req.ReadOnly = true
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"done","response":"Ready"}`, 0600)
	runTurn(t, mockCLI(t, req, "agy", recordingCLI), req)
	args := recordedArgs(t, req)
	requireArg(t, args, "--mode", "plan")
	if slices.Contains(args, "--settings") || slices.Contains(args, "--dangerously-skip-permissions") {
		t.Fatal(args)
	}
}

func TestAgyErrorAndBoundedStderr(t *testing.T) {
	req := fixtureRequest(t)
	driver := mockCLI(t, req, "agy", `cat events.jsonl; cat stderr.log >&2; exit 1`)
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), "", 0600)
	stderr := "START" + strings.Repeat("A", 128*1024) + "CLI failed for " + req.MCPToken
	writeFixture(t, filepath.Join(req.Workdir, "stderr.log"), stderr, 0600)
	events := runTurn(t, driver, req)
	if got := eventTypes(events); !slices.Equal(got, []string{"error"}) {
		t.Fatalf("unexpected CLI exit events: %v", got)
	}
	message := asString(events[0].Data["error"])
	if len(message) != 1500 || !strings.HasSuffix(message, "CLI failed for [redacted]") {
		t.Fatal("stderr diagnostics did not retain the bounded, redacted tail")
	}

	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"error","error":{"message":"Structured error"}}`, 0600)
	events = runTurn(t, driver, req)
	if len(events) != 1 || events[0].Type != "error" || events[0].Data["error"] != "Structured error" {
		t.Fatalf("unexpected agy error events: %v", events)
	}

	var tail stderrTail
	for _, part := range []string{stderr[:10000], stderr[10000:80000], stderr[80000:]} {
		n, err := tail.Write([]byte(part))
		if err != nil || n != len(part) {
			t.Fatalf("stderr writer accepted %d/%d bytes: %v", n, len(part), err)
		}
	}
	if len(tail) != stderrLimit || string(tail) != stderr[len(stderr)-stderrLimit:] {
		t.Fatal("stderr writer retained the wrong bytes")
	}
}

func TestAgyKnownModelRetry(t *testing.T) {
	const firstFailure = `{"event":"result","result":{"status":"ERROR","usage":{"context_tokens":342977,"input_tokens":0,"output_tokens":0,"thinking_tokens":0},"error":"invalid model selection: model rejected because it is not recognized as a known model"}}`
	const finalFailure = `{"event":"error","message":"INVALID MODEL SELECTION: second attempt is not recognized as a known model"}`
	const success = `{"event":"result","result":{"response":"Recovered reply"}}`
	const modelID = "gemini-2.5-pro-xhigh"
	tests := []struct {
		name, model, progress, stderr, second string
		mcpCall, lateMCPCall, customBridge    bool
		attempts, errors                      int
	}{
		{name: "context only", model: modelID, second: success, attempts: 2},
		{name: "lingering failure", model: modelID, second: success, attempts: 2},
		{name: "both fail", model: "gemini-2.5-pro-high", second: finalFailure, attempts: 2, errors: 1},
		{name: "stderr", model: modelID, stderr: "INVALID MODEL SELECTION: model is NOT RECOGNIZED AS A KNOWN MODEL", second: success, attempts: 2},
		{name: "stale stderr", model: modelID, stderr: "previous error: invalid model selection: model is not recognized as a known model\nfatal: disk full", attempts: 1, errors: 1},
		{name: "typo", model: modelID + "h", attempts: 1, errors: 1},
		{name: "other driver model", model: "gpt-5.4", attempts: 1, errors: 1},
		{name: "text", model: modelID, progress: `{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"Started"}}`, attempts: 1, errors: 1},
		{name: "tool start", model: modelID, progress: `{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE"}}`, attempts: 1, errors: 1},
		{name: "tool completion", model: modelID, progress: `{"event":"step_update","step_update":{"step_type":"tool","state":"DONE"}}`, attempts: 1, errors: 1},
		{name: "empty step update", model: modelID, progress: `{"event":"step_update"}`, attempts: 1, errors: 1},
		{name: "thinking event", model: modelID, progress: `{"event":"thinking","text":"Already reasoning"}`, attempts: 1, errors: 1},
		{name: "nonzero usage", model: modelID, progress: `{"event":"usage","usage":{"input_tokens":1}}`, attempts: 1, errors: 1},
		{name: "nonzero cost", model: modelID, progress: `{"event":"usage","usage":{"cost_usd":0.01}}`, attempts: 1, errors: 1},
		{name: "cache usage", model: modelID, progress: `{"event":"usage","usage":{"cache_creation_input_tokens":1}}`, attempts: 1, errors: 1},
		{name: "MCP event", model: modelID, progress: `{"event":"mcp_tool_call"}`, attempts: 1, errors: 1},
		{name: "MCP call before tool stream event", model: modelID, mcpCall: true, attempts: 1, errors: 1},
		{name: "MCP call during backoff", model: modelID, lateMCPCall: true, attempts: 1, errors: 1},
		{name: "custom bridge", model: modelID, customBridge: true, attempts: 1, errors: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := fixtureRequest(t)
			req.Model = tt.model
			if !tt.customBridge {
				req.MCPBridgeCmd = nil
			}
			writeFixture(t, filepath.Join(req.Workdir, "second.jsonl"), tt.second, 0600)
			first := tt.progress + "\n" + firstFailure
			if tt.stderr != "" {
				first = ""
			}
			writeFixture(t, filepath.Join(req.Workdir, "first.jsonl"), first, 0600)
			if tt.name == "lingering failure" {
				writeFixture(t, filepath.Join(req.Workdir, "linger"), "", 0600)
			}
			writeFixture(t, filepath.Join(req.Workdir, "stderr.log"), tt.stderr, 0600)
			if tt.mcpCall {
				writeFixture(t, filepath.Join(req.Workdir, "mark-tool-call"), "", 0600)
			}
			driver := mockCLI(t, req, "agy", `
if [ "$1" = models ]; then
	printf 'gemini-2.5-pro-high\tGemini 2.5 Pro (High)\ngemini-2.5-pro-xhigh\tGemini 2.5 Pro (XHigh)\n'
	exit 0
fi
if [ ! -e attempts ]; then
	printf '1\n' >> attempts
	if [ -e mark-tool-call ]; then
		marker=$(sed -n 's/.*"TERRACE_MCP_TOOL_ACTIVITY_PATH": "\([^"]*\)".*/\1/p' context/.agents/plugins/project-hub/mcp_config.json)
		mkdir "$marker"
	fi
	cat first.jsonl
	if [ -e linger ]; then printf "\n"; exec sleep 30; fi
	cat stderr.log >&2
	exit 1
fi
printf '2\n' >> attempts
if grep -q 'TERRACE_MCP_TOOL_ACTIVITY_PATH' context/.agents/plugins/project-hub/mcp_config.json; then
	echo 'second attempt inherited the first bridge activity path' >&2
	exit 2
fi
cat second.jsonl
`).(agyDriver)
			driver.terminalGrace = 50 * time.Millisecond
			driver.retryWait = func(context.Context) error {
				if tt.lateMCPCall {
					dirs, err := filepath.Glob(filepath.Join(req.CtxDir, ".agy-mcp-activity-*"))
					if err != nil || len(dirs) != 1 {
						t.Fatalf("activity directory during backoff: %v (%v)", dirs, err)
					}
					return os.Mkdir(filepath.Join(dirs[0], "tool-call"), 0700)
				}
				return nil
			}
			_ = driver.cfg.GetModelCatalog(true)
			events := runTurn(t, driver, req)
			if got := len(strings.Fields(readFixture(t, filepath.Join(req.Workdir, "attempts")))); got != tt.attempts {
				t.Errorf("started %d attempts, want %d; events = %v", got, tt.attempts, events)
			}
			errors := 0
			for _, event := range events {
				if event.Type == "error" {
					errors++
				}
			}
			if errors != tt.errors {
				t.Errorf("emitted %d errors, want %d; events = %v", errors, tt.errors, events)
			}
			if tt.second == success && eventData(t, events, "done")["response"] != "Recovered reply" {
				t.Errorf("lost final reply: %v", events)
			}
			if tt.second == finalFailure && !strings.Contains(asString(eventData(t, events, "error")["error"]), "second attempt") {
				t.Errorf("lost final error: %v", events)
			}
			if paths, err := filepath.Glob(filepath.Join(req.CtxDir, ".agy-mcp-activity-*")); err != nil || len(paths) != 0 {
				t.Errorf("activity directory was not cleaned: %v (%v)", paths, err)
			}
		})
	}
}

func TestAgyKnownModelRetryCanceledDuringBackoff(t *testing.T) {
	req := fixtureRequest(t)
	req.Model = "gemini-2.5-pro-xhigh"
	req.MCPBridgeCmd = nil
	d := mockCLI(t, req, "agy", `
if [ "$1" = models ]; then
	printf 'gemini-2.5-pro-high\tGemini 2.5 Pro (High)\ngemini-2.5-pro-xhigh\tGemini 2.5 Pro (XHigh)\n'
	exit 0
fi
printf 'attempt\n' >> attempts
printf '%s\n' '{"event":"error","message":"invalid model selection: model is not recognized as a known model"}'
exit 1
`).(agyDriver)
	_ = d.cfg.GetModelCatalog(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := make(chan struct{})
	d.retryWait = func(ctx context.Context) error {
		close(waiting)
		return waitForAgyRetry(ctx)
	}
	finished := make(chan error, 1)
	go func() {
		finished <- d.RunTurn(ctx, req, func(event model.DriverEvent) {
			t.Errorf("unexpected event during canceled retry: %v", event)
		})
	}()
	select {
	case <-waiting:
	case err := <-finished:
		t.Fatalf("turn exited before retry backoff: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not enter retry backoff")
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RunTurn error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("backoff did not return promptly after cancellation")
	}
	if got := readFixture(t, filepath.Join(req.Workdir, "attempts")); got != "attempt\n" {
		t.Errorf("CLI attempts = %q, want one attempt", got)
	}
}

func TestCodexExecAndResume(t *testing.T) {
	req := fixtureRequest(t)
	req.Model = "gpt-5.4"
	image := filepath.Join(req.Workdir, "sample image.png")
	req.Attachments = []model.Attachment{{IsImage: true, FilePath: image}, {FilePath: "ignored.txt"}}
	extraDir := t.TempDir()
	req.ExtraDirs = []string{req.Workdir, extraDir}
	fixture := `{"method":"item/started","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i1","type":"commandExecution","command":"ls","status":"inProgress"}}}
{"method":"item/completed","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i1","type":"commandExecution","command":"ls","aggregatedOutput":"a.go","status":"completed"}}}
{"method":"item/completed","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i2","type":"agentMessage","text":"Checking files."}}}
{"method":"item/started","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i3","type":"agentMessage","text":""}}}
{"method":"item/agentMessage/delta","params":{"threadId":"cdx-999","turnId":"turn-1","itemId":"i3","delta":"partial"}}
{"method":"item/completed","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i3","type":"agentMessage","text":"Codex reply"}}}
{"method":"item/completed","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i4","type":"agentMessage","text":" "}}}
{"method":"item/completed","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i5","type":"reasoning","summary":["Reasoning"]}}}
{"method":"item/completed","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i6","type":"mcpToolCall","tool":"read_project","arguments":{"query":"sample"},"result":{"value":123},"status":"completed"}}}
{"method":"item/completed","params":{"threadId":"cdx-999","turnId":"turn-1","item":{"id":"i7","type":"fileChange","changes":[{"path":"a.go","kind":"update"}],"status":"completed"}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-999","turnId":"turn-1","tokenUsage":{"total":{"inputTokens":50,"outputTokens":10,"reasoningOutputTokens":3,"cachedInputTokens":4,"cacheWriteInputTokens":12},"last":{"inputTokens":50}}}}
{"method":"turn/completed","params":{"threadId":"cdx-999","turn":{"id":"turn-1","status":"completed","items":[]}}}
`
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
	t.Setenv("TERRACE_MCP_TOKEN", "stale-capability")
	driver := mockCLI(t, req, "codex", `
printf '%s\n' "$TERRACE_HUB_SOCK" "$TERRACE_MCP_TOKEN" "$TERRACE_THREAD_ROLE" > mcp.env
`+codexRecordingAppServer("cdx-999", "turn-1"))
	events := runTurn(t, driver, req)
	wantTypes := []string{
		"session_id", "tool_start", "tool_done",
		"text_replace", "work_trace", "text_delta", "text_replace",
		"work_trace", "text_replace", "work_trace",
		"tool_done", "tool_done", "usage",
		"work_trace", "text_replace", "done",
	}
	if got := eventTypes(events); !slices.Equal(got, wantTypes) {
		t.Fatalf("Codex event types = %v, want %v", got, wantTypes)
	}
	if eventData(t, events, "session_id")["session_id"] != "cdx-999" ||
		eventData(t, events, "done")["response"] != "Codex reply" {
		t.Fatal("Codex session or reply did not round-trip")
	}
	var toolDones []object
	for _, ev := range events {
		if ev.Type == "tool_done" {
			toolDones = append(toolDones, ev.Data)
		}
	}
	if len(toolDones) != 3 || toolDones[0]["name"] != "run_command" || toolDones[0]["output"] != "a.go" ||
		toolDones[1]["name"] != "read_project" || toolDones[1]["output"] != `{"value":123}` ||
		toolDones[2]["name"] != "file_change" || len(asArray(toolDones[2]["parameters"])) != 1 {
		t.Errorf("incorrect tool events: %v", toolDones)
	}
	if usage := eventData(t, events, "usage"); usage["input_tokens"] != 50 || usage["output_tokens"] != 10 ||
		usage["thinking_tokens"] != 3 || usage["cache_read_tokens"] != 4 || usage["cache_creation_tokens"] != 12 ||
		usage["usage_scope"] != "turn" || usage["session_id"] != "cdx-999" || usage["session_resumed"] != false {
		t.Errorf("wrong Codex usage: %v", usage)
	}
	args := recordedArgs(t, req)
	if len(args) < 2 || args[0] != "app-server" || args[1] != "--stdio" ||
		slices.Contains(args, "--full-auto") ||
		slices.Contains(args, "--dangerously-bypass-approvals-and-sandbox") || slices.Contains(args, "ignored.txt") {
		t.Errorf("wrong fresh Codex flags: %v", args)
	}
	requireArg(t, args, "-c", `mcp_servers.project_hub.command="bridge command"`)
	requireArg(t, args, "-c", `mcp_servers.project_hub.args=["arg with \"quotes\"", "second arg"]`)
	requireArg(t, args, "-c", "mcp_servers.project_hub.env={}")
	requireArg(t, args, "-c", `mcp_servers.project_hub.env_vars=["TERRACE_FORWARD_ASK", "TERRACE_HUB_SOCK", "TERRACE_MCP_TOKEN", "TERRACE_THREAD_ROLE"]`)
	requireArg(t, args, "-c", `mcp_servers.project_hub.default_tools_approval_mode="approve"`)
	env := readFixture(t, filepath.Join(req.Workdir, "mcp.env"))
	if env != strings.Join([]string{req.HubSock, req.MCPToken, req.Role, ""}, "\n") ||
		strings.Contains(strings.Join(args, "\x00"), req.MCPToken) {
		t.Fatal("Codex capability was missing from the environment or exposed in argv")
	}
	rpcs := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
	if len(rpcs) != 4 || rpcs[2]["method"] != "thread/start" || rpcs[3]["method"] != "turn/start" {
		t.Fatalf("unexpected fresh RPC sequence: %+v", rpcs)
	}
	if asObject(rpcs[2]["params"])["developerInstructions"] != req.SystemContext ||
		asObject(rpcs[2]["params"])["model"] != req.Model ||
		asObject(rpcs[2]["params"])["cwd"] != req.Workdir {
		t.Fatalf("wrong fresh Codex thread/start params: %+v", rpcs[2]["params"])
	}
	inputs := asArray(asObject(rpcs[3]["params"])["input"])
	if len(inputs) != 2 || asObject(inputs[0])["text"] != req.Instruction() ||
		asObject(inputs[1])["type"] != "localImage" || asObject(inputs[1])["path"] != image {
		t.Fatalf("wrong fresh Codex turn/start input: %+v", inputs)
	}
	roots := asArray(asObject(asObject(rpcs[3]["params"])["sandboxPolicy"])["writableRoots"])
	if !slices.Contains(roots, any(filepath.Clean(extraDir))) {
		t.Fatalf("extra dir missing from writableRoots: %v", roots)
	}

	req.RemoteSessionID = "cdx-999"
	req.UnrestrictedMode = true
	standing := strings.Repeat("字", 7200) + " Preserve this standing instruction."
	req.SystemContext = standing + "\n\n" + model.ProjectContextHeading + "\nAuxiliary workspace snapshot"
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"method":"error","params":{"threadId":"cdx-999","turnId":"turn-2","willRetry":false,"error":{"message":"Unsupported model"}}}
{"method":"turn/completed","params":{"threadId":"cdx-999","turn":{"id":"turn-2","status":"failed","error":{"message":"Unsupported model"},"items":[]}}}
`, 0600)
	driver = mockCLI(t, req, "codex", codexRecordingAppServer("cdx-999", "turn-2"))
	events = runTurn(t, driver, req)
	if !slices.Equal(eventTypes(events), []string{"session_id", "error"}) || events[1].Data["error"] != "Unsupported model" {
		t.Fatalf("duplicate or incorrect Codex error: %v", events)
	}
	rpcs = readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
	if len(rpcs) != 4 || rpcs[2]["method"] != "thread/resume" {
		t.Fatalf("expected thread/resume RPC: %+v", rpcs)
	}
	resParams := asObject(rpcs[2]["params"])
	// Project Context stays in the stable prefix even when standing instructions exceed the legacy snapshot limit.
	if resParams["threadId"] != req.RemoteSessionID || resParams["excludeTurns"] != true ||
		resParams["sandbox"] != "danger-full-access" || resParams["developerInstructions"] != req.SystemContext {
		t.Fatalf("expected Codex resume to preserve the full system context and session settings, got %+v", resParams)
	}
	if asObject(asObject(rpcs[3]["params"])["sandboxPolicy"])["type"] != "dangerFullAccess" {
		t.Fatalf("wrong unrestricted sandboxPolicy: %+v", rpcs[3]["params"])
	}
}

func TestCodexResumePreservesRequiredContextAndCutsCompleteSnapshotRows(t *testing.T) {
	standing := strings.Repeat("驻", 6800) + "\nKeep the playbook."
	workspace := "\n\n" + model.ProjectContextHeading + "\n- Your branch: fixture"
	snapshot := "\n\n" + model.ProjectSnapshotHeading + "\n- Recently updated fixture"
	oversizeRow := "\n- Must be omitted " + strings.Repeat("文", resumeContextLimit)
	req := model.TurnRequest{
		SystemContext:   standing + workspace + snapshot + oversizeRow,
		RemoteSessionID: "resume-fixture", Prompt: "请继续。",
		TurnContext: "[Terrace turn origin: direct user message]",
	}
	want := standing + workspace + snapshot
	if got := codexDeveloperInstructions(req); got != want {
		t.Fatal("resume lost required context or clipped a snapshot row mid-entry")
	}
}

func TestCodexLargePromptViaStdin(t *testing.T) {
	req := fixtureRequest(t)
	req.SystemContext = strings.Repeat("Instruction ", 8000)
	req.Prompt = strings.Repeat("字", 12000)
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"),
		`{"method":"turn/completed","params":{"threadId":"cdx-large","turn":{"id":"turn-large","status":"completed","items":[]}}}`+"\n", 0600)
	driver := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-large", "turn-large"))
	if got := eventTypes(runTurn(t, driver, req)); !slices.Equal(got, []string{"session_id", "done"}) {
		t.Fatalf("unexpected Codex events: %v", got)
	}
	args := recordedArgs(t, req)
	if slices.Contains(args, "-m") || strings.Contains(strings.Join(args, "\x00"), "Instruction ") {
		t.Fatal("Codex should pass large prompt and system context over JSON-RPC stdin and use its CLI default model")
	}
	rpcs := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
	if asObject(rpcs[2]["params"])["developerInstructions"] != req.SystemContext ||
		asObject(rpcs[2]["params"])["model"] != nil {
		t.Fatal("thread/start did not preserve exact large SystemContext or omit default model")
	}
	inputs := asArray(asObject(rpcs[3]["params"])["input"])
	if len(inputs) != 1 || asObject(inputs[0])["text"] != req.Instruction() {
		t.Fatal("turn/start did not preserve exact large instruction bytes over stdin")
	}
}

func TestCodexSafeFlagCompatibility(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume=%v", resume), func(t *testing.T) {
			req := fixtureRequest(t)
			if resume {
				req.RemoteSessionID = "cdx-999"
			}
			writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"),
				`{"method":"turn/completed","params":{"threadId":"cdx-999","turn":{"id":"turn-1","status":"completed","items":[]}}}`+"\n", 0600)
			driver := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-999", "turn-1"))
			if got := eventTypes(runTurn(t, driver, req)); !slices.Equal(got, []string{"session_id", "done"}) {
				t.Fatalf("safe app-server turn did not complete: %v", got)
			}
			args := recordedArgs(t, req)
			if len(args) < 2 || args[0] != "app-server" || args[1] != "--stdio" ||
				slices.Contains(args, "--full-auto") || slices.Contains(args, "--dangerously-bypass-approvals-and-sandbox") {
				t.Fatalf("unexpected argv flags: %v", args)
			}
			rpcs := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
			thParams := asObject(rpcs[2]["params"])
			turnParams := asObject(rpcs[3]["params"])
			if thParams["sandbox"] != "workspace-write" || thParams["approvalPolicy"] != "never" ||
				asObject(turnParams["sandboxPolicy"])["type"] != "workspaceWrite" || turnParams["approvalPolicy"] != "never" {
				t.Fatalf("unexpected safe RPC sandbox/approval params: thread=%+v turn=%+v", thParams, turnParams)
			}
		})
	}
}

func TestClaudeStreamAndPermissions(t *testing.T) {
	req := fixtureRequest(t)
	req.Model = "sonnet"
	req.RemoteSessionID = "cld-prev"
	req.ExtraDirs = []string{t.TempDir()}
	fixture := `{"type":"system","subtype":"init","session_id":"cld-77"}
{"type":"assistant","session_id":"cld-77","message":{"content":[{"type":"tool_use","id":"tu1","name":"Read","input":{"path":"a.go"}},{"type":"text","text":"Reading."}]}}
{"type":"user","session_id":"cld-77","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"text","text":"file body"},{"type":"text","text":"second line"}]}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Done."}]}}
{"type":"result","session_id":"cld-77","is_error":false,"result":"Done.","usage":{"input_tokens":30,"output_tokens":8,"cache_read_input_tokens":11}}
`
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
	driver := mockCLI(t, req, "claude", `
printf '%s\000' "$@" > argv
while [ "$#" -gt 0 ]; do
	if [ "$1" = "--mcp-config" ] && [ "$#" -ge 2 ]; then
		cp -p "$2" claude_mcp.json
		shift
	fi
	shift
done
IFS= read -r prompt
printf '%s\n' "$prompt" > prompt.json
cat events.jsonl
`)
	events := runTurn(t, driver, req)
	wantTypes := []string{"session_id", "session_id", "tool_start", "work_trace", "session_id", "tool_done", "text_replace", "session_id", "usage", "done"}
	if got := eventTypes(events); !slices.Equal(got, wantTypes) {
		t.Fatalf("Claude event types = %v, want %v", got, wantTypes)
	}
	if eventData(t, events, "session_id")["session_id"] != "cld-77" ||
		eventData(t, events, "work_trace")["kind"] != "commentary" ||
		eventData(t, events, "work_trace")["text"] != "Reading." ||
		eventData(t, events, "text_replace")["text"] != "Done." ||
		eventData(t, events, "done")["response"] != "Done." {
		t.Fatal("Claude session or reply did not round-trip")
	}
	if tool := eventData(t, events, "tool_start"); tool["name"] != "Read" ||
		asObject(tool["parameters"])["path"] != "a.go" || tool["id"] != "tu1" {
		t.Errorf("wrong Claude tool start: %v", tool)
	}
	if tool := eventData(t, events, "tool_done"); tool["id"] != "tu1" ||
		tool["output"] != "file body\nsecond line" || tool["error"] != nil {
		t.Errorf("wrong Claude tool result: %v", tool)
	}
	if usage := eventData(t, events, "usage"); usage["input_tokens"] != 30 ||
		usage["output_tokens"] != 8 || usage["cache_read_tokens"] != 11 {
		t.Errorf("wrong Claude usage: %v", usage)
	}
	testBridgeFile(t, filepath.Join(req.Workdir, "claude_mcp.json"), req)
	if turnDirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(turnDirs) != 0 {
		t.Fatalf("Claude left a credential-bearing turn directory behind: %v (%v)", turnDirs, err)
	}
	args := recordedArgs(t, req)
	requireArg(t, args, "--input-format", "stream-json")
	requireArg(t, args, "--output-format", "stream-json")
	requireArg(t, args, "--model", req.Model)
	requireArg(t, args, "--resume", req.RemoteSessionID)
	requireArg(t, args, "--add-dir", req.ExtraDirs[0])
	requireArg(t, args, "--append-system-prompt", req.SystemContext)
	requireArg(t, args, "--permission-mode", "acceptEdits")
	// Claude parses --allowedTools as a variadic option. The next flag
	// terminates the list so only this server is preapproved.
	i := slices.Index(args, "--allowedTools")
	if i < 0 || i+2 >= len(args) || args[i+1] != "mcp__project_hub" || !strings.HasPrefix(args[i+2], "--") {
		t.Fatalf("unexpected restricted Claude allowlist: %v", args)
	}
	if slices.Contains(args, "--dangerously-skip-permissions") || !slices.Contains(args, "--verbose") ||
		!slices.Contains(args, "--replay-user-messages") || strings.Contains(strings.Join(args, "\x00"), req.MCPToken) {
		t.Errorf("unexpected safe Claude flags: %v", args)
	}

	// A prompt identical to a bypass flag stays on stream-json stdin and never touches argv.
	req.Prompt = "--dangerously-skip-permissions"
	runTurn(t, driver, req)
	args = recordedArgs(t, req)
	if slices.Contains(args, "--dangerously-skip-permissions") || slices.Contains(args, req.Instruction()) {
		t.Fatalf("Claude prompt was exposed to option parsing: %v", args)
	}
	var stdinPrompt claudeInputFrame
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "prompt.json"))), &stdinPrompt); err != nil {
		t.Fatal(err)
	}
	if stdinPrompt.Type != "user" || stdinPrompt.UUID == "" || stdinPrompt.Message.Role != "user" ||
		len(stdinPrompt.Message.Content) != 1 || stdinPrompt.Message.Content[0].Text != req.Instruction() {
		t.Fatalf("Claude stdin prompt frame = %+v", stdinPrompt)
	}

	req.UnrestrictedMode = true
	req.Model = ""
	req.Effort = "high"
	req.Prompt = "Use the CLI default model."
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"type":"result","result":"Fallback."}`, 0600)
	events = runTurn(t, driver, req)
	if got := eventTypes(events); !slices.Equal(got, []string{"text_replace", "done"}) ||
		events[0].Data["text"] != "Fallback." {
		t.Fatalf("wrong Claude fallback: %v", events)
	}
	if args := recordedArgs(t, req); !slices.Contains(args, "--dangerously-skip-permissions") ||
		slices.Contains(args, "--allowedTools") || slices.Contains(args, "--permission-mode") || slices.Contains(args, "--model") {
		t.Fatalf("unexpected unrestricted Claude flags: %v", args)
	} else {
		requireArg(t, args, "--effort", "high")
	}
}

func TestClaudeTurnCapturesProviderQuota(t *testing.T) {
	req := fixtureRequest(t)
	bin := filepath.Join(req.Workdir, "claude")
	writeFixture(t, bin, "#!/bin/sh\n"+recordingCLI, 0700)
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"type":"system","subtype":"init","session_id":"cld-quota"}
{"type":"result","result":"OK"}
{"type":"rate_limit_event","session_id":"cld-quota","rate_limit_info":{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":0.08,"resetsAt":4102444800}},"email":"private-value"}}
`, 0600)
	driver, err := NewRegistry(&config.Config{ClaudeBin: bin, DataDir: t.TempDir()}).Get("claude")
	if err != nil {
		t.Fatal(err)
	}
	events := runTurn(t, driver, req)
	if !slices.Equal(eventTypes(events), []string{"session_id", "text_replace", "done"}) {
		t.Fatalf("provider event leaked into the conversation: %v", eventTypes(events))
	}
	dir := driver.(*claudeDriver).cfg.DataDir
	quota := usage.NewQuotaReader(usage.QuotaOptions{ClaudeQuotaDir: dir}).CachedSnapshots(t.Context())[0]
	if quota.Status != "ok" || quota.Source != "cli_stream" || len(quota.Meters) != 1 ||
		quota.Meters[0].Meter != "seven_day" || *quota.Meters[0].RemainingPercent != 92 {
		t.Fatalf("Claude turn did not publish quota: %+v", quota)
	}
}

func TestClaudeAPIErrors(t *testing.T) {
	req := fixtureRequest(t)
	driver := mockCLI(t, req, "claude", recordingCLI+"\nexit 1")
	for _, test := range []struct {
		fixture string
		want    string
	}{
		{
			`{"type":"assistant","is_api_error_message":true,"message":{"content":[{"type":"text","text":"API denied"},{"type":"text","text":"the request"}]}}
{"type":"result","is_error":true,"result":"API denied the request"}`,
			"API denied the request",
		},
		{`{"type":"assistant","is_api_error_message":true}`, "Claude API error"},
		{`{"type":"result","is_error":true,"result":"Execution failed"}`, "Execution failed"},
	} {
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), test.fixture, 0600)
		events := runTurn(t, driver, req)
		if len(events) != 1 || events[0].Type != "error" || events[0].Data["error"] != test.want {
			t.Errorf("Claude error = %v, want a single %q", events, test.want)
		}
	}
}

func TestCancelTerminatesProcessGroup(t *testing.T) {
	req := fixtureRequest(t)
	driver := mockCLI(t, req, "codex", `
trap '' TERM
(sleep 60) &
child=$!
printf '%d\n' "$child" > child.pid
IFS= read -r init_req || true
printf '%s\n' '{"id":1,"result":{"userAgent":"codex-fixture"}}'
IFS= read -r init_notif || true
IFS= read -r thread_req || true
printf '%s\n' '{"id":2,"result":{"thread":{"id":"child-ready"}}}'
IFS= read -r turn_req || true
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-child-1","status":"inProgress","items":[]}}}' || true
wait "$child"
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan *exec.Cmd, 1)
	req.OnProcess = func(cmd *exec.Cmd) { started <- cmd }
	ready := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- driver.RunTurn(ctx, req, func(event model.DriverEvent) {
			if event.Type == "session_id" && event.Data["session_id"] == "child-ready" {
				close(ready)
			}
		})
	}()
	select {
	case <-ready:
	case err := <-finished:
		t.Fatalf("driver exited before spawning child: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not start background child")
	}
	cmd := <-started
	child, err := strconv.Atoi(strings.TrimSpace(readFixture(t, filepath.Join(req.Workdir, "child.pid"))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if processRunning(child) {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	})
	group, err := syscall.Getpgid(child)
	if err != nil || group != cmd.Process.Pid || !processRunning(child) {
		t.Fatalf("child does not hold the CLI process group: child=%d group=%d cli=%d error=%v", child, group, cmd.Process.Pid, err)
	}

	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunTurn returned %v after cancellation", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation hung on a descendant holding stdout")
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("CLI ignored SIGTERM and should have been killed and reaped: %v", cmd.ProcessState)
	}
	deadline := time.Now().Add(time.Second)
	for processRunning(child) {
		if time.Now().After(deadline) {
			t.Fatalf("child process %d survived group cancellation", child)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunCLIRejectsOversizedFrameAndReapsProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// Leave an oversized frame open so the reader must stop the process.
	cmd := exec.Command("sh", "-c", "head -c 16781312 /dev/zero; exec sleep 30")
	result, err := runCLI(ctx, cmd, nil, nil, nil, nil, func(object) {
		t.Error("oversized data was delivered as an event")
	})
	if err == nil || !strings.Contains(err.Error(), "JSON frame exceeds") || cmd.ProcessState == nil {
		t.Fatalf("expected an oversized frame error and a reaped process, got %v, state %v, stderr %q", err, cmd.ProcessState, result.stderr)
	}
}

func TestRunCLIDrainsOutputAfterSlowEventHandler(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Fill the buffered reader with just the first line so the last record
	// and its EOF still require reading the pipe after the handler returns.
	cmd := exec.Command("sh", "-c", `printf '%4095s\n%s' '{"phase":"first"}' '{"phase":"last"}'`)
	exited := make(chan struct{})
	var phases []string
	result, err := runCLI(ctx, cmd, nil, nil, func() { close(exited) }, nil, func(event object) {
		phase := asString(event["phase"])
		phases = append(phases, phase)
		if phase == "first" {
			<-exited
			time.Sleep(drainGrace + 250*time.Millisecond)
		}
	})
	if err != nil || result.exitErr != nil || !slices.Equal(phases, []string{"first", "last"}) {
		t.Fatalf("post-exit output = %v, exit error = %v, read error = %v", phases, result.exitErr, err)
	}
}

func TestExitedCLIWithDetachedPipeHolder(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid unavailable")
	}
	for _, tc := range []struct {
		name       string
		descendant string
		wantErr    error
	}{
		{"silent stdout and stderr", "exec sleep 30", os.ErrDeadlineExceeded},
		{"continuously writing stderr", "exec 1>/dev/null; while :; do printf x >&2; sleep 0.05; done", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			driver := mockCLI(t, req, "codex", `
setsid sh -c 'printf "%d\n" "$$" > detached.pid; `+tc.descendant+`' &
while [ ! -s detached.pid ]; do sleep 0.01; done
`)
			pidPath := filepath.Join(req.Workdir, "detached.pid")
			t.Cleanup(func() {
				if data, err := os.ReadFile(pidPath); err == nil {
					if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
						_ = syscall.Kill(-pid, syscall.SIGKILL)
					}
				}
			})
			if err := driver.RunTurn(ctx, req, func(model.DriverEvent) {}); !errors.Is(err, tc.wantErr) {
				t.Fatalf("driver should bound the drain before the context expires, got %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func processRunning(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	// Transitional dead and zombie tasks no longer execute or hold pipes.
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 || end+2 >= len(stat) {
		return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	return stat[end+2] != 'Z' && stat[end+2] != 'X' && stat[end+2] != 'x'
}

func TestClaudeReportedUsageAndCostScope(t *testing.T) {
	req := fixtureRequest(t)
	req.RemoteSessionID = "session-prev"
	d := mockCLI(t, req, "claude", recordingCLI)
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"type":"system","subtype":"init","session_id":"session-prev","claude_code_version":"2.1.277"}
{"type":"result","session_id":"session-prev","usage":{"input_tokens":0,"output_tokens":36,"cache_read_input_tokens":1657,"cache_creation_input_tokens":178,"thinking_tokens":12},"modelUsage":{"claude-sonnet":{"inputTokens":50,"cacheCreationInputTokens":178,"costUSD":0.75,"private_metadata":"ignored"}},"model_usage_since_last_result":{"claude-sonnet":{"costUSD":0.125},"claude-haiku":{"costUSD":0.0625}},"total_cost_usd":0.75}
`, 0600)
	got := eventData(t, runTurn(t, d, req), "usage")
	for key, want := range map[string]any{
		"input_tokens": 0, "output_tokens": 36, "cache_read_tokens": 1657, "cache_creation_tokens": 178,
		"thinking_tokens": 12, "cost_usd": 0.75, "turn_cost_usd": 0.1875, "session_id": "session-prev", "cost_scope": "session", "session_resumed": true,
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	model := asObject(asObject(got["modelUsage"])["claude-sonnet"])
	if model["cacheCreationInputTokens"] != 178 || model["costUSD"] != 0.75 || model["private_metadata"] != nil {
		t.Errorf("modelUsage not preserved or allowlisted: %v", model)
	}

	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"type":"system","subtype":"init","session_id":"session-prev","claude_code_version":"2.1.276"}
{"type":"result","usage":{"input_tokens":9},"total_cost_usd":0.01}
`, 0600)
	got = eventData(t, runTurn(t, d, req), "usage")
	if got["cost_usd"] != 0.01 || got["cost_scope"] != nil {
		t.Errorf("legacy per-turn cost was not preserved: %v", got)
	}

	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"type":"result","usage":{"input_tokens":9}}`, 0600)
	got = eventData(t, runTurn(t, d, req), "usage")
	if _, ok := got["cost_usd"]; ok {
		t.Errorf("cost emitted without a source: %v", got)
	}
}

func TestRunCLIDoesNotStartAfterCancellationDuringGroupSetup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	cmd := exec.Command("sh", "-c", "touch launched")
	cmd.Dir = dir
	cleaned := false
	startGroup := func() (int, func(), error) {
		cancel()
		return 0, func() { cleaned = true }, nil
	}
	_, err := runCLI(ctx, cmd, startGroup, nil, nil, nil, func(object) {})
	if !errors.Is(err, context.Canceled) || !cleaned {
		t.Fatalf("expected canceled launch and group cleanup, got %v, cleanup=%t", err, cleaned)
	}
	if _, err := os.Stat(filepath.Join(dir, "launched")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("CLI ran after its group setup canceled")
	}
}

func TestDriverEffortFlagsAndContextUsage(t *testing.T) {
	t.Run("agy effort flag", func(t *testing.T) {
		req := fixtureRequest(t)
		req.Effort = "high"
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"result","result":{"status":"SUCCESS","response":"ok","usage":{"input_tokens":40000,"cache_read_tokens":2000,"output_tokens":500}}}`, 0600)
		d := mockCLI(t, req, "agy", `
if [ "$1" = models ]; then
	printf 'gemini-2.5-pro-low\tGemini 2.5 Pro (Low)\ngemini-2.5-pro-medium\tGemini 2.5 Pro (Medium)\ngemini-2.5-pro-high\tGemini 2.5 Pro (High)\ngemini-2.5-pro-xhigh\tGemini 2.5 Pro (XHigh)\ngemini-2.5-router\tRouter\n'
	exit 0
fi
`+recordingCLI)
		_ = d.(agyDriver).cfg.GetModelCatalog(true)
		runTurn(t, d, req)
		requireArg(t, recordedArgs(t, req), "--effort", "high")

		req.Effort = "bogus"
		runTurn(t, d, req)
		if slices.Contains(recordedArgs(t, req), "--effort") {
			t.Fatalf("invalid effort passed to agy: %v", recordedArgs(t, req))
		}

		// Grouped variant model resolves cleanly without contradictory --effort flag.
		req.Model = "gemini-2.5-pro-high"
		req.Effort = "xhigh"
		runTurn(t, d, req)
		args := recordedArgs(t, req)
		requireArg(t, args, "--model", "gemini-2.5-pro-xhigh")
		if slices.Contains(args, "--effort") {
			t.Fatalf("grouped agy variant should not emit contradictory --effort: %v", args)
		}

		// Non-effort agy model omits --effort completely.
		req.Model = "gemini-2.5-router"
		req.Effort = "high"
		runTurn(t, d, req)
		args = recordedArgs(t, req)
		requireArg(t, args, "--model", "gemini-2.5-router")
		if slices.Contains(args, "--effort") {
			t.Fatalf("router model should not receive --effort: %v", args)
		}
	})

	t.Run("claude effort flag and assistant context tracking", func(t *testing.T) {
		req := fixtureRequest(t)
		req.Effort = "max"
		fixture := `{"type":"system","subtype":"init","session_id":"cld-ctx"}
{"type":"assistant","session_id":"cld-ctx","message":{"usage":{"input_tokens":1000,"cache_read_input_tokens":9000,"cache_creation_input_tokens":500},"content":[{"type":"text","text":"Step 1"}]}}
{"type":"assistant","session_id":"cld-ctx","message":{"usage":{"input_tokens":2000,"cache_read_input_tokens":38000,"cache_creation_input_tokens":2000},"content":[{"type":"text","text":"Final"}]}}
{"type":"result","session_id":"cld-ctx","is_error":false,"result":"Final","usage":{"input_tokens":3000,"cache_read_input_tokens":47000,"cache_creation_input_tokens":2500,"output_tokens":300},"modelUsage":{"claude-sonnet":{"contextWindow":200000,"costUSD":0.1}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "claude", recordingCLI)
		events := runTurn(t, d, req)
		requireArg(t, recordedArgs(t, req), "--effort", "max")
		usage := eventData(t, events, "usage")
		if usage["context_tokens"] != 42000 || usage["context_window"] != 200000 {
			t.Fatalf("unexpected claude context usage: %v", usage)
		}

		// Legacy Claude models without effort capability omit --effort.
		req.Model = "claude-haiku-4-5"
		req.Effort = "high"
		runTurn(t, d, req)
		if slices.Contains(recordedArgs(t, req), "--effort") {
			t.Fatalf("claude-haiku-4-5 should not receive --effort: %v", recordedArgs(t, req))
		}
	})

	t.Run("codex reasoning effort on fresh and resume", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		req := fixtureRequest(t)
		req.Model = "gpt-5.4"
		req.Effort = "xhigh"
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"),
			`{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-1","turnId":"turn-1","tokenUsage":{"total":{"inputTokens":12000,"cachedInputTokens":4000,"outputTokens":200}}}}
{"method":"turn/completed","params":{"threadId":"cdx-1","turn":{"id":"turn-1","status":"completed","items":[]}}}
`, 0600)
		d := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-1", "turn-1"))
		checkEffort := func(want string) {
			t.Helper()
			rpcs := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
			turnEffort := asString(asObject(rpcs[3]["params"])["effort"])
			cfgEffort := asString(asObject(asObject(rpcs[2]["params"])["config"])["model_reasoning_effort"])
			if turnEffort != want || cfgEffort != want {
				t.Fatalf("codex effort = (turn:%q, cfg:%q), want %q", turnEffort, cfgEffort, want)
			}
		}

		runTurn(t, d, req)
		checkEffort("xhigh")

		req.RemoteSessionID = "cdx-1"
		runTurn(t, d, req)
		checkEffort("xhigh")

		req.Model = "custom-codex-model"
		req.Effort = "ultra"
		runTurn(t, d, req)
		checkEffort("ultra")

		// gpt-5.4 does not advertise ultra, so invalid ultra must not leak into RPC params.
		req.Model = "gpt-5.4"
		req.Effort = "ultra"
		runTurn(t, d, req)
		checkEffort("")

		req.Effort = "max"
		runTurn(t, d, req)
		checkEffort("max")

		req.Effort = "bogus"
		runTurn(t, d, req)
		checkEffort("")
	})

	t.Run("pi thinking effort flag", func(t *testing.T) {
		req := fixtureRequest(t)
		req.Effort = "minimal"
		d := mockCLI(t, req, "pi", `
printf '%s\000' "$@" > argv
`+piReadPrompt+`
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"agent_settled","aborted":false}'
`)
		runTurn(t, d, req)
		requireArg(t, recordedArgs(t, req), "--thinking", "minimal")

		req.Effort = "high"
		runTurn(t, d, req)
		requireArg(t, recordedArgs(t, req), "--thinking", "high")

		req.Effort = "bogus"
		runTurn(t, d, req)
		if slices.Contains(recordedArgs(t, req), "--thinking") {
			t.Fatalf("invalid effort passed to pi: %v", recordedArgs(t, req))
		}
	})
}

func TestDriverContextTokensExcludeCumulativeBilling(t *testing.T) {
	t.Run("agy multi-step cumulative 203M uses last transcript PLANNER_RESPONSE 180k", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		convID := "conv-multi-203m"
		transcriptPath := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(transcriptPath), 0700); err != nil {
			t.Fatal(err)
		}
		// Include a >200KB PLANNER_RESPONSE line spanning multiple 64KB chunks,
		// multiple earlier PLANNER_RESPONSE steps, and a trailing 0-token ERROR step.
		transcript := strings.Join([]string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":15000,"cache_read_tokens":30000,"output_tokens":500}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":5246,"cache_read_tokens":174754,"output_tokens":596,"thinking":"` + strings.Repeat("t", 210*1024) + `"}`,
			`{"step_index":3,"type":"GENERIC","status":"DONE","content":"` + strings.Repeat("x", 140*1024) + `"}`,
			`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","input_tokens":0,"cache_read_tokens":0,"output_tokens":0}`,
			`{"step_index":5,"type":"SYSTEM_MESSAGE","status":"DONE","content":"done"}`,
		}, "\n") + "\n"
		writeFixture(t, transcriptPath, transcript, 0600)

		req := fixtureRequest(t)
		req.Model = "gemini-2.5-pro-high"
		fixture := `{"event":"init","conversation_id":"` + convID + `"}
{"event":"step_update","step_update":{"conversation_id":"` + convID + `","step_type":"agent_response","text_delta":"Done."}}
{"event":"result","result":{"conversation_id":"` + convID + `","status":"SUCCESS","response":"Done.","usage":{"input_tokens":65620987,"cache_read_tokens":137737454,"output_tokens":900594,"thinking_tokens":427714}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "agy", recordingCLI)
		usage := eventData(t, runTurn(t, d, req), "usage")
		if usage["input_tokens"] != 65620987 || usage["cache_read_tokens"] != 137737454 || usage["output_tokens"] != 900594 {
			t.Fatalf("agy billing totals altered: %v", usage)
		}
		if usage["context_tokens"] != 180000 {
			t.Fatalf("agy context_tokens = %v, want 180000 (not 203.4M cumulative)", usage["context_tokens"])
		}
	})

	t.Run("agy step_update per-step usage takes precedence over cumulative result", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		req := fixtureRequest(t)
		fixture := `{"event":"init","conversation_id":"conv-step-usage"}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"Working ","usage":{"input_tokens":10000,"cache_read_tokens":50000}}}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"done.","usage":{"input_tokens":5000,"cache_read_tokens":175000,"context_window":1000000}}}
{"event":"result","result":{"conversation_id":"conv-step-usage","status":"SUCCESS","response":"Working done.","usage":{"input_tokens":65620987,"cache_read_tokens":137737454,"output_tokens":900594}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "agy", recordingCLI)
		usage := eventData(t, runTurn(t, d, req), "usage")
		if usage["context_tokens"] != 180000 || usage["context_window"] != 1000000 {
			t.Fatalf("agy step context usage = %v, want context_tokens=180000 context_window=1000000", usage)
		}
		if usage["input_tokens"] != 65620987 {
			t.Fatalf("agy billing input_tokens = %v, want 65620987", usage["input_tokens"])
		}
	})

	t.Run("agy without transcript or step usage omits context_tokens instead of reporting 203M", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		req := fixtureRequest(t)
		fixture := `{"event":"init","conversation_id":"conv-no-transcript"}
{"event":"result","result":{"conversation_id":"conv-no-transcript","status":"SUCCESS","response":"ok","usage":{"input_tokens":65620987,"cache_read_tokens":137737454,"output_tokens":900594}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "agy", recordingCLI)
		usage := eventData(t, runTurn(t, d, req), "usage")
		if usage["input_tokens"] != 65620987 || usage["cache_read_tokens"] != 137737454 {
			t.Fatalf("agy billing totals missing: %v", usage)
		}
		if _, ok := usage["context_tokens"]; ok {
			t.Fatalf("agy emitted context_tokens without single-step source: %v", usage)
		}
	})

	t.Run("codex multi-step cumulative 170M uses rollout last_token_usage 180k and model_context_window", func(t *testing.T) {
		codexHome := t.TempDir()
		t.Setenv("TERRACE_CODEX_SESSIONS", "")
		t.Setenv("CODEX_HOME", codexHome)
		sessionID := "01a20bcc-0b2b-7ae1-a3b5-1511bdc74249"
		rolloutPath := filepath.Join(codexHome, "sessions", "2026", "11", "24", "rollout-2026-11-24T23-13-57-"+sessionID+".jsonl")
		if err := os.MkdirAll(filepath.Dir(rolloutPath), 0700); err != nil {
			t.Fatal(err)
		}
		rollout := strings.Join([]string{
			`{"type":"session_meta","payload":{"id":"` + sessionID + `"}}`,
			`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":500000,"cached_input_tokens":450000},"last_token_usage":{"input_tokens":60000,"cached_input_tokens":55000},"model_context_window":828400}}}`,
			`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":170618701,"cached_input_tokens":169889408},"last_token_usage":{"input_tokens":180000,"cached_input_tokens":175000,"output_tokens":459},"model_context_window":828400}}}`,
			`{"type":"event_msg","payload":{"type":"token_count","info":null}}`,
			`{"type":"event_msg","payload":{"type":"task_complete"}}`,
		}, "\n") + "\n"
		writeFixture(t, rolloutPath, rollout, 0600)

		req := fixtureRequest(t)
		fixture := `{"method":"thread/tokenUsage/updated","params":{"threadId":"` + sessionID + `","turnId":"turn-ctx","tokenUsage":{"total":{"inputTokens":170618701,"cachedInputTokens":169889408,"outputTokens":246771,"reasoningOutputTokens":137665}}}}
{"method":"turn/completed","params":{"threadId":"` + sessionID + `","turn":{"id":"turn-ctx","status":"completed","items":[]}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "codex", codexRecordingAppServer(sessionID, "turn-ctx"))
		usage := eventData(t, runTurn(t, d, req), "usage")
		if usage["input_tokens"] != 170618701 || usage["cache_read_tokens"] != 169889408 || usage["usage_scope"] != "turn" {
			t.Fatalf("codex billing totals altered: %v", usage)
		}
		if usage["context_tokens"] != 180000 || usage["context_window"] != 828400 {
			t.Fatalf("codex context usage = %v, want context_tokens=180000 context_window=828400", usage)
		}
	})

	t.Run("codex without rollout omits context_tokens instead of reporting cumulative session sum", func(t *testing.T) {
		t.Setenv("TERRACE_CODEX_SESSIONS", "")
		t.Setenv("CODEX_HOME", t.TempDir())
		req := fixtureRequest(t)
		fixture := `{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-missing-rollout","turnId":"turn-no-rollout","tokenUsage":{"total":{"inputTokens":170618701,"cachedInputTokens":169889408,"outputTokens":246771}}}}
{"method":"turn/completed","params":{"threadId":"cdx-missing-rollout","turn":{"id":"turn-no-rollout","status":"completed","items":[]}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-missing-rollout", "turn-no-rollout"))
		usage := eventData(t, runTurn(t, d, req), "usage")
		if usage["input_tokens"] != 170618701 {
			t.Fatalf("codex billing input_tokens = %v, want 170618701", usage["input_tokens"])
		}
		if _, ok := usage["context_tokens"]; ok {
			t.Fatalf("codex emitted context_tokens without single-step source: %v", usage)
		}
	})

	t.Run("claude uses last main assistant call, ignores subagent and cumulative 203M result", func(t *testing.T) {
		req := fixtureRequest(t)
		fixture := `{"type":"system","subtype":"init","session_id":"cld-subagent"}
{"type":"assistant","session_id":"cld-subagent","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":10000,"cache_read_input_tokens":45000,"cache_creation_input_tokens":5000},"content":[{"type":"text","text":"Step 1"}]}}
{"type":"assistant","session_id":"cld-subagent","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":5000,"cache_read_input_tokens":170000,"cache_creation_input_tokens":5000},"content":[{"type":"text","text":"Step 2"}]}}
{"type":"assistant","session_id":"cld-subagent","parent_tool_use_id":"toolu_sub_1","message":{"model":"claude-haiku-4-5","usage":{"input_tokens":2000,"cache_read_input_tokens":10000,"cache_creation_input_tokens":0},"content":[{"type":"text","text":"Subagent"}]}}
{"type":"result","session_id":"cld-subagent","is_error":false,"result":"Step 2","usage":{"input_tokens":65000000,"cache_read_input_tokens":138000000,"output_tokens":900000},"modelUsage":{"claude-sonnet-4-6":{"contextWindow":1000000,"costUSD":1.2},"claude-haiku-4-5":{"contextWindow":200000,"costUSD":0.05}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "claude", recordingCLI)
		usage := eventData(t, runTurn(t, d, req), "usage")
		if usage["input_tokens"] != 65000000 || usage["cache_read_tokens"] != 138000000 {
			t.Fatalf("claude billing totals altered: %v", usage)
		}
		if usage["context_tokens"] != 180000 || usage["context_window"] != 1000000 {
			t.Fatalf("claude context usage = %v, want context_tokens=180000 context_window=1000000", usage)
		}
	})

	t.Run("claude result-only cumulative usage omits context_tokens", func(t *testing.T) {
		req := fixtureRequest(t)
		fixture := `{"type":"result","session_id":"cld-res-only","is_error":false,"result":"Done","usage":{"input_tokens":65000000,"cache_read_input_tokens":138000000,"output_tokens":900000}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "claude", recordingCLI)
		usage := eventData(t, runTurn(t, d, req), "usage")
		if usage["input_tokens"] != 65000000 {
			t.Fatalf("claude billing input_tokens = %v", usage["input_tokens"])
		}
		if _, ok := usage["context_tokens"]; ok {
			t.Fatalf("claude emitted context_tokens from cumulative result.usage: %v", usage)
		}
	})
}

func TestWorkTraceSeparationAcrossDrivers(t *testing.T) {
	t.Run("codex explicit commentary reasoning web_search and final_answer", func(t *testing.T) {
		req := fixtureRequest(t)
		fixture := `{"method":"item/completed","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","item":{"id":"r1","type":"reasoning","summary":["Checking service with ` + req.MCPToken + `"]}}}
{"method":"item/completed","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","item":{"id":"c1","type":"agentMessage","phase":"commentary","text":"Checking the host and port 443."}}}
{"method":"item/started","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","item":{"id":"t1","type":"commandExecution","command":"curl -I https://example.test"}}}
{"method":"item/completed","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","item":{"id":"t1","type":"commandExecution","command":"curl -I https://example.test","aggregatedOutput":"HTTP/2 200","status":"completed"}}}
{"method":"item/completed","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","item":{"id":"t2","type":"webSearch","query":"status page maintenance","output":"Maintenance active"}}}
{"method":"item/completed","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","item":{"id":"c2","type":"agentMessage","phase":"commentary","text":"Port 443 recovered; running final check."}}}
{"method":"item/completed","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Service is back online."}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-trace-1","turnId":"turn-tr","tokenUsage":{"total":{"inputTokens":10,"outputTokens":5}}}}
{"method":"turn/completed","params":{"threadId":"cdx-trace-1","turn":{"id":"turn-tr","status":"completed","items":[]}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-trace-1", "turn-tr"))
		events := runTurn(t, d, req)

		var traces []object
		var replaces []string
		for _, ev := range events {
			switch ev.Type {
			case "work_trace":
				traces = append(traces, ev.Data)
			case "text_replace":
				replaces = append(replaces, asString(ev.Data["text"]))
			}
		}
		if len(traces) != 3 {
			t.Fatalf("codex work_trace count = %d (%v), want 3", len(traces), traces)
		}
		if traces[0]["kind"] != "thinking" || traces[0]["text"] != "Checking service with [redacted]" {
			t.Fatalf("unexpected thinking trace: %v", traces[0])
		}
		if traces[1]["kind"] != "commentary" || traces[1]["text"] != "Checking the host and port 443." {
			t.Fatalf("unexpected commentary 1: %v", traces[1])
		}
		if traces[2]["kind"] != "commentary" || traces[2]["text"] != "Port 443 recovered; running final check." {
			t.Fatalf("unexpected commentary 2: %v", traces[2])
		}
		if !slices.Equal(replaces, []string{"Service is back online."}) {
			t.Fatalf("codex visible replaces = %v, want only final answer", replaces)
		}
		if eventData(t, events, "done")["response"] != "Service is back online." {
			t.Fatalf("codex done response = %v", eventData(t, events, "done"))
		}
		var webTool object
		for _, ev := range events {
			if ev.Type == "tool_done" && ev.Data["name"] == "web_search" {
				webTool = ev.Data
			}
		}
		if asObject(webTool["parameters"])["query"] != "status page maintenance" {
			t.Fatalf("codex web_search query lost: %v", webTool)
		}
	})

	t.Run("codex text-only turn emits no work_trace", func(t *testing.T) {
		req := fixtureRequest(t)
		fixture := `{"method":"item/completed","params":{"threadId":"cdx-plain","turnId":"turn-plain","item":{"id":"m1","type":"agentMessage","text":"Plain answer."}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-plain","turnId":"turn-plain","tokenUsage":{"total":{"inputTokens":5,"outputTokens":3}}}}
{"method":"turn/completed","params":{"threadId":"cdx-plain","turn":{"id":"turn-plain","status":"completed","items":[]}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-plain", "turn-plain"))
		events := runTurn(t, d, req)
		for _, ev := range events {
			if ev.Type == "work_trace" {
				t.Fatalf("unexpected work_trace on text-only codex turn: %v", ev)
			}
		}
		if eventData(t, events, "done")["response"] != "Plain answer." {
			t.Fatalf("codex plain reply = %v", eventData(t, events, "done"))
		}
	})

	t.Run("agy promotes pre-tool commentary captures thinking and replaces with final answer", func(t *testing.T) {
		req := fixtureRequest(t)
		fixture := `{"event":"init","conversation_id":"agy-trace-1"}
{"event":"step_update","step_update":{"step_index":1,"step_type":"thinking","text_delta":"Plan with ` + req.MCPToken + `"}}
{"event":"step_update","step_update":{"step_index":2,"step_type":"agent_response","text_delta":"Let me check the files."}}
{"event":"step_update","step_update":{"step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"parameters":{"Path":"main.go"}}}}
{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"output":"package main"}}}
{"event":"step_update","step_update":{"step_index":4,"step_type":"agent_response","text_delta":"Clean final answer."}}
{"event":"result","result":{"conversation_id":"agy-trace-1","status":"SUCCESS","response":"Clean final answer."}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "agy", recordingCLI)
		events := runTurn(t, d, req)
		var traces []object
		for _, ev := range events {
			if ev.Type == "work_trace" {
				traces = append(traces, ev.Data)
			}
		}
		if len(traces) != 2 || traces[0]["kind"] != "thinking" || traces[0]["delta"] != "Plan with [redacted]" ||
			traces[1]["kind"] != "commentary" || traces[1]["text"] != "Let me check the files." {
			t.Fatalf("unexpected agy traces: %v", traces)
		}
		if eventData(t, events, "done")["response"] != "Clean final answer." {
			t.Fatalf("agy final response = %v", eventData(t, events, "done"))
		}
	})

	t.Run("claude captures thinking promotes pre-tool text and preserves text-only turns", func(t *testing.T) {
		req := fixtureRequest(t)
		fixture := `{"type":"system","subtype":"init","session_id":"cld-trace-1"}
{"type":"assistant","session_id":"cld-trace-1","message":{"id":"m1","content":[{"type":"thinking","thinking":"Inspect ` + req.MCPToken + `"}]}}
{"type":"assistant","session_id":"cld-trace-1","message":{"id":"m1","content":[{"type":"text","text":"Checking main.go now."}]}}
{"type":"assistant","session_id":"cld-trace-1","message":{"id":"m1","content":[{"type":"tool_use","id":"tu1","name":"Read","input":{"path":"main.go"}}]}}
{"type":"user","session_id":"cld-trace-1","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"ok"}]}}
{"type":"assistant","session_id":"cld-trace-1","message":{"id":"m2","content":[{"type":"text","text":"All checks passed."}]}}
{"type":"result","session_id":"cld-trace-1","is_error":false,"result":"All checks passed."}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		d := mockCLI(t, req, "claude", recordingCLI)
		events := runTurn(t, d, req)
		var traces []object
		for _, ev := range events {
			if ev.Type == "work_trace" {
				traces = append(traces, ev.Data)
			}
		}
		if len(traces) != 2 || traces[0]["kind"] != "thinking" || traces[0]["text"] != "Inspect [redacted]" ||
			traces[1]["kind"] != "commentary" || traces[1]["text"] != "Checking main.go now." {
			t.Fatalf("unexpected claude traces: %v", traces)
		}
		if eventData(t, events, "done")["response"] != "All checks passed." {
			t.Fatalf("claude done response = %v", eventData(t, events, "done"))
		}

		// Text-only Claude turn emits zero work_trace.
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"),
			`{"type":"assistant","message":{"id":"m3","content":[{"type":"text","text":"Direct answer."}]}}
{"type":"result","is_error":false,"result":"Direct answer."}
`, 0600)
		plain := runTurn(t, d, req)
		for _, ev := range plain {
			if ev.Type == "work_trace" {
				t.Fatalf("unexpected work_trace on text-only claude turn: %v", ev)
			}
		}
	})

	t.Run("cross-chunk token redaction fallback redaction error preservation and codex/claude edge cases", func(t *testing.T) {
		// 1. AGY split-delta MCP token redaction + trailing whitespace does not lose fallback + error not overwritten.
		req := fixtureRequest(t)
		half := len(req.MCPToken) / 2
		part1, part2 := req.MCPToken[:half], req.MCPToken[half:]
		fixture := `{"event":"init","conversation_id":"agy-edge-1"}
{"event":"step_update","step_update":{"step_index":1,"step_type":"thinking","text_delta":"Secret ` + part1 + `"}}
{"event":"step_update","step_update":{"step_index":1,"step_type":"thinking","text_delta":"` + part2 + ` end"}}
{"event":"step_update","step_update":{"step_index":2,"step_type":"agent_response","text_delta":"Draft with ` + req.MCPToken + `"}}
{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"output":"ok"}}}
{"event":"step_update","step_update":{"step_index":4,"step_type":"agent_response","text_delta":"\n"}}
{"event":"result","result":{"conversation_id":"agy-edge-1","status":"SUCCESS","response":""}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		agyDrv := mockCLI(t, req, "agy", recordingCLI)
		events := runTurn(t, agyDrv, req)
		var thinking strings.Builder
		for _, ev := range events {
			if ev.Type == "work_trace" || ev.Type == "done" || ev.Type == "text_replace" {
				raw, _ := json.Marshal(ev.Data)
				if strings.Contains(string(raw), req.MCPToken) {
					t.Fatalf("MCP token leaked in agy event %+v", ev)
				}
			}
			if ev.Type == "work_trace" && ev.Data["kind"] == "thinking" {
				thinking.WriteString(asString(ev.Data["delta"]))
				thinking.WriteString(asString(ev.Data["text"]))
			}
		}
		if thinking.String() != "Secret [redacted] end" {
			t.Fatalf("cross-chunk agy thinking = %q, want %q", thinking.String(), "Secret [redacted] end")
		}
		if got := eventData(t, events, "done")["response"]; got != "Draft with [redacted]" {
			t.Fatalf("agy fallback response = %q, want redacted draft", got)
		}

		// 2. AGY explicit error after promoted commentary must not emit text_replace on EOF.
		errFixture := `{"event":"init","conversation_id":"agy-err-1"}
{"event":"step_update","step_update":{"step_index":1,"step_type":"agent_response","text_delta":"Working on it."}}
{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"output":"ok"}}}
{"event":"error","error":"upstream rate limit"}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), errFixture, 0600)
		errEvents := runTurn(t, agyDrv, req)
		sawError := false
		for _, ev := range errEvents {
			if ev.Type == "error" {
				sawError = true
			} else if sawError && ev.Type == "text_replace" {
				t.Fatalf("unexpected text_replace after explicit error: %+v", ev)
			}
		}
		if !sawError {
			t.Fatalf("expected error event, got %v", errEvents)
		}

		// 3. Claude multi-block final answer keeps full text when result echoes only last block.
		cldFixture := `{"type":"assistant","message":{"id":"m_multi","content":[{"type":"text","text":"Part one."},{"type":"text","text":"Part two."}]}}
{"type":"result","is_error":false,"result":"Part two."}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), cldFixture, 0600)
		cldDrv := mockCLI(t, req, "claude", recordingCLI)
		cldEvents := runTurn(t, cldDrv, req)
		if got := eventData(t, cldEvents, "done")["response"]; got != "Part one.\n\nPart two." {
			t.Fatalf("claude multi-block response = %q, want %q", got, "Part one.\n\nPart two.")
		}

		// 4. Codex delta without phase followed by item/completed final_answer on same ID emits zero work_trace.
		cdxFixture := `{"method":"item/started","params":{"threadId":"cdx-same-id","turnId":"turn-same","item":{"id":"msg_same","type":"agentMessage","text":""}}}
{"method":"item/agentMessage/delta","params":{"threadId":"cdx-same-id","turnId":"turn-same","itemId":"msg_same","delta":"Partial"}}
{"method":"item/completed","params":{"threadId":"cdx-same-id","turnId":"turn-same","item":{"id":"msg_same","type":"agentMessage","phase":"final_answer","text":"Partial answer complete."}}}
{"method":"turn/completed","params":{"threadId":"cdx-same-id","turn":{"id":"turn-same","status":"completed","items":[]}}}
`
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), cdxFixture, 0600)
		cdxDrv := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-same-id", "turn-same"))
		cdxEvents := runTurn(t, cdxDrv, req)
		for _, ev := range cdxEvents {
			if ev.Type == "work_trace" {
				t.Fatalf("same-ID codex final_answer must not promote prefix to work_trace: %+v", ev)
			}
		}
		if got := eventData(t, cdxEvents, "done")["response"]; got != "Partial answer complete." {
			t.Fatalf("codex final response = %q", got)
		}
	})
}

func TestAgyUsageSnapshotIdentity(t *testing.T) {
	for _, id := range []string{"original", "changed"} {
		var events []model.DriverEvent
		s := agyStream{turnStream: turnStream{emit: func(event model.DriverEvent) { events = append(events, event) }}, resumedID: "original"}
		s.consume(object{"event": "result", "conversation_id": id, "usage": object{"input_tokens": float64(100), "context_tokens": float64(10)}})
		u := eventData(t, events, "usage")
		if u["session_id"] != id || u["session_resumed"] != (id == "original") || u["usage_scope"] != "session" || u["input_tokens"] != 100 {
			t.Fatalf("snapshot: %v", u)
		}
	}
}

func TestTurnIdentityEnvironment(t *testing.T) {
	t.Setenv("TERRACE_TURN_IDENTITY_TOKEN", "stale")
	for _, p := range []*model.ExecutionPolicy{nil, {EnvMode: "allowlist"}, {EnvSet: map[string]string{"X": "1"}}} {
		if slices.ContainsFunc(driverExecEnv(model.TurnRequest{ExecPolicy: p}), func(s string) bool { return strings.HasPrefix(s, turnIdentityEnv) }) {
			t.Fatal("inherited stale token")
		}
	}
	req := model.TurnRequest{ExecPolicy: &model.ExecutionPolicy{TurnIdentityAudience: "example", EnvMode: "allowlist"}}
	if applyExecutionPolicy(&req) == nil {
		t.Fatal("missing token")
	}
	req.TurnIdentityToken = "fixture.secret"
	if err := applyExecutionPolicy(&req); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", `printf '{"text":"%s"}\n' "$TERRACE_TURN_IDENTITY_TOKEN"; printf '%s' "$TERRACE_TURN_IDENTITY_TOKEN" >&2`)
	cmd.Env = driverExecEnv(req)
	if !slices.Contains(cmd.Env, turnIdentityEnv+req.TurnIdentityToken) {
		t.Fatal("missing credential")
	}
	var got any
	result, err := runCLI(t.Context(), cmd, nil, nil, nil, nil, func(e object) { got = e["text"] })
	if err != nil || got != "[redacted]" || result.stderr != "[redacted]" {
		t.Fatal("credential echo not redacted", err)
	}
}
