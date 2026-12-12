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
		{"agy", "You have exhausted your quota on this model. Retry at 2032-01-01T03:00:00+02:00", 4 * time.Hour},
		{"pi", "provider: insufficient_quota", 15 * time.Minute},
	} {
		l, ok := TerminalLimit(tc.driver, tc.text, now)
		if !ok || l.Until.Sub(now) != tc.delay || l.Estimated != (tc.driver == "pi") {
			t.Errorf("%s: %+v", tc.driver, l)
		}
		for _, msg := range []string{"429 Too Many Requests", "invalid token", "overloaded_error", "rate limit", "payment required", "RESOURCE_EXHAUSTED", "quota exceeded for requests per minute",
			"usage limit reached", "usage limit exceeded", "usage limit reached for requests per minute",
			"Error 429: usage limit reached for requests per minute, retry at 10:01",
			"Error: MCP server foo: usage limit reached for tool calls",
			"MCP server foo: insufficient_quota", "usage_limit_reached: 429 requests per minute",
			"You have exhausted your capacity on this model", "429: rate_limit_exceeded"} {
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

func TestQuotaResetFormats(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		text  string
		delay time.Duration
	}{
		{"try again at Dec 15th, 2026 2:31 PM", 74*time.Hour + 31*time.Minute},
		{"try again at December 15, 2026 at 2:31pm (UTC)", 74*time.Hour + 31*time.Minute},
		{"resets Dec 13 at 2pm (Asia/Shanghai)", 18 * time.Hour},
		{"try again in 3 hours", 3 * time.Hour},
		{"retry in 1 hour 15 minutes", 75 * time.Minute},
		{"resets in 3d 3h 59m", 75*time.Hour + 59*time.Minute},
		{"resets in 81h51m32s", 81*time.Hour + 51*time.Minute + 32*time.Second},
		{"try again in 32 seconds", 32 * time.Second},
	} {
		l, ok := TerminalLimit("codex", "You've hit your usage limit. "+tc.text, now)
		if !ok || l.Estimated || l.Until.Sub(now) != tc.delay {
			t.Errorf("%q: %+v, want %v", tc.text, l, tc.delay)
		}
	}
}
