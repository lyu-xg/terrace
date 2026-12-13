package driver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func codexAppServerHandshake(threadID, turnID string) string {
	return `
printf '%s\000' "$@" > argv
IFS= read -r init_req
printf '%s\n' "$init_req" > rpc.jsonl
printf '%s\n' '{"id":1,"result":{"userAgent":"codex-fixture"}}'
IFS= read -r init_notif
printf '%s\n' "$init_notif" >> rpc.jsonl
IFS= read -r thread_req
printf '%s\n' "$thread_req" >> rpc.jsonl
printf '%s\n' '{"id":2,"result":{"thread":{"id":"` + threadID + `"}}}'
IFS= read -r turn_req
printf '%s\n' "$turn_req" >> rpc.jsonl
printf '%s\n' '{"id":3,"result":{"turn":{"id":"` + turnID + `","status":"inProgress","items":[]}}}'
`
}

func codexRecordingAppServer(threadID, turnID string) string {
	return codexAppServerHandshake(threadID, turnID) + `
cat events.jsonl
if IFS= read -r extra; then exit 2; fi
`
}

func readRPCMessages(t *testing.T, path string) []object {
	t.Helper()
	raw := strings.TrimSpace(readFixture(t, path))
	if raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	msgs := make([]object, 0, len(lines))
	for _, line := range lines {
		var msg object
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("unmarshal RPC line %q: %v", line, err)
		}
		msgs = append(msgs, msg)
	}
	return msgs
}

