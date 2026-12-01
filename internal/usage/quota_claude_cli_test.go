package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const claudeCLIExample = "You are currently using your subscription to power your Claude Code usage\n\n" +
	"Current week (all models): 8% used · resets Dec 1, 5pm (UTC)\n" +
	"Current week (Sonnet): 0% used · resets Dec 1, 5pm (UTC)"

func claudeCLIResult(body string) string {
	encoded, _ := json.Marshal(body)
	return fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"duration_api_ms":0,"num_turns":0,
		"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,
		"cache_read_input_tokens":0},"modelUsage":{},"result":%s}`, encoded)
}

func TestClaudeCLIQuotaParser(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	body := claudeCLIExample + "\nCurrent session: 12% used · resets 10:05am (UTC)\n" +
		"Current week (Opus): 101% used · resets Dec 1, 5pm (UTC)\n" +
		"Current week (private-model): 59% used · resets Dec 1, 5pm (UTC)\n" +
		"Extra usage: private-billing-details"
	raw := claudeCLIResult(body)
	meters := claudeCLIMeters([]byte(raw), now)
	wantNames := []string{"five_hour", "seven_day", "seven_day_sonnet"}
	if !slices.EqualFunc(meters, wantNames, func(m Meter, n string) bool { return m.Meter == n }) {
		t.Fatalf("wrong windows: %+v", meters)
	}
	if *meters[0].RemainingPercent != 88 || meters[0].WindowMinutes != 300 ||
		meters[0].ResetsAt.Format(time.RFC3339) != "2026-11-26T10:05:00Z" ||
		*meters[1].RemainingPercent != 92 || meters[1].WindowMinutes != 10080 ||
		meters[1].ResetsAt.Format(time.RFC3339) != "2026-12-01T17:00:00Z" ||
		*meters[2].RemainingPercent != 100 {
		t.Fatalf("wrong typed quota: %+v", meters)
	}

	for _, invalid := range []string{
		strings.Replace(raw, `"num_turns":0`, `"num_turns":1`, 1),
		strings.Replace(raw, `"total_cost_usd":0`, `"total_cost_usd":0.1`, 1),
		strings.Replace(raw, `"output_tokens":0`, `"output_tokens":1`, 1),
		strings.Replace(raw, `"cache_read_input_tokens":0`, `"cache_read_input_tokens":null`, 1),
		strings.Replace(raw, `"is_error":false`, `"is_error":true`, 1),
		claudeCLIResult("Current week (all models): 8% used · resets tomorrow (private)"),
		claudeCLIResult("Current week (all models): 8% used\nCurrent week (all models): 9% used"),
	} {
		if got := claudeCLIMeters([]byte(invalid), now); len(got) != 0 {
			t.Errorf("unexpected quota from %s: %+v", invalid, got)
		}
	}

	yearEnd := time.Date(2026, 12, 31, 23, 50, 0, 0, time.UTC)
	meters = claudeCLIMeters([]byte(claudeCLIResult("Current session: 7% used · resets 12:45am (UTC)\n"+
		"Current week (all models): 22% used · resets Jan 2, 5pm (UTC)\nCurrent week (Opus): 0% used")), yearEnd)
	if len(meters) != 3 || meters[0].ResetsAt.Format(time.RFC3339) != "2027-01-01T00:45:00Z" ||
		meters[1].ResetsAt.Format(time.RFC3339) != "2027-01-02T17:00:00Z" || meters[2].ResetsAt != nil {
		t.Fatalf("wrong reset rollover or missing reset: %+v", meters)
	}
}

func TestClaudeCLIQuotaCacheDeduplicatesAndPrefersFreshStream(t *testing.T) {
	dir := t.TempDir()
	path, calls, release := filepath.Join(dir, "claude"), filepath.Join(dir, "calls"), filepath.Join(dir, "release")
	fixtureFile(t, path, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then echo '2.1.0 (Claude Code)'; exit; fi
[ "$*" = '-p /usage --output-format json --no-session-persistence --safe-mode --strict-mcp-config --tools ' ] || exit 42
[ "$TZ" = UTC ] && [ "$ENABLE_CLAUDEAI_MCP_SERVERS" = false ] || exit 42
case "$PWD" in */terrace-claude-usage-*) ;; *) exit 42 ;; esac
echo usage >> %q
while [ ! -f %q ]; do sleep .02; done
cat <<'JSON'
%s
JSON
`, calls, release, claudeCLIResult(claudeCLIExample)), 0700)
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	reader := NewQuotaReader(QuotaOptions{ClaudeBin: path, ClaudeQuotaDir: dir, Now: func() time.Time { return now }})
	get := func(refresh bool) Quota { return reader.Snapshots(t.Context(), refresh)[0] }
	checkQuota(t, reader.CachedSnapshots(t.Context())[0], "claude", "unavailable", "refresh_required")
	record := func(used float64) {
		t.Helper()
		if err := RecordClaudeRateLimit(dir, map[string]any{"rateLimitType": "seven_day", "utilization": used}, now); err != nil {
			t.Fatal(err)
		}
	}
	record(0.41)
	if q := get(false); q.Source != "cli_stream" || q.Refreshing {
		t.Fatalf("recent stream did not suppress the automatic probe: %+v", q)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("probe ran before the stream snapshot was due for refresh: %v", err)
	}

	now = now.Add(claudeQuotaTTL)
	for range 3 {
		q := get(false)
		if q.Source != "cli_stream" || !q.Refreshing || *q.Meters[0].UsedPercent != 41 {
			t.Fatalf("automatic refresh lost the visible passive data: %+v", q)
		}
	}
	fixtureFile(t, release, "", 0600)
	if q := get(true); q.Source != "headless_cli" || q.Refreshing || *q.Meters[0].UsedPercent != 8 {
		t.Fatalf("manual refresh did not join the probe: %+v", q)
	}
	if q := get(false); q.Source != "headless_cli" || q.Refreshing {
		t.Fatalf("automatic request missed the recent cache: %+v", q)
	}
	if raw, err := os.ReadFile(calls); err != nil || string(raw) != "usage\n" {
		t.Fatalf("expected one shared probe, got %q (%v)", raw, err)
	}

	now = now.Add(time.Minute)
	record(0.62)
	if q := get(false); q.Source != "cli_stream" || q.Refreshing || *q.Meters[0].UsedPercent != 62 {
		t.Fatalf("newer passive snapshot did not win: %+v", q)
	}
	if q := get(true); q.Source != "headless_cli" || q.Refreshing {
		t.Fatalf("manual refresh did not re-probe with a fresh stream: %+v", q)
	}
	if raw, err := os.ReadFile(calls); err != nil || string(raw) != "usage\nusage\n" {
		t.Fatalf("expected an additional manual probe, got %q (%v)", raw, err)
	}
}

