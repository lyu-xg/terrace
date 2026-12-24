package model

import (
	"testing"
	"time"
)

func TestGuardProgress(t *testing.T) {
	start := time.Unix(0, 0)
	g := StartGuard(Timing{StallMinutes: 1, WallMinutes: 2, ConsecutiveToolErrors: 2}, "execution", "thread", start)
	text := DriverEvent{"text_delta", map[string]any{"delta": "a"}}
	g = g.Observe(text, 1, start.Add(time.Second))
	g = g.Observe(text, 1, start.Add(time.Minute))
	g = g.Observe(DriverEvent{"text_replace", map[string]any{"text": "a"}}, 2, start.Add(time.Minute))
	for i, k := range []string{"work_wait", "session_id", "agent_group", "usage"} {
		g = g.Observe(DriverEvent{k, nil}, int64(i+3), start.Add(time.Minute))
	}
	if g.Check(start.Add(time.Minute)) != nil || g.Check(start.Add(61*time.Second)).Kind != "stall" {
		t.Fatal(g)
	}
	g = g.Observe(text, 7, start.Add(119*time.Second))
	if g.Check(start.Add(2*time.Minute)).Kind != "wall_timeout" {
		t.Fatal(g)
	}
	for i, id := range []string{"a", "a", "b", "c", "d"} {
		outcome := "failure"
		if id == "b" {
			outcome = "declined"
		}
		g = g.Observe(DriverEvent{"tool_done", map[string]any{"id": id, "outcome": outcome}}, int64(8+i), start.Add(119*time.Second))
		if (g.Check(start.Add(119*time.Second)) != nil) != (id == "d") {
			t.Fatal(g)
		}
	}
}
