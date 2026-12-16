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
	used, size := int64(tokens)*100, int64(window)
	switch {
	case used >= size*90:
		return PressureCritical
	case used >= size*75 || used >= size*50 && burn24h/size >= 20:
		return PressureRecommend
	case used >= size*60:
		return PressureWarn
	default:
		return PressureOK
	}
}
