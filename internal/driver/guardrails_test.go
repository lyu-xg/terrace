package driver

import (
	"github.com/lyu-xg/terrace/internal/model"
	"testing"
)

func TestGuardToolOutcomes(t *testing.T) {
	var result any
	stream := turnStream{emit: func(e model.DriverEvent) {
		if e.Type == "tool_done" {
			result = e.Data["outcome"]
		}
	}}
	for _, test := range []struct {
		flag any
		want string
	}{{true, "failure"}, {false, "success"}, {nil, "unknown"}} {
		result = nil
		(&piStream{turnStream: stream}).tool(object{"toolCallId": "a", "isError": test.flag, "type": "tool_execution_end"})
		if result != test.want {
			t.Errorf("pi: %v", result)
		}
		result = nil
		(&claudeStream{turnStream: stream}).consume(object{"type": "user", "message": object{"content": []any{object{"type": "tool_result", "tool_use_id": "a", "content": "failed", "is_error": test.flag}}}})
		if result != test.want {
			t.Errorf("claude: %v", result)
		}
	}
	for status, want := range map[string]string{"failed": "failure", "declined": "declined", "completed": "success", "": "unknown"} {
		if got := codexToolPayload("commandExecution", object{"id": "a", "status": status}, true, "error")["outcome"]; got != want {
			t.Errorf("codex: %v", got)
		}
	}
	for _, test := range []struct {
		index, err any
		want       string
	}{{1, "oops", "failure"}, {1, "", "success"}, {1, nil, "unknown"}, {nil, "oops", "unknown"}} {
		result = nil
		(&agyStream{turnStream: stream}).tool(object{"step_index": test.index, "state": "DONE", "tool_info": object{"error": test.err, "output": "error"}})
		if result != test.want {
			t.Errorf("agy: %v want %v", result, test.want)
		}
	}
}

func TestGuardCodexEmptyError(t *testing.T) {
	for _, empty := range []any{"", object{}} {
		for status, want := range map[string]string{"completed": "success", "failed": "failure", "declined": "declined"} {
			got := codexToolPayload("commandExecution", object{"id": "a", "status": status, "error": empty}, true, "")
			if got["outcome"] != want || status == "completed" && got["error"] != nil {
				t.Fatal(got)
			}
		}
	}
}
