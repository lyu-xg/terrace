package usage

import (
	"testing"
	"time"
)

func TestTerminalLimits(t *testing.T) {
	now := time.Date(2031, 12, 31, 21, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		driver, text string
		delay        time.Duration
	}{
		{"codex", "You've hit your usage limit. Resets at 01-01 00:30", 210 * time.Minute},
		{"claude", "You've hit your session limit · resets 11pm (UTC)", 2 * time.Hour},
		{"agy", "Model quota exhausted. Retry at 2032-01-01T03:00:00+02:00", 4 * time.Hour},
		{"pi", "provider: insufficient_quota", 15 * time.Minute},
	} {
		l, ok := TerminalLimit(tc.driver, tc.text, now)
		if !ok || l.Until.Sub(now) != tc.delay || l.Estimated != (tc.driver == "pi") {
			t.Errorf("%s: %+v", tc.driver, l)
		}
		for _, msg := range []string{"429 Too Many Requests", "invalid token", "overloaded_error", "rate limit", "payment required", "RESOURCE_EXHAUSTED", "quota exceeded for requests per minute"} {
			if _, ok := TerminalLimit(tc.driver, msg, now); ok {
				t.Errorf("%s classified %q", tc.driver, msg)
			}
		}
	}
}

func TestMeterLimitScope(t *testing.T) {
	now := time.Now()
	until := now.Add(time.Hour)
	zero := 0.0
	q := Quota{Driver: "claude", Status: "ok", ObservedAt: &now, Meters: []Meter{{Meter: "seven_day_opus", RemainingPercent: &zero, ResetsAt: &until}}}
	if !MeterLimit(q, "claude-opus", now).Until.Equal(until) || !MeterLimit(q, "sonnet", now).Until.IsZero() {
		t.Fatal("wrong model family")
	}
	q.Driver = "codex"
	q.Meters[0].Meter = "primary"
	if !MeterLimit(q, "", now).Until.Equal(until) {
		t.Fatal("missed shared meter")
	}
	q.Status = "stale"
	if !MeterLimit(q, "", now).Until.IsZero() {
		t.Fatal("routed on stale observation")
	}
	q.Status = "ok"
	q.Credits = &Credits{HasCredits: new(true)}
	if !MeterLimit(q, "", now).Until.IsZero() {
		t.Fatal("ignored credits")
	}
}
