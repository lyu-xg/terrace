package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func fixtureFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func checkQuota(t *testing.T, q Quota, driver, status, reason string) {
	t.Helper()
	if q.Driver != driver || q.Status != status || q.Reason != reason {
		t.Fatalf("quota = %+v, want %s/%s/%s", q, driver, status, reason)
	}
}

func TestCodexQuotaLatestFreshStaleAndMissing(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 10, 2, 19, 0, 0, 0, time.UTC)
	asEvent := func(at time.Time, limits string) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":%s}}`+"\n", at.Format(time.RFC3339), limits)
	}
	stale := asEvent(now.Add(-8*time.Hour), `{"primary":{"used_percent":90}}`)
	freshAt := now.Add(-time.Minute)
	fresh := asEvent(freshAt, `{"primary":{"used_percent":37.5,"window_minutes":300,"resets_at":1790970000},
		"secondary":{"used_percent":0,"window_minutes":10080,"resets_at":"opaque-reset"},
		"credits":{"has_credits":true,"unlimited":false,"balance":"12.5","account_id":"opaque-account"},
		"limit_name":"opaque-path"}`)
	fresh = strings.ReplaceAll(fresh, "\n\t\t", "")
	session := filepath.Join(root, "2026", "10", "02")
	fixtureFile(t, filepath.Join(session, "rollout-a.jsonl"),
		strings.Repeat("old\n", maxQuotaBytes)+stale+fresh+asEvent(now, "null")+asEvent(now, "{}")+
			asEvent(now, `{"limit_id":"other-meter","primary":{"used_percent":99}}`)+
			asEvent(now.Add(24*time.Hour), `{"primary":{"used_percent":99}}`)+"{partial", 0600)
	fixtureFile(t, filepath.Join(session, "rollout-b.jsonl"), stale, 0600)
	fixtureFile(t, filepath.Join(session, "other.jsonl"), asEvent(now, `{"primary":{"used_percent":99}}`), 0600)
	target := filepath.Join(t.TempDir(), "outside.jsonl")
	fixtureFile(t, target, asEvent(now, `{"primary":{"used_percent":99}}`), 0600)
	if err := os.Symlink(target, filepath.Join(session, "rollout-linked.jsonl")); err != nil {
		t.Fatal(err)
	}
	reader := NewQuotaReader(QuotaOptions{CodexSessions: root, Now: func() time.Time { return now }})
	q := reader.Snapshots(t.Context(), false)[1]
	checkQuota(t, q, "codex", "ok", "")
	if q.Source != "local_session_log" || q.ObservedAt == nil || !q.ObservedAt.Equal(freshAt) ||
		len(q.Meters) != 2 || q.Meters[0].Meter != "primary" || *q.Meters[0].UsedPercent != 37.5 ||
		*q.Meters[0].RemainingPercent != 62.5 || q.Meters[0].WindowMinutes != 300 ||
		q.Meters[0].ResetsAt.Unix() != 1790970000 || q.Meters[1].Meter != "secondary" ||
		*q.Meters[1].RemainingPercent != 100 || q.Meters[1].ResetsAt != nil ||
		q.Credits == nil || *q.Credits.Balance != 12.5 || *q.Credits.Unlimited {
		t.Fatalf("unexpected Codex quota: %+v", q)
	}
	raw, err := json.Marshal(q)
	if err != nil || strings.Contains(string(raw), "opaque") {
		t.Fatalf("quota failed allowlist: %s (%v)", raw, err)
	}
	now = now.Add(6 * time.Hour)
	checkQuota(t, reader.Snapshots(t.Context(), false)[1], "codex", "stale", "")
	reader = NewQuotaReader(QuotaOptions{CodexSessions: t.TempDir()})
	checkQuota(t, reader.Snapshots(t.Context(), true)[1], "codex", "unavailable", "no_local_snapshot")
}

func TestAgyQuotaCommandAndCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mock agy")
	fixtureFile(t, path, `#!/bin/sh
if [ "$1" = "--version" ]; then printf '%s\n' 'agy 1.5.14'; exit 0; fi
[ "$#" -eq 4 ] && [ "$1" = "-p" ] && [ "$2" = "/usage" ] &&
[ "$3" = "--output-format" ] && [ "$4" = "json" ] || exit 42
printf '%s\n' '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"private-name","buckets":[{"id":"private-id","window":"weekly","remaining_fraction":0.25,"reset_time":"2026-10-03T00:00:00Z"},{"remaining_amount":0},{"disabled":true,"used_percent":100}]}]}},"token":"private-token"}'
`, 0700)
	now := time.Date(2026, 10, 2, 20, 0, 0, 0, time.UTC)
	reader := NewQuotaReader(QuotaOptions{AgyBin: path, Now: func() time.Time { return now }})
	checkQuota(t, reader.CachedSnapshots(t.Context())[3], "agy", "unavailable", "refresh_required")
	q := reader.Snapshots(t.Context(), true)[3]
	checkQuota(t, q, "agy", "ok", "")
	if q.Source != "headless_cli" || !q.ObservedAt.Equal(now) || len(q.Meters) != 2 ||
		*q.Meters[0].UsedPercent != 75 || *q.Meters[0].RemainingPercent != 25 || q.Meters[0].WindowMinutes != 10080 ||
		q.Meters[0].ResetsAt.Format(time.RFC3339) != "2026-10-03T00:00:00Z" ||
		q.Meters[1].RemainingPercent != nil || *q.Meters[1].RemainingAmount != 0 {
		t.Fatalf("unexpected Antigravity quota: %+v", q)
	}
	raw, err := json.Marshal(q)
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatalf("quota failed allowlist: %s (%v)", raw, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	checkQuota(t, reader.Snapshots(t.Context(), false)[3], "agy", "ok", "")
	now = now.Add(5 * time.Minute)
	checkQuota(t, reader.CachedSnapshots(t.Context())[3], "agy", "stale", "")
	checkQuota(t, reader.Snapshots(t.Context(), true)[3], "agy", "unavailable", "cli_missing")
	// Once cache is cleared and agy is absent, agy card is omitted from snapshots.
	after := reader.Snapshots(t.Context(), false)
	if len(after) != 3 || after[0].Driver != "claude" || after[1].Driver != "codex" || after[2].Driver != "pi" {
		t.Fatalf("expected [claude codex pi] when agy uninstalled and uncached, got %+v", after)
	}
}

