package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	piTestSession  = "6844ec78-f427-4638-a339-f28e72455509"
	piReadCommands = `
IFS= read -r state
IFS= read -r prompt
printf '%s\n' "$state" > state.json
printf '%s\n' "$prompt" > prompt.json
`
	piReadPrompt = piReadCommands + `
printf '%s\n' '{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"` + piTestSession + `"}}'
printf '%s\n' '{"type":"response","id":"prompt","command":"prompt","success":true,"data":{"disposition":"started"}}'
`
)

func TestPiStreamingResumeAndBridge(t *testing.T) {
	req := fixtureRequest(t)
	req.Model = "openrouter/vendor/unlisted-model:free"
	image := filepath.Join(req.Workdir, "image.png")
	imageData := testPNG(t, 384, 384)
	writeFixture(t, image, string(imageData), 0600)
	req.Attachments = []model.Attachment{
		{IsImage: true, MimeType: "image/png", FilePath: image},
		{FilePath: "file-mentioned-in-prompt.txt"},
	}
	driver := mockCLI(t, req, "pi", `
printf '%s\000' "$@" > argv
while [ "$#" -gt 0 ]; do
	case "$1" in
		--extension)
			if [ -f "$2" ]; then cp -p "$2" extension.ts; fi
			shift ;;
		--append-system-prompt) cp "$2" instructions.md; shift ;;
	esac
	shift
done
`+piReadPrompt+`
cat events.jsonl
if IFS= read -r extra; then exit 2; fi
`)
	if driver.Name() != "pi" || !driver.SupportsNativeSteer() {
		t.Fatal("Pi registry entry does not advertise native steering")
	}
	large := strings.Repeat("字", 45000)
	fixture := `{"type":"message_start","message":{"role":"assistant"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"Checking "}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Checking files."}],"stopReason":"toolUse","usage":{"input":50,"output":10,"cacheRead":5,"cacheWrite":2,"cacheWrite1h":1,"reasoning":4,"totalTokens":67,"cost":{"input":0.01,"output":0.02,"cacheRead":0.002,"cacheWrite":0.001,"total":0.032,"totalFromProvider":true}}}}
{"type":"tool_execution_start","toolCallId":"a1","toolName":"read","args":{"path":"a.go"}}
{"type":"tool_execution_end","toolCallId":"a1","toolName":"read","args":{"path":"a.go"},"result":{"content":[{"type":"text","text":"` + large + `"}]},"isError":false,"durationMs":250}
{"type":"agent_end","willRetry":true}
{"type":"message_start","message":{"role":"assistant"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Done."}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"private"},{"type":"text","text":"Done."}],"stopReason":"stop","usage":{"input":60,"output":12,"cacheRead":3,"cacheWrite":1,"totalTokens":76,"cost":{"input":0.02,"output":0.01,"cacheRead":0.001,"cacheWrite":0.001,"total":0.031}}}}
{"type":"agent_end","willRetry":false}
{"type":"agent_settled","aborted":false}
`
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
	events := runTurn(t, driver, req)
	wantTypes := []string{"session_id", "text_delta", "work_trace", "text_replace", "tool_start", "tool_done", "text_delta", "work_trace", "usage", "done"}
	if got := eventTypes(events); !slices.Equal(got, wantTypes) {
		t.Fatalf("Pi event types = %v, want %v", got, wantTypes)
	}
	if eventData(t, events, "session_id")["session_id"] != piTestSession ||
		eventData(t, events, "text_replace")["text"] != "" ||
		eventData(t, events, "done")["response"] != "Done." {
		t.Fatal("Pi session or reply did not round-trip")
	}
	var piTraces []object
	for _, ev := range events {
		if ev.Type == "work_trace" {
			piTraces = append(piTraces, ev.Data)
		}
	}
	if len(piTraces) != 2 || piTraces[0]["kind"] != "commentary" || piTraces[0]["text"] != "Checking files." ||
		piTraces[1]["kind"] != "thinking" || piTraces[1]["text"] != "private" {
		t.Fatalf("Pi work_trace = %v", piTraces)
	}
	if got := joinedDeltas(events); got != "Checking Done." {
		t.Errorf("Pi deltas = %q", got)
	}
	if tool := eventData(t, events, "tool_start"); tool["id"] != "a1" || tool["name"] != "read" ||
		asObject(tool["parameters"])["path"] != "a.go" {
		t.Errorf("wrong Pi tool start: %v", tool)
	}
	if done := eventData(t, events, "tool_done"); done["output"] != strings.Repeat("字", 4000) ||
		done["duration_seconds"] != 0.25 || done["error"] != nil {
		t.Error("large Pi tool result lost its output or duration")
	}
	usage := eventData(t, events, "usage")
	for key, want := range map[string]int{
		"input_tokens": 110, "output_tokens": 22, "cache_read_tokens": 8, "cache_write_tokens": 3,
		"cache_write_1h_tokens": 1, "thinking_tokens": 4, "total_tokens": 143,
		"context_tokens": 64, // last single assistant call: 60 + 3 + 1 (not cumulative 110 + 8 + 3)
	} {
		if usage[key] != want {
			t.Errorf("Pi %s = %v, want %d", key, usage[key], want)
		}
	}
	cost, ok := usage["cost_usd"].(float64)
	if !ok || math.Abs(cost-0.063) > 1e-9 || usage["provider_cost_usd"] != 0.032 {
		t.Errorf("Pi cost = %v", usage)
	}
	args := recordedArgs(t, req)
	requireArg(t, args, "--mode", "rpc")
	requireArg(t, args, "--session-dir", filepath.Join(req.CtxDir, "pi-sessions"))
	requireArg(t, args, "--model", req.Model)
	requireArg(t, args, "--extension", "builtin:mcp")
	requireArg(t, args, "--tools", "read,grep,find,ls,mcp__project_hub__*")
	if !slices.Contains(args, "--no-extensions") || !slices.Contains(args, "--no-approve") ||
		slices.Contains(args, "--session-id") || strings.Contains(strings.Join(args, "\x00"), req.MCPToken) {
		t.Fatal("wrong fresh Pi flags or capability exposed in argv")
	}
	if got := readFixture(t, filepath.Join(req.Workdir, "instructions.md")); got != req.SystemContext {
		t.Fatal("Pi system prompt file did not preserve Terrace context")
	}

	extension := filepath.Join(req.Workdir, "extension.ts")
	info, err := os.Stat(extension)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("Pi bridge was stored with mode %o", info.Mode().Perm())
	}
	_, rawConfig, ok := strings.Cut(readFixture(t, extension), `pi.registerMcpServer("project_hub", `)
	if !ok {
		t.Fatal("Pi extension did not register the Terrace bridge")
	}
	rawConfig, _, _ = strings.Cut(rawConfig, ");")
	var bridge struct {
		mcpServer
		Exposure string `json:"exposure"`
	}
	if err := json.Unmarshal([]byte(rawConfig), &bridge); err != nil {
		t.Fatal(err)
	}
	if bridge.Command != req.MCPBridgeCmd[0] || !slices.Equal(bridge.Args, req.MCPBridgeCmd[1:]) ||
		bridge.Exposure != "direct" || bridge.Env["TERRACE_HUB_SOCK"] != req.HubSock ||
		bridge.Env["TERRACE_MCP_TOKEN"] != req.MCPToken || bridge.Env["TERRACE_THREAD_ROLE"] != req.Role {
		t.Fatal("wrong Pi bridge command, environment, or exposure")
	}
	turnDirs, err := filepath.Glob(filepath.Join(req.CtxDir, "pi-turn-*"))
	if err != nil || len(turnDirs) != 0 {
		t.Fatal("Pi left a credential-bearing turn directory behind")
	}
	var state, prompt piCommand
	for name, destination := range map[string]*piCommand{"state.json": &state, "prompt.json": &prompt} {
		if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, name))), destination); err != nil {
			t.Fatal(err)
		}
	}
	if state.Type != "get_state" || prompt.Type != "prompt" || prompt.Message != req.Instruction() ||
		len(prompt.Images) != 1 || prompt.Images[0].Type != "image" ||
		prompt.Images[0].MimeType != "image/png" || !bytes.Equal(prompt.Images[0].Data, imageData) {
		t.Fatal("Pi RPC prompt, state, or large image did not round-trip")
	}

	req.RemoteSessionID = asString(events[0].Data["session_id"])
	req.UnrestrictedMode = true
	runTurn(t, driver, req)
	args = recordedArgs(t, req)
	requireArg(t, args, "--session-id", piTestSession)
	if slices.Contains(args, "--tools") || slices.Contains(args, "--no-extensions") || slices.Contains(args, "--no-approve") {
		t.Errorf("unexpected Pi unrestricted flags: %v", args)
	}
}