func TestCodexAppServerHandshakeStreamingUsageAndImages(t *testing.T) {
	req := fixtureRequest(t)
	req.Model = "gpt-5.4"
	req.Effort = "high"
	img1 := filepath.Join(req.Workdir, "diagram.png")
	img2 := filepath.Join(req.Workdir, "photo.jpg")
	req.Attachments = []model.Attachment{
		{IsImage: true, FilePath: img1},
		{IsImage: false, FilePath: filepath.Join(req.Workdir, "notes.txt")},
		{IsImage: true, FilePath: img2},
	}
	extraDir := t.TempDir()
	req.ExtraDirs = []string{req.Workdir, extraDir, extraDir}

	fixture := strings.Join([]string{
		`{"method":"thread/started","params":{"thread":{"id":"cdx-stream-1"}}}`,
		`{"method":"turn/started","params":{"threadId":"cdx-stream-1","turn":{"id":"turn-stream-1","status":"inProgress","items":[]}}}`,
		`{"method":"item/started","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"r1","type":"reasoning","summary":[]}}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","itemId":"r1","delta":"Inspecting ","summaryIndex":0}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","itemId":"r1","delta":"with ` + req.MCPToken + `","summaryIndex":0}}`,
		`{"method":"item/completed","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"r1","type":"reasoning","summary":["Inspecting with ` + req.MCPToken + `"]}}}`,
		`{"method":"item/started","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"c1","type":"agentMessage","phase":"commentary","text":""}}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","itemId":"c1","delta":"Running "}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","itemId":"c1","delta":"tests."}}`,
		`{"method":"item/completed","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"c1","type":"agentMessage","phase":"commentary","text":"Running tests."}}}`,
		`{"method":"turn/plan/updated","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","plan":[{"step":"Inspect","status":"completed"},{"step":"Verify","status":"inProgress"}]}}`,
		`{"method":"item/started","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"cmd1","type":"commandExecution","command":"go test ./...","status":"inProgress"}}}`,
		`{"method":"item/commandExecution/outputDelta","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","itemId":"cmd1","delta":"PASS\n"}}`,
		`{"method":"item/completed","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"cmd1","type":"commandExecution","command":"go test ./...","status":"completed","exitCode":0,"durationMs":250}}}`,
		`{"method":"item/started","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"mcp1","type":"mcpToolCall","server":"project_hub","tool":"project_memory_list","arguments":{"category":"architecture"},"status":"inProgress"}}}`,
		`{"method":"item/completed","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"mcp1","type":"mcpToolCall","server":"project_hub","tool":"project_memory_list","arguments":{"category":"architecture"},"status":"completed","durationMs":12,"result":{"content":[{"type":"text","text":"ok-from-mcp"}]}}}}`,
		`{"method":"item/started","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":""}}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","itemId":"f1","delta":"All "}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","itemId":"f1","delta":"green."}}`,
		`{"method":"item/completed","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"All green."}}}`,
		`{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","tokenUsage":{"total":{"inputTokens":20000,"cachedInputTokens":12000,"cacheWriteInputTokens":0,"outputTokens":40,"reasoningOutputTokens":10,"totalTokens":20040},"last":{"inputTokens":20000,"cachedInputTokens":12000,"outputTokens":40,"reasoningOutputTokens":10,"totalTokens":20040},"modelContextWindow":828400}}}`,
		`{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-stream-1","turnId":"turn-stream-1","tokenUsage":{"total":{"inputTokens":45000,"cachedInputTokens":35000,"cacheWriteInputTokens":50,"outputTokens":95,"reasoningOutputTokens":25,"totalTokens":45095},"last":{"inputTokens":25000,"cachedInputTokens":23000,"outputTokens":55,"reasoningOutputTokens":15,"totalTokens":25055},"modelContextWindow":828400}}}`,
		`{"method":"turn/completed","params":{"threadId":"cdx-stream-1","turn":{"id":"turn-stream-1","status":"completed","items":[]}}}`,
	}, "\n") + "\n"
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)

	drv := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-stream-1", "turn-stream-1"))
	if !drv.SupportsNativeSteer() {
		t.Fatal("codexDriver must advertise SupportsNativeSteer() == true")
	}
	events := runTurn(t, drv, req)

	// Verify session_id emitted exactly once despite both thread/start response and thread/started notification.
	sessionCount := 0
	for _, ev := range events {
		if ev.Type == "session_id" {
			sessionCount++
			if ev.Data["session_id"] != "cdx-stream-1" {
				t.Fatalf("unexpected session_id: %v", ev.Data)
			}
		}
	}
	if sessionCount != 1 {
		t.Fatalf("session_id count = %d, want 1", sessionCount)
	}

	// Verify live streaming deltas and clean final reply without redundant text_replace.
	if got := joinedDeltas(events); got != "All green." {
		t.Fatalf("joined text_delta = %q, want %q", got, "All green.")
	}
	for _, ev := range events {
		if ev.Type == "text_replace" {
			t.Fatalf("unexpected text_replace when final_answer streamed cleanly: %+v", ev)
		}
	}
	if got := eventData(t, events, "done")["response"]; got != "All green." {
		t.Fatalf("done response = %q, want %q", got, "All green.")
	}

	// Verify thinking & commentary streamed via work_trace with token redaction.
	var thinking, commentary strings.Builder
	for _, ev := range events {
		if ev.Type == "work_trace" {
			raw, _ := json.Marshal(ev.Data)
			if strings.Contains(string(raw), req.MCPToken) {
				t.Fatalf("MCP token leaked in work_trace: %s", raw)
			}
			switch ev.Data["kind"] {
			case "thinking":
				thinking.WriteString(asString(ev.Data["delta"]))
				thinking.WriteString(asString(ev.Data["text"]))
			case "commentary":
				commentary.WriteString(asString(ev.Data["delta"]))
				commentary.WriteString(asString(ev.Data["text"]))
			}
		}
	}
	if thinking.String() != "Inspecting with [redacted]" {
		t.Fatalf("thinking trace = %q, want %q", thinking.String(), "Inspecting with [redacted]")
	}
	if commentary.String() != "Running tests." {
		t.Fatalf("commentary trace = %q, want %q", commentary.String(), "Running tests.")
	}

	// Verify commandExecution used outputDelta fallback and mcpToolCall extracted text content.
	var toolDones []object
	for _, ev := range events {
		if ev.Type == "tool_done" {
			toolDones = append(toolDones, ev.Data)
		}
	}
	if len(toolDones) != 2 {
		t.Fatalf("tool_done count = %d (%v), want 2", len(toolDones), toolDones)
	}
	if toolDones[0]["name"] != "run_command" || toolDones[0]["output"] != "PASS\n" || toolDones[0]["duration_seconds"] != 0.25 {
		t.Fatalf("unexpected commandExecution tool_done: %v", toolDones[0])
	}
	if toolDones[1]["name"] != "project_memory_list" || toolDones[1]["output"] != "ok-from-mcp" || toolDones[1]["duration_seconds"] != 0.012 {
		t.Fatalf("unexpected mcpToolCall tool_done: %v", toolDones[1])
	}

	// Verify plan snapshot.
	planSteps := eventData(t, events, "plan")["steps"].([]model.PlanStep)
	if len(planSteps) != 2 || planSteps[0].Status != "done" || planSteps[1].Status != "in_progress" {
		t.Fatalf("unexpected plan steps: %+v", planSteps)
	}

	// Verify usage emitted ONCE with the fresh turn total and the last call’s context usage and window.
	usageCount := 0
	var usage object
	for _, ev := range events {
		if ev.Type == "usage" {
			usageCount++
			usage = ev.Data
		}
	}
	if usageCount != 1 {
		t.Fatalf("usage count = %d, want 1", usageCount)
	}
	for key, want := range map[string]any{
		"input_tokens":          45000,
		"output_tokens":         95,
		"cache_read_tokens":     35000,
		"cache_creation_tokens": 50,
		"thinking_tokens":       25,
		"context_tokens":        25000,
		"context_window":        828400,
		"usage_scope":           "turn",
		"session_id":            "cdx-stream-1",
		"session_resumed":       false,
	} {
		if usage[key] != want {
			t.Errorf("usage[%q] = %v (%T), want %v (%T)", key, usage[key], usage[key], want, want)
		}
	}

	// Verify exact JSON-RPC handshake frames.
	rpcs := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
	if len(rpcs) != 4 {
		t.Fatalf("RPC request count = %d, want 4: %+v", len(rpcs), rpcs)
	}
	if rpcs[0]["method"] != "initialize" {
		t.Fatalf("rpc[0] = %v, want initialize", rpcs[0])
	}
	initParams := asObject(rpcs[0]["params"])
	if initParams["capabilities"] != nil {
		t.Fatalf("initialize capabilities = %v, want nil", initParams["capabilities"])
	}
	if rpcs[1]["method"] != "initialized" || rpcs[1]["id"] != nil {
		t.Fatalf("rpc[1] = %v, want initialized notification", rpcs[1])
	}
	if rpcs[2]["method"] != "thread/start" {
		t.Fatalf("rpc[2] = %v, want thread/start", rpcs[2])
	}
	thParams := asObject(rpcs[2]["params"])
	if thParams["model"] != "gpt-5.4" || thParams["cwd"] != req.Workdir ||
		thParams["approvalPolicy"] != "never" || thParams["sandbox"] != "workspace-write" ||
		thParams["developerInstructions"] != req.SystemContext ||
		asObject(thParams["config"])["model_reasoning_effort"] != "high" {
		t.Fatalf("unexpected thread/start params: %+v", thParams)
	}
	if rpcs[3]["method"] != "turn/start" {
		t.Fatalf("rpc[3] = %v, want turn/start", rpcs[3])
	}
	turnParams := asObject(rpcs[3]["params"])
	if turnParams["threadId"] != "cdx-stream-1" || turnParams["effort"] != "high" ||
		turnParams["model"] != "gpt-5.4" || turnParams["cwd"] != req.Workdir ||
		turnParams["approvalPolicy"] != "never" {
		t.Fatalf("unexpected turn/start params: %+v", turnParams)
	}
	sb := asObject(turnParams["sandboxPolicy"])
	if sb["type"] != "workspaceWrite" {
		t.Fatalf("sandboxPolicy = %+v", sb)
	}
	roots := asArray(sb["writableRoots"])
	if len(roots) != 2 || roots[0] != filepath.Clean(req.Workdir) || roots[1] != filepath.Clean(extraDir) {
		t.Fatalf("writableRoots = %v, want [%s %s]", roots, req.Workdir, extraDir)
	}
	inputs := asArray(turnParams["input"])
	if len(inputs) != 3 ||
		asObject(inputs[0])["type"] != "text" || asObject(inputs[0])["text"] != req.Instruction() ||
		asObject(inputs[1])["type"] != "localImage" || asObject(inputs[1])["path"] != img1 ||
		asObject(inputs[2])["type"] != "localImage" || asObject(inputs[2])["path"] != img2 {
		t.Fatalf("unexpected turn/start input: %+v", inputs)
	}
}

