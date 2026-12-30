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
	imageData := testPNG(t, 384, 384) // >130 KiB, larger than Linux pipe buffer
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
	mark := watchSteerMark()
	go func() {
		finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
			events = append(events, ev)
			mark.observe(ev)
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
	mark.returned(t)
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

	assertSteerMarkBefore(t, events, "Plan B applied.")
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
		// The steer lands in the grace window after result 1, so promoting
		// that result must precede the steer's mark.
		promotedBeforeMark bool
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
			name:               "steer arrives after result1 and before u1 completed",
			promotedBeforeMark: true,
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
			mark := watchSteerMark()
			go func() {
				finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
					events = append(events, ev)
					mark.observe(ev)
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
			mark.returned(t)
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
			assertSteerMarkBefore(t, events, "Revised answer.")
			if tc.promotedBeforeMark {
				promoted := slices.IndexFunc(events, func(ev model.DriverEvent) bool {
					return ev.Type == "work_trace" && ev.Data["kind"] == "commentary"
				})
				mark := slices.IndexFunc(events, func(ev model.DriverEvent) bool { return ev.Type == SteerAcceptedEvent })
				if promoted < 0 || mark < promoted {
					t.Fatalf("result 1 was promoted at %d, after the steer mark at %d: %+v", promoted, mark, events)
				}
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

func setClaudeTestGraces(t *testing.T, shutdown, lifecycle, taskNotify time.Duration) {
	t.Helper()
	prevShutdown, prevLifecycle, prevTaskNotify := claudeShutdownGrace, claudeLifecycleGrace, claudeTaskNotifyGrace
	claudeShutdownGrace = shutdown
	claudeLifecycleGrace = lifecycle
	claudeTaskNotifyGrace = taskNotify
	t.Cleanup(func() {
		claudeShutdownGrace = prevShutdown
		claudeLifecycleGrace = prevLifecycle
		claudeTaskNotifyGrace = prevTaskNotify
	})
}

func TestClaudeAsyncBackgroundAgentsAndTaskNotifications(t *testing.T) {
	t.Run("three async agents outlive initial result and complete via task-notification", func(t *testing.T) {
		// Use a short shutdown grace (200ms) while background agents run for 450ms
		// after result #1 + u1 completed, proving stdin stays open and the teardown
		// watchdog is NOT triggered prematurely.
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-async"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-async"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-async","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-async","message":{"id":"m1","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":1000},"content":[{"type":"tool_use","id":"tu_a1","name":"Agent","input":{"description":"Audit 1","run_in_background":true}}]}}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-1","task_type":"local_agent","description":"Audit 1"}],"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_started","task_id":"a1","run_id":"run-1","tool_use_id":"tu_a1","is_backgrounded":true,"task_type":"local_agent","session_id":"cld-async"}\n'
printf '{"type":"user","session_id":"cld-async","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_a1","content":[{"type":"text","text":"Async agent launched successfully."}]}]}}\n'
printf '{"type":"assistant","session_id":"cld-async","message":{"id":"m1","content":[{"type":"tool_use","id":"tu_a2","name":"Agent","input":{"description":"Audit 2","run_in_background":true}}]}}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-1","task_type":"local_agent"},{"task_id":"a2","run_id":"run-2","task_type":"local_agent"}],"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_started","task_id":"a2","run_id":"run-2","tool_use_id":"tu_a2","is_backgrounded":true,"task_type":"local_agent","session_id":"cld-async"}\n'
printf '{"type":"user","session_id":"cld-async","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_a2","content":[{"type":"text","text":"Async agent launched successfully."}]}]}}\n'
printf '{"type":"assistant","session_id":"cld-async","message":{"id":"m1","content":[{"type":"tool_use","id":"tu_a3","name":"Agent","input":{"description":"Audit 3","run_in_background":true}}]}}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-1","task_type":"local_agent"},{"task_id":"a2","run_id":"run-2","task_type":"local_agent"},{"task_id":"a3","run_id":"run-3","task_type":"local_agent"}],"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_started","task_id":"a3","run_id":"run-3","tool_use_id":"tu_a3","is_backgrounded":true,"task_type":"local_agent","session_id":"cld-async"}\n'
printf '{"type":"user","session_id":"cld-async","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_a3","content":[{"type":"text","text":"Async agent launched successfully."}]}]}}\n'
printf '{"type":"assistant","session_id":"cld-async","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":120,"cache_read_input_tokens":2000},"content":[{"type":"text","text":"Waiting for the three sub-audits to finish."}]}}\n'
printf '{"type":"result","session_id":"cld-async","subtype":"success","is_error":false,"result":"Waiting for the three sub-audits to finish.","user_message_uuids":["%s"],"usage":{"input_tokens":120,"output_tokens":40,"cache_read_input_tokens":2000},"total_cost_usd":0.50,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.50}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":120,"outputTokens":40,"costUSD":0.50}}}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-async"}\n' "$u1"

# Subagents run longer than claudeShutdownGrace (200ms) after u1 completed.
sleep 0.25
printf '{"type":"assistant","parent_tool_use_id":"tu_a1","agent_id":"a1","session_id":"cld-async","message":{"id":"sub1","model":"claude-haiku-4-5","usage":{"input_tokens":999999},"content":[{"type":"tool_use","id":"tu_sub_bash","name":"Bash","input":{"command":"wc -l internal/driver/*.go"}}]}}\n'
printf '{"type":"system","subtype":"task_progress","task_id":"a1","run_id":"run-1","tool_use_id":"tu_a1","last_tool_name":"Bash","session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_started","task_id":"sub_bash_1","run_id":"run-sub-bash","owned_by_subagent":true,"is_backgrounded":false,"parent_task_id":"a1","task_type":"local_bash","session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_notification","task_id":"sub_bash_1","run_id":"run-sub-bash","owned_by_subagent":true,"status":"completed","session_id":"cld-async"}\n'
printf '{"type":"user","parent_tool_use_id":"tu_a1","agent_id":"a1","session_id":"cld-async","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_sub_bash","content":"420 lines"}]}}\n'
printf '{"type":"assistant","parent_tool_use_id":"tu_a1","agent_id":"a1","session_id":"cld-async","message":{"id":"sub2","content":[{"type":"text","text":"SUBAGENT_INTERNAL_TEXT"}]}}\n'

sleep 0.20
printf '{"type":"system","subtype":"task_updated","task_id":"a1","run_id":"run-1","patch":{"status":"completed"},"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-1","tool_use_id":"tu_a1","status":"completed","summary":"Audit 1 done","session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a2","run_id":"run-2","task_type":"local_agent"},{"task_id":"a3","run_id":"run-3","task_type":"local_agent"}],"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_updated","task_id":"a2","run_id":"run-2","patch":{"status":"completed"},"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_notification","task_id":"a2","run_id":"run-2","tool_use_id":"tu_a2","status":"completed","summary":"Audit 2 done","session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a3","run_id":"run-3","task_type":"local_agent"}],"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_updated","task_id":"a3","run_id":"run-3","patch":{"status":"completed"},"session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"task_notification","task_id":"a3","run_id":"run-3","tool_use_id":"tu_a3","status":"completed","summary":"Audit 3 done","session_id":"cld-async"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-async"}\n'

# Autonomous follow-up synthesis turn starts after background_tasks_changed:[].
sleep 0.10
printf '{"type":"system","subtype":"init","session_id":"cld-async","claude_code_version":"2.1.277"}\n'
sleep 0.25
printf '{"type":"assistant","session_id":"cld-async","message":{"id":"m3","model":"claude-sonnet-4-6","usage":{"input_tokens":80,"cache_read_input_tokens":3500},"content":[{"type":"text","text":"Final cross-checked audit report."}]}}\n'
printf '{"type":"result","session_id":"cld-async","subtype":"success","is_error":false,"result":"Final cross-checked audit report.","origin":{"kind":"task-notification","producer":"session-task","runId":"run-3"},"usage":{"input_tokens":80,"output_tokens":60,"cache_read_input_tokens":3500},"total_cost_usd":0.90,"modelUsage":{"claude-sonnet-4-6":{"contextWindow":200000,"costUSD":0.90}},"model_usage_since_last_result":{"claude-sonnet-4-6":{"inputTokens":80,"outputTokens":60,"costUSD":0.40}}}\n'
if IFS= read -r extra; then exit 2; fi
`)
		events := runTurn(t, drv, req)
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("async agent turn unexpectedly failed: %+v", ev)
			}
			if ev.Type == "text_replace" && strings.Contains(asString(ev.Data["text"]), "SUBAGENT_INTERNAL_TEXT") {
				t.Fatalf("subagent text leaked into main reply stream: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Final cross-checked audit report." {
			t.Fatalf("done response = %q, want final synthesis report", got)
		}
		var commentaries []string
		var sawSubToolStart, sawSubToolDone bool
		for _, ev := range events {
			if ev.Type == "work_trace" && ev.Data["kind"] == "commentary" {
				commentaries = append(commentaries, asString(ev.Data["text"]))
			}
			if ev.Type == "tool_start" && ev.Data["id"] == "tu_sub_bash" {
				sawSubToolStart = true
			}
			if ev.Type == "tool_done" && ev.Data["id"] == "tu_sub_bash" {
				sawSubToolDone = true
			}
		}
		if !slices.Equal(commentaries, []string{"Waiting for the three sub-audits to finish."}) {
			t.Fatalf("commentaries = %v, want initial waiting text only", commentaries)
		}
		if !sawSubToolStart || !sawSubToolDone {
			t.Fatalf("subagent tool activity should stay visible: start=%v done=%v", sawSubToolStart, sawSubToolDone)
		}
		u := eventData(t, events, "usage")
		if u["input_tokens"] != 200 || u["output_tokens"] != 100 || u["context_tokens"] != 3580 {
			t.Fatalf("merged async usage mismatch: %+v", u)
		}
		costUSD, _ := u["cost_usd"].(float64)
		turnCostUSD, _ := u["turn_cost_usd"].(float64)
		if math.Abs(costUSD-0.90) > 1e-9 || math.Abs(turnCostUSD-0.90) > 1e-9 {
			t.Fatalf("merged async costs = (%v, %v), want (0.90, 0.90)", costUSD, turnCostUSD)
		}
		if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
			t.Fatalf("temp dir leaked after async agent turn: %v (%v)", dirs, err)
		}
	})

	t.Run("coalesced multi-notification follow-up turns after result", func(t *testing.T) {
		setClaudeTestGraces(t, 250*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-coal"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-coal"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-coal","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","run_id":"run-b1","task_type":"local_bash"}],"session_id":"cld-coal"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","run_id":"run-b1","task_type":"local_bash"},{"task_id":"b2","run_id":"run-b2","task_type":"local_bash"}],"session_id":"cld-coal"}\n'
# Both background tasks finish right before result #1, leaving tasks:[] at result #1.
printf '{"type":"system","subtype":"task_notification","task_id":"b1","run_id":"run-b1","status":"completed","session_id":"cld-coal"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b2","run_id":"run-b2","task_type":"local_bash"}],"session_id":"cld-coal"}\n'
printf '{"type":"system","subtype":"task_notification","task_id":"b2","run_id":"run-b2","status":"completed","session_id":"cld-coal"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-coal"}\n'
printf '{"type":"assistant","session_id":"cld-coal","message":{"id":"m1","content":[{"type":"text","text":"Waiting for both."}]}}\n'
printf '{"type":"result","session_id":"cld-coal","subtype":"success","is_error":false,"result":"Waiting for both.","user_message_uuids":["%s"],"usage":{"input_tokens":10,"output_tokens":5},"total_cost_usd":0.01}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-coal"}\n' "$u1"

# Follow-up #1 is coalesced empty (num_turns:0, result:""); follow-up #2 produces final answer.
sleep 0.08
printf '{"type":"system","subtype":"init","session_id":"cld-coal","claude_code_version":"2.1.277"}\n'
printf '{"type":"result","session_id":"cld-coal","subtype":"success","is_error":false,"num_turns":0,"result":"","origin":{"kind":"task-notification","producer":"session-task","runId":"run-b1"},"total_cost_usd":0.01}\n'
sleep 0.08
printf '{"type":"system","subtype":"init","session_id":"cld-coal","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-coal","message":{"id":"m2","content":[{"type":"text","text":"Both background tasks done."}]}}\n'
printf '{"type":"result","session_id":"cld-coal","subtype":"success","is_error":false,"num_turns":1,"result":"Both background tasks done.","origin":{"kind":"task-notification","producer":"session-task","runId":"run-b2"},"usage":{"input_tokens":20,"output_tokens":8},"total_cost_usd":0.02}\n'
if IFS= read -r extra; then exit 2; fi
`)
		events := runTurn(t, drv, req)
		if got := eventData(t, events, "done")["response"]; got != "Both background tasks done." {
			t.Fatalf("done response = %q, want %q", got, "Both background tasks done.")
		}
		var commentaries []string
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("unexpected error: %+v", ev)
			}
			if ev.Type == "work_trace" && ev.Data["kind"] == "commentary" {
				commentaries = append(commentaries, asString(ev.Data["text"]))
			}
		}
		if !slices.Equal(commentaries, []string{"Waiting for both."}) {
			t.Fatalf("commentaries = %v, want [Waiting for both.]", commentaries)
		}
	})

	t.Run("native steer accepted while background agent is still running", func(t *testing.T) {
		setClaudeTestGraces(t, 250*time.Millisecond, 2*time.Second, 400*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-bg-steer"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-bg-steer"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-bg-steer","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-s1","task_type":"local_agent"}],"session_id":"cld-bg-steer"}\n'
printf '{"type":"assistant","session_id":"cld-bg-steer","message":{"id":"m1","content":[{"type":"text","text":"Waiting on worker."}]}}\n'
printf '{"type":"result","session_id":"cld-bg-steer","subtype":"success","is_error":false,"result":"Waiting on worker.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-bg-steer"}\n' "$u1"

# stdin must remain open so a steer can arrive while a1 is still running.
IFS= read -r steer
u2=$(extract_uuid "$steer")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-bg-steer"}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-bg-steer"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-bg-steer","message":{"id":"m2","content":[{"type":"text","text":"Steer noted while waiting."}]}}\n'
printf '{"type":"result","session_id":"cld-bg-steer","subtype":"success","is_error":false,"result":"Steer noted while waiting.","user_message_uuids":["%s"]}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-bg-steer"}\n' "$u2"

printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-s1","status":"completed","session_id":"cld-bg-steer"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-bg-steer"}\n'
printf '{"type":"system","subtype":"init","session_id":"cld-bg-steer","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-bg-steer","message":{"id":"m3","content":[{"type":"text","text":"Combined steer and worker report."}]}}\n'
printf '{"type":"result","session_id":"cld-bg-steer","subtype":"success","is_error":false,"result":"Combined steer and worker report.","origin":{"kind":"task-notification","producer":"session-task","runId":"run-s1"}}\n'
if IFS= read -r extra; then exit 2; fi
`)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		waitingPromoted := make(chan struct{})
		finished := make(chan error, 1)
		var events []model.DriverEvent
		go func() {
			finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) {
				events = append(events, ev)
				if ev.Type == "work_trace" && ev.Data["kind"] == "commentary" && ev.Data["text"] == "Waiting on worker." {
					close(waitingPromoted)
				}
			})
		}()
		select {
		case <-waitingPromoted:
		case <-ctx.Done():
			t.Fatal("initial waiting result was not promoted while background agent ran")
		}
		if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Include edge cases."); err != nil || !accepted {
			t.Fatalf("steer while background agent running = (%v, %v), want (true, nil)", accepted, err)
		}
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
		if got := eventData(t, events, "done")["response"]; got != "Combined steer and worker report." {
			t.Fatalf("done response = %q", got)
		}
	})

	t.Run("late follow-up turn arriving after stdin EOF suspends teardown watchdog", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 80*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-late"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-late"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-late","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-late","task_type":"local_agent"}],"session_id":"cld-late"}\n'
printf '{"type":"result","session_id":"cld-late","subtype":"success","is_error":false,"result":"Waiting.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-late"}\n' "$u1"
printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-late","status":"completed","session_id":"cld-late"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-late"}\n'
# Wait until taskNotifyGrace expires and closes stdin.
if IFS= read -r extra; then exit 2; fi
# EOF already synchronizes the follow-up with shutdown. Emit init with a
# shell builtin so starting a child process cannot consume the 200ms grace.
printf '{"type":"system","subtype":"init","session_id":"cld-late","claude_code_version":"2.1.277"}\n'
sleep 0.35
printf '{"type":"assistant","session_id":"cld-late","message":{"id":"m2","content":[{"type":"text","text":"Late follow-up succeeded."}]}}\n'
printf '{"type":"result","session_id":"cld-late","subtype":"success","is_error":false,"result":"Late follow-up succeeded.","origin":{"kind":"task-notification","producer":"session-task","runId":"run-late"}}\n'
`)
		events := runTurn(t, drv, req)
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("late post-EOF follow-up failed: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Late follow-up succeeded." {
			t.Fatalf("done response = %q", got)
		}
	})

	t.Run("foreground task_started and task_notification do not delay shutdown", func(t *testing.T) {
		// Use a long taskNotifyGrace (4s): if foreground tasks were wrongly treated
		// as background tasks, this test would stall past 1.5s.
		setClaudeTestGraces(t, 1*time.Second, 2*time.Second, 4*time.Second)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-fg"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-fg"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-fg","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"task_started","task_id":"fg1","run_id":"run-fg1","is_backgrounded":false,"task_type":"local_bash","session_id":"cld-fg"}\n'
printf '{"type":"system","subtype":"task_notification","task_id":"fg1","run_id":"run-fg1","status":"completed","output_file":"","session_id":"cld-fg"}\n'
printf '{"type":"assistant","session_id":"cld-fg","message":{"id":"m1","content":[{"type":"text","text":"Foreground done."}]}}\n'
printf '{"type":"result","session_id":"cld-fg","subtype":"success","is_error":false,"result":"Foreground done.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-fg"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
`)
		start := time.Now()
		events := runTurn(t, drv, req)
		elapsed := time.Since(start)
		if elapsed > 1500*time.Millisecond {
			t.Fatalf("foreground task unexpectedly delayed shutdown: %v", elapsed)
		}
		if got := eventData(t, events, "done")["response"]; got != "Foreground done." {
			t.Fatalf("done response = %q", got)
		}
	})
}

func TestClaudePostEOFShutdownTeardownAndPreResultHang(t *testing.T) {
	t.Run("slow clean exit after stdin EOF succeeds within shutdown grace", func(t *testing.T) {
		setClaudeTestGraces(t, 800*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		started := make(chan *exec.Cmd, 1)
		req.OnProcess = func(cmd *exec.Cmd) { started <- cmd }
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-slow"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-slow"}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-slow","message":{"id":"m1","content":[{"type":"text","text":"Finished cleanly."}]}}\n'
printf '{"type":"result","session_id":"cld-slow","subtype":"success","is_error":false,"result":"Finished cleanly.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-slow"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
# Simulate slow MCP server teardown within claudeShutdownGrace.
sleep 0.20
`)
		events := runTurn(t, drv, req)
		cmd := <-started
		if got := eventData(t, events, "done")["response"]; got != "Finished cleanly." {
			t.Fatalf("done response = %q", got)
		}
		if cmd.ProcessState == nil || !cmd.ProcessState.Success() {
			t.Fatalf("slow clean exit should not be signaled: %v", cmd.ProcessState)
		}
	})

	t.Run("lingering process group after completed result is reaped without failing turn", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		started := make(chan *exec.Cmd, 1)
		req.OnProcess = func(cmd *exec.Cmd) { started <- cmd }
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
trap '' TERM
IFS= read -r first
u1=$(extract_uuid "$first")
sleep 60 &
child=$!
printf '%d\n' "$child" > child.pid
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-linger"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-linger"}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-linger","message":{"id":"m1","content":[{"type":"text","text":"Completed before teardown hang."}]}}\n'
printf '{"type":"result","session_id":"cld-linger","subtype":"success","is_error":false,"result":"Completed before teardown hang.","user_message_uuids":["%s"],"usage":{"input_tokens":15,"output_tokens":9},"total_cost_usd":0.02}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-linger"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
# Linger indefinitely after stdin EOF (e.g. stuck MCP teardown).
wait "$child"
`)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var events []model.DriverEvent
		if err := drv.RunTurn(ctx, req, func(ev model.DriverEvent) { events = append(events, ev) }); err != nil {
			t.Fatalf("RunTurn returned unexpected error: %v", err)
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

		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("completed turn must not fail when CLI only lingered on teardown: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Completed before teardown hang." {
			t.Fatalf("done response = %q", got)
		}
		if u := eventData(t, events, "usage"); u["input_tokens"] != 15 || u["output_tokens"] != 9 {
			t.Fatalf("usage missing on preserved turn: %+v", u)
		}
		if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("lingering CLI was not torn down and reaped: %v", cmd.ProcessState)
		}
		deadline := time.Now().Add(time.Second)
		for processRunning(child) {
			if time.Now().After(deadline) {
				t.Fatal("descendant child survived teardown cleanup")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
			t.Fatalf("temp dir leaked after lingering teardown: %v (%v)", dirs, err)
		}
	})

	t.Run("pre-result hang after stdin EOF fails with shutdown error and reaps process", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		started := make(chan *exec.Cmd, 1)
		req.OnProcess = func(cmd *exec.Cmd) { started <- cmd }
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-preresult"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-preresult"}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-preresult","message":{"id":"m1","content":[{"type":"text","text":"Partial output without result."}]}}\n'
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"cancelled","session_id":"cld-preresult"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
sleep 60
`)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var events []model.DriverEvent
		if err := drv.RunTurn(ctx, req, func(ev model.DriverEvent) { events = append(events, ev) }); err != nil {
			t.Fatalf("RunTurn returned unexpected error: %v", err)
		}
		cmd := <-started
		for _, ev := range events {
			if ev.Type == "done" {
				t.Fatalf("pre-result hang must not emit done: %+v", ev)
			}
		}
		if got := asString(eventData(t, events, "error")["error"]); !strings.Contains(got, "did not shut down after stdin closed") {
			t.Fatalf("expected shutdown timeout error, got %q", got)
		}
		if cmd.ProcessState == nil || cmd.ProcessState.Success() {
			t.Fatalf("hung pre-result CLI was not terminated: %v", cmd.ProcessState)
		}
	})

	t.Run("error result followed by post-EOF hang preserves original error", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-errhang"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-errhang"}\n' "$u1"
