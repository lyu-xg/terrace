package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
	"github.com/lyu-xg/terrace/internal/usage"
)

var claudeUUIDv4RE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

const claudeExtractUUIDShell = `
extract_uuid() {
	printf '%s' "$1" | sed -n 's/.*"uuid":"\([^"]*\)".*/\1/p'
}
`

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "run-turn":
			if len(os.Args) < 3 {
				os.Exit(2)
			}
			cfg := &config.Config{
				ClaudeBin: os.Getenv("CLAUDE_BIN"),
				DataDir:   os.Getenv("TERRACE_DATA_DIR"),
			}
			if err := runner.Supervise(context.Background(), os.Args[2], "test", NewRegistry(cfg).Get); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		case "guard-turn":
			if err := runner.GuardGroup(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func assertValidUUIDv4(t *testing.T, id string) {
	t.Helper()
	if !claudeUUIDv4RE.MatchString(id) {
		t.Fatalf("expected valid UUIDv4, got %q", id)
	}
}

func TestClaudeStreamJSONSingleTurnImageResumeAndCleanup(t *testing.T) {
	req := fixtureRequest(t)
	req.Model = "sonnet"
	req.Effort = "high"
	req.RemoteSessionID = "cld-resume-01"
	extraDir := t.TempDir()
	req.ExtraDirs = []string{extraDir}

	imagePath := filepath.Join(req.Workdir, "large.png")
	imageData := bytes.Repeat([]byte("pngdata"), 20000) // >130 KiB, larger than Linux pipe buffer
	writeFixture(t, imagePath, string(imageData), 0600)
	req.Attachments = []model.Attachment{
		{IsImage: true, MimeType: "image/png", FilePath: imagePath},
		{IsImage: false, MimeType: "text/plain", FilePath: filepath.Join(req.Workdir, "ignored.txt")},
	}

	dataDir := t.TempDir()
	bin := filepath.Join(req.Workdir, "mock-claude")
	writeFixture(t, bin, "#!/bin/sh\nset -eu\n"+claudeExtractUUIDShell+`
printf '%s\000' "$@" > argv
while [ "$#" -gt 0 ]; do
	if [ "$1" = "--mcp-config" ] && [ "$#" -ge 2 ]; then
		cp -p "$2" captured_mcp.json
		shift
	fi
	shift
done
IFS= read -r first
printf '%s\n' "$first" > prompt.json
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-resume-01"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-resume-01"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-resume-01","claude_code_version":"2.1.277"}\n'
printf '{"type":"user","uuid":"%s","isReplay":true,"session_id":"cld-resume-01","message":{"role":"user","content":[{"type":"text","text":"echo"}]}}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-resume-01","message":{"id":"m1","model":"claude-sonnet-4-6","usage":{"input_tokens":500,"cache_read_input_tokens":4000,"cache_creation_input_tokens":200},"content":[{"type":"text","text":"Image inspected."}]}}\n'
printf '{"type":"rate_limit_event","session_id":"cld-resume-01","rate_limit_info":{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":0.15,"resetsAt":4102444800}}}}\n'
printf '{"type":"result","session_id":"cld-resume-01","is_error":false,"result":"Image inspected.","user_message_uuids":["%s"],"usage":{"input_tokens":500,"output_tokens":25,"cache_read_input_tokens":4000,"cache_creation_input_tokens":200},"total_cost_usd":0.12,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.12}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":500,"outputTokens":25,"costUSD":0.04}}}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-resume-01"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
`, 0700)

	drv, err := NewRegistry(&config.Config{ClaudeBin: bin, DataDir: dataDir}).Get("claude")
	if err != nil {
		t.Fatal(err)
	}
	if !drv.SupportsNativeSteer() {
		t.Fatal("claude driver must advertise native steer")
	}
	events := runTurn(t, drv, req)
	if got := eventData(t, events, "done")["response"]; got != "Image inspected." {
		t.Fatalf("done response = %q, want %q", got, "Image inspected.")
	}
	for _, ev := range events {
		if ev.Type == "work_trace" {
			t.Fatalf("plain single turn must not emit work_trace: %+v", ev)
		}
	}

	// Verify CLI flags and clean MCP temp dir removal.
	args := recordedArgs(t, req)
	requireArg(t, args, "--input-format", "stream-json")
	requireArg(t, args, "--output-format", "stream-json")
	requireArg(t, args, "--model", "sonnet")
	requireArg(t, args, "--effort", "high")
	requireArg(t, args, "--resume", "cld-resume-01")
	requireArg(t, args, "--add-dir", extraDir)
	requireArg(t, args, "--permission-mode", "acceptEdits")
	requireArg(t, args, "--append-system-prompt", req.SystemContext)
	if !slices.Contains(args, "-p") || !slices.Contains(args, "--verbose") || !slices.Contains(args, "--replay-user-messages") {
		t.Fatalf("missing required stream-json flags: %v", args)
	}
	if strings.Contains(strings.Join(args, "\x00"), req.MCPToken) || strings.Contains(strings.Join(args, "\x00"), req.Prompt) {
		t.Fatalf("MCP token or prompt leaked into argv: %v", args)
	}
	testBridgeFile(t, filepath.Join(req.Workdir, "captured_mcp.json"), req)
	if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
		t.Fatalf("claude-turn-* temp dir was not cleaned up: %v (%v)", dirs, err)
	}

	// Verify initial stdin NDJSON frame (UUIDv4 + Anthropic base64 image block + text block).
	var frame claudeInputFrame
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "prompt.json"))), &frame); err != nil {
		t.Fatal(err)
	}
	assertValidUUIDv4(t, frame.UUID)
	if frame.Type != "user" || frame.Message.Role != "user" || len(frame.Message.Content) != 2 {
		t.Fatalf("unexpected initial frame structure: %+v", frame)
	}
	imgBlock := frame.Message.Content[0]
	if imgBlock.Type != "image" || imgBlock.Source == nil || imgBlock.Source.Type != "base64" || imgBlock.Source.MediaType != "image/png" {
		t.Fatalf("unexpected image block: %+v", imgBlock)
	}
	decoded, err := base64.StdEncoding.DecodeString(imgBlock.Source.Data)
	if err != nil || !bytes.Equal(decoded, imageData) {
		t.Fatalf("base64 image payload did not round-trip: err=%v len=%d", err, len(decoded))
	}
	txtBlock := frame.Message.Content[1]
	if txtBlock.Type != "text" || txtBlock.Text != req.Instruction() {
		t.Fatalf("text block = %+v, want %q", txtBlock, req.Instruction())
	}

	// Verify passive quota snapshot and usage metadata.
	u := eventData(t, events, "usage")
	if u["input_tokens"] != 500 || u["output_tokens"] != 25 || u["cache_read_tokens"] != 4000 ||
		u["cache_creation_tokens"] != 200 || u["context_tokens"] != 4700 || u["context_window"] != 200000 ||
		u["cost_usd"] != 0.12 || u["turn_cost_usd"] != 0.04 || u["cost_scope"] != "session" ||
		u["session_id"] != "cld-resume-01" || u["session_resumed"] != true {
		t.Fatalf("unexpected usage payload: %+v", u)
	}
	quota := usage.NewQuotaReader(usage.QuotaOptions{ClaudeQuotaDir: dataDir}).CachedSnapshots(t.Context())[0]
	if quota.Status != "ok" || quota.Source != "cli_stream" || len(quota.Meters) != 1 || *quota.Meters[0].RemainingPercent != 85 {
		t.Fatalf("passive Claude rate_limit_event quota mismatch: %+v", quota)
	}
}