func TestCodexAppServerResumeUnrestricted(t *testing.T) {
	req := fixtureRequest(t)
	req.RemoteSessionID = "cdx-existing-42"
	req.UnrestrictedMode = true
	req.Model = ""
	t.Setenv("TERRACE_CODEX_SESSIONS", req.Workdir)
	writeFixture(t, filepath.Join(req.Workdir, "rollout-fixture-cdx-existing-42.jsonl"),
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":10,"cached_input_tokens":40,"cache_write_input_tokens":0,"reasoning_output_tokens":4}}}}`, 0600)
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"),
		`{"method":"item/completed","params":{"threadId":"cdx-existing-42","turnId":"turn-r1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Resumed cleanly."}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-existing-42","turnId":"turn-r1","tokenUsage":{"total":{"inputTokens":100,"outputTokens":10,"cachedInputTokens":40,"cacheWriteInputTokens":0,"reasoningOutputTokens":4},"last":{"inputTokens":100,"outputTokens":10},"modelContextWindow":100000}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-existing-42","turnId":"turn-r1","tokenUsage":{"total":{"inputTokens":130,"outputTokens":13,"cachedInputTokens":50,"cacheWriteInputTokens":4,"reasoningOutputTokens":5},"last":{"inputTokens":30,"outputTokens":3,"cachedInputTokens":10,"cacheWriteInputTokens":4,"reasoningOutputTokens":1},"modelContextWindow":100000}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-existing-42","turnId":"turn-r1","tokenUsage":{"total":{"inputTokens":180,"outputTokens":20,"cachedInputTokens":65,"cacheWriteInputTokens":5,"reasoningOutputTokens":8},"last":{"inputTokens":50,"outputTokens":7,"cachedInputTokens":15,"cacheWriteInputTokens":1,"reasoningOutputTokens":3},"modelContextWindow":100000}}}
{"method":"turn/completed","params":{"threadId":"cdx-existing-42","turn":{"id":"turn-r1","status":"completed","items":[]}}}
`, 0600)

	drv := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-existing-42", "turn-r1"))
	events := runTurn(t, drv, req)
	if got := eventData(t, events, "done")["response"]; got != "Resumed cleanly." {
		t.Fatalf("done response = %q", got)
	}
	usage := eventData(t, events, "usage")
	if usage["session_resumed"] != true || usage["session_id"] != "cdx-existing-42" || usage["context_tokens"] != 50 ||
		usage["context_window"] != 100000 || usage["usage_scope"] != "turn" || usage["input_tokens"] != 80 ||
		usage["output_tokens"] != 10 || usage["cache_read_tokens"] != 25 || usage["cache_creation_tokens"] != 5 || usage["thinking_tokens"] != 4 {
		t.Fatalf("unexpected resumed usage: %+v", usage)
	}

	rpcs := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
	if len(rpcs) != 4 || rpcs[2]["method"] != "thread/resume" {
		t.Fatalf("expected thread/resume, got %+v", rpcs)
	}
	resParams := asObject(rpcs[2]["params"])
	if resParams["threadId"] != "cdx-existing-42" || resParams["excludeTurns"] != true ||
		resParams["sandbox"] != "danger-full-access" || resParams["approvalPolicy"] != "never" ||
		resParams["model"] != nil {
		t.Fatalf("unexpected thread/resume params: %+v", resParams)
	}
	turnParams := asObject(rpcs[3]["params"])
	if asObject(turnParams["sandboxPolicy"])["type"] != "dangerFullAccess" || turnParams["model"] != nil {
		t.Fatalf("unexpected unrestricted turn/start params: %+v", turnParams)
	}
}

