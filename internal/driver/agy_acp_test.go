package driver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const acpScript = `#!/bin/sh
set -eu
[ "$1" = acp ] && [ "$2" = --stdio ] || exit 1
if [ -e context/.agents/plugins/project-hub ]; then
 echo 'stale project-hub plugin at ACP startup' >&2
 exit 1
fi
if [ -e context/AGENTS.md ]; then
 echo 'stale AGENTS.md at ACP startup' >&2
 exit 1
fi
read_frame() {
 IFS= read -r line
 printf '%s\n' "$line" > "$1"
}
update() {
 printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sample","update":%s}}\n' "$1"
}
text() {
 update "{\"sessionUpdate\":\"agent_message_chunk\",\"messageId\":\"$1\",\"content\":{\"type\":\"text\",\"text\":\"$2\"}}"
}
finish() {
 printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$1"
}
read_frame init
echo '{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"sessionCapabilities":{"resume":{}},"_meta":{"antigravity":{"systemPrompt":{"append":true}}}}}}'
read_frame session
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sample","models":{"availableModels":[{"modelId":"sample-low"},{"modelId":"sample-high"}]}}}'
`

func fakeAgyACP(t *testing.T, req model.TurnRequest, script string) agyDriver {
	t.Helper()
	bin := filepath.Join(req.Workdir, "fixture")
	writeFixture(t, bin, acpScript+script+"\n", 0700)
	d, err := NewRegistry(&config.Config{AgyBin: bin}).Get("agy")
	if err != nil {
		t.Fatal(err)
	}
	return d.(agyDriver)
}

func acpFrame(t *testing.T, req model.TurnRequest, file string) object {
	t.Helper()
	var frame object
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, file))), &frame); err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestAgyACPModelRequiresPrefix(t *testing.T) {
	models := object{"availableModels": []any{object{"modelId": "high"}, object{"modelId": "sample-low"}}}
	if got := agyACPModel(models, "sample", ""); got != "sample-low" {
		t.Fatal(got)
	}
}

func TestAgyACPEmptyThreadID(t *testing.T) {
	req := fixtureRequest(t)
	req.ThreadID = ""
	d := fakeAgyACP(t, req, "read_frame prompt\nfinish 10")
	var started bool
	err := d.RunTurn(t.Context(), req, func(e model.DriverEvent) {
		if e.Type == "session_id" {
			started = true
			if _, ok := agyActive.Load(agyKey{d.cliDriver, ""}); ok {
				t.Error("registered a steer target without a thread ID")
			}
		}
	})
	if err != nil || !started {
		t.Fatalf("started=%v err=%v", started, err)
	}
}

func TestAgyACPRemovesStaleCLIFilesBeforeStart(t *testing.T) {
	req := fixtureRequest(t)
	req.RemoteSessionID = "sample"
	req.ExtraDirs = []string{req.CtxDir}
	plugins := filepath.Join(req.CtxDir, ".agents", "plugins")
	plugin := filepath.Join(plugins, "project-hub")
	if err := os.MkdirAll(plugin, 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(plugin, "plugin.json"), `{"name":"project-hub"}`, 0600)
	for _, name := range []string{"mcp.json", "mcp_config.json"} {
		writeFixture(t, filepath.Join(plugin, name), `{"mcpServers":{"project_hub":{"command":"stale"}}}`, 0600)
	}
	other := filepath.Join(plugins, "keep")
	writeFixture(t, other, "unrelated", 0600)

	writeFixture(t, filepath.Join(req.CtxDir, "AGENTS.md"), "stale instructions", 0600)

	// The fake checks both CLI paths before reading the initialize frame.
	d := fakeAgyACP(t, req, "read_frame prompt\nfinish 10")
	events := runTurn(t, d, req)
	if !slices.Contains(eventTypes(events), "done") || acpFrame(t, req, "session")["method"] != "session/resume" {
		t.Fatal(events)
	}
	if readFixture(t, other) != "unrelated" {
		t.Fatal("modified unrelated plugin data")
	}
}