func TestClaudeMidToolSteerSingleProcess(t *testing.T) {
	req := fixtureRequest(t)
	drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
printf '%s\n' "$$" >> pids.log
IFS= read -r first
printf '%s\n' "$first" > prompt.json
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-tool"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-tool"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-tool","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-tool","message":{"id":"m1","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"sleep 1"}}]}}\n'
IFS= read -r steer
printf '%s\n' "$steer" > steer.json
u2=$(extract_uuid "$steer")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-tool"}\n' "$u2"
printf '{"type":"user","session_id":"cld-tool","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"ok"}]}}\n'
printf '{"type":"user","uuid":"%s","isReplay":true,"session_id":"cld-tool","message":{"role":"user","content":[{"type":"text","text":"steered"}]}}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-tool"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-tool","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":300,"cache_read_input_tokens":1200,"cache_creation_input_tokens":50},"content":[{"type":"text","text":"Plan B applied."}]}}\n'
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-tool"}\n' "$u2"
printf '{"type":"result","session_id":"cld-tool","is_error":false,"result":"Plan B applied.","user_message_uuids":["%s","%s"],"usage":{"input_tokens":310,"output_tokens":42,"cache_read_input_tokens":1200,"cache_creation_input_tokens":50},"total_cost_usd":0.06,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.06}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":310,"outputTokens":42,"costUSD":0.06}}}\n' "$u1" "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-tool"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
`)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	toolStarted := make(chan struct{})
	finished := make(chan error, 1)
	var events []model.DriverEvent
	go func() {
		finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
			events = append(events, ev)
			if ev.Type == "tool_start" {
				close(toolStarted)
			}
		})
	}()

	select {
	case <-toolStarted:
	case <-ctx.Done():
		t.Fatal("Claude mock did not emit tool_start")
	}

	if accepted, err := drv.SteerActiveTurn(ctx, "unrelated-thread", "wrong thread"); err != nil || accepted {
		t.Fatalf("unrelated thread steer = (%v, %v), want (false, nil)", accepted, err)
	}
	steerPrompt := "[New instruction from a direct user message]\nSwitch to Plan B."
	if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, steerPrompt); err != nil || !accepted {
		t.Fatalf("mid-tool steer = (%v, %v), want (true, nil)", accepted, err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}

	// Single process, distinct valid UUIDv4s, exact steer payload.
	pids := strings.Fields(readFixture(t, filepath.Join(req.Workdir, "pids.log")))
	if len(pids) != 1 {
		t.Fatalf("expected single Claude process, got %d PIDs: %v", len(pids), pids)
	}
	var firstFrame, steerFrame claudeInputFrame
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "prompt.json"))), &firstFrame); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "steer.json"))), &steerFrame); err != nil {
		t.Fatal(err)
	}
	assertValidUUIDv4(t, firstFrame.UUID)
	assertValidUUIDv4(t, steerFrame.UUID)
	if firstFrame.UUID == steerFrame.UUID {
		t.Fatalf("initial and steer frames reused UUID %q", firstFrame.UUID)
	}
	if steerFrame.Type != "user" || steerFrame.Message.Role != "user" ||
		len(steerFrame.Message.Content) != 1 || steerFrame.Message.Content[0].Text != steerPrompt {
		t.Fatalf("unexpected steer frame: %+v", steerFrame)
	}

	if got := eventData(t, events, "done")["response"]; got != "Plan B applied." {
		t.Fatalf("done response = %q, want %q", got, "Plan B applied.")
	}
	if got := eventData(t, events, "tool_done")["output"]; got != "ok" {
		t.Fatalf("tool_done output = %v", got)
	}
	if u := eventData(t, events, "usage"); u["input_tokens"] != 310 || u["output_tokens"] != 42 || u["context_tokens"] != 1550 {
		t.Fatalf("unexpected usage: %+v", u)
	}

	// Late steer after exit returns (false, nil).
	if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "too late"); err != nil || accepted {
		t.Fatalf("late steer = (%v, %v), want (false, nil)", accepted, err)
	}
}

func TestClaudeMidTextSteerMultiResultUsageAndPromotion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
	}{
		{
			name: "result1 and u1 completed arrive before u2 queued ack",
			script: claudeExtractUUIDShell + `
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-multi","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m1","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500},"content":[{"type":"text","text":"Initial draft."}]}}\n'
IFS= read -r steer
u2=$(extract_uuid "$steer")
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Initial draft.","user_message_uuids":["%s"],"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"thinking_tokens":10},"total_cost_usd":0.05,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.05}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":100,"outputTokens":20,"costUSD":0.05}}}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-multi"}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-multi"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":50,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100},"content":[{"type":"text","text":"Revised answer."}]}}\n'
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Revised answer.","user_message_uuids":["%s"],"usage":{"input_tokens":250,"output_tokens":45,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100,"output_tokens_details":{"thinking_tokens":15}},"total_cost_usd":0.14,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.14}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":250,"outputTokens":45,"costUSD":0.09}}}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-multi"}\n' "$u2"
if IFS= read -r extra; then exit 2; fi
`,
		},
		{
			name: "u2 queued ack arrives before result1",
			script: claudeExtractUUIDShell + `
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-multi","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m1","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500},"content":[{"type":"text","text":"Initial draft."}]}}\n'
IFS= read -r steer
u2=$(extract_uuid "$steer")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-multi"}\n' "$u2"
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Initial draft.","user_message_uuids":["%s"],"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"thinking_tokens":10},"total_cost_usd":0.05,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.05}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":100,"outputTokens":20,"costUSD":0.05}}}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-multi"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":50,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100},"content":[{"type":"text","text":"Revised answer."}]}}\n'
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Revised answer.","user_message_uuids":["%s"],"usage":{"input_tokens":250,"output_tokens":45,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100,"output_tokens_details":{"thinking_tokens":15}},"total_cost_usd":0.14,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.14}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":250,"outputTokens":45,"costUSD":0.09}}}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-multi"}\n' "$u2"
if IFS= read -r extra; then exit 2; fi
`,
		},
		{
			name: "steer arrives after result1 and before u1 completed",
			script: claudeExtractUUIDShell + `
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-multi","claude_code_version":"2.1.277"}\n'
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Initial draft.","user_message_uuids":["%s"],"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"thinking_tokens":10},"total_cost_usd":0.05,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.05}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":100,"outputTokens":20,"costUSD":0.05}}}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m1","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500},"content":[{"type":"text","text":"Initial draft."}]}}\n'
IFS= read -r steer
u2=$(extract_uuid "$steer")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-multi"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-multi"}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-multi"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":50,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100},"content":[{"type":"text","text":"Revised answer."}]}}\n'
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Revised answer.","user_message_uuids":["%s"],"usage":{"input_tokens":250,"output_tokens":45,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100,"output_tokens_details":{"thinking_tokens":15}},"total_cost_usd":0.14,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.14}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":250,"outputTokens":45,"costUSD":0.09}}}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-multi"}\n' "$u2"
if IFS= read -r extra; then exit 2; fi
`,
		},
		{
			name: "replay-only ack without command_lifecycle",
			script: claudeExtractUUIDShell + `
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"system","subtype":"init","session_id":"cld-multi","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m1","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500},"content":[{"type":"text","text":"Initial draft."}]}}\n'
IFS= read -r steer
u2=$(extract_uuid "$steer")
printf '{"type":"user","uuid":"%s","isReplay":true,"session_id":"cld-multi","message":{"role":"user","content":[{"type":"text","text":"steer"}]}}\n' "$u2"
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Initial draft.","user_message_uuids":["%s"],"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"thinking_tokens":10},"total_cost_usd":0.05,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.05}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":100,"outputTokens":20,"costUSD":0.05}}}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-multi","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":50,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100},"content":[{"type":"text","text":"Revised answer."}]}}\n'
printf '{"type":"result","session_id":"cld-multi","is_error":false,"result":"Revised answer.","user_message_uuids":["%s"],"usage":{"input_tokens":250,"output_tokens":45,"cache_read_input_tokens":2000,"cache_creation_input_tokens":100,"output_tokens_details":{"thinking_tokens":15}},"total_cost_usd":0.14,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.14}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":250,"outputTokens":45,"costUSD":0.09}}}\n' "$u2"
if IFS= read -r extra; then exit 2; fi
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			drv := mockCLI(t, req, "claude", tc.script)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			ready := make(chan struct{})
			var readyOnce bool
			finished := make(chan error, 1)
			var events []model.DriverEvent
			go func() {
				finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
					events = append(events, ev)
					if ev.Type == "text_replace" && !readyOnce {
						readyOnce = true
						close(ready)
					}
				})
			}()

			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal("Claude did not emit initial assistant text")
			}

			if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Revise answer."); err != nil || !accepted {
				t.Fatalf("mid-text steer = (%v, %v), want (true, nil)", accepted, err)
			}
			if err := <-finished; err != nil {
				t.Fatal(err)
			}

			// Verify result #1 text was promoted to commentary work_trace.
			var commentaries []string
			var usageEvents []object
			for _, ev := range events {
				if ev.Type == "work_trace" && ev.Data["kind"] == "commentary" {
					commentaries = append(commentaries, asString(ev.Data["text"]))
				}
				if ev.Type == "usage" {
					usageEvents = append(usageEvents, ev.Data)
				}
			}
			if !slices.Equal(commentaries, []string{"Initial draft."}) {
				t.Fatalf("promoted commentaries = %v, want [Initial draft.]", commentaries)
			}
			if got := eventData(t, events, "done")["response"]; got != "Revised answer." {
				t.Fatalf("final response = %q, want %q", got, "Revised answer.")
			}

			// Exactly one merged usage event at settle time.
			if len(usageEvents) != 1 {
				t.Fatalf("usage event count = %d, want 1 (%+v)", len(usageEvents), usageEvents)
			}
			u := usageEvents[0]
			for key, want := range map[string]int{
				"input_tokens":          350,
				"output_tokens":         65,
				"cache_read_tokens":     3000,
				"cache_creation_tokens": 600,
				"thinking_tokens":       25,
				"context_tokens":        2150,
				"context_window":        200000,
			} {
				if u[key] != want {
					t.Errorf("merged usage[%q] = %v, want %d", key, u[key], want)
				}
			}
			costUSD, _ := u["cost_usd"].(float64)
			turnCostUSD, _ := u["turn_cost_usd"].(float64)
			if math.Abs(costUSD-0.14) > 1e-9 || math.Abs(turnCostUSD-0.14) > 1e-9 {
				t.Fatalf("merged costs = (cost_usd=%v, turn_cost_usd=%v), want (0.14, 0.14)", costUSD, turnCostUSD)
			}
			if u["cost_scope"] != "session" || u["session_id"] != "cld-multi" || u["session_resumed"] != false {
				t.Fatalf("merged usage session scope mismatch: %+v", u)
			}
			since := asObject(asObject(u["model_usage_since_last_result"])["claude-sonnet-4-6"])
			if since["inputTokens"] != 350 || since["outputTokens"] != 65 {
				t.Fatalf("summed model_usage_since_last_result = %+v", since)
			}
		})
	}
}