func TestCodexAppServerResumeWithoutRolloutBaseline(t *testing.T) {
	req := fixtureRequest(t)
	req.RemoteSessionID = "fixture-no-rollout"
	t.Setenv("TERRACE_CODEX_SESSIONS", req.Workdir)
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"method":"thread/tokenUsage/updated","params":{"threadId":"fixture-no-rollout","turnId":"previous","tokenUsage":{"total":{"inputTokens":100,"outputTokens":10},"last":{"inputTokens":100,"outputTokens":10}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"fixture-no-rollout","turnId":"current","tokenUsage":{"total":{"inputTokens":100,"outputTokens":10},"last":{"inputTokens":100,"outputTokens":10}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"fixture-no-rollout","turnId":"current","tokenUsage":{"total":{"inputTokens":130,"outputTokens":13},"last":{"inputTokens":30,"outputTokens":3}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"fixture-no-rollout","turnId":"current","tokenUsage":{"total":{"inputTokens":130,"outputTokens":13},"last":{"inputTokens":30,"outputTokens":3}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"fixture-no-rollout","turnId":"current","tokenUsage":{"total":{"inputTokens":180,"outputTokens":20},"last":{"inputTokens":50,"outputTokens":7},"modelContextWindow":100000}}}
{"method":"turn/completed","params":{"threadId":"fixture-no-rollout","turn":{"id":"current","status":"completed"}}}
`, 0600)
	d := mockCLI(t, req, "codex", codexRecordingAppServer(req.RemoteSessionID, "current"))
	u := eventData(t, runTurn(t, d, req), "usage")
	if u["input_tokens"] != 80 || u["output_tokens"] != 10 || u["context_tokens"] != 50 || u["context_window"] != 100000 {
		t.Fatalf("resumed usage = %v", u)
	}
}

func TestCodexRolloutSearchBoundsDirectoryEntries(t *testing.T) {
	dir := t.TempDir()
	subdir := filepath.Join(dir, "2026")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(subdir, "rollout-fixture.jsonl")
	writeFixture(t, want, "fixture", 0600)
	writeFixture(t, filepath.Join(dir, "unrelated.jsonl"), "fixture", 0600)
	remaining := 2
	if got := findCodexRolloutFile(dir, "-fixture.jsonl", 4, &remaining); got != "" || remaining != 0 {
		t.Fatalf("search crossed exhausted budget: path %q, remaining %d", got, remaining)
	}
	remaining = 3
	if got := findCodexRolloutFile(dir, "-fixture.jsonl", 4, &remaining); got != want || remaining != 0 {
		t.Fatalf("search inside budget: path %q, remaining %d", got, remaining)
	}
}

func TestCodexAppServerActiveSteerACKAndCASRejection(t *testing.T) {
	t.Run("active steer accepted with matching turnId", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "codex", codexAppServerHandshake("cdx-steer-1", "turn-steer-1")+`
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-steer-1","turnId":"turn-steer-1","item":{"id":"cmd1","type":"commandExecution","command":"sleep 3","status":"inProgress"}}}'
IFS= read -r steer_req
printf '%s\n' "$steer_req" > steer.json
printf '%s\n' '{"id":4,"result":{"turnId":"turn-steer-1"}}'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"cdx-steer-1","turnId":"turn-steer-1","item":{"id":"cmd1","type":"commandExecution","command":"sleep 3","status":"completed","exitCode":0}}}'
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-steer-1","turnId":"turn-steer-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":""}}}'
printf '%s\n' '{"method":"item/agentMessage/delta","params":{"threadId":"cdx-steer-1","turnId":"turn-steer-1","itemId":"f1","delta":"Steered OK"}}'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"cdx-steer-1","turnId":"turn-steer-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Steered OK"}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"cdx-steer-1","turn":{"id":"turn-steer-1","status":"completed","items":[]}}}'
if IFS= read -r extra; then exit 2; fi
`)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		toolReady := make(chan struct{})
		finished := make(chan error, 1)
		var (
			mu     sync.Mutex
			events []model.DriverEvent
		)
		go func() {
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
				if ev.Type == "tool_start" {
					close(toolReady)
				}
			})
		}()

		select {
		case <-toolReady:
		case err := <-finished:
			t.Fatalf("turn exited before tool_start: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for tool_start")
		}

		// Wrong thread must not steer.
		if accepted, err := drv.SteerActiveTurn(ctx, "other-thread", "ignore"); accepted || err != nil {
			t.Fatalf("unrelated thread steer = (%t, %v), want (false, nil)", accepted, err)
		}

		// Matching active turn receives turn/steer with exact threadId & expectedTurnId.
		accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Switch to plan B")
		if err != nil || !accepted {
			t.Fatalf("active steer = (%t, %v), want (true, nil)", accepted, err)
		}

		if err := <-finished; err != nil {
			t.Fatalf("RunTurn failed: %v", err)
		}

		var steerMsg object
		if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "steer.json"))), &steerMsg); err != nil {
			t.Fatal(err)
		}
		if steerMsg["method"] != "turn/steer" {
			t.Fatalf("steer method = %v, want turn/steer", steerMsg["method"])
		}
		params := asObject(steerMsg["params"])
		if params["threadId"] != "cdx-steer-1" || params["expectedTurnId"] != "turn-steer-1" {
			t.Fatalf("steer CAS params = %+v", params)
		}
		inputs := asArray(params["input"])
		if len(inputs) != 1 || asObject(inputs[0])["type"] != "text" || asObject(inputs[0])["text"] != "Switch to plan B" {
			t.Fatalf("steer input = %+v", inputs)
		}

		mu.Lock()
		gotDone := eventData(t, events, "done")["response"]
		assertSteerMarkBefore(t, events, "Steered OK")
		mu.Unlock()
		if gotDone != "Steered OK" {
			t.Fatalf("done response = %q, want Steered OK", gotDone)
		}

		// Post-exit steer returns (false, nil) cleanly.
		if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "too late"); accepted || err != nil {
			t.Fatalf("post-exit steer = (%t, %v), want (false, nil)", accepted, err)
		}
	})

	for _, tc := range []struct {
		name     string
		errReply string
	}{
		{"stale expectedTurnId CAS mismatch", `{"id":4,"error":{"code":-32600,"message":"expected active turn id stale but found turn-cas-1"}}`},
		{"activeTurnNotSteerable", `{"id":4,"error":{"code":-32600,"message":"no active turn to steer","data":{"reason":"activeTurnNotSteerable"}}}`},
		{"mismatched turnId in result", `{"id":4,"result":{"turnId":"different-turn"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			drv := mockCLI(t, req, "codex", codexAppServerHandshake("cdx-cas-1", "turn-cas-1")+`
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-cas-1","turnId":"turn-cas-1","item":{"id":"cmd1","type":"commandExecution","command":"work","status":"inProgress"}}}'
IFS= read -r steer_req
printf '%s\n' '`+tc.errReply+`'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"cdx-cas-1","turnId":"turn-cas-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Original finished"}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"cdx-cas-1","turn":{"id":"turn-cas-1","status":"completed","items":[]}}}'
if IFS= read -r extra; then exit 2; fi
`)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			toolReady := make(chan struct{})
			finished := make(chan error, 1)
			var (
				mu     sync.Mutex
				events []model.DriverEvent
			)
			go func() {
				finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
					mu.Lock()
					events = append(events, ev)
					mu.Unlock()
					if ev.Type == "tool_start" {
						close(toolReady)
					}
				})
			}()
			<-toolReady

			accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Should be rejected")
			if accepted || err == nil {
				t.Fatalf("rejected steer = (%t, %v), want (false, non-nil error)", accepted, err)
			}
			if err := <-finished; err != nil {
				t.Fatalf("turn should still finish cleanly after CAS rejection: %v", err)
			}
			mu.Lock()
			gotDone := eventData(t, events, "done")["response"]
			if slices.ContainsFunc(events, func(event model.DriverEvent) bool { return event.Type == SteerAcceptedEvent }) {
				t.Fatalf("rejected steer was marked as accepted: %+v", events)
			}
			mu.Unlock()
			if gotDone != "Original finished" {
				t.Fatalf("done response = %q", gotDone)
			}
		})
	}
}

func TestCodexAppServerSteerRaceWithTurnCompleted(t *testing.T) {
	req := fixtureRequest(t)
	// Server emits turn/completed immediately after reading turn/steer, then returns "no active turn to steer".
	// The driver must keep stdin open until the in-flight steer response arrives, then close stdin cleanly.
	drv := mockCLI(t, req, "codex", codexAppServerHandshake("cdx-race-1", "turn-race-1")+`
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-race-1","turnId":"turn-race-1","item":{"id":"cmd1","type":"commandExecution","command":"work","status":"inProgress"}}}'
IFS= read -r steer_req
printf '%s\n' '{"method":"item/completed","params":{"threadId":"cdx-race-1","turnId":"turn-race-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Finished just before steer"}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"cdx-race-1","turn":{"id":"turn-race-1","status":"completed","items":[]}}}'
sleep 0.05
printf '%s\n' '{"id":4,"error":{"code":-32600,"message":"no active turn to steer"}}'
if IFS= read -r extra; then exit 2; fi
`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ready := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
			if ev.Type == "tool_start" {
				close(ready)
			}
		})
	}()
	<-ready

	accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Late steer")
	if accepted || err == nil || !strings.Contains(err.Error(), "no active turn to steer") {
		t.Fatalf("race steer = (%t, %v), want rejection error", accepted, err)
	}
	if err := <-finished; err != nil {
		t.Fatalf("RunTurn error = %v", err)
	}
}

