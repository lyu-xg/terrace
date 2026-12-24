package model

const (
	PressureOK        = "ok"
	PressureWarn      = "warn"
	PressureRecommend = "recommend"
	PressureCritical  = "critical"
)

type ContextPressure struct {
	Level   string  `json:"level"`
	Ratio   float64 `json:"ratio"`
	Tokens  int     `json:"tokens"`
	Window  int     `json:"window"`
	Burn24h int64   `json:"burn_24h,omitempty"`
	Reason  string  `json:"reason,omitempty"`
}

// ComputeContextPressure uses occupancy, never cumulative billing usage.
// burn24h is the sum of assistant context measurements in the last day.
func ComputeContextPressure(tokens, window int, burn24h int64) ContextPressure {
	p := ContextPressure{Tokens: tokens, Window: window, Burn24h: burn24h, Level: PressureOK}
	if window <= 0 || tokens <= 0 {
		return p
	}
	p.Ratio = float64(tokens) / float64(window)
	switch {
	case p.Ratio >= .90:
		p.Level, p.Reason = PressureCritical, "ratio"
	case p.Ratio >= .75:
		p.Level, p.Reason = PressureRecommend, "ratio"
	case p.Ratio >= .50 && burn24h/int64(window) >= 20:
		p.Level, p.Reason = PressureRecommend, "burn"
	case p.Ratio >= .60:
		p.Level, p.Reason = PressureWarn, "ratio"
	}
	return p
}

// Keep the level consumed by notifications and older clients in sync.
func (t *Thread) SetContextPressure(burn24h int64) {
	t.ContextPressure = ComputeContextPressure(t.ContextTokens, t.ContextWindow, burn24h)
	t.Pressure = t.ContextPressure.Level
}

// SanitizeContext drops impossible provider readings before publication.
func (t *Thread) SanitizeContext() {
	if t.ContextTokens < 0 || (t.ContextWindow > 0 && t.ContextTokens > t.ContextWindow) {
		t.ContextTokens = 0
	}
	t.SetContextPressure(t.ContextPressure.Burn24h)
}