func TestClaudeMultipleSequentialSteers(t *testing.T) {
	req := fixtureRequest(t)
	drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
printf '%s\n' "$$" >> pids.log
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-seq"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-seq"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-seq","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-seq","message":{"id":"m1","content":[{"type":"text","text":"Step one."}]}}\n'

IFS= read -r s1
u2=$(extract_uuid "$s1")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-seq"}\n' "$u2"
printf '{"type":"result","session_id":"cld-seq","is_error":false,"result":"Step one.","user_message_uuids":["%s"],"usage":{"input_tokens":10,"output_tokens":5},"total_cost_usd":0.01,"model_usage_since_last_result":{"claude-sonnet-4-6":{"costUSD":0.01}}}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-seq"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-seq"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-seq","message":{"id":"m2","content":[{"type":"text","text":"Step two."}]}}\n'

IFS= read -r s2
u3=$(extract_uuid "$s2")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-seq"}\n' "$u3"
printf '{"type":"result","session_id":"cld-seq","is_error":false,"result":"Step two.","user_message_uuids":["%s"],"usage":{"input_tokens":20,"output_tokens":7},"total_cost_usd":0.03,"model_usage_since_last_result":{"claude-sonnet-4-6":{"costUSD":0.02}}}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-seq"}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-seq"}\n' "$u3"
printf '{"type":"assistant","session_id":"cld-seq","message":{"id":"m3","content":[{"type":"text","text":"Final step three."}]}}\n'
printf '{"type":"result","session_id":"cld-seq","is_error":false,"result":"Final step three.","user_message_uuids":["%s"],"usage":{"input_tokens":30,"output_tokens":9},"total_cost_usd":0.06,"model_usage_since_last_result":{"claude-sonnet-4-6":{"costUSD":0.03}}}\n' "$u3"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-seq"}\n' "$u3"
if IFS= read -r extra; then exit 2; fi
printf '%s\n%s\n%s\n' "$u1" "$u2" "$u3" > uuids.log
`)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	step1Ready := make(chan struct{})
	step2Ready := make(chan struct{})
	finished := make(chan error, 1)
	var events []model.DriverEvent
	go func() {
		finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
			events = append(events, ev)
			if ev.Type == "text_replace" {
				switch asString(ev.Data["text"]) {
				case "Step one.":
					close(step1Ready)
				case "Step two.":
					close(step2Ready)
				}
			}
		})
	}()

	select {
	case <-step1Ready:
	case <-ctx.Done():
		t.Fatal("missing step 1")
	}
	if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "First steer"); err != nil || !accepted {
		t.Fatalf("first sequential steer = (%v, %v)", accepted, err)
	}

	select {
	case <-step2Ready:
	case <-ctx.Done():
		t.Fatal("missing step 2")
	}
	if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Second steer"); err != nil || !accepted {
		t.Fatalf("second sequential steer = (%v, %v)", accepted, err)
	}

	if err := <-finished; err != nil {
		t.Fatal(err)
	}

	if pids := strings.Fields(readFixture(t, filepath.Join(req.Workdir, "pids.log"))); len(pids) != 1 {
		t.Fatalf("expected 1 process across sequential steers, got %v", pids)
	}
	uuids := strings.Fields(readFixture(t, filepath.Join(req.Workdir, "uuids.log")))
	if len(uuids) != 3 || uuids[0] == uuids[1] || uuids[1] == uuids[2] || uuids[0] == uuids[2] {
		t.Fatalf("expected 3 distinct UUIDs, got %v", uuids)
	}
	for _, id := range uuids {
		assertValidUUIDv4(t, id)
	}

	var commentaries []string
	for _, ev := range events {
		if ev.Type == "work_trace" && ev.Data["kind"] == "commentary" {
			commentaries = append(commentaries, asString(ev.Data["text"]))
		}
	}
	if !slices.Equal(commentaries, []string{"Step one.", "Step two."}) {
		t.Fatalf("commentaries = %v, want [Step one., Step two.]", commentaries)
	}
	if got := eventData(t, events, "done")["response"]; got != "Final step three." {
		t.Fatalf("done response = %q", got)
	}
	u := eventData(t, events, "usage")
	if u["input_tokens"] != 60 || u["output_tokens"] != 21 {
		t.Fatalf("summed tokens = %+v, want input=60 output=21", u)
	}
	costUSD, _ := u["cost_usd"].(float64)
	turnCostUSD, _ := u["turn_cost_usd"].(float64)
	if math.Abs(costUSD-0.06) > 1e-9 || math.Abs(turnCostUSD-0.06) > 1e-9 {
		t.Fatalf("costs = (%v, %v), want (0.06, 0.06)", costUSD, turnCostUSD)
	}
}

func TestClaudeSteerErrorPathsAndCancel(t *testing.T) {
	t.Run("ack timeout terminates unresponsive child without hang", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-timeout"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-timeout"}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-timeout","message":{"id":"m1","content":[{"type":"text","text":"Ready."}]}}\n'
IFS= read -r steer
# Never emit command_lifecycle ACK for steer; block until stdin closes.
if IFS= read -r extra; then exit 2; fi
`)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ready := make(chan struct{})
		finished := make(chan error, 1)
		var events []model.DriverEvent
		go func() {
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				events = append(events, ev)
				if ev.Type == "text_replace" {
					close(ready)
				}
			})
		}()
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("Claude did not start streaming")
		}
		steerCtx, stopSteer := context.WithTimeout(ctx, 200*time.Millisecond)
		defer stopSteer()
		accepted, err := drv.SteerActiveTurn(steerCtx, req.ThreadID, "Unacknowledged steer")
		if accepted || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unacknowledged steer = (%v, %v), want (false, DeadlineExceeded)", accepted, err)
		}
		select {
		case err := <-finished:
			if err != nil {
				t.Fatalf("RunTurn returned unexpected error: %v", err)
			}
			if got := asString(eventData(t, events, "error")["error"]); !strings.Contains(got, "steer acknowledgement") {
				t.Fatalf("missing steer ACK timeout diagnosis: %q", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Claude turn hung after steer acknowledgement timeout")
		}
		if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
			t.Fatalf("temp dir leaked after ACK timeout: %v (%v)", dirs, err)
		}
	})

	t.Run("rejected steer returns false without breaking active turn", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-rej"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-rej"}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-rej","message":{"id":"m1","content":[{"type":"text","text":"Working."}]}}\n'
