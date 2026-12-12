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
{"type":"assistant","is_api_error_message":true,"message":{"content":[{"type":"text","text":"You've hit your session limit"}]}}
{"type":"result","is_error":true,"result":"You've hit your session limit"}`},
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
			if _, ok := usage.TerminalLimit(tc.driver, asString(data["error"]), time.Now()); !ok {
				t.Fatalf("missed limit, events %v", eventTypes(events))
			}
			if (tc.driver == "claude" || tc.driver == "codex") && data["quota_reset"] != time.Unix(1956628800, 0).UTC().Format(time.RFC3339) {
				t.Fatal("lost reset")
			}
		})
	}
}