func TestAgyQuotaAutomaticRefreshIsNonblockingAndDeduplicated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	calls := filepath.Join(dir, "calls")
	release := filepath.Join(dir, "release")
	fixtureFile(t, path, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then echo 1.5.18; exit 0; fi
echo usage >> %q
while [ ! -f %q ]; do sleep .02; done
echo '{"command":{"name":"usage","data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}'
`, calls, release), 0700)
	now := time.Now()
	reader := NewQuotaReader(QuotaOptions{AgyBin: path, Now: func() time.Time { return now }, AgyTimeout: 3 * time.Second})
	checkQuota(t, reader.CachedSnapshots(t.Context())[3], "agy", "unavailable", "refresh_required")
	request, cancel := context.WithCancel(t.Context())
	q := reader.Snapshots(request, false)[3]
	cancel()
	checkQuota(t, q, "agy", "pending", "")
	if !q.Refreshing {
		t.Fatal("cold refresh omitted the pending flag")
	}
	for range 3 {
		checkQuota(t, reader.Snapshots(t.Context(), false)[3], "agy", "pending", "")
	}
	checkQuota(t, reader.Snapshots(request, true)[3], "agy", "unavailable", "timeout")
	waitForSnapshot := func() Quota {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for {
			q := reader.CachedSnapshots(t.Context())[3]
			if q.Status == "ok" || time.Now().After(deadline) {
				return q
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	fixtureFile(t, release, "", 0600)
	q = waitForSnapshot()
	checkQuota(t, q, "agy", "ok", "")
	if q.Refreshing || len(q.Meters) != 1 || q.Meters[0].ResetsAt != nil || *q.Meters[0].RemainingPercent != 100 {
		t.Fatalf("inaccurate completed snapshot: %+v", q)
	}
	checkQuota(t, reader.Snapshots(t.Context(), false)[3], "agy", "ok", "")
	if data, err := os.ReadFile(calls); err != nil || string(data) != "usage\n" {
		t.Fatalf("want one background command joined by manual refresh, got %q (%v)", data, err)
	}
	if err := os.Remove(release); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	q = reader.Snapshots(t.Context(), false)[3]
	checkQuota(t, q, "agy", "stale", "")
	if !q.Refreshing || len(q.Meters) != 1 {
		t.Fatalf("expired cache lost the previous meters while refreshing: %+v", q)
	}
	fixtureFile(t, release, "", 0600)
	checkQuota(t, waitForSnapshot(), "agy", "ok", "")
}

func TestAgyQuotaFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason string
	}{
		{"timeout", "sleep 10 & wait", "timeout"},
		{"pipe held after exit", "sleep 10 & exit 0", "timeout"},
		{"offline", "echo private-diagnostic >&2; exit 1", "command_failed"},
		{"unknown envelope", `echo '{"response":"private-diagnostic","quota":{"a":{"used_percent":101}}}'`, "unrecognized_response"},
		{"oversized output", "head -c 300000 /dev/zero", "command_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agy")
			fixtureFile(t, path, "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 1.1.11; exit 0; fi\n"+tc.script+"\n", 0700)
			reader := NewQuotaReader(QuotaOptions{AgyBin: path, AgyTimeout: 350 * time.Millisecond})
			start := time.Now()
			checkQuota(t, reader.Snapshots(t.Context(), true)[3], "agy", "unavailable", tc.reason)
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("quota timeout took %s", elapsed)
			}
		})
	}
}

func TestClaudeQuotaStatusFeedAndLocalFallback(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 10, 2, 19, 0, 0, 0, time.UTC)
	statusPath := filepath.Join(root, "status.json")
	projects := filepath.Join(root, "projects")
	fixtureFile(t, statusPath, `{"rate_limits":{"five_hour":{"used_percentage":12.5,"resets_at":1790970000},
		"seven_day":{"used_percentage":42,"resets_at":1791370000}},"transcript_path":"private-source"}`, 0600)
	at := now.Add(-time.Minute)
	if err := os.Chtimes(statusPath, at, at); err != nil {
		t.Fatal(err)
	}
	reader := NewQuotaReader(QuotaOptions{ClaudeStatusFile: statusPath, ClaudeProjects: projects, Now: func() time.Time { return now }})
	quotas := reader.Snapshots(t.Context(), false)
	if len(quotas) != 3 {
		t.Fatalf("expected 3 quotas without agy installed, got %d: %+v", len(quotas), quotas)
	}
	q := quotas[0]
	checkQuota(t, q, "claude", "ok", "")
	if q.Source != "status_line" || !q.ObservedAt.Equal(at) || len(q.Meters) != 2 ||
		q.Meters[0].Meter != "five_hour" || q.Meters[0].WindowMinutes != 300 || *q.Meters[0].RemainingPercent != 87.5 ||
		q.Meters[1].Meter != "seven_day" || *q.Meters[1].UsedPercent != 42 {
		t.Fatalf("unexpected Claude quota: %+v", q)
	}
	checkQuota(t, quotas[2], "pi", "unavailable", "multi_provider")
	older := now.Add(-9 * time.Hour)
	if err := os.Chtimes(statusPath, older, older); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, filepath.Join(projects, "folder", "test.jsonl"),
		fmt.Sprintf(`{"timestamp":%q,"rate_limits":{"five_hour":{"used_percentage":4}}}`+"\n", now.Add(-8*time.Hour).Format(time.RFC3339))+
			`{"rate_limits":{"five_hour":{"used_percentage":2}}}`+"\n", 0600)
	q = reader.Snapshots(t.Context(), true)[0]
	checkQuota(t, q, "claude", "stale", "")
	if q.Source != "local_session_log" || !slices.EqualFunc(q.Meters, []float64{4}, func(m Meter, want float64) bool {
		return *m.UsedPercent == want
	}) {
		t.Fatalf("unexpected Claude local fallback: %+v", q)
	}
	reader = NewQuotaReader(QuotaOptions{ClaudeStatusFile: filepath.Join(root, "missing-status.json")})
	q = reader.Snapshots(context.Background(), false)[0]
	checkQuota(t, q, "claude", "unavailable", "no_claude_snapshot")
	if !strings.Contains(q.Note, "/usage") {
		t.Fatalf("missing fallback instructions: %+v", q)
	}
}

func TestClaudeQuotaStreamMergesWindowsAndReadsPastCachedMiss(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	reader := NewQuotaReader(QuotaOptions{ClaudeQuotaDir: dir, Now: func() time.Time { return now }})
	checkQuota(t, reader.CachedSnapshots(t.Context())[0], "claude", "unavailable", "no_claude_snapshot")

	var writes sync.WaitGroup
	for _, sample := range []struct {
		at   time.Time
		info map[string]any
	}{
		{now.Add(-time.Second), map[string]any{
			"rateLimitType": "seven_day", "resetsAt": now.Add(80 * time.Hour).Unix(),
			"unifiedWindows": map[string]any{
				"seven_day":   map[string]any{"utilization": 0.08, "resetsAt": now.Add(80 * time.Hour).Unix(), "email": "private-value"},
				"opaque-type": map[string]any{"utilization": 0.4},
			},
		}},
		{now, map[string]any{"rateLimitType": "five_hour", "utilization": 0.25, "resetsAt": now.Add(time.Minute).Unix()}},
		{now.Add(-time.Hour), map[string]any{"rateLimitType": "five_hour", "utilization": 0.4}},
		{now, map[string]any{"rateLimitType": "seven_day_sonnet", "resetsAt": now.Add(80 * time.Hour).Unix()}},
	} {
		writes.Go(func() {
			if err := RecordClaudeRateLimit(dir, sample.info, sample.at); err != nil {
				t.Error(err)
			}
		})
	}
	writes.Wait()

	q := reader.CachedSnapshots(t.Context())[0]
	checkQuota(t, q, "claude", "ok", "")
	if q.Source != "cli_stream" || len(q.Meters) != 2 || q.Meters[0].Meter != "five_hour" ||
		*q.Meters[0].RemainingPercent != 75 || q.Meters[1].Meter != "seven_day" || *q.Meters[1].UsedPercent != 8 ||
		!q.ObservedAt.Equal(now) {
		t.Fatalf("wrong captured quota: %+v", q)
	}
	file := filepath.Join(dir, claudeQuotaFilename)
	raw, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(raw), "private-value") || strings.Contains(string(raw), "opaque-type") {
		t.Fatalf("unauthorized stream fields in quota cache: %s (%v)", raw, err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("quota snapshot is not private: %v (%v)", info, err)
	}
	now = now.Add(2 * time.Minute)
	q = NewQuotaReader(QuotaOptions{ClaudeQuotaDir: dir, Now: func() time.Time { return now }}).
		CachedSnapshots(t.Context())[0]
	checkQuota(t, q, "claude", "ok", "")
	if len(q.Meters) != 1 || q.Meters[0].Meter != "seven_day" {
		t.Fatalf("an expired short window displaced an active weekly window: %+v", q)
	}
}

func TestAgyQuotaSkipsUnsupportedPrintModeAndUnrelatedAmounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	marker := filepath.Join(dir, "unexpected-prompt")
	fixtureFile(t, path, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then echo 'agy 1.1.10'; exit 0; fi
touch %q
`, marker), 0700)
	reader := NewQuotaReader(QuotaOptions{AgyBin: path})
	checkQuota(t, reader.Snapshots(t.Context(), true)[3], "agy", "unavailable", "cli_version")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the unsupported binary was sent a prompt: %v", err)
	}
	meters := agyMeters([]byte(`{"unrelated":{"remaining_amount":987.6},
		"response":"{\"quota\":{\"bucket\":{\"remaining_fraction\":0.5}}}"}`))
	if len(meters) != 1 || meters[0].RemainingAmount != nil || *meters[0].RemainingPercent != 50 {
		t.Fatalf("unrelated fields displaced structured quota: %+v", meters)
	}
}