func TestPiStateContextWindow(t *testing.T) {
	for _, window := range []int{1_000_000, 1_048_576, 262_144, 0, -1} {
		t.Run(strconv.Itoa(window), func(t *testing.T) {
			req := fixtureRequest(t)
			driver := mockCLI(t, req, "pi", piReadCommands+`
cat <<'EVENTS'
{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"`+piTestSession+`","model":{"contextWindow":`+strconv.Itoa(window)+`,"maxTokens":8192}}}
{"type":"response","id":"prompt","success":true,"data":{"disposition":"started"}}
{"type":"message_end","message":{"role":"assistant","usage":{"input":200000,"cacheRead":50000}}}
{"type":"agent_settled","aborted":false}
EVENTS
`)
			usage := eventData(t, runTurn(t, driver, req), "usage")
			got, exists := usage["context_window"]
			if usage["context_tokens"] != 250_000 || exists != (window > 0) || (exists && got != window) {
				t.Errorf("Pi usage for window %d = %v", window, usage)
			}
		})
	}
}

func TestPiSuccessfulExitSurvivesSlowGroupCleanup(t *testing.T) {
	req := fixtureRequest(t)
	driver := mockCLI(t, req, "pi", piReadPrompt+`
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Settled."}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"agent_settled","aborted":false}'
if IFS= read -r extra; then exit 2; fi
`)
	req.StartProcessGroup = func() (int, func(), error) {
		return 0, func() { time.Sleep(drainGrace + 100*time.Millisecond) }, nil
	}
	events := runTurn(t, driver, req)
	if got := eventData(t, events, "done")["response"]; got != "Settled." {
		t.Fatalf("Pi response after group cleanup = %q", got)
	}
}

