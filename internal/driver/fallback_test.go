package driver

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/usage"
)

func TestQuotaTerminalCLI(t *testing.T) {
	for _, tc := range []struct{ driver, script, events string }{
		{"codex", codexRecordingAppServer("thread-q", "turn-q"), `{"method":"turn/completed","params":{"threadId":"thread-q","turn":{"id":"turn-q","status":"failed","error":{"message":"Unavailable","codexErrorInfo":"usageLimitExceeded","resetsAt":1956628800}}}}`},
		{"claude", recordingCLI, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1956628800}}
{"type":"assistant","is_api_error_message":true,"message":{"content":[{"type":"text","text":"Request declined"}]}}
{"type":"result","is_error":true,"result":"Request declined"}`},
		{"agy", recordingCLI, `{"event":"error","error":{"message":"You have exhausted your quota on this model"}}`},
		{"pi", piReadPrompt + "\ncat events.jsonl\n", `{"type":"message_start","message":{"role":"assistant"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"insufficient_quota"}}
{"type":"agent_settled","aborted":false}`},
	} {
		t.Run(tc.driver, func(t *testing.T) {
			req := fixtureRequest(t)
			writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), tc.events+"\n", 0600)
			events := runTurn(t, mockCLI(t, req, tc.driver, tc.script), req)
			data := eventData(t, events, "error")
			reset := time.Unix(1956628800, 0).UTC()
			limit, ok := usage.TerminalEventLimit(tc.driver, data, reset.Add(-time.Hour))
			if !ok {
				t.Fatalf("missed limit, events %v", eventTypes(events))
			}
			if (tc.driver == "claude" || tc.driver == "codex") && (limit.Estimated || !limit.Until.Equal(reset)) {
				t.Fatal("lost reset")
			}
		})
	}
}

func TestClaudeQuotaRejectionSettlement(t *testing.T) {
	const rejected = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}` + "\n"
	for _, tc := range []struct {
		name, frames, terminal string
		exhausted              bool
	}{
		{"no result or reset", rejected, "error", true},
		{"recovered", rejected + `{"type":"result","is_error":false,"result":"Recovered."}`, "done", false},
		{"allowed then unrelated failure", `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}
{"type":"result","is_error":true,"result":"Invalid login"}`, "error", false},
		{"warning only", `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning"}}
{"type":"result","is_error":false,"result":"Done."}`, "done", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), tc.frames+"\n", 0600)
			events := runTurn(t, mockCLI(t, req, "claude", recordingCLI), req)
			data := eventData(t, events, tc.terminal)
			if _, ok := usage.TerminalEventLimit("claude", data, time.Now()); ok != tc.exhausted {
				t.Fatalf("unexpected quota classification %t for %s", ok, tc.name)
			}
		})
	}
}
