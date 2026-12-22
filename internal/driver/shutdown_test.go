package driver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// Exercise the protocol frames and stdin EOF through the real driver. A final
// message can be visible before the driver has a terminal result.
func TestRPCShutdownOutcome(t *testing.T) {
	const codexReply = `{"method":"item/completed","params":{"item":{"type":"agentMessage","id":"m1","phase":"final_answer","text":"Report."}}}
{"method":"thread/tokenUsage/updated","params":{"turnId":"turn-1","tokenUsage":{"total":{"inputTokens":17,"outputTokens":4}}}}
`
	const piReply = `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Report."}],"stopReason":"stop","usage":{"input":17,"output":4}}}
`
	const codexDone = `{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"completed"}}}`
	const codexError = `{"method":"error","params":{"turnId":"turn-1","willRetry":false,"error":{"message":"request failed"}}}`
	const foreignError = `{"method":"error","params":{"turnId":"other","willRetry":false,"error":{"message":"foreign error"}}}`
	const piDone = `{"type":"agent_settled","aborted":false}`
	const linger = `if IFS= read -r extra; then exit 2; fi
sleep 60 &
child=$!
echo "$child" > child.pid
trap 'wait "$child" || :; exit 0' TERM
wait "$child"`
	for _, tc := range []struct {
		driver, name, events, after, wantError string
	}{
		{"codex", "completed then lingered", codexReply + codexDone, linger, ""},
		{"pi", "completed then lingered", piReply + piDone, linger, ""},
		{"codex", "non-retry error then completed", codexReply + codexError + "\n" + codexDone, "exit 0", ""},
		{"codex", "non-retry error then completed and lingered", codexReply + codexError + "\n" + codexDone, linger, ""},
		{"codex", "non-retry error after completion", codexReply + codexDone + "\n" + codexError, linger, "request failed"},
		{"codex", "foreign turn error after completion", codexReply + codexDone + "\n" + foreignError, "exit 0", ""},
		{"pi", "retried model error", `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"retryable"}}
` + piReply + piDone, "exit 0", ""},
		{"codex", "failed then lingered", codexReply + `{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"failed","error":{"message":"provider unavailable"}}}}`, linger, "provider unavailable"},
		{"pi", "aborted then lingered", piReply + `{"type":"agent_settled","aborted":true}`, linger, "Pi aborted the turn"},
		{"codex", "incomplete", codexReply, "exit 0", "Codex app-server exited before completing the turn"},
		{"pi", "incomplete", piReply, "exit 0", "Pi exited before completing the RPC turn"},
		{"codex", "nonzero exit", codexReply + codexDone, "echo 'CLI crashed' >&2; exit 5", "CLI crashed"},
		{"pi", "nonzero exit", piReply + piDone, "echo 'CLI crashed' >&2; exit 5", "CLI crashed"},
	} {
		t.Run(tc.driver+"/"+tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), tc.events+"\n", 0600)
			handshake := piReadPrompt
			if tc.driver == "codex" {
				handshake = codexAppServerHandshake("cdx-shutdown", "turn-1")
			}
			drv := mockCLI(t, req, tc.driver, handshake+"cat events.jsonl\n"+tc.after)
			events := runTurn(t, drv, req)
			if tc.after == linger {
				pid, err := strconv.Atoi(strings.TrimSpace(readFixture(t, filepath.Join(req.Workdir, "child.pid"))))
				if err != nil || pid < 2 || processRunning(pid) {
					t.Fatalf("expected terminated descendant after EOF, pid=%d err=%v", pid, err)
				}
			}
			usage := eventData(t, events, "usage")
			if usage["input_tokens"] != 17 || usage["output_tokens"] != 4 {
				t.Fatalf("usage = %+v", usage)
			}
			if tc.wantError != "" {
				if got := eventData(t, events, "error")["error"]; got != tc.wantError || slices.Contains(eventTypes(events), "done") {
					t.Fatalf("want error %q, events = %+v", tc.wantError, events)
				}
				return
			}
			if got := eventData(t, events, "done")["response"]; got != "Report." || slices.Contains(eventTypes(events), "error") {
				t.Fatalf("want completed report, events = %+v", events)
			}
		})
	}
}