func TestCodexQuotaOverageAndResetBoundary(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 10, 2, 19, 0, 0, 0, time.UTC)
	reset := now.Add(time.Minute)
	fixtureFile(t, filepath.Join(root, "rollout-quota.jsonl"), fmt.Sprintf(
		`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":120,"resets_at":%d}}}}`,
		now.Format(time.RFC3339), reset.Unix()), 0600)
	reader := NewQuotaReader(QuotaOptions{CodexSessions: root, Now: func() time.Time { return now }})
	q := reader.Snapshots(t.Context(), false)[1]
	checkQuota(t, q, "codex", "ok", "")
	if len(q.Meters) != 1 || *q.Meters[0].UsedPercent != 120 || *q.Meters[0].RemainingPercent != 0 {
		t.Fatalf("incorrect Codex overage: %+v", q)
	}
	now = reset
	checkQuota(t, reader.Snapshots(t.Context(), false)[1], "codex", "stale", "")
}

func TestAgy1517EnvelopeAndDisabledBucket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy")
	fixtureFile(t, path, `#!/bin/sh
if [ "$1" = "--version" ]; then printf '%s\n' '1.5.17'; exit 0; fi
cat <<'EOF'
{"conversation_id":"","status":"SUCCESS","response":"Gemini Models\tWeekly Limit Remaining\t74%\t2026-12-01T03:28:56Z\nGemini Models\tFive Hour Limit Remaining\t89%\t2026-11-25T17:58:06Z\nClaude and GPT models\tWeekly Limit Remaining\t0%\t2026-11-26T11:48:02Z\nClaude and GPT models\tFive Hour Limit Remaining\tdisabled\t\n","duration_seconds":0,"num_turns":0,"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0},"command":{"name":"usage","data":{"description":"Quota description","groups":[{"name":"Gemini Models","description":"Models in Gemini group","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","description":"Weekly prose","window":"weekly","remaining_fraction":0.7362428307533264,"reset_time":"2026-12-01T03:28:56Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","description":"5h prose","window":"5h","remaining_fraction":0.8885053396224976,"reset_time":"2026-11-25T17:58:06Z"}]},{"name":"Claude and GPT models","description":"Models in 3p group","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","description":"Hit weekly limit","window":"weekly","remaining_fraction":0,"reset_time":"2026-11-26T11:48:02Z"},{"id":"3p-5h","name":"Five Hour Limit Remaining","description":"5h disabled","window":"5h","disabled":true,"remaining_fraction":1},{"id":"3p-missing","name":"Missing Fraction","window":"5h"}]}]}}}
EOF
`, 0700)
	now := time.Date(2026, 11, 25, 14, 17, 0, 0, time.UTC)
	reader := NewQuotaReader(QuotaOptions{AgyBin: path, Now: func() time.Time { return now }})
	q := reader.Snapshots(t.Context(), true)[3]
	checkQuota(t, q, "agy", "ok", "")
	if q.Source != "headless_cli" || len(q.Meters) != 3 {
		t.Fatalf("want 3 active meters (disabled & missing skipped), got %+v", q)
	}
	if q.Meters[0].Group != "gemini" || q.Meters[0].WindowMinutes != 10080 ||
		q.Meters[0].RemainingPercent == nil || *q.Meters[0].RemainingPercent < 73.6 || *q.Meters[0].RemainingPercent > 73.7 ||
		q.Meters[0].ResetsAt == nil || q.Meters[0].ResetsAt.Format(time.RFC3339) != "2026-12-01T03:28:56Z" {
		t.Fatalf("unexpected gemini-weekly meter: %+v", q.Meters[0])
	}
	if q.Meters[1].Group != "gemini" || q.Meters[1].WindowMinutes != 300 ||
		q.Meters[1].RemainingPercent == nil || *q.Meters[1].RemainingPercent < 88.8 || *q.Meters[1].RemainingPercent > 88.9 ||
		q.Meters[1].ResetsAt == nil || q.Meters[1].ResetsAt.Format(time.RFC3339) != "2026-11-25T17:58:06Z" {
		t.Fatalf("unexpected gemini-5h meter: %+v", q.Meters[1])
	}
	if q.Meters[2].Group != "claude_gpt" || q.Meters[2].WindowMinutes != 10080 ||
		q.Meters[2].RemainingPercent == nil || *q.Meters[2].RemainingPercent != 0 ||
		q.Meters[2].UsedPercent == nil || *q.Meters[2].UsedPercent != 100 ||
		q.Meters[2].ResetsAt == nil || q.Meters[2].ResetsAt.Format(time.RFC3339) != "2026-11-26T11:48:02Z" {
		t.Fatalf("unexpected 3p-weekly meter: %+v", q.Meters[2])
	}
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"description", "prose", "Gemini Models", "Claude and GPT models", "gemini-weekly", "3p-5h", "disabled"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("allowlist leaked %q in %s", forbidden, raw)
		}
	}
	// Non-string bucket IDs must not prevent valid quota values from parsing.
	numericMeters := agyMeters([]byte(`{"buckets":[{"id":7,"window":"5h","remaining_fraction":0.5}]}`))
	if len(numericMeters) != 1 || numericMeters[0].Group != "" || *numericMeters[0].RemainingPercent != 50 {
		t.Fatalf("numeric bucket id failed to parse: %+v", numericMeters)
	}
}

