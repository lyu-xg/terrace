package usage

import "time"

type Window string

// Bounds uses rolling windows in UTC; Today is the preceding 24 hours.
func (w Window) Bounds(now time.Time) (time.Time, bool) {
	switch w {
	case "today":
		return now.Add(-24 * time.Hour), true
	case "7d":
		return now.Add(-7 * 24 * time.Hour), true
	case "30d":
		return now.Add(-30 * 24 * time.Hour), true
	case "all":
		return time.Time{}, true
	default:
		return time.Time{}, false
	}
}

type Totals struct {
	Turns               int     `json:"turns"`
	TurnsWithUsage      int     `json:"turns_with_usage"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	ThinkingTokens      int64   `json:"thinking_tokens"`
	ReportedCostUSD     float64 `json:"reported_cost_usd"`
	TelemetryCoverage   float64 `json:"telemetry_coverage"`
}

func (t *Totals) Add(turn Totals) {
	t.Turns += turn.Turns
	t.TurnsWithUsage += turn.TurnsWithUsage
	t.InputTokens += turn.InputTokens
	t.OutputTokens += turn.OutputTokens
	t.CacheReadTokens += turn.CacheReadTokens
	t.CacheCreationTokens += turn.CacheCreationTokens
	t.ThinkingTokens += turn.ThinkingTokens
	t.ReportedCostUSD += turn.ReportedCostUSD
	if t.Turns > 0 {
		t.TelemetryCoverage = float64(t.TurnsWithUsage) / float64(t.Turns)
	}
}

type DriverTotals struct {
	Driver string `json:"driver"`
	Totals
}

type ModelTotals struct {
	Driver string `json:"driver"`
	Model  string `json:"model"`
	Totals
}

type ProjectTotals struct {
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Totals
}

type Ledger struct {
	Totals    Totals          `json:"totals"`
	ByDriver  []DriverTotals  `json:"by_driver"`
	ByModel   []ModelTotals   `json:"by_model"`
	ByProject []ProjectTotals `json:"by_project"`
}
