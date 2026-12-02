package driver

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestNativePlanSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []string
		want   [][]model.PlanStep
	}{
		{"codex app-server plan", []string{
			`{"method":"turn/plan/updated","params":{"plan":[{"step":"Read","status":"inProgress"},{"step":"Build","status":"pending"}]}}`,
			`{"method":"turn/plan/updated","params":{"plan":[{"step":"Read","status":"completed"},{"step":"Build","status":"inProgress"}]}}`,
			`{"method":"turn/plan/updated","params":{"plan":[{"step":"Read","status":"completed"},{"step":"Build","status":"completed"}]}}`,
		}, [][]model.PlanStep{
			{{ID: nativePlanID("Read", 1), Title: "Read", Status: "in_progress"}, {ID: nativePlanID("Build", 1), Title: "Build", Status: "pending"}},
			{{ID: nativePlanID("Read", 1), Title: "Read", Status: "done"}, {ID: nativePlanID("Build", 1), Title: "Build", Status: "in_progress"}},
			{{ID: nativePlanID("Read", 1), Title: "Read", Status: "done"}, {ID: nativePlanID("Build", 1), Title: "Build", Status: "done"}},
		}},
		{"codex explicit plan", []string{
			`{"method":"turn/plan/updated","params":{"plan":[{"step":"Read","status":"pending"},{"step":"Build","status":"inProgress"}]}}`,
			`{"method":"turn/plan/updated","params":{"plan":[{"step":"Read","status":"completed"},{"step":"Build","status":"inProgress"}]}}`,
		}, [][]model.PlanStep{
			{{ID: nativePlanID("Read", 1), Title: "Read", Status: "pending"}, {ID: nativePlanID("Build", 1), Title: "Build", Status: "in_progress"}},
			{{ID: nativePlanID("Read", 1), Title: "Read", Status: "done"}, {ID: nativePlanID("Build", 1), Title: "Build", Status: "in_progress"}},
		}},
		{"claude TodoWrite", []string{
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","id":"accepted","input":{"todos":[{"content":"Read","status":"completed"},{"content":"Write","status":"in_progress"},{"content":"Check","status":"in_progress"}]}}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"accepted"}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","id":"failed","input":{"todos":[]}}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"failed","is_error":true}]}}`,
		}, [][]model.PlanStep{{
			{ID: nativePlanID("Read", 1), Title: "Read", Status: "done"}, {ID: nativePlanID("Write", 1), Title: "Write", Status: "in_progress"},
			{ID: nativePlanID("Check", 1), Title: "Check", Status: "pending"},
		}}},
		{"pi todo extension", []string{
			`{"type":"tool_execution_start","toolCallId":"todo-1","toolName":"todo","args":{"action":"list"}}`,
			`{"type":"tool_execution_end","toolCallId":"todo-1","toolName":"todo","result":{"details":{"action":"list","todos":[{"id":7,"text":"Read","done":true},{"id":9,"text":"Write","done":false}]}}}`,
			`{"type":"tool_execution_end","toolCallId":"todo-2","toolName":"todo","result":{"details":{"todos":[],"error":"failed"}}}`,
			`{"type":"tool_execution_end","toolCallId":"todo-3","toolName":"todo","result":{"details":{"todos":[]}}}`,
		}, [][]model.PlanStep{
			{{ID: "pi-7", Title: "Read", Status: "done"}, {ID: "pi-9", Title: "Write", Status: "in_progress"}},
			{},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var plans [][]model.PlanStep
			stream := turnStream{emit: func(event model.DriverEvent) {
				if event.Type == "plan" {
					plans = append(plans, event.Data["steps"].([]model.PlanStep))
				}
			}}
			var consume func(object)
			switch {
			case strings.HasPrefix(tc.name, "codex"):
				consume = (&codexStream{turnStream: stream}).consume
			case strings.HasPrefix(tc.name, "claude"):
				consume = (&claudeStream{turnStream: stream}).consume
			default:
				consume = (&piStream{turnStream: stream}).consume
			}
			for _, line := range tc.events {
				var event object
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				consume(event)
			}
			if !slices.EqualFunc(plans, tc.want, slices.Equal[[]model.PlanStep]) {
				t.Fatalf("plans = %+v, want %+v", plans, tc.want)
			}
		})
	}
}

func TestNativePlanPreservesIdentityAndRejectsOversize(t *testing.T) {
	var events []model.DriverEvent
	s := turnStream{emit: func(event model.DriverEvent) { events = append(events, event) }}
	a := object{"text": "A", "completed": true}
	b := object{"text": "B", "completed": false}
	s.planSnapshot([]any{a, b, b}, "text", "completed")
	s.planSnapshot([]any{b, a, b}, "text", "completed")
	first := events[0].Data["steps"].([]model.PlanStep)
	reordered := events[1].Data["steps"].([]model.PlanStep)
	if first[0].ID != reordered[1].ID || first[1].ID != reordered[0].ID ||
		first[2].ID != reordered[2].ID || first[1].ID == first[2].ID {
		t.Fatalf("reorder or duplicate changed step identity: %+v -> %+v", first, reordered)
	}
	oversized := make([]any, 0, model.MaxPlanSteps+1)
	for range model.MaxPlanSteps {
		oversized = append(oversized, a)
	}
	oversized = append(oversized, b)
	s.planSnapshot(oversized, "text", "completed")
	if len(events) != 3 || events[2].Data["error"] == nil || events[2].Data["steps"] != nil {
		t.Fatalf("oversized plan yielded a snapshot: %+v", events[2:])
	}
}