func TestCodexAppServerUnexpectedServerRequestsAutoDeclined(t *testing.T) {
	req := fixtureRequest(t)
	drv := mockCLI(t, req, "codex", codexAppServerHandshake("cdx-sr-1", "turn-sr-1")+`
printf '%s\n' '{"id":101,"method":"item/commandExecution/requestApproval","params":{"threadId":"cdx-sr-1","turnId":"turn-sr-1","itemId":"c1"}}'
IFS= read -r r1
printf '%s\n' "$r1" > sr1.json
printf '%s\n' '{"id":"req-elicit","method":"mcpServer/elicitation/request","params":{"serverName":"hub","threadId":"cdx-sr-1"}}'
IFS= read -r r2
printf '%s\n' "$r2" > sr2.json
printf '%s\n' '{"id":103,"method":"item/tool/requestUserInput","params":{"threadId":"cdx-sr-1","turnId":"turn-sr-1","itemId":"q1","questions":[]}}'
IFS= read -r r3
printf '%s\n' "$r3" > sr3.json
printf '%s\n' '{"id":104,"method":"item/permissions/requestApproval","params":{"threadId":"cdx-sr-1","turnId":"turn-sr-1","itemId":"p1","permissions":{}}}'
IFS= read -r r4
printf '%s\n' "$r4" > sr4.json
printf '%s\n' '{"id":105,"method":"applyPatchApproval","params":{"conversationId":"cdx-sr-1","callId":"a1","fileChanges":{}}}'
IFS= read -r r5
printf '%s\n' "$r5" > sr5.json
printf '%s\n' '{"id":106,"method":"unknown/futureServerMethod","params":{}}'
IFS= read -r r6
printf '%s\n' "$r6" > sr6.json
printf '%s\n' '{"method":"item/completed","params":{"threadId":"cdx-sr-1","turnId":"turn-sr-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"No deadlock"}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"cdx-sr-1","turn":{"id":"turn-sr-1","status":"completed","items":[]}}}'
if IFS= read -r extra; then exit 2; fi
`)

	events := runTurn(t, drv, req)
	if got := eventData(t, events, "done")["response"]; got != "No deadlock" {
		t.Fatalf("done response = %q", got)
	}

	readJSON := func(name string) object {
		var obj object
		if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, name))), &obj); err != nil {
			t.Fatalf("unmarshal %s: %v", name, err)
		}
		return obj
	}
	if r1 := readJSON("sr1.json"); r1["id"] != float64(101) || asObject(r1["result"])["decision"] != "decline" {
		t.Fatalf("unexpected command approval decline: %+v", r1)
	}
	if r2 := readJSON("sr2.json"); r2["id"] != "req-elicit" || asObject(r2["result"])["action"] != "decline" {
		t.Fatalf("unexpected elicitation decline: %+v", r2)
	}
	if r3 := readJSON("sr3.json"); r3["id"] != float64(103) || asObject(r3["result"])["answers"] == nil {
		t.Fatalf("unexpected user input decline: %+v", r3)
	}
	if r4 := readJSON("sr4.json"); r4["id"] != float64(104) || asObject(r4["result"])["permissions"] == nil {
		t.Fatalf("unexpected permissions decline: %+v", r4)
	}
	if r5 := readJSON("sr5.json"); r5["id"] != float64(105) || asObject(asObject(r5["result"])["decision"])["denied"] == nil {
		t.Fatalf("unexpected applyPatch decline: %+v", r5)
	}
	if r6 := readJSON("sr6.json"); r6["id"] != float64(106) || asObject(r6["error"])["code"] != float64(-32601) {
		t.Fatalf("unexpected unknown server request error: %+v", r6)
	}
}

func TestCodexInterruptWaitsForCurrentWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := net.Pipe()
		defer reader.Close()
		defer writer.Close()
		ctx, stop := context.WithCancelCause(t.Context())
		defer stop(nil)
		rpc := newCodexRPC(writer, ctx, stop, nil)
		rpc.noteTurnStarted("thread", "turn")
		var frame object
		received := make(chan error, 1)
		go func() { received <- json.NewDecoder(reader).Decode(&frame) }()

		// A server may acknowledge a request before its writer releases stdin.
		rpc.writeLock <- struct{}{}
		sent := make(chan bool, 1)
		go func() { sent <- rpc.interrupt() }()
		synctest.Wait()
		<-rpc.writeLock
		if !<-sent {
			t.Fatal("interrupt dropped during a concurrent write")
		}
		if err := <-received; err != nil || frame["method"] != "turn/interrupt" {
			t.Fatalf("interrupt frame: %v, %v", frame, err)
		}

		// Both waiting for the writer and writing to an unread pipe are bounded.
		checkTimeout := func() {
			t.Helper()
			start := time.Now()
			if rpc.interrupt() || time.Since(start) != codexInterruptWriteTimeout {
				t.Fatalf("interrupt did not time out at its deadline (elapsed %v)", time.Since(start))
			}
		}
		rpc.writeLock <- struct{}{}
		checkTimeout()
		<-rpc.writeLock
		checkTimeout()
	})
}

func TestCodexAppServerCancelSendsTurnInterruptAndKillsGroup(t *testing.T) {
	t.Run("healthy app-server receives turn/interrupt and exits cleanly", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "codex", codexAppServerHandshake("cdx-int-1", "turn-int-1")+`
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-int-1","turnId":"turn-int-1","item":{"id":"cmd1","type":"commandExecution","command":"sleep 30","status":"inProgress"}}}'
IFS= read -r interrupt_req
printf '%s\n' "$interrupt_req" > interrupt.json
printf '%s\n' '{"id":4,"result":{}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"cdx-int-1","turn":{"id":"turn-int-1","status":"interrupted","items":[]}}}'
if IFS= read -r extra; then exit 2; fi
`)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready := make(chan struct{})
		finished := make(chan error, 1)
		go func() {
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				if ev.Type == "tool_start" {
					close(ready)
				}
			})
		}()
		<-ready
		cancel()

		select {
		case err := <-finished:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("RunTurn err = %v, want context.Canceled", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("RunTurn hung on cancellation")
		}

		var intMsg object
		if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "interrupt.json"))), &intMsg); err != nil {
			t.Fatal(err)
		}
		if intMsg["method"] != "turn/interrupt" ||
			asObject(intMsg["params"])["threadId"] != "cdx-int-1" ||
			asObject(intMsg["params"])["turnId"] != "turn-int-1" {
			t.Fatalf("unexpected turn/interrupt request: %+v", intMsg)
		}
	})

	t.Run("stubborn child ignoring interrupt and SIGTERM is SIGKILLed with process group", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "codex", codexAppServerHandshake("cdx-kill-1", "turn-kill-1")+`
trap '' TERM
sleep 60 &
child=$!
printf '%d\n' "$child" > child.pid
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-kill-1","turnId":"turn-kill-1","item":{"id":"cmd1","type":"commandExecution","command":"sleep 60","status":"inProgress"}}}'
wait "$child"
`)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started := make(chan *exec.Cmd, 1)
		req.OnProcess = func(cmd *exec.Cmd) { started <- cmd }
		ready := make(chan struct{})
		finished := make(chan error, 1)
		go func() {
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				if ev.Type == "tool_start" {
					close(ready)
				}
			})
		}()
		<-ready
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
		cancel()
		select {
		case err := <-finished:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("RunTurn err = %v, want context.Canceled", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("cancellation hung on stubborn child")
		}
		if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("expected SIGKILL reaping, got %v", cmd.ProcessState)
		}
		deadline := time.Now().Add(time.Second)
		for processRunning(child) {
			if time.Now().After(deadline) {
				t.Fatalf("child %d survived group cancellation", child)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

func TestCodexAppServerTransientRetryErrorAndHandshakeError(t *testing.T) {
	t.Run("willRetry true error notification does not fail a recovering turn", func(t *testing.T) {
		req := fixtureRequest(t)
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"),
			`{"method":"error","params":{"threadId":"cdx-retry","turnId":"turn-r","willRetry":true,"error":{"message":"transient 503"}}}
{"method":"item/completed","params":{"threadId":"cdx-retry","turnId":"turn-r","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Recovered"}}}
{"method":"turn/completed","params":{"threadId":"cdx-retry","turn":{"id":"turn-r","status":"completed","items":[]}}}
`, 0600)
		drv := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-retry", "turn-r"))
		events := runTurn(t, drv, req)
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("willRetry=true should not emit error event: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Recovered" {
			t.Fatalf("done response = %q", got)
		}
	})

	t.Run("handshake JSON-RPC error emits clean error and closes stdin", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "codex", `
IFS= read -r init_req
printf '%s\n' '{"id":1,"result":{"userAgent":"codex-fixture"}}'
IFS= read -r init_notif
IFS= read -r thread_req
printf '%s\n' '{"id":2,"error":{"code":-32600,"message":"unknown model configured"}}'
if IFS= read -r extra; then exit 2; fi
`)
		events := runTurn(t, drv, req)
		if !slices.Equal(eventTypes(events), []string{"error"}) ||
			!strings.Contains(asString(events[0].Data["error"]), "unknown model configured") {
			t.Fatalf("unexpected handshake error events: %+v", events)
		}
	})
}