func TestAgyACPSession(t *testing.T) {
	for _, method := range []string{"session/new", "session/resume"} {
		t.Run(method, func(t *testing.T) {
			req := fixtureRequest(t)
			if method == "session/resume" {
				req.RemoteSessionID = "sample"
				req.Role = "worker"
			}
			req.Model, req.Effort = "sample", "high"
			extra := t.TempDir()
			req.ExtraDirs = []string{req.Workdir, extra, filepath.Join(extra, "missing")}
			path := filepath.Join(extra, "image")
			raw := testPNG(t, 16, 16)
			writeFixture(t, path, string(raw), 0600)
			req.Attachments = []model.Attachment{{FilePath: path, IsImage: true, MimeType: "image/png"}}
			d := fakeAgyACP(t, req, `
read_frame model
echo '{"jsonrpc":"2.0","id":3,"result":{}}'
read_frame prompt
update '{"sessionUpdate":"agent_thought_chunk","messageId":"a","content":{"type":"text","text":"consider"}}'
text a hello
finish 10
`)
			events := runTurn(t, d, req)
			if !slices.Equal(eventTypes(events), []string{"session_id", "work_trace", "text_delta", "done"}) || events[0].Data["session_id"] != "sample" || events[3].Data["response"] != "hello" {
				t.Fatal(events)
			}
			session := acpFrame(t, req, "session")
			p := asObject(session["params"])
			if session["method"] != method || asString(p["sessionId"]) != req.RemoteSessionID || p["cwd"] != req.Workdir || !slices.Equal(asArray(p["additionalDirectories"]), []any{extra}) {
				t.Fatal("wrong session parameters")
			}
			if asObject(asObject(asObject(p["_meta"])["antigravity"])["systemPrompt"])["append"] != req.SystemContext {
				t.Fatal("system prompt missing")
			}
			server := asObject(asArray(p["mcpServers"])[0])
			env := map[string]string{}
			for _, v := range asArray(server["env"]) {
				opt := asObject(v)
				env[asString(opt["name"])] = asString(opt["value"])
			}
			if server["name"] != "project_hub" || server["command"] != req.MCPBridgeCmd[0] || env["TERRACE_MCP_TOKEN"] != req.MCPToken || env["TERRACE_HUB_SOCK"] != req.HubSock || env["TERRACE_THREAD_ROLE"] != req.Role {
				t.Fatal("bridge mismatch")
			}
			if asObject(acpFrame(t, req, "model")["params"])["modelId"] != "sample-high" {
				t.Fatal("wrong model")
			}
			blocks := asArray(asObject(acpFrame(t, req, "prompt")["params"])["prompt"])
			if len(blocks) != 2 || asObject(blocks[0])["text"] != req.Instruction() || asObject(blocks[1])["data"] != base64.StdEncoding.EncodeToString(raw) || asObject(blocks[1])["mimeType"] != "image/png" {
				t.Fatal(blocks)
			}
		})
	}
}

// Synchronize with the actual stream. The server cannot proceed past a
// read_frame until the driver writes a concurrent prompt on this pipe.
func runACPSteers(t *testing.T, script string, count int, stop bool) ([]model.DriverEvent, bool, error) {
	t.Helper()
	req := fixtureRequest(t)
	d := fakeAgyACP(t, req, "read_frame prompt\n"+script)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var events []model.DriverEvent
	ready := make(chan struct{}, count)
	finished := make(chan error, 1)
	watch := watchSteerMark()
	go func() {
		finished <- d.RunTurn(ctx, req, func(e model.DriverEvent) {
			events = append(events, e)
			if count == 1 {
				watch.observe(e)
			}
			if e.Type == "tool_start" || e.Data["delta"] == "start" {
				ready <- struct{}{}
			}
			if stop && e.Data["delta"] == "cancel" {
				cancel()
			}
		})
	}()
	var ok bool
	var err error
	for i := 0; i < count; i++ {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case runErr := <-finished:
			t.Fatalf("exited before steer: %v %v", runErr, events)
		}
		ok, err = d.SteerActiveTurn(ctx, req.ThreadID, "pivot")
		if ok && count == 1 {
			watch.returned(t)
		}
		if !ok && count > 1 {
			t.Fatal(err)
		}
	}
	if runErr := <-finished; runErr != nil && !(stop && errors.Is(runErr, context.Canceled)) {
		t.Fatal(runErr)
	}
	for _, name := range []string{"steer", "again"}[:count] {
		f := acpFrame(t, req, name)
		p := asObject(f["params"])
		if f["method"] != "session/prompt" || p["sessionId"] != "sample" || asObject(asArray(p["prompt"])[0])["text"] != "pivot" {
			t.Fatal(f)
		}
	}
	if stop && acpFrame(t, req, "stop")["method"] != "session/cancel" {
		t.Fatal("stop was not forwarded")
	}
	return events, ok, err
}