func TestPiSteerAcknowledgementAndSettleRace(t *testing.T) {
	for _, test := range []struct {
		name   string
		events string
	}{
		{"queued", `
printf '%s\n' '{"type":"response","id":"steer-1","command":"prompt","success":true,"data":{"disposition":"queued"}}'
`},
		{"started after previous run settled", `
printf '%s\n' '{"type":"agent_settled","aborted":false}'
printf '%s\n' '{"type":"response","id":"steer-1","command":"prompt","success":true,"data":{"disposition":"started"}}'
`},
		{"started after previous run aborted", `
printf '%s\n' '{"type":"agent_settled","aborted":true}'
printf '%s\n' '{"type":"response","id":"steer-1","command":"prompt","success":true,"data":{"disposition":"started"}}'
`},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := fixtureRequest(t)
			driver := mockCLI(t, req, "pi", piReadPrompt+`
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Working."}}'
IFS= read -r steer
printf '%s\n' "$steer" > steer.json
`+test.events+`
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Working."}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Steered."}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"agent_settled","aborted":false}'
if IFS= read -r extra; then exit 2; fi
`)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ready := make(chan struct{})
			finished := make(chan error, 1)
			var events []model.DriverEvent
			mark := watchSteerMark()
			go func() {
				finished <- driver.RunTurn(ctx, req, func(event model.DriverEvent) {
					events = append(events, event)
					mark.observe(event)
					if event.Type == "text_delta" {
						close(ready)
					}
				})
			}()
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal("Pi did not start streaming")
			}
			if accepted, err := driver.SteerActiveTurn(ctx, "other-thread", "wrong thread"); err != nil || accepted {
				t.Fatalf("Pi accepted an unrelated steer: %v, %v", accepted, err)
			}
			if accepted, err := driver.SteerActiveTurn(ctx, req.ThreadID, "Change direction."); err != nil || !accepted {
				t.Fatalf("Pi rejected a matching steer: %v, %v", accepted, err)
			}
			mark.returned(t)
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
			var steer piCommand
			if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "steer.json"))), &steer); err != nil {
				t.Fatal(err)
			}
			if steer.ID != "steer-1" || steer.Type != "prompt" || steer.StreamingBehavior != "steer" ||
				steer.Message != "Change direction." {
				t.Fatalf("Pi steering wire command = %+v", steer)
			}
			assertSteerMarkBefore(t, events, "Steered.")
			if got := eventData(t, events, "done")["response"]; got != "Working.\n\nSteered." {
				t.Fatalf("Pi ended the turn before the steering run: %q", got)
			}
			if accepted, err := driver.SteerActiveTurn(ctx, req.ThreadID, "late"); err != nil || accepted {
				t.Fatalf("Pi accepted a steer after its turn exited: %v, %v", accepted, err)
			}
		})
	}
}

