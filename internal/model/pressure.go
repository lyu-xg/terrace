package model

const (
	PressureOK        = "ok"
	PressureWarn      = "warn"
	PressureRecommend = "recommend"
	PressureCritical  = "critical"
)

// ContextPressure uses per-request occupancy, never cumulative billing usage.
// burn24h is the sum of assistant context measurements in the last day.
func ContextPressure(tokens, window int, burn24h int64) string {
	if window <= 0 || tokens <= 0 || tokens > window {
		return PressureOK
	}
	ratio := float64(tokens) / float64(window)
	switch {
	case ratio >= .90:
		return PressureCritical
	case ratio >= .75 || ratio >= .50 && burn24h/int64(window) >= 20:
		return PressureRecommend
	case ratio >= .60:
		return PressureWarn
	default:
		return PressureOK
	}
}