func TestAgyTimeoutDefaultSlowCommandAndVersionCache(t *testing.T) {
	if got := NewQuotaReader(QuotaOptions{}).AgyTimeout(); got != 20*time.Second {
		t.Fatalf("default AgyTimeout = %s, want 20s", got)
	}
	if got := NewQuotaReader(QuotaOptions{AgyTimeout: 2 * time.Minute}).AgyTimeout(); got != maxAgyTimeout {
		t.Fatalf("clamped AgyTimeout = %s, want %s", got, maxAgyTimeout)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	versionCalls := filepath.Join(dir, "version-calls")
	delayFlag := filepath.Join(dir, "slow")
	fixtureFile(t, delayFlag, "1", 0600)
	fixtureFile(t, path, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
  echo x >> %q
  printf '%%s\n' '1.5.17'
  exit 0
fi
if [ -f %q ]; then
  sleep 4.2
fi
printf '%%s\n' '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.8}]}]}}}'
`, versionCalls, delayFlag), 0700)
	now := time.Date(2026, 11, 25, 14, 17, 0, 0, time.UTC)
	reader := NewQuotaReader(QuotaOptions{AgyBin: path, Now: func() time.Time { return now }})
	q := reader.Snapshots(t.Context(), true)[3]
	checkQuota(t, q, "agy", "ok", "")
	if len(q.Meters) != 1 || q.Meters[0].Group != "gemini" || *q.Meters[0].RemainingPercent != 80 {
		t.Fatalf("unexpected slow agy quota: %+v", q)
	}
	// Second refresh uses the cached --version compatibility check.
	_ = os.Remove(delayFlag)
	q2 := reader.Snapshots(t.Context(), true)[3]
	checkQuota(t, q2, "agy", "ok", "")
	data, err := os.ReadFile(versionCalls)
	if err != nil {
		t.Fatal(err)
	}
	if lines := len(strings.Split(strings.TrimSpace(string(data)), "\n")); lines != 1 {
		t.Fatalf("--version called %d times across 2 refreshes, want 1", lines)
	}
	// Atomic replacement preserving size & mtime still invalidates cache via inode identity.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, "agy.new")
	scriptBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, replacement, string(scriptBytes), 0700)
	if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	checkQuota(t, reader.Snapshots(t.Context(), true)[3], "agy", "ok", "")
	data, err = os.ReadFile(versionCalls)
	if err != nil {
		t.Fatal(err)
	}
	if lines := len(strings.Split(strings.TrimSpace(string(data)), "\n")); lines != 2 {
		t.Fatalf("--version called %d times after atomic replacement, want 2", lines)
	}
	// A transient empty --version output must not poison future refreshes.
	emptyFlag := filepath.Join(dir, "empty-version")
	fixtureFile(t, emptyFlag, "1", 0600)
	flaky := filepath.Join(dir, "agy-flaky")
	fixtureFile(t, flaky, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
  if [ -f %q ]; then exit 0; fi
  echo '1.5.17'
  exit 0
fi
printf '%%s\n' '{"quota":{"a":{"remaining_fraction":0.5}}}'
`, emptyFlag), 0700)
	flakyReader := NewQuotaReader(QuotaOptions{AgyBin: flaky, Now: func() time.Time { return now }})
	checkQuota(t, flakyReader.Snapshots(t.Context(), true)[3], "agy", "unavailable", "cli_version")
	_ = os.Remove(emptyFlag)
	checkQuota(t, flakyReader.Snapshots(t.Context(), true)[3], "agy", "ok", "")
}