func TestAgyACPReplyWaves(t *testing.T) {
	const terminalOnly = `update '{"sessionUpdate":"tool_call","toolCallId":"t","status":"completed"}'
`
	const delayed = `update '{"sessionUpdate":"tool_call","toolCallId":"background","status":"in_progress"}'
text a first
update '{"sessionUpdate":"tool_call_update","toolCallId":"background","status":"completed"}'
`
	const think = `update '{"sessionUpdate":"agent_thought_chunk","content":{"text":"consider"}}'
`
	const tool = `update '{"sessionUpdate":"tool_call","toolCallId":"t","name":"inspect","status":"in_progress"}'
update '{"sessionUpdate":"tool_call_update","toolCallId":"t","status":"completed"}'
`
	for _, tc := range []struct {
		name, steps, reply, commentary string
	}{
		{"wakeup", "text a first\n" + think + tool + "text b second\n", "first\n\nsecond", ""},
		{"delayed completion before next tool", delayed + tool + "text b second\n", "first\n\nsecond", ""},
		{"terminal only", "text a checking\n" + terminalOnly + "text b answer\n", "answer", "checking"},
		{"pre-tool", "text a checking\n" + tool + "text b answer\n", "answer", "checking"},
		{"mixed", "text a first\n" + think + "text b checking\n" + tool + "text c second\n", "first\n\nsecond", "checking"},
		{"silent wakeup", "text a first\n" + think + "text b checking\n" + tool, "first", "checking"},
		{"new message", "text a first\ntext b sec\ntext b ond\n", "first\n\nsecond", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			d := fakeAgyACP(t, req, "read_frame prompt\n"+think+tc.steps+"finish 10")
			events := runTurn(t, d, req)
			var visible, commentary string
			for _, e := range events {
				switch e.Type {
				case "text_delta":
					visible += asString(e.Data["delta"])
				case "text_replace":
					visible = asString(e.Data["text"])
					if tc.reply != "answer" && visible != "first" {
						t.Fatalf("lost first reply during wakeup: %v", events)
					}
				case "work_trace":
					if e.Data["kind"] == "commentary" {
						commentary += asString(e.Data["text"])
					}
				}
			}
			if visible != tc.reply || eventData(t, events, "done")["response"] != tc.reply || commentary != tc.commentary {
				t.Fatal(events)
			}
		})
	}
}

func TestAgyACPSettledReplySteer(t *testing.T) {
	events, ok, err := runACPSteers(t, `
text a first
update '{"sessionUpdate":"agent_thought_chunk","messageId":"b","content":{"text":"start"}}'
read_frame steer
finish 10
text c pivot
finish 11
`, 1, false)
	want := []string{"session_id", "text_delta", "work_trace", SteerAcceptedEvent, "text_delta", "done"}
	if !ok || err != nil || !slices.Equal(eventTypes(events), want) || events[1].Data["delta"] != "first" ||
		events[4].Data["delta"] != "pivot" || events[5].Data["response"] != "pivot" {
		t.Fatal(ok, err, events)
	}
}

func TestAgyACPToolSteer(t *testing.T) {
	events, ok, err := runACPSteers(t, `
update '{"sessionUpdate":"tool_call","toolCallId":"old","status":"in_progress","name":"inspect","rawInput":{"path":"sample"}}'
read_frame steer
finish 10
update '{"sessionUpdate":"tool_call_update","toolCallId":"old","status":"completed","rawOutput":"complete"}'
text b pivot
finish 11
`, 1, false)
	if !ok || err != nil || !slices.Equal(eventTypes(events), []string{"session_id", "tool_start", "tool_done", SteerAcceptedEvent, "text_delta", "done"}) || events[2].Data["output"] != "complete" || events[2].Data["id"] != "old" || events[5].Data["response"] != "pivot" {
		t.Fatal(ok, err, events)
	}
}

func TestAgyACPParallelToolSteer(t *testing.T) {
	events, ok, err := runACPSteers(t, `
update '{"sessionUpdate":"tool_call","toolCallId":"t1","status":"in_progress"}'
read_frame steer
update '{"sessionUpdate":"tool_call","toolCallId":"t2","status":"in_progress"}'
finish 10
update '{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed"}'
text b pivot
update '{"sessionUpdate":"tool_call_update","toolCallId":"t2","status":"completed"}'
finish 11
`, 1, false)
	want := []string{"session_id", "tool_start", "tool_start", "tool_done", "tool_done", SteerAcceptedEvent, "text_delta", "done"}
	if !ok || err != nil || !slices.Equal(eventTypes(events), want) ||
		events[2].Data["id"] != "t2" || events[4].Data["id"] != "t2" || events[6].Data["delta"] != "pivot" {
		t.Fatal(ok, err, events)
	}
}