IFS= read -r steer
u2=$(extract_uuid "$steer")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"rejected","session_id":"cld-rej"}\n' "$u2"
printf '{"type":"result","session_id":"cld-rej","is_error":false,"result":"Working.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-rej"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
`)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ready := make(chan struct{})
		finished := make(chan error, 1)
		var events []model.DriverEvent
		go func() {
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				events = append(events, ev)
				if ev.Type == "text_replace" {
					close(ready)
				}
			})
		}()
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("Claude did not start streaming")
		}
		if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Will be rejected"); accepted || err != nil {
			t.Fatalf("rejected steer = (%v, %v), want (false, nil)", accepted, err)
		}
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
		if got := eventData(t, events, "done")["response"]; got != "Working." {
			t.Fatalf("active turn should finish cleanly after rejected steer, got %q", got)
		}
	})

	t.Run("hard cancel kills process group and unblocks in-flight steer", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
trap '' TERM
IFS= read -r first
u1=$(extract_uuid "$first")
sleep 60 &
child=$!
printf '%d\n' "$child" > child.pid
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-cancel"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-cancel"}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-cancel","message":{"id":"m1","content":[{"type":"text","text":"Running."}]}}\n'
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
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				if ev.Type == "text_replace" {
					close(ready)
				}
			})
		}()
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("Claude did not start")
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
			t.Fatalf("child outside Claude process group: pgid=%d cli=%d err=%v", group, cmd.Process.Pid, err)
		}

		steered := make(chan bool, 1)
		go func() {
			accepted, _ := drv.SteerActiveTurn(t.Context(), req.ThreadID, "Pending steer during cancel")
			steered <- accepted
		}()
		for {
			if _, err := os.Stat(filepath.Join(req.Workdir, "steer.json")); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("Claude did not receive steer before cancel")
			case <-time.After(10 * time.Millisecond):
			}
		}

		cancel()
		select {
		case err := <-finished:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("RunTurn after cancel = %v, want context.Canceled", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Claude cancel hung on lingering child")
		}
		select {
		case accepted := <-steered:
			if accepted {
				t.Fatal("in-flight unacknowledged steer must not report accepted after cancel")
			}
		case <-time.After(time.Second):
			t.Fatal("SteerActiveTurn blocked after turn cancellation")
		}
		if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("Claude process was not SIGKILLed and reaped: %v", cmd.ProcessState)
		}
		deadline := time.Now().Add(time.Second)
		for processRunning(child) {
			if time.Now().After(deadline) {
				t.Fatal("descendant child survived process-group cancellation")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
			t.Fatalf("temp dir leaked after cancel: %v (%v)", dirs, err)
		}
	})

	t.Run("closed stdin pipe returns error cleanly without deadlock", func(t *testing.T) {
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
exec <&-
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-epipe"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-epipe"}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-epipe","message":{"id":"m1","content":[{"type":"text","text":"Closed stdin."}]}}\n'
sleep 30
`)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ready := make(chan struct{})
		finished := make(chan error, 1)
		var events []model.DriverEvent
		go func() {
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				events = append(events, ev)
				if ev.Type == "text_replace" {
					close(ready)
				}
			})
		}()
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("Claude did not start streaming")
		}
		accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Write to closed stdin")
		if accepted || err == nil {
			t.Fatalf("closed-stdin steer = (%v, %v), want (false, non-nil error)", accepted, err)
		}
		select {
		case runErr := <-finished:
			if runErr != nil {
				t.Fatalf("RunTurn returned unexpected error: %v", runErr)
			}
			if got := asString(eventData(t, events, "error")["error"]); !strings.Contains(got, "write Claude stream-json steer") {
				t.Fatalf("missing closed-stdin write diagnosis: %q", got)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Claude turn hung after broken-pipe steer write")
		}
		if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
			t.Fatalf("temp dir leaked after closed-stdin error: %v (%v)", dirs, err)
		}
	})
}