func TestCodexAppServerDetachedRunnerSteerEndToEnd(t *testing.T) {
	// Exercise the real terrace detached supervisor (run-turn + guard-turn + steer-<id>)
	// end-to-end with TERRACE_DETACHED_TURNS=1 and a fake codex app-server binary.
	binary := os.Getenv("TERRACE_GO_TEST_BIN")
	if binary == "" {
		binary = filepath.Join(t.TempDir(), "terrace")
		cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildvcs=false", "-o", binary, "../../cmd/terrace")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build terrace test binary: %v\n%s", err, out)
		}
	}

	dataDir := t.TempDir()
	req := fixtureRequest(t)
	bin := filepath.Join(req.Workdir, "mock-codex")
	writeFixture(t, bin, "#!/bin/sh\nset -eu\n"+codexAppServerHandshake("cdx-det-1", "turn-det-1")+`
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-det-1","turnId":"turn-det-1","item":{"id":"cmd1","type":"commandExecution","command":"long-step","status":"inProgress"}}}'
IFS= read -r steer_req
printf '%s\n' "$steer_req" > steer.json
printf '%s\n' '{"id":4,"result":{"turnId":"turn-det-1"}}'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"cdx-det-1","turnId":"turn-det-1","item":{"id":"cmd1","type":"commandExecution","command":"long-step","status":"completed","exitCode":0}}}'
printf '%s\n' '{"method":"item/started","params":{"threadId":"cdx-det-1","turnId":"turn-det-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":""}}}'
printf '%s\n' '{"method":"item/agentMessage/delta","params":{"threadId":"cdx-det-1","turnId":"turn-det-1","itemId":"f1","delta":"Detached steered."}}'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"cdx-det-1","turnId":"turn-det-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Detached steered."}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"cdx-det-1","turn":{"id":"turn-det-1","status":"completed","items":[]}}}'
if IFS= read -r extra; then exit 2; fi
`, 0700)

	t.Setenv("TERRACE_DETACHED_TURNS", "1")
	t.Setenv("CODEX_BIN", bin)

	mgr, err := runner.New(dataDir, binary, "test-1.0", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	turnID, err := mgr.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	turn, err := mgr.Turn(turnID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = turn.Stop("stop")
	})
	pid, err := mgr.Start(turn, "codex", req)
	if err != nil || pid <= 1 {
		t.Fatalf("start detached supervisor: pid=%d err=%v", pid, err)
	}

	// Wait until spool contains tool_start (turn active and ready for steer).
	deadline := time.Now().Add(15 * time.Second)
	for {
		raw, _ := os.ReadFile(turn.SpoolPath())
		if strings.Contains(string(raw), `"tool_start"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for tool_start in spool; spool=%q", string(raw))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Deliver detached steer via steer-<queue_id> control file.
	const steerQueueID = "queue_0123456789abcdef0123456789abcdef"
	if err := turn.Steer(steerQueueID, "Detached steer instruction"); err != nil {
		t.Fatal(err)
	}

	// Wait for supervisor lease to release cleanly.
	deadline = time.Now().Add(15 * time.Second)
	for {
		alive, err := turn.Alive()
		if err != nil {
			t.Fatal(err)
		}
		if !alive {
			break
		}
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(turn.SpoolPath())
			t.Fatalf("detached supervisor did not exit cleanly; spool=%q", string(raw))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Parse spool records and verify steer receipt + live delta + done + clean exit.
	spoolBytes, err := os.ReadFile(turn.SpoolPath())
	if err != nil {
		t.Fatal(err)
	}
	var (
		gotAgentGroup     bool
		gotSteerDelivered bool
		gotDelta          string
		gotDone           string
		gotExit           *runner.Exit
	)
	for _, line := range strings.Split(strings.TrimSpace(string(spoolBytes)), "\n") {
		var rec runner.Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode spool line %q: %v", line, err)
		}
		if rec.Steer != nil && rec.Steer.ID == steerQueueID && rec.Steer.Delivered {
			gotSteerDelivered = true
		}
		if rec.Event != nil {
			if rec.Event.Type == "agent_group" {
				gotAgentGroup = true
			}
			if rec.Event.Type == "text_delta" {
				gotDelta += asString(rec.Event.Data["delta"])
			}
			if rec.Event.Type == "done" {
				gotDone = asString(rec.Event.Data["response"])
			}
		}
		if rec.Exit != nil {
			gotExit = rec.Exit
		}
	}
	if !gotAgentGroup {
		t.Fatalf("missing agent_group record in spool:\n%s", string(spoolBytes))
	}
	if !gotSteerDelivered {
		t.Fatalf("missing delivered steer receipt in spool:\n%s", string(spoolBytes))
	}
	if gotDelta != "Detached steered." || gotDone != "Detached steered." {
		t.Fatalf("detached output mismatch: delta=%q done=%q", gotDelta, gotDone)
	}
	if gotExit == nil || gotExit.Error != "" {
		t.Fatalf("unexpected detached exit record: %+v", gotExit)
	}
	if !strings.Contains(readFixture(t, filepath.Join(req.Workdir, "steer.json")), "Detached steer instruction") {
		t.Fatal("fake codex did not receive detached steer prompt")
	}
}

func TestCodexAppServerReviewHardening(t *testing.T) {
	t.Run("multi-chunk final_answer after settled answer and foreign thread/turn filtering", func(t *testing.T) {
		req := fixtureRequest(t)
		fixture := strings.Join([]string{
			// Foreign thread notifications must be ignored completely.
			`{"method":"thread/tokenUsage/updated","params":{"threadId":"foreign-thread","turnId":"foreign-turn","tokenUsage":{"total":{"inputTokens":999999,"outputTokens":999}}}}`,
			`{"method":"turn/completed","params":{"threadId":"foreign-thread","turn":{"id":"foreign-turn","status":"failed","error":{"message":"foreign failure"},"items":[]}}}`,
			// Foreign turn on same thread must not complete active turn.
			`{"method":"turn/completed","params":{"threadId":"cdx-hard-1","turn":{"id":"stale-turn-0","status":"completed","items":[]}}}`,
			// Reasoning summaryTextDelta takes precedence over textDelta without concatenating raw content.
			`{"method":"item/started","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","item":{"id":"r1","type":"reasoning","summary":[]}}}`,
			`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","itemId":"r1","delta":"Clean summary","summaryIndex":0}}`,
			`{"method":"item/reasoning/textDelta","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","itemId":"r1","delta":"RAW_CONTENT_IGNORED","contentIndex":0}}`,
			`{"method":"item/completed","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","item":{"id":"r1","type":"reasoning","summary":["Clean summary"],"content":["RAW_CONTENT_IGNORED"]}}}`,
			// First final_answer completes; second final_answer streams multiple chunks without item/completed.
			`{"method":"item/started","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":""}}}`,
			`{"method":"item/agentMessage/delta","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","itemId":"f1","delta":"Part one."}}`,
			`{"method":"item/completed","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","item":{"id":"f1","type":"agentMessage","phase":"final_answer","text":"Part one."}}}`,
			`{"method":"item/started","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","item":{"id":"f2","type":"agentMessage","phase":"final_answer","text":""}}}`,
			`{"method":"item/agentMessage/delta","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","itemId":"f2","delta":"Part "}}`,
			`{"method":"item/agentMessage/delta","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","itemId":"f2","delta":"two."}}`,
			`{"method":"thread/tokenUsage/updated","params":{"threadId":"cdx-hard-1","turnId":"turn-hard-1","tokenUsage":{"total":{"inputTokens":123,"outputTokens":45},"last":{"inputTokens":100},"modelContextWindow":100000}}}`,
			`{"method":"turn/completed","params":{"threadId":"cdx-hard-1","turn":{"id":"turn-hard-1","status":"completed","items":[]}}}`,
		}, "\n") + "\n"
		writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), fixture, 0600)
		drv := mockCLI(t, req, "codex", codexRecordingAppServer("cdx-hard-1", "turn-hard-1"))
		events := runTurn(t, drv, req)

		if got := joinedDeltas(events); got != "Part one.\n\nPart two." {
			t.Fatalf("joined deltas = %q, want %q", got, "Part one.\n\nPart two.")
		}
		if got := eventData(t, events, "done")["response"]; got != "Part one.\n\nPart two." {
			t.Fatalf("done response = %q, want %q", got, "Part one.\n\nPart two.")
		}
		if usage := eventData(t, events, "usage"); usage["input_tokens"] != 123 || usage["context_tokens"] != 100 {
			t.Fatalf("foreign usage leaked: %+v", usage)
		}
		var thinking strings.Builder
		for _, ev := range events {
			if ev.Type == "work_trace" && ev.Data["kind"] == "thinking" {
				thinking.WriteString(asString(ev.Data["delta"]))
				thinking.WriteString(asString(ev.Data["text"]))
			}
		}
		if thinking.String() != "Clean summary" {
			t.Fatalf("reasoning trace mashed raw textDelta: %q", thinking.String())
		}
	})

	t.Run("turn/start omitting turn.id fails handshake cleanly", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "codex", `
IFS= read -r init_req
printf '%s\n' '{"id":1,"result":{"userAgent":"codex-fixture"}}'
IFS= read -r init_notif
IFS= read -r thread_req
printf '%s\n' '{"id":2,"result":{"thread":{"id":"cdx-noturn"}}}'
IFS= read -r turn_req
printf '%s\n' '{"id":3,"result":{"turn":{}}}'
if IFS= read -r extra; then exit 2; fi
`)
		events := runTurn(t, drv, req)
		if !strings.Contains(asString(eventData(t, events, "error")["error"]), "no turn id") {
			t.Fatalf("expected missing turn id error, got %+v", events)
		}
	})
}