func TestPiCancelKillsGroupAndUnblocksSteer(t *testing.T) {
	req := fixtureRequest(t)
	driver := mockCLI(t, req, "pi", piReadPrompt+`
trap '' TERM
sleep 60 &
child=$!
printf '%d\n' "$child" > child.pid
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Ready."}}'
IFS= read -r steer
printf '%s\n' "$steer" > steer.json
wait "$child"
`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan *exec.Cmd, 1)
	req.OnProcess = func(cmd *exec.Cmd) { started <- cmd }
	ready := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- driver.RunTurn(ctx, req, func(event model.DriverEvent) {
			if event.Type == "text_delta" {
				close(ready)
			}
		})
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("Pi did not start the lingering process")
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
		t.Fatalf("Pi child is outside CLI process group: %v", err)
	}

	steered := make(chan bool, 1)
	go func() {
		accepted, _ := driver.SteerActiveTurn(t.Context(), req.ThreadID, "Pending steer")
		steered <- accepted
	}()
	for {
		if _, err := os.Stat(filepath.Join(req.Workdir, "steer.json")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("Pi did not receive the steer before cancellation")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Pi cancellation returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Pi cancellation hung on a child holding stdout")
	}
	select {
	case accepted := <-steered:
		if accepted {
			t.Fatal("Pi accepted a steer without an acknowledgement")
		}
	case <-time.After(time.Second):
		t.Fatal("Pi steering waited after turn cancellation")
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("Pi was not killed and reaped: %v", cmd.ProcessState)
	}
	deadline := time.Now().Add(time.Second)
	for processRunning(child) {
		if time.Now().After(deadline) {
			t.Fatal("Pi child survived cancellation")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPiErrorExitAndStructuredError(t *testing.T) {
	req := fixtureRequest(t)
	log := "discarded prefix" + strings.Repeat("x", 128*1024) + "Pi exit " + req.MCPToken
	writeFixture(t, filepath.Join(req.Workdir, "stderr.log"), log, 0600)
	driver := mockCLI(t, req, "pi", `cat stderr.log >&2; exit 5`)
	events := runTurn(t, driver, req)
	if !slices.Equal(eventTypes(events), []string{"error"}) {
		t.Fatalf("Pi exit events = %v", eventTypes(events))
	}
	if got := asString(events[0].Data["error"]); len(got) != 1500 || !strings.HasSuffix(got, "Pi exit [redacted]") {
		t.Fatal("Pi diagnostics did not preserve a bounded, redacted stderr tail")
	}

	driver = mockCLI(t, req, "pi", piReadPrompt+`
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"provider unavailable"}}'
printf '%s\n' '{"type":"agent_settled","aborted":false}'
if IFS= read -r extra; then exit 2; fi
`)
	events = runTurn(t, driver, req)
	if !slices.Equal(eventTypes(events), []string{"session_id", "error"}) ||
		eventData(t, events, "error")["error"] != "provider unavailable" {
		t.Fatalf("Pi provider error events = %v", events)
	}
}

func TestPiMissingSteerAcknowledgementEndsTurn(t *testing.T) {
	req := fixtureRequest(t)
	driver := mockCLI(t, req, "pi", piReadPrompt+`
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Ready."}}'
IFS= read -r steer
printf '%s\n' '{"type":"agent_settled","aborted":false}'
if IFS= read -r extra; then exit 2; fi
`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{})
	finished := make(chan error, 1)
	var events []model.DriverEvent
	go func() {
		finished <- driver.RunTurn(ctx, req, func(event model.DriverEvent) {
			events = append(events, event)
			if event.Type == "text_delta" {
				close(ready)
			}
		})
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("Pi did not start streaming")
	}
	steerCtx, stopSteer := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stopSteer()
	if accepted, err := driver.SteerActiveTurn(steerCtx, req.ThreadID, "Unacknowledged"); accepted ||
		!errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unacknowledged steer = %t, %v", accepted, err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
		if got := asString(eventData(t, events, "error")["error"]); !strings.Contains(got, "steer acknowledgement") {
			t.Fatalf("missing RPC timeout diagnosis: %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Pi turn hung after its steer acknowledgement timed out")
	}
}

func TestPiThinkingDeltaAndTextOnlyTurn(t *testing.T) {
	req := fixtureRequest(t)
	driver := mockCLI(t, req, "pi", piReadPrompt+`
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"Step 1 "`+`}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"with `+req.MCPToken+`"}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Let me check."}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Let me check."}],"stopReason":"toolUse"}}'
printf '%s\n' '{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"ls"}}'
printf '%s\n' '{"type":"tool_execution_end","toolCallId":"t1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}'
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Clean answer."}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Clean answer."}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"agent_settled","aborted":false}'
if IFS= read -r extra; then exit 2; fi
`)
	events := runTurn(t, driver, req)
	var thinkingDeltas strings.Builder
	var commentaries []string
	for _, ev := range events {
		if ev.Type == "work_trace" {
			if ev.Data["kind"] == "thinking" {
				thinkingDeltas.WriteString(asString(ev.Data["delta"]))
			} else if ev.Data["kind"] == "commentary" {
				commentaries = append(commentaries, asString(ev.Data["text"]))
			}
		}
	}
	if thinkingDeltas.String() != "Step 1 with [redacted]" {
		t.Fatalf("Pi thinking deltas = %q, want redacted thinking", thinkingDeltas.String())
	}
	if !slices.Equal(commentaries, []string{"Let me check."}) {
		t.Fatalf("Pi commentaries = %v", commentaries)
	}
	if got := eventData(t, events, "done")["response"]; got != "Clean answer." {
		t.Fatalf("Pi final response = %q", got)
	}

	// Text-only Pi turn emits no work_trace.
	plainDriver := mockCLI(t, req, "pi", piReadPrompt+`
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Direct reply."}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Direct reply."}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"agent_settled","aborted":false}'
if IFS= read -r extra; then exit 2; fi
`)
	plainEvents := runTurn(t, plainDriver, req)
	for _, ev := range plainEvents {
		if ev.Type == "work_trace" {
			t.Fatalf("unexpected work_trace on plain Pi turn: %v", ev)
		}
	}
	if got := eventData(t, plainEvents, "done")["response"]; got != "Direct reply." {
		t.Fatalf("Pi plain response = %q", got)
	}
}

// assertSteerMarkBefore checks that a driver marks an accepted steer once,
// before the output that follows it.
func assertSteerMarkBefore(t *testing.T, events []model.DriverEvent, text string) {
	t.Helper()
	mark, marks := -1, 0
	for i, event := range events {
		if event.Type == SteerAcceptedEvent {
			mark, marks = i, marks+1
		}
	}
	after := slices.IndexFunc(events, func(event model.DriverEvent) bool {
		return strings.Contains(eventString(event.Data, "delta")+eventString(event.Data, "text"), text)
	})
	if marks != 1 || after < 0 || mark > after {
		t.Fatalf("steer mark at %d (%d marks), first %q output at %d: %+v", mark, marks, text, after, events)
	}
}

func eventString(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return value
}

// steerMarkWatch checks that a driver emits its steer mark before the
// acknowledgement releases SteerActiveTurn. The event callback holds the
// stream reader briefly; a steer that returns meanwhile was acknowledged first.
type steerMarkWatch struct {
	steerReturned atomic.Bool
	early         chan bool
}

func watchSteerMark() *steerMarkWatch { return &steerMarkWatch{early: make(chan bool, 1)} }

func (w *steerMarkWatch) observe(event model.DriverEvent) {
	if event.Type == SteerAcceptedEvent {
		time.Sleep(50 * time.Millisecond)
		w.early <- !w.steerReturned.Load()
	}
}

func (w *steerMarkWatch) returned(t *testing.T) {
	t.Helper()
	w.steerReturned.Store(true)
	select {
	case early := <-w.early:
		if !early {
			t.Fatal("SteerActiveTurn returned before the driver marked the steer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not mark the accepted steer")
	}
}

func TestPiPromptLargeImage(t *testing.T) {
	req := fixtureRequest(t)
	req.Attachments = []model.Attachment{testAttachment(t, "large.png", "image/png", testPNG(t, 2064, 1024))}
	cmd := piPrompt(req)
	if len(cmd.Images) != 1 || cmd.Images[0].Type != "image" || cmd.Message != req.Instruction() {
		t.Fatal("missing image or changed text")
	}
	checkPreview(t, cmd.Images[0].MimeType, cmd.Images[0].Data)
}