func TestPiRejectedStateSurvivesShutdown(t *testing.T) {
	req := fixtureRequest(t)
	// get_state and prompt were already written together. Later output from
	// the prompt must preserve the state request's failure.
	drv := mockCLI(t, req, "pi", piReadCommands+`
cat <<'JSON'
{"type":"response","id":"state","success":false,"error":"session unavailable"}
{"type":"response","id":"prompt","success":true,"data":{"disposition":"started"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Report."}]}}
{"type":"agent_settled","aborted":false}
JSON
if IFS= read -r extra; then exit 2; fi
exec sleep 60
`)
	events := runTurn(t, drv, req)
	if got := eventData(t, events, "error")["error"]; got != "session unavailable" || slices.Contains(eventTypes(events), "done") {
		t.Fatalf("want rejected state, events = %+v", events)
	}
}

func TestRPCUserCancelAfterCompletion(t *testing.T) {
	for _, tc := range []struct{ driver, script string }{
		{"codex", codexAppServerHandshake("cdx-shutdown", "turn-1") + `
printf '%s\n' '{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"completed"}}}'`},
		{"pi", piReadPrompt + `
printf '%s\n' '{"type":"agent_settled","aborted":false}'`},
	} {
		t.Run(tc.driver, func(t *testing.T) {
			req := fixtureRequest(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			drv := mockCLI(t, req, tc.driver, tc.script+`
if IFS= read -r extra; then exit 2; fi
touch stdin-closed
exec sleep 60
`)
			var events []model.DriverEvent
			finished := make(chan error, 1)
			go func() {
				finished <- drv.RunTurn(ctx, req, func(ev model.DriverEvent) { events = append(events, ev) })
			}()
			for {
				if _, err := os.Stat(filepath.Join(req.Workdir, "stdin-closed")); err == nil {
					break
				}
				select {
				case err := <-finished:
					t.Fatalf("turn ended before cancellation: %v", err)
				case <-ctx.Done():
					t.Fatal("fixture did not observe stdin EOF")
				case <-time.After(10 * time.Millisecond):
				}
			}
			cancel()
			if err := <-finished; !errors.Is(err, context.Canceled) || slices.Contains(eventTypes(events), "done") {
				t.Fatalf("want cancellation after EOF, got err=%v events=%+v", err, events)
			}
		})
	}
}

func TestAgyTerminalGrace(t *testing.T) {
	const success = `printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"Full response"}}'
printf '%s\n' '{"event":"result","result":{"status":"SUCCESS","response":"Full response","usage":{"input_tokens":17,"output_tokens":4}}}'
`
	const linger = `sleep 30 &
echo $! > child.pid
wait
`
	for _, tc := range []struct {
		name, script    string
		linger, failure bool
	}{
		{"success with inherited pipes", success + linger, true, false},
		{"error with inherited pipes", `echo '{"event":"error","message":"fatal failure"}'
` + linger, true, true},
		{"closed pipes with live process", success + "exec >/dev/null 2>&1\n" + linger, true, false},
		{"normal exit", success, false, false},
		{"quiet before result", "sleep 0.15\n" + success, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			drv := mockCLI(t, req, "agy", tc.script).(agyDriver)
			drv.terminalGrace = 50 * time.Millisecond
			if tc.name == "normal exit" {
				drv.terminalGrace = 10 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var events []model.DriverEvent
			var terminal time.Time
			err := drv.RunTurn(ctx, req, func(e model.DriverEvent) {
				events = append(events, e)
				if e.Type == "done" || e.Type == "error" {
					terminal = time.Now()
				}
			})
			if err != nil || terminal.IsZero() {
				t.Fatalf("terminal event missing or run failed: %v, %v", events, err)
			}
			if tc.linger {
				if time.Since(terminal) < drv.terminalGrace {
					t.Fatal("terminated before grace expired")
				}
				pid, err := strconv.Atoi(strings.TrimSpace(readFixture(t, filepath.Join(req.Workdir, "child.pid"))))
				if err != nil || pid < 2 || processRunning(pid) {
					t.Fatalf("child %d still running or missing: %v", pid, err)
				}
			}
			if tc.failure {
				if !slices.Equal(eventTypes(events), []string{"error"}) || eventData(t, events, "error")["error"] != "fatal failure" {
					t.Fatal(events)
				}
			} else {
				if !slices.Equal(eventTypes(events), []string{"text_delta", "usage", "done"}) || eventData(t, events, "done")["response"] != "Full response" {
					t.Fatal(events)
				}
				usage := eventData(t, events, "usage")
				if usage["input_tokens"] != 17 || usage["output_tokens"] != 4 {
					t.Fatal(usage)
				}
			}
		})
	}
}