func TestCodexPersistentInteraction(t *testing.T) {
	var events []model.DriverEvent
	s := newCodexStream(func(e model.DriverEvent) { events = append(events, e) }, "secret", "thread", nil)
	s.persistent, s.turnID = true, "turn"
	notify := func(method string, params object) {
		params["threadId"] = "thread"
		if params["turnId"] == nil {
			params["turnId"] = "turn"
		}
		s.consume(object{"method": method, "params": params})
	}
	say := func(id string, parts ...string) {
		item := object{"type": "agentMessage", "id": id, "phase": "commentary"}
		notify("item/started", object{"item": item})
		for _, part := range parts {
			notify("item/agentMessage/delta", object{"itemId": id, "delta": part})
		}
		item["text"] = strings.Join(parts, "")
		notify("item/completed", object{"item": item})
	}
	say("intro", "Checking the palette.")
	tool := object{"type": "webSearch", "id": "search"}
	notify("item/started", object{"item": tool})
	notify("item/completed", object{"item": tool})
	say("guide", "Open the palette.\n", "Choose sec", "ret blue.")
	ask := object{"type": "agentMessage", "id": "ask", "phase": "final_answer", "delivery": "async", "text": "Which shade?", "questions": []any{object{"title": "Which shade?"}}}
	notify("item/started", object{"item": ask})
	notify("item/completed", object{"item": ask})
	sleep := object{"type": "sleep", "id": "pause", "durationMs": 600000.0}
	notify("item/started", object{"item": sleep, "turnId": "another", "startedAtMs": 900.0})
	notify("item/started", object{"item": sleep, "startedAtMs": 1000.0})
	notify("item/started", object{"item": sleep, "startedAtMs": 1100.0})
	notify("item/completed", object{"item": object{"type": "sleep", "id": "other"}, "completedAtMs": 1200.0})
	notify("item/completed", object{"item": sleep, "completedAtMs": 2500.0})
	say("next", "Select **Apply**.")
	notify("item/started", object{"item": object{"id": "pause2", "type": "sleep"}, "startedAtMs": 3000.0})
	notify("turn/completed", object{"turn": object{"id": "turn", "status": "completed"}})
	want := "Open the palette.\nChoose [redacted] blue.\n\nWhich shade?\n\nSelect **Apply**."
	if got := s.resolveFinalReply(); got != want {
		t.Fatalf("reply = %q", got)
	}
	var visible string
	var waits []string
	trace := map[string]string{}
	for _, event := range events {
		switch event.Type {
		case "text_replace":
			visible = asString(event.Data["text"])
		case "text_delta":
			visible += asString(event.Data["delta"])
		case "work_trace":
			id := asString(event.Data["id"])
			if event.Data["action"] == "remove" {
				delete(trace, id)
			} else {
				trace[id] = asString(event.Data["text"])
			}
		case "work_wait":
			waits = append(waits, visible)
			if len(waits) == 2 && event.Data["at_ms"] != 2500.0 {
				t.Fatalf("wake time: %v", event)
			}
		}
		if strings.Contains(visible, "secret") {
			t.Fatal("exposed token")
		}
	}
	first := strings.Split(want, "\n\nSelect")[0]
	if !slices.Equal(waits, []string{first, first, want}) || len(trace) != 1 || trace["intro"] != "Checking the palette." {
		t.Fatalf("during waits %q, trace %q", waits, trace)
	}
}