func TestAgyACPSteerDuringAnonymousThought(t *testing.T) {
	events, ok, err := runACPSteers(t, `
update '{"sessionUpdate":"agent_thought_chunk","content":{"text":"start"}}'
read_frame steer
finish 10
update '{"sessionUpdate":"agent_thought_chunk","content":{"text":"tail"}}'
text b pivot
finish 11
`, 1, false)
	want := []string{"session_id", "work_trace", "work_trace", SteerAcceptedEvent, "text_delta", "done"}
	if !ok || err != nil || !slices.Equal(eventTypes(events), want) ||
		events[1].Data["id"] != events[2].Data["id"] || events[2].Data["delta"] != "tail" || events[4].Data["delta"] != "pivot" {
		t.Fatal(ok, err, events)
	}
}

func TestAgyACPTextSteerAndUsage(t *testing.T) {
	for _, id := range []string{"new", "old"} {
		t.Run(id, func(t *testing.T) {
			events, ok, err := runACPSteers(t, `
text old start
read_frame steer
finish 10
text old tail
update '{"sessionUpdate":"usage_update","used":15,"size":1000,"_meta":{"antigravity":{"turnUsage":{"inputTokens":12,"outputTokens":3}}}}'
text `+id+` pivot
update '{"sessionUpdate":"usage_update","used":21,"size":1000,"_meta":{"antigravity":{"turnUsage":{"inputTokens":20,"outputTokens":7}}}}'
echo '{"jsonrpc":"2.0","id":11,"result":{"stopReason":"end_turn","usage":{"inputTokens":20,"outputTokens":7,"thoughtTokens":3,"cachedReadTokens":9}}}'
`, 1, false)
			if !ok || err != nil || !slices.Equal(eventTypes(events), []string{"session_id", "text_delta", "text_delta", SteerAcceptedEvent, "text_delta", "usage", "done"}) || events[2].Data["delta"] != "tail" || events[6].Data["response"] != "pivot" {
				t.Fatal(ok, err, events)
			}
			u := events[5].Data
			if u["usage_scope"] != "turn" || u["input_tokens"] != 20 || u["output_tokens"] != 7 || u["thinking_tokens"] != 3 || u["cache_read_tokens"] != 9 || u["context_tokens"] != 21 || u["context_window"] != 1000 {
				t.Fatal(u)
			}
		})
	}
}

func TestAgyACPSequentialSteers(t *testing.T) {
	events, ok, err := runACPSteers(t, `
text a start
read_frame steer
echo '{"id":10,"result":{"stopReason":"end_turn","usage":{"inputTokens":12}}}'
text a tail
text b start
read_frame again
finish 11
update '{"sessionUpdate":"agent_thought_chunk","messageId":"c","content":{"text":"next"}}'
text c answer
echo '{"id":12,"result":{"stopReason":"end_turn","usage":{"inputTokens":18}}}'
`, 2, false)
	if !ok || err != nil || !slices.Equal(eventTypes(events), []string{"session_id", "text_delta", "text_delta", SteerAcceptedEvent, "text_delta", SteerAcceptedEvent, "work_trace", "text_delta", "usage", "done"}) || events[8].Data["input_tokens"] != 30 || events[9].Data["response"] != "answer" {
		t.Fatal(ok, err, events)
	}
}

func TestAgyACPSteerDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, script      string
		unknown, stop, ok bool
	}{
		{"disconnect", "exit 1", true, false, false},
		{"cancel", "text a cancel\nread_frame stop", true, true, false},
		{"rejected", `echo '{"id":11,"error":{"code":-1,"message":"rejected"}}'`, false, false, false},
		{"empty", "finish 10\nfinish 11", false, false, true},
		{"superseded cancelled", `echo '{"id":10,"result":{"stopReason":"cancelled"}}'
text b pivot
finish 11`, false, false, true},
		{"current cancelled", `echo '{"id":11,"result":{"stopReason":"cancelled"}}'`, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, ok, err := runACPSteers(t, "text a start\nread_frame steer\n"+tc.script, 1, tc.stop)
			if ok != tc.ok || (err == nil) != tc.ok || errors.Is(err, model.ErrSteerDeliveryUnknown) != tc.unknown || slices.Contains(eventTypes(events), SteerAcceptedEvent) != ok {
				t.Fatal(ok, err, events)
			}
			if !ok && !tc.stop && !slices.Contains(eventTypes(events), "error") {
				t.Fatal(events)
			}
		})
	}
}

