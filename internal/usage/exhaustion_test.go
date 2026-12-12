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

func TestQuotaProviderMessages(t *testing.T) {
	now := time.Unix(1765569600, 0).UTC().Add(-time.Hour)
	for _, tc := range []struct {
		driver, text string
		delay        time.Duration // zero skips the exact time assertion
	}{
		{"claude", "You've hit your session limit · resets 3pm (Asia/Shanghai)", 0},
		{"claude", "You've hit your usage limit · resets 3pm", 0},
		{"claude", "You've hit your Opus limit · resets 3pm", 0},
		{"claude", "You've hit your limit · resets 3pm", 0},
		{"claude", "Opus limit", 0},
		{"claude", "Claude AI usage limit reached|1765569600", time.Hour},
		{"codex", "Usage limit reached. You've reached your usage limit. Increase your limits to continue using codex.", 0},
		{"codex", "usage_limit_reached: You've hit your usage limit. Upgrade to Pro or try again in 2 days 3 hours.", 51 * time.Hour},
		{"codex", "You're out of credits", 0},
		{"agy", "5-hour usage limit reached", 0},
		{"agy", "5-hour usage limit reached. Your quota will reset after 2h", 2 * time.Hour},
		{"agy", "You have exhausted your quota on this model.", 0},
		{"pi", `429 {"error":{"type":"insufficient_quota","message":"You exceeded your current quota"}}`, 0},
	} {
		limit, ok := TerminalLimit(tc.driver, tc.text, now)
		if !ok || (tc.delay > 0 && (limit.Estimated || !limit.Until.Equal(now.Add(tc.delay)))) {
			t.Errorf("%s %q: got %+v, classified=%t", tc.driver, tc.text, limit, ok)
		}
	}
}

func TestQuotaRejectsRateLimits(t *testing.T) {
	for _, tc := range []struct{ driver, text string }{
		{"claude", `API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed the rate limit for your organization of 50,000 input tokens per minute."}}`},
		{"codex", "stream disconnected: Rate limit reached for gpt-5 in organization org-x on tokens per min (TPM): Limit 30000"},
		{"codex", "exceeded retry limit, last status: 429 Too Many Requests"},
		{"agy", "RESOURCE_EXHAUSTED: Quota exceeded for quota metric 'Generate Content API requests per minute'"},
		{"pi", `429 {"error":{"code":"rate_limit_exceeded","message":"Rate limit reached ... on requests per min (RPM)"}}`},
		{"claude", "429: You've hit your limit of 10 requests per minute"},
		{"claude", "You've hit your usage limit for tokens per second"},
		{"claude", "MCP server example: You've hit your Opus limit"},
		{"claude", `{"type":"rate_limit_error","message":"Opus limit: retry later"}`},
		{"claude", "You've hit your limit for tool calls"},
		{"codex", "You've reached your usage limit on tokens per min"},
		{"codex", "MCP server example: You're out of credits"},
		{"codex", "429 Too Many Requests: You've reached your usage limit"},
		{"agy", "5-hour usage limit reached for tool calls"},
		{"pi", "rate_limit_exceeded: requests per minute, retry in 2s"},
	} {
		if _, ok := TerminalLimit(tc.driver, tc.text, time.Now()); ok {
			t.Errorf("%s classified %q as quota exhaustion", tc.driver, tc.text)
		}
	}
}