func TestDisabledDriverQuotas(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe")
	fixtureFile(t, probe, "#!/bin/sh\n: > "+dir+"/ran\n", 0700)
	r := NewQuotaReader(QuotaOptions{DisabledDrivers: []string{"claude", "pi", "agy"}, ClaudeBin: probe, AgyBin: probe, PiBin: probe, ClaudeProjects: dir, ClaudeStatusFile: probe, ClaudeQuotaDir: dir, CodexSessions: dir})
	for _, quotas := range [][]Quota{r.CachedSnapshots(t.Context()), r.Snapshots(t.Context(), true), r.Snapshots(t.Context(), false)} {
		if len(quotas) != 1 || quotas[0].Driver != "codex" {
			t.Fatalf("unexpected quotas: %+v", quotas)
		}
	}
	if r.claude.hasCachedSnapshot() || r.claudeActive.hasCachedSnapshot() || r.agy.hasCachedSnapshot() {
		t.Fatal("disabled provider filled a cache")
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
		t.Fatal("ran a disabled quota probe")
	}
	none := NewQuotaReader(QuotaOptions{DisabledDrivers: []string{"codex", "claude", "pi", "agy"}})
	if got := none.Snapshots(t.Context(), true); got == nil || len(got) != 0 {
		t.Fatalf("want empty JSON array, got %#v", got)
	}
}