func TestClaudeCLIQuotaRefreshesAtResetAndSkipsUnverifiedVersions(t *testing.T) {
	dir := t.TempDir()
	path, calls := filepath.Join(dir, "claude"), filepath.Join(dir, "calls")
	fixtureFile(t, path, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then echo '2.1.80 (Claude Code)'; exit; fi
echo usage >> %q
cat <<'JSON'
%s
JSON
`, calls, claudeCLIResult(claudeCLIExample+"\nCurrent session: 9% used · resets 8:01am (UTC)")), 0700)
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	reader := NewQuotaReader(QuotaOptions{ClaudeBin: path, Now: func() time.Time { return now }})
	q := reader.Snapshots(t.Context(), true)[0]
	if len(q.Meters) != 3 || q.Meters[0].Meter != "five_hour" {
		t.Fatalf("short window missing before reset: %+v", q)
	}
	now = now.Add(time.Minute)
	q = reader.Snapshots(t.Context(), false)[0]
	if !q.Refreshing || len(q.Meters) != 2 || q.Meters[0].Meter != "seven_day" {
		t.Fatalf("short window reset should refresh and retain the weekly data: %+v", q)
	}
	q = reader.Snapshots(t.Context(), true)[0]
	if len(q.Meters) != 2 || q.Meters[0].Meter != "seven_day" {
		t.Fatalf("expired window reappeared: %+v", q)
	}
	fixtureFile(t, path, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then echo '2.0.99 (Claude Code)'; exit; fi
echo unexpected >> %q
`, calls), 0700)
	checkQuota(t, reader.Snapshots(t.Context(), true)[0], "claude", "unavailable", "claude_cli_version")
	if raw, err := os.ReadFile(calls); err != nil || strings.Contains(string(raw), "unexpected") {
		t.Fatalf("an unsupported older version ran /usage: %q (%v)", raw, err)
	}
}

func TestClaudeCLIQuotaTimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	path, started, leaked := filepath.Join(dir, "claude"), filepath.Join(dir, "started"), filepath.Join(dir, "leaked")
	fixtureFile(t, path, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then echo '2.1.0 (Claude Code)'; exit; fi
(sleep .7; touch %q) &
touch %q
wait
`, leaked, started), 0700)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	reader := NewQuotaReader(QuotaOptions{ClaudeBin: path})
	start := time.Now()
	checkQuota(t, reader.readClaudeCLI(ctx, time.Now()), "claude", "unavailable", "timeout")
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("unexpected timeout latency: %s", elapsed)
	}
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("probe never started: %v", err)
	}
	time.Sleep(750 * time.Millisecond)
	if _, err := os.Stat(leaked); !os.IsNotExist(err) {
		t.Fatalf("process group escaped cleanup: %v", err)
	}
}