func TestAgyACPPermission(t *testing.T) {
	req := fixtureRequest(t)
	d := fakeAgyACP(t, req, `
read_frame prompt
echo '{"id":"x","method":"session/request_permission","params":{"sessionId":"sample","toolCall":{"name":"call_mcp_tool","rawInput":{"ServerName":"project_hub"}},"options":[{"optionId":"yes","kind":"allow_once"}]}}'
read_frame grant
echo '{"id":"y","method":"session/request_permission","params":{"sessionId":"sample","toolCall":{"name":"run_command"},"options":[{"optionId":"yes","kind":"allow_once"},{"optionId":"no","kind":"reject_once"}]}}'
read_frame deny
text 1 "I can still answer."
finish 10
`)
	runTurn(t, d, req)
	for file, want := range map[string]string{"grant": "yes", "deny": "no"} {
		f := acpFrame(t, req, file)
		if asObject(asObject(f["result"])["outcome"])["optionId"] != want {
			t.Fatal(f)
		}
	}
}

func TestAgyACPRestrictedPaths(t *testing.T) {
	for _, mode := range []string{"chat", "compact", "readOnly"} {
		t.Run(mode, func(t *testing.T) {
			req := fixtureRequest(t)
			req.Compact, req.ReadOnly = mode == "compact", mode == "readOnly"
			if mode == "chat" {
				req.Role = "chat"
			}
			d := fakeAgyACP(t, req, "")
			writeFixture(t, d.bin, `#!/bin/sh
echo "$@" >> calls
cat >/dev/null
echo '{"event":"result","result":{"response":"ok"}}'
`, 0700)
			runTurn(t, d, req)
			args := readFixture(t, filepath.Join(req.Workdir, "calls"))
			if strings.Contains(args, "acp") || !strings.Contains(args, "-p") || !strings.Contains(args, "--mode plan") {
				t.Fatal(args)
			}
			if ok, err := d.SteerActiveTurn(t.Context(), req.ThreadID, "x"); ok || err != nil {
				t.Fatal(ok, err)
			}
		})
	}
}

func TestAgyACPKnownModelRetry(t *testing.T) {
	req := fixtureRequest(t)
	req.Model, req.AgyCatalogModel, req.MCPBridgeCmd = "sample-high", "sample-high", nil
	d := fakeAgyACP(t, req, `
read_frame model
if [ ! -f attempted ]; then
 touch attempted
 echo '{"id":3,"error":{"message":"invalid model selection: sample is not recognized as a known model"}}'
 exit 1
fi
echo '{"id":3,"result":{}}'
read_frame prompt
text a recovered
finish 10
`)
	d.retryWait = func(context.Context) error { return nil }
	events := runTurn(t, d, req)
	if !slices.Equal(eventTypes(events), []string{"session_id", "text_delta", "done"}) || events[2].Data["response"] != "recovered" {
		t.Fatal(events)
	}
}

func TestAgyACPClosedStdoutBoundsExit(t *testing.T) {
	req := fixtureRequest(t)
	d := fakeAgyACP(t, req, `
read_frame prompt
exec >/dev/null
exec sleep 30
`)
	events := runTurn(t, d, req)
	if !slices.Contains(eventTypes(events), "error") {
		t.Fatal(events)
	}
}

const acpMediaError = `{"code":-32602,"message":"Invalid prompt: prompt[5]: total inline media exceeds 30MB limit"}`

func TestAgyACPMediaRetry(t *testing.T) {
	req := fixtureRequest(t)
	att := testAttachment(t, "sample.png", "image/png", testPNG(t, 8, 8))
	req.Attachments = []model.Attachment{att, att, testAttachment(t, "broken.jpg", "image/jpeg", nil)}
	d := fakeAgyACP(t, req, `
read_frame prompt
echo '{"jsonrpc":"2.0","id":10,"error":`+acpMediaError+`}'
read_frame retry
text a recovered
finish 11
`)
	events := runTurn(t, d, req)
	if !slices.Equal(eventTypes(events), []string{"session_id", "text_delta", "done"}) || events[2].Data["response"] != "recovered" {
		t.Fatal(events)
	}
	first, second := acpFrame(t, req, "prompt"), acpFrame(t, req, "retry")
	for i, frame := range []object{first, second} {
		if tokens(frame["id"]) != 10+i || frame["method"] != "session/prompt" || asObject(frame["params"])["sessionId"] != "sample" {
			t.Fatal(frame)
		}
	}
	before := asArray(asObject(first["params"])["prompt"])
	after := asArray(asObject(second["params"])["prompt"])
	if len(before) != 3 || asObject(before[1])["type"] != "image" || asObject(before[2])["type"] != "image" || len(after) != 1 || asObject(after[0])["type"] != "text" {
		t.Fatal(before, after)
	}
	original := asString(asObject(before[0])["text"])
	retry := asString(asObject(after[0])["text"])
	if !strings.HasPrefix(original, req.Instruction()) || !strings.Contains(original, "broken.jpg") || !strings.HasPrefix(retry, original) || !strings.Contains(retry, "Inline images omitted") {
		t.Fatal(original, retry)
	}
}

