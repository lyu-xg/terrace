package model

import (
	"encoding/json"
	"hash/fnv"
	"slices"
	"time"
)

// Timing is captured once per execution, including retries and native steers.
type Timing struct {
	StallMinutes          int `json:"stall_minutes"`
	WallMinutes           int `json:"wall_minutes"`
	ConsecutiveToolErrors int `json:"consecutive_tool_errors"`
}

type GuardTrip struct {
	Kind         string    `json:"kind"`
	Observed     float64   `json:"observed"`
	Limit        float64   `json:"limit"`
	At           time.Time `json:"at"`
	Scope        string    `json:"scope"`
	ScopeID      string    `json:"scope_id"`
	Incident     string    `json:"incident"`
	Acknowledged bool      `json:"acknowledged,omitempty"`
}

type GuardIncident struct {
	GuardTrip
	ProjectID string `json:"project_id"`
	ThreadID  string `json:"thread_id"`
	MessageID string `json:"message_id"`
}

// GuardState contains no prompt or output. Observe returns a new value so a
// failed spool checkpoint can be retried against the original state.
type GuardState struct {
	Timing
	ExecutionID, ThreadID     string
	StartedAt, LastProgressAt time.Time
	LastSequence              int64
	ErrorStreak               int
	Final                     bool
	Text, Trace, Plan         uint64
	Recent                    []uint64   `json:",omitempty"`
	Trip                      *GuardTrip `json:",omitempty"`
}

func StartGuard(p Timing, execution, thread string, now time.Time) GuardState {
	return GuardState{Timing: p, ExecutionID: execution, ThreadID: thread, StartedAt: now, LastProgressAt: now}
}

func fingerprint(v any) uint64 {
	h := fnv.New64a()
	_ = json.NewEncoder(h).Encode(v)
	return h.Sum64()
}

// Rolling fingerprint keeps a replacement comparable to prior text deltas.
func textHash(h uint64, text string) uint64 {
	for i := 0; i < len(text); i++ {
		h = (h ^ uint64(text[i])) * 1099511628211
	}
	return h
}

func (g GuardState) Observe(e DriverEvent, seq int64, at time.Time) GuardState {
	if g.StartedAt.IsZero() || g.Trip != nil || g.Final || seq > 0 && seq <= g.LastSequence {
		return g
	}
	g.LastSequence = seq
	switch e.Type {
	case "done", "error":
		g.Final = true
		return g
	case "text_delta":
		delta, _ := e.Data["delta"].(string)
		if delta == "" {
			return g
		}
		g.Text = textHash(g.Text, delta)
	case "text_replace":
		text, ok := e.Data["text"].(string)
		h := textHash(0, text)
		if !ok || h == g.Text {
			return g
		}
		g.Text = h
	case "plan":
		h := fingerprint(e.Data["steps"])
		if e.Data["steps"] == nil || h == g.Plan {
			return g
		}
		g.Plan = h
	case "work_trace":
		text, _ := e.Data["text"].(string)
		delta, _ := e.Data["delta"].(string)
		if text == "" && delta == "" {
			return g
		}
		h := fingerprint([]any{e.Data["id"], e.Data["kind"], text, delta})
		if h == g.Trace {
			return g
		}
		g.Trace = h
	case "tool_start", "tool_done":
		id, _ := e.Data["id"].(string)
		if id == "" || id == "step_None" || id == "item" || id == "tool" {
			if e.Type == "tool_done" {
				g.ErrorStreak = 0
			}
			return g
		}
		key := fingerprint(id) &^ 1
		if e.Type == "tool_done" {
			key |= 1
		}
		if slices.Contains(g.Recent, key) || slices.Contains(g.Recent, key|1) {
			return g
		}
		g.Recent = append(slices.Clone(g.Recent[max(0, len(g.Recent)-127):]), key)
		if e.Type == "tool_done" {
			if e.Data["outcome"] == "failure" {
				g.ErrorStreak++
			} else {
				g.ErrorStreak = 0
			}
		}
	default:
		return g
	}
	if at.After(g.LastProgressAt) {
		g.LastProgressAt = at
	}
	return g
}

func (g GuardState) Check(now time.Time) *GuardTrip {
	if g.Trip != nil || g.StartedAt.IsZero() || g.Final {
		return nil
	}
	for _, b := range []struct {
		k            string
		value, limit float64
	}{
		{"wall_timeout", now.Sub(g.StartedAt).Seconds(), float64(g.WallMinutes) * 60},
		{"stall", now.Sub(g.LastProgressAt).Seconds(), float64(g.StallMinutes) * 60},
		{"consecutive_tool_errors", float64(g.ErrorStreak), float64(g.ConsecutiveToolErrors)},
	} {
		if b.limit > 0 && b.value >= b.limit {
			return &GuardTrip{Kind: b.k, Observed: b.value, Limit: b.limit, At: now, Scope: "thread", ScopeID: g.ThreadID, Incident: g.ExecutionID}
		}
	}
	return nil
}

// Alert uses only fixed copy. Neither driver data nor project titles are sent.
func (g GuardTrip) Alert(zh bool) string {
	reasons := map[string][2]string{
		"stall":                   {"No visible progress", "长时间无可见进展"},
		"wall_timeout":            {"Time limit reached", "达到总时限"},
		"consecutive_tool_errors": {"Repeated tool failures", "工具连续失败"},
		"thread_tokens":           {"Thread token limit reached", "对话已达 token 上限"},
		"project_tokens":          {"Project token limit reached", "项目已达 token 上限"},
		"thread_cost_usd":         {"Thread cost limit reached", "对话已达费用上限"},
		"project_cost_usd":        {"Project cost limit reached", "项目已达费用上限"},
	}
	reason, ok := reasons[g.Kind]
	if !ok {
		reason = [2]string{"Guardrail triggered", "已触发保护"}
	}
	if zh {
		return reason[1] + "。自动执行已暂停，请在任务中查看并恢复。"
	}
	return reason[0] + ". Automatic work paused. Review and resume in Tasks."
}