printf '{"type":"result","session_id":"cld-errhang","is_error":true,"result":"Tool sandbox denied","user_message_uuids":["%s"]}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
sleep 60
`)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var events []model.DriverEvent
		if err := drv.RunTurn(ctx, req, func(ev model.DriverEvent) { events = append(events, ev) }); err != nil {
			t.Fatalf("RunTurn returned unexpected error: %v", err)
		}
		for _, ev := range events {
			if ev.Type == "done" {
				t.Fatalf("error result must not emit done: %+v", ev)
			}
		}
		if got := asString(eventData(t, events, "error")["error"]); got != "Tool sandbox denied" {
			t.Fatalf("error = %q, want %q", got, "Tool sandbox denied")
		}
	})
}

func TestClaudeResultWithoutCompletedLifecycleSettles(t *testing.T) {
	t.Run("result without command_lifecycle completed settles after lifecycle grace", func(t *testing.T) {
		setClaudeTestGraces(t, 1*time.Second, 150*time.Millisecond, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-nocomp"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-nocomp"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-nocomp","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-nocomp","message":{"id":"m1","content":[{"type":"text","text":"Settled without completed."}]}}\n'
printf '{"type":"result","session_id":"cld-nocomp","subtype":"success","is_error":false,"result":"Settled without completed.","user_message_uuids":["%s"],"usage":{"input_tokens":12,"output_tokens":7}}\n' "$u1"
# Intentionally omit command_lifecycle(completed) and wait for stdin EOF.
if IFS= read -r extra; then exit 2; fi
`)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		var events []model.DriverEvent
		if err := drv.RunTurn(ctx, req, func(ev model.DriverEvent) { events = append(events, ev) }); err != nil {
			t.Fatalf("RunTurn hung or failed without completed lifecycle: %v", err)
		}
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("unexpected error: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Settled without completed." {
			t.Fatalf("done response = %q", got)
		}
		if dirs, err := filepath.Glob(filepath.Join(req.CtxDir, "claude-turn-*")); err != nil || len(dirs) != 0 {
			t.Fatalf("temp dir leaked: %v (%v)", dirs, err)
		}
	})

	t.Run("mid-window steer still accepted when u1 never emits completed", func(t *testing.T) {
		setClaudeTestGraces(t, 1*time.Second, 500*time.Millisecond, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-nocomp-steer"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-nocomp-steer"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-nocomp-steer","claude_code_version":"2.1.277"}\n'
# Emit result before assistant so observing text_replace proves result was
# already consumed and lifecycleTimer was already armed before steering.
printf '{"type":"result","session_id":"cld-nocomp-steer","subtype":"success","is_error":false,"result":"First draft.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"assistant","session_id":"cld-nocomp-steer","message":{"id":"m1","content":[{"type":"text","text":"First draft."}]}}\n'
# Never emit u1 completed; wait for steer inside lifecycle grace window.
IFS= read -r steer
u2=$(extract_uuid "$steer")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-nocomp-steer"}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-nocomp-steer"}\n' "$u2"
printf '{"type":"assistant","session_id":"cld-nocomp-steer","message":{"id":"m2","content":[{"type":"text","text":"Steered final."}]}}\n'
printf '{"type":"result","session_id":"cld-nocomp-steer","subtype":"success","is_error":false,"result":"Steered final.","user_message_uuids":["%s"]}\n' "$u2"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-nocomp-steer"}\n' "$u2"
# u1 still never emits completed; lifecycle grace must prune stale u1 and close stdin.
if IFS= read -r extra; then exit 2; fi
`)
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
			t.Fatal("initial text did not arrive")
		}
		if accepted, err := drv.SteerActiveTurn(ctx, req.ThreadID, "Refine draft."); err != nil || !accepted {
			t.Fatalf("mid-window steer = (%v, %v), want (true, nil)", accepted, err)
		}
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
		if got := eventData(t, events, "done")["response"]; got != "Steered final." {
			t.Fatalf("done response = %q", got)
		}
	})

	t.Run("ambient and child-parented tasks do not block shutdown", func(t *testing.T) {
		setClaudeTestGraces(t, 1*time.Second, 2*time.Second, 4*time.Second)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-ambient"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-ambient"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-ambient","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"watch1","run_id":"run-w1","ambient":true,"task_type":"local_bash"},{"task_id":"child1","run_id":"run-c1","parent_task_id":"a1","task_type":"local_bash"}],"session_id":"cld-ambient"}\n'
printf '{"type":"system","subtype":"task_started","task_id":"watch1","run_id":"run-w1","is_backgrounded":true,"ambient":true,"task_type":"local_bash","session_id":"cld-ambient"}\n'
printf '{"type":"assistant","session_id":"cld-ambient","message":{"id":"m1","content":[{"type":"text","text":"Ambient ignored."}]}}\n'
printf '{"type":"result","session_id":"cld-ambient","subtype":"success","is_error":false,"result":"Ambient ignored.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-ambient"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
`)
		start := time.Now()
		events := runTurn(t, drv, req)
		if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
			t.Fatalf("ambient/child tasks blocked shutdown: %v", elapsed)
		}
		if got := eventData(t, events, "done")["response"]; got != "Ambient ignored." {
			t.Fatalf("done response = %q", got)
		}
	})

	t.Run("reused task_id with distinct run_id settles both runs properly", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-reuse"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-reuse"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-reuse","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-1","task_type":"local_agent"}],"session_id":"cld-reuse"}\n'
printf '{"type":"result","session_id":"cld-reuse","subtype":"success","is_error":false,"result":"Wait 1.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-reuse"}\n' "$u1"

printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-1","status":"completed","session_id":"cld-reuse"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-reuse"}\n'
printf '{"type":"system","subtype":"init","session_id":"cld-reuse","claude_code_version":"2.1.277"}\n'
# Follow-up resumes the SAME task_id a1 with a new run_id run-2.
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-2","task_type":"local_agent"}],"session_id":"cld-reuse"}\n'
printf '{"type":"system","subtype":"task_started","task_id":"a1","run_id":"run-2","is_backgrounded":true,"task_type":"local_agent","session_id":"cld-reuse"}\n'
printf '{"type":"result","session_id":"cld-reuse","subtype":"success","is_error":false,"result":"Wait 2.","origin":{"kind":"task-notification","producer":"session-task","runId":"run-1"}}\n'
# Stale run-1 update must not clear active run-2.
printf '{"type":"system","subtype":"task_updated","task_id":"a1","run_id":"run-1","patch":{"status":"completed"},"session_id":"cld-reuse"}\n'
sleep 0.25
printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-2","status":"completed","session_id":"cld-reuse"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-reuse"}\n'
sleep 0.10
printf '{"type":"system","subtype":"init","session_id":"cld-reuse","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-reuse","message":{"id":"m3","content":[{"type":"text","text":"Resumed run-2 complete."}]}}\n'
printf '{"type":"result","session_id":"cld-reuse","subtype":"success","is_error":false,"result":"Resumed run-2 complete.","origin":{"kind":"task-notification","producer":"session-task","runId":"run-2"}}\n'
if IFS= read -r extra; then exit 2; fi
`)
		events := runTurn(t, drv, req)
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("reused task_id turn failed: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Resumed run-2 complete." {
			t.Fatalf("done response = %q", got)
		}
	})

	t.Run("post-EOF status spam does not extend teardown watchdog indefinitely", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-spam"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-spam"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"cancelled","session_id":"cld-spam"}\n' "$u1"
if IFS= read -r extra; then exit 2; fi
i=0
while [ "$i" -lt 200 ]; do
	printf '{"type":"system","subtype":"status","session_id":"cld-spam"}\n'
	sleep 0.05
	i=$((i+1))
done
`)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		start := time.Now()
		var events []model.DriverEvent
		if err := drv.RunTurn(ctx, req, func(ev model.DriverEvent) { events = append(events, ev) }); err != nil {
			t.Fatalf("RunTurn returned unexpected error: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
			t.Fatalf("post-EOF status spam delayed teardown past bound: %v", elapsed)
		}
		if got := asString(eventData(t, events, "error")["error"]); !strings.Contains(got, "did not shut down after stdin closed") {
			t.Fatalf("expected bounded shutdown timeout error, got %q", got)
		}
	})

	t.Run("missing completed lifecycle with task-notification user frame and no second init", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 120*time.Millisecond, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-noinit"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-noinit"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-noinit","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-ni","task_type":"local_agent"}],"session_id":"cld-noinit"}\n'
printf '{"type":"result","session_id":"cld-noinit","subtype":"success","is_error":false,"result":"Waiting.","user_message_uuids":["%s"]}\n' "$u1"
# Omit u1 completed; finish a1 and begin follow-up via user task-notification without a second init.
printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-ni","status":"completed","session_id":"cld-noinit"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-noinit"}\n'
printf '{"type":"user","origin":{"kind":"task-notification"},"session_id":"cld-noinit","message":{"role":"user","content":[{"type":"text","text":"task finished"}]}}\n'
sleep 0.25
printf '{"type":"assistant","session_id":"cld-noinit","message":{"id":"m2","content":[{"type":"text","text":"Follow-up without init done."}]}}\n'
printf '{"type":"result","session_id":"cld-noinit","subtype":"success","is_error":false,"result":"Follow-up without init done.","origin":{"kind":"task-notification","producer":"session-task","runId":"run-ni"}}\n'
if IFS= read -r extra; then exit 2; fi
`)
		events := runTurn(t, drv, req)
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("follow-up without second init failed: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Follow-up without init done." {
			t.Fatalf("done response = %q", got)
		}
	})

	t.Run("autonomous follow-up turn exiting without result fails instead of returning partial text", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 500*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-trunc"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-trunc"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-trunc","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-tr","task_type":"local_agent"}],"session_id":"cld-trunc"}\n'
printf '{"type":"result","session_id":"cld-trunc","subtype":"success","is_error":false,"result":"Waiting.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-trunc"}\n' "$u1"
printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-tr","status":"completed","session_id":"cld-trunc"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-trunc"}\n'
printf '{"type":"system","subtype":"init","session_id":"cld-trunc","claude_code_version":"2.1.277"}\n'
printf '{"type":"assistant","session_id":"cld-trunc","message":{"id":"m2","content":[{"type":"text","text":"Half-written reply"}]}}\n'
# Exit 0 without emitting a terminal result for the follow-up turn.
`)
		events := runTurn(t, drv, req)
		for _, ev := range events {
			if ev.Type == "done" {
				t.Fatalf("incomplete follow-up turn must not emit done: %+v", ev)
			}
		}
		if got := asString(eventData(t, events, "error")["error"]); !strings.Contains(got, "follow-up turn") {
			t.Fatalf("expected incomplete follow-up error, got %q", got)
		}
	})

	t.Run("background task ending without follow-up preserves initial result even on teardown linger", func(t *testing.T) {
		setClaudeTestGraces(t, 200*time.Millisecond, 2*time.Second, 100*time.Millisecond)
		req := fixtureRequest(t)
		drv := mockCLI(t, req, "claude", claudeExtractUUIDShell+`
IFS= read -r first
u1=$(extract_uuid "$first")
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"queued","session_id":"cld-nofollow"}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started","session_id":"cld-nofollow"}\n' "$u1"
printf '{"type":"system","subtype":"init","session_id":"cld-nofollow","claude_code_version":"2.1.277"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"run-nf","task_type":"local_agent"}],"session_id":"cld-nofollow"}\n'
printf '{"type":"assistant","session_id":"cld-nofollow","message":{"id":"m1","content":[{"type":"text","text":"Initial completed answer."}]}}\n'
printf '{"type":"result","session_id":"cld-nofollow","subtype":"success","is_error":false,"result":"Initial completed answer.","user_message_uuids":["%s"]}\n' "$u1"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"cld-nofollow"}\n' "$u1"
printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-nf","status":"stopped","session_id":"cld-nofollow"}\n'
printf '{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"cld-nofollow"}\n'
# No follow-up turn starts; after taskNotifyGrace closes stdin, emit a duplicate
# late task_notification and linger on teardown.
if IFS= read -r extra; then exit 2; fi
printf '{"type":"system","subtype":"task_notification","task_id":"a1","run_id":"run-nf","status":"stopped","session_id":"cld-nofollow"}\n'
sleep 60
`)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		var events []model.DriverEvent
		if err := drv.RunTurn(ctx, req, func(ev model.DriverEvent) { events = append(events, ev) }); err != nil {
			t.Fatalf("RunTurn returned unexpected error: %v", err)
		}
		for _, ev := range events {
			if ev.Type == "error" {
				t.Fatalf("completed initial result with stopped bg task must not fail on teardown linger: %+v", ev)
			}
		}
		if got := eventData(t, events, "done")["response"]; got != "Initial completed answer." {
			t.Fatalf("done response = %q", got)
		}
	})
}

func TestClaudeInitialFrameLargeImage(t *testing.T) {
	req := fixtureRequest(t)
	req.Attachments = []model.Attachment{testAttachment(t, "large.png", "image/png", testPNG(t, 2064, 1024))}
	frame, err := claudeInitialFrame(req)
	if err != nil {
		t.Fatal(err)
	}
	content := frame.Message.Content
	if len(content) != 2 || content[0].Source == nil || content[1].Text != req.Instruction() {
		t.Fatal("missing image or changed text")
	}
	source := content[0].Source
	data, err := base64.StdEncoding.DecodeString(source.Data)
	if err != nil {
		t.Fatal(err)
	}
	checkPreview(t, source.MediaType, data)
}