func TestAgyACPMediaRetryBlocked(t *testing.T) {
	for _, tc := range []struct{ name, progress string }{
		{"running", `update '{"sessionUpdate":"tool_call","toolCallId":"one","status":"in_progress"}'`},
		{"completed", `update '{"sessionUpdate":"tool_call","toolCallId":"one"}'
update '{"sessionUpdate":"tool_call_update","toolCallId":"one","status":"completed"}'`},
		{"update only", `update '{"sessionUpdate":"tool_call_update","toolCallId":"one","status":"failed"}'`},
		{"missing tool ID", `update '{"sessionUpdate":"tool_call"}'`},
		{"permission", `echo '{"id":99,"method":"session/request_permission","params":{"sessionId":"sample","toolCall":{}}}'
read_frame permission`},
		{"text", "text a started"},
		{"thought", `update '{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"started"}}'`},
		{"no image", ""},
		{"already retried", ""},
		{"rate limit", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			if tc.name != "no image" {
				req.Attachments = []model.Attachment{testAttachment(t, "sample.png", "image/png", testPNG(t, 8, 8))}
			}
			rejection := acpMediaError
			want := "total inline media exceeds"
			if tc.name == "rate limit" {
				want = "media rate limit reached"
				rejection = `{"message":"media rate limit reached"}`
			}
			script := "read_frame prompt\n" + tc.progress + "\n" + `echo '{"id":10,"error":` + rejection + `}'`
			if tc.name == "already retried" {
				script += `
read_frame retry
echo '{"id":11,"error":` + rejection + `}'`
			}
			d := fakeAgyACP(t, req, script+`
if IFS= read -r line; then
 echo unexpected > extra
fi
`)
			events := runTurn(t, d, req)
			if !strings.Contains(asString(eventData(t, events, "error")["error"]), want) || slices.Contains(eventTypes(events), "done") {
				t.Fatal(events)
			}
			if _, err := os.Stat(filepath.Join(req.Workdir, "extra")); !os.IsNotExist(err) {
				t.Fatal("unexpected replay")
			}
			if tc.name == "already retried" && tokens(acpFrame(t, req, "retry")["id"]) != 11 {
				t.Fatal("missing first retry")
			}
		})
	}
}

func TestAgyACPRejectionsPerSteer(t *testing.T) {
	a := &agyACP{pending: &agyCorrection{answer: make(chan error, 1)}}
	a.emit = func(model.DriverEvent) {}
	for _, name := range []string{"one", "one", "two", "three", "four", "five", "six"} {
		a.recordRejection(name)
	}
	if a.rejectedCount != 7 || !slices.Equal(a.rejectedTools, []string{"one", "two", "three", "four", "five"}) {
		t.Fatal(a.rejectedCount, a.rejectedTools)
	}
	a.accept()
	if a.rejectedCount != 0 || len(a.rejectedTools) != 0 {
		t.Fatal(a.rejectedCount, a.rejectedTools)
	}
}

func TestAgyACPRestrictedEmptyReply(t *testing.T) {
	for _, deny := range []bool{true, false} {
		req := fixtureRequest(t)
		script := "read_frame prompt\n"
		if deny {
			script += `echo '{"id":"y","method":"session/request_permission","params":{"sessionId":"sample","toolCall":{"name":"run_command"},"options":[{"optionId":"no","kind":"reject_once"}]}}'
read_frame deny
`
		}
		d := fakeAgyACP(t, req, script+"text 1 '  '\nfinish 10")
		err := d.RunTurn(t.Context(), req, func(model.DriverEvent) {})
		if deny && (err == nil || !strings.Contains(err.Error(), "restricted mode") || !strings.Contains(err.Error(), "run_command")) || !deny && err != nil {
			t.Fatal(deny, err)
		}
	}
}