func TestCodexPersistentCommentaryOnly(t *testing.T) {
	s := newCodexStream(func(model.DriverEvent) {}, "", "", nil)
	s.persistent = true
	s.itemCompleted(object{"type": "agentMessage", "id": "a", "phase": "commentary", "text": "First step."})
	s.itemCompleted(object{"type": "agentMessage", "id": "b", "phase": "commentary", "text": "Second step."})
	if got := s.resolveFinalReply(); got != "First step.\n\nSecond step." {
		t.Fatal(got)
	}
	s.itemCompleted(object{"type": "agentMessage", "id": "c", "phase": "final_answer", "delivery": "async", "questions": []any{object{"title": "Which?", "options": []any{"A", "B"}}}})
	if got := s.resolveFinalReply(); got != "First step.\n\nSecond step.\n\nWhich?\n- A\n- B" {
		t.Fatal(got)
	}
}

func streamPersistentCommentary(s *codexStream, id string, parts ...string) {
	item := object{"id": id, "type": "agentMessage", "phase": "commentary"}
	s.itemStarted(item)
	for _, part := range parts {
		s.agentMessageDelta(id, part)
	}
	item["text"] = strings.Join(parts, "")
	s.itemCompleted(item)
}

func TestCodexPersistentProgressBeforeTools(t *testing.T) {
	for _, scenario := range []string{"direct", "reasoning", "consecutive"} {
		t.Run(scenario, func(t *testing.T) {
			trace := map[string]string{}
			s := newCodexStream(func(e model.DriverEvent) {
				switch e.Type {
				case "text_delta", "text_replace":
					t.Fatalf("unexpected reply event: %v", e)
				case "work_trace":
					if e.Data["action"] == "remove" {
						t.Fatalf("progress removed: %v", e)
					}
					if e.Data["kind"] == "commentary" {
						trace[asString(e.Data["id"])] = asString(e.Data["text"])
					}
				}
			}, "", "", nil)
			s.persistent = true
			for i := range 3 {
				id := strconv.Itoa(i)
				streamPersistentCommentary(s, id, "Checking ", "colors.")
				switch scenario {
				case "reasoning":
					r := object{"type": "reasoning", "id": "r" + id}
					s.itemStarted(r)
					s.reasoningDelta("r"+id, "Compare", 0, true)
					r["text"] = "Compare colors."
					s.itemCompleted(r)
				case "consecutive":
					streamPersistentCommentary(s, "more"+id, "Checking shades.")
				}
				tool := object{"type": "webSearch", "id": "search" + id}
				s.itemStarted(tool)
				s.itemCompleted(tool)
				if trace[id] != "Checking colors." || (scenario == "consecutive" && trace["more"+id] != "Checking shades.") {
					t.Fatalf("missing progress: %v", trace)
				}
			}
			if got := s.resolveFinalReply(); got != "" {
				t.Fatal(got)
			}
		})
	}
}

func TestCodexPersistentReplyAtSleep(t *testing.T) {
	for _, parts := range [][]string{{"Open the palette."}, {"1. Open the palette.\n", "2. Choose blue."}, {strings.Repeat("a", 100), "b"}} {
		var visible string
		var waits []bool
		var traced bool
		want := strings.Join(parts, "")
		s := newCodexStream(func(e model.DriverEvent) {
			switch e.Type {
			case "text_delta":
				visible += asString(e.Data["delta"])
			case "text_replace":
				visible = asString(e.Data["text"])
			case "work_trace":
				traced = e.Data["action"] != "remove"
			case "work_wait":
				if at, ok := e.Data["at_ms"].(int64); !ok || at <= 0 {
					t.Fatalf("missing wait timestamp: %v", e)
				}
				if visible != want || traced {
					t.Fatalf("at sleep visible=%q traced=%v", visible, traced)
				}
				waits = append(waits, e.Data["waiting"].(bool))
			}
		}, "", "", nil)
		s.persistent = true
		streamPersistentCommentary(s, "guide", parts...)
		if len(parts) > 1 {
			if visible != want || traced {
				t.Fatalf("before search visible=%q traced=%v", visible, traced)
			}
			tool := object{"type": "webSearch", "id": "lookup"}
			s.itemStarted(tool)
			s.itemCompleted(tool)
		} else if visible != "" || !traced {
			t.Fatalf("before sleep visible=%q traced=%v", visible, traced)
		}
		sleep := object{"item": object{"type": "sleep", "id": "pause"}}
		s.sleepEvent("item/started", sleep)
		s.sleepEvent("item/completed", sleep)
		if got := s.resolveFinalReply(); got != want || !slices.Equal(waits, []bool{true, false}) {
			t.Fatalf("reply=%q waits=%v", got, waits)
		}
	}
}

func TestCodexPersistentCompletedItems(t *testing.T) {
	s := newCodexStream(func(model.DriverEvent) {}, "", "", nil)
	s.persistent = true
	s.handleTurnCompleted(object{"status": "completed", "items": []any{
		object{"type": "agentMessage", "phase": "commentary", "id": "intro", "text": "Checking colors."},
		object{"type": "webSearch", "id": "search"},
		object{"type": "agentMessage", "phase": "commentary", "id": "guide", "text": "Choose blue."},
		object{"type": "agentMessage", "phase": "final_answer", "delivery": "async", "id": "ask", "text": "Which shade?"},
	}})
	if got := s.resolveFinalReply(); got != "Choose blue.\n\nWhich shade?" {
		t.Fatal(got)
	}
}