func TestClaudeDetachedRunnerNativeSteer(t *testing.T) {
	t.Setenv("TERRACE_DETACHED_TURNS", "1")
	dataDir := t.TempDir()
	t.Setenv("TERRACE_DATA_DIR", dataDir)

	req := fixtureRequest(t)
	fakeClaude := filepath.Join(req.Workdir, "fake-claude")
	writeFixture(t, fakeClaude, "#!/bin/sh\nset -eu\n"+claudeExtractUUIDShell+`
printf '%s\n' "$$" >> pids.log
IFS= read -r first
printf '%s\n' "$first" > prompt.json
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-detached"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-detached"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-detached","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-detached","message":{"id":"m1","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"check"}}]}}\n'
IFS= read -r steer
printf '%s\n' "$steer" > steer.json
u2=$(extract_uuid "$steer")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-detached"}\n' "$u2"
printf '{"type":"user","session_id":"cld-detached","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"checked"}]}}\n'
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-detached"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-detached","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":80,"cache_read_input_tokens":420},"content":[{"type":"text","text":"Detached plan B done."}]}}\n'
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-detached"}\n' "$u2"
printf '{"type":"result","session_id":"cld-detached","is_error":false,"result":"Detached plan B done.","user_message_uuids":["%s","%s"],"usage":{"input_tokens":80,"output_tokens":19,"cache_read_input_tokens":420},"total_cost_usd":0.03,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.03}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":80,"outputTokens":19,"costUSD":0.03}}}\n' "$u1" "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-detached"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
`, 0700)
	t.Setenv("CLAUDE_BIN", fakeClaude)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := runner.New(dataDir, exe, "test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	turnID, err := manager.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	turn, err := manager.Turn(turnID)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := manager.Start(turn, "claude", req)
	if err != nil || pid <= 0 {
		t.Fatalf("start detached claude supervisor = (%d, %v)", pid, err)
	}
	t.Cleanup(func() {
		_ = turn.Stop("cleanup")
	})

	readRecords := func() []runner.Record {
		f, err := os.Open(turn.SpoolPath())
		if err != nil {
			return nil
		}
		defer f.Close()
		var records []runner.Record
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			var rec runner.Record
			if json.Unmarshal(scanner.Bytes(), &rec) == nil {
				records = append(records, rec)
			}
		}
		return records
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		sawToolStart := false
		for _, rec := range readRecords() {
			if rec.Event != nil && rec.Event.Type == "tool_start" {
				sawToolStart = true
				break
			}
		}
		if sawToolStart {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("detached supervisor did not emit tool_start; records=%+v", readRecords())
		}
		time.Sleep(20 * time.Millisecond)
	}

	const queueID = "queue_0123456789abcdef"
	steerPrompt := "[New instruction from a direct user message]\nSwitch to detached plan B."
	if err := turn.Steer(queueID, steerPrompt); err != nil {
		t.Fatalf("write detached steer control file: %v", err)
	}

	for {
		alive, err := turn.Alive()
		if err != nil {
			t.Fatal(err)
		}
		if !alive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("detached supervisor did not settle after native steer; records=%+v", readRecords())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := os.Stat(filepath.Join(turn.ControlPath(), "steer-"+queueID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("detached steer control file was not cleared after receipt: %v", err)
	}

	records := readRecords()
	var sawStart, sawGroup, sawSteerDelivered, sawDone, sawExitOK bool
	var doneReply string
	for _, rec := range records {
		if rec.Start != nil && rec.Start.PID > 0 {
			sawStart = true
		}
		if rec.Steer != nil && rec.Steer.ID == queueID && rec.Steer.Delivered {
			sawSteerDelivered = true
		}
		if rec.Event != nil {
			switch rec.Event.Type {
			case "agent_group":
				sawGroup = true
			case "done":
				sawDone = true
				doneReply = asString(rec.Event.Data["response"])
			}
		}
		if rec.Exit != nil && rec.Exit.Error == "" {
			sawExitOK = true
		}
	}
	if !sawStart || !sawGroup || !sawSteerDelivered || !sawDone || !sawExitOK || doneReply != "Detached plan B done." {
		t.Fatalf("detached spool assertions failed: start=%v group=%v steer=%v done=%v exitOK=%v reply=%q records=%+v",
			sawStart, sawGroup, sawSteerDelivered, sawDone, sawExitOK, doneReply, records)
	}

	if pids := strings.Fields(readFixture(t, filepath.Join(req.Workdir, "pids.log"))); len(pids) != 1 {
		t.Fatalf("detached native steer should keep single Claude process, got %v", pids)
	}
	var steerFrame claudeInputFrame
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "steer.json"))), &steerFrame); err != nil {
		t.Fatal(err)
	}
	assertValidUUIDv4(t, steerFrame.UUID)
	if len(steerFrame.Message.Content) != 1 || steerFrame.Message.Content[0].Text != steerPrompt {
		t.Fatalf("detached steer frame mismatch: %+v", steerFrame)
	}
	if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
		t.Fatalf("detached turn leaked claude-turn-* dir: %v (%v)", dirs, err)
	}
}
