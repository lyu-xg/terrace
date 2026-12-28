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

// Totals reports uncached input separately from cache reads and creation.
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

// ThreadTotals separates uncached input from cache reads and creation across
// providers. WorkedMS counts persisted assistant time, including unmetered turns.
type ThreadTotals struct {
	Totals
	WorkedMS int64 `json:"worked_ms"`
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
	Kind        string `json:"kind,omitempty"`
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

// EfficiencyReport is also the operator response. It contains no project
// identifiers, quota snapshots or message content.
type EfficiencyReport struct {
	Window      Window          `json:"window"`
	GeneratedAt time.Time       `json:"generated_at"`
	Efficiency  UsageEfficiency `json:"efficiency"`
}

// UsageEfficiency counts uncached input + output. Cache and thinking
// counters are never added separately. Rates are fractions and are zero for empty samples.
type UsageEfficiency struct {
	CompletedTurns   int               `json:"completed_turns"`
	FailedTurns      int               `json:"failed_turns"`
	TotalTokens      int64             `json:"total_tokens"`
	WastedTokens     int64             `json:"wasted_tokens"`
	WasteRatio       float64           `json:"waste_ratio"`
	FallbackSwitches int               `json:"fallback_switches"`
	Workers          WorkerOutcomes    `json:"workers"`
	ByModel          []ModelEfficiency `json:"by_model"`
}

type WorkerOutcomes struct {
	Resolved                    int     `json:"resolved"`
	Done                        int     `json:"done"`
	Failed                      int     `json:"failed"`
	Cancelled                   int     `json:"cancelled"`
	Active                      int     `json:"active"`
	CompletionRate              float64 `json:"completion_rate"`
	AvgTokensPerCompletedWorker float64 `json:"avg_tokens_per_completed_worker"`
}

type ModelEfficiency struct {
	Driver           string  `json:"driver"`
	Model            string  `json:"model"`
	CompletedTurns   int     `json:"completed_turns"`
	FailedTurns      int     `json:"failed_turns"`
	PassRate         float64 `json:"pass_rate"`
	TotalTokens      int64   `json:"total_tokens"`
	AvgTokensPerTurn float64 `json:"avg_tokens_per_turn"`
	WastedTokens     int64   `json:"wasted_tokens"`
}

// BudgetUsage is one consistent project snapshot. ByThread allows one refresh
// to cover all concurrent executions in the project.
type BudgetUsage struct {
	Project, Thread Totals
	ByThread        map[string]Totals
	CostDrivers     map[string]bool
}
