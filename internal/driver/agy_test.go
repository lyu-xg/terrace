package driver

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyCLIReplyWaves(t *testing.T) {
	const start = `{"event":"step_update","step_update":{"step_index":0,"step_type":"tool","state":"ACTIVE"}}
`
	const complete = `{"event":"step_update","step_update":{"step_index":0,"step_type":"tool","state":"DONE"}}
`
	const first = `{"event":"step_update","step_update":{"step_index":1,"step_type":"agent_response","text_delta":"first"}}
`
	const next = `{"event":"step_update","step_update":{"step_index":2,"step_type":"agent_response","text_delta":"second"}}
`
	const wake = `{"event":"step_update","step_update":{"step_index":2,"step_type":"thinking","text":"checking"}}
`
	const snapshot = `{"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","text":"second"}}
`
	const nextTool = `{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","state":"ACTIVE"}}
{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","state":"DONE"}}
`
	const newline = `{"event":"step_update","step_update":{"step_index":1,"step_type":"agent_response","text_delta":"\n"}}
`
	const third = `{"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","text_delta":"third"}}
`
	const code = `{"event":"step_update","step_update":{"step_index":2,"step_type":"agent_response","text_delta":"    code"}}
`
	const both = "first\n\nsecond"
	for _, tc := range []struct {
		name, steps, result, want string
	}{
		{"step rollover", next, "second", both},
		{"full result", next, both, both},
		{"snapshot", wake + snapshot, "", both},
		{"revised result", next, "updated", "first\n\nupdated"},
		{"silent wakeup", wake, "", "first"},
		{"echo after wakeup", wake, "first", "first"},
		{"result only after wakeup", wake, "second", both},
		{"late tool completion", complete + wake + snapshot, "second", both},
		{"single newline", newline + next, "first\nsecond", both},
		{"blank line", newline + next, both, both},
		{"original newline", newline + next, "first\n\n\nsecond", both},
		{"horizontal space", newline + next, "  first\tsecond", both},
		{"indented reply", code, "first\n    code", "first\n\n    code"},
		{"last step only", newline + next, "second", both},
		{"echo with whitespace", newline + wake, " first \r\n", "first"},
		{"partial word", next, "firsthand", "first\n\nfirsthand"},
		{"mixed separators", next + third, "first\nsecond\tthird", both + "\n\nthird"},
		{"partial match", next + third, "first seconds", both + "\n\nfirst seconds"},
		{"delayed completion before next tool", complete + nextTool + third, "third", "first\n\nthird"},
		{"active update", start + newline + first, "", "first\nfirst"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			result, err := json.Marshal(object{"event": "result", "result": object{"response": tc.result}})
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), start+first+tc.steps+string(result), 0600)
			events := runTurn(t, mockCLI(t, req, "agy", recordingCLI), req)
			var visible string
			for _, e := range events {
				switch e.Type {
				case "text_delta":
					visible += asString(e.Data["delta"])
				case "text_replace":
					visible = asString(e.Data["text"])
				case "work_trace":
					if e.Data["kind"] == "commentary" {
						t.Fatalf("unexpected commentary: %v", events)
					}
				}
				if e.Type != "tool_start" && !strings.HasPrefix(visible, "first") {
					t.Fatalf("lost first reply: %v", events)
				}
			}
			if visible != tc.want || eventData(t, events, "done")["response"] != tc.want {
				t.Fatal(events)
			}
		})
	}
}
