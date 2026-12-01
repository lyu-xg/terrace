package usage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	claudeQuotaTTL     = 5 * time.Minute
	claudeQuotaTimeout = 8 * time.Second
)

var claudeVersionRE = regexp.MustCompile(`(?:^|\s)v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:\s|$|[-+])`)

func claudeSupportsHeadlessUsage(output []byte) bool {
	text := strings.TrimSpace(string(output))
	if !strings.Contains(strings.ToLower(text), "claude code") {
		return false
	}
	match := claudeVersionRE.FindStringSubmatch(text)
	if match == nil {
		return false
	}
	major, err1 := strconv.Atoi(match[1])
	minor, err2 := strconv.Atoi(match[2])
	patch, err3 := strconv.Atoi(match[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	return major > 2 || (major == 2 && (minor > 1 || (minor == 1 && patch >= 0)))
}

func (r *QuotaReader) claudeQuota(ctx context.Context, local Quota, now time.Time, mode cacheMode) Quota {
	passive := newerClaudeQuota(local, r.readClaudeStream(now), now)
	if r.options.ClaudeBin == "" {
		return passive
	}
	if mode == refreshAsync && claudeQuotaFresh(passive, now, claudeQuotaTTL) {
		mode = cacheOnly
	}
	fallback := unavailable("claude", "timeout")
	if mode == cacheOnly {
		fallback = unavailable("claude", "refresh_required")
	}
	active := r.claudeActive.get(ctx, now, claudeQuotaTTL, claudeQuotaTimeout, mode, fallback, r.readClaudeCLI)
	if mode == refreshAndWait {
		// A detached Claude turn may have published a new snapshot while
		// the browser waited for the CLI.
		now = r.options.Now().UTC()
		passive = newerClaudeQuota(local, r.readClaudeStream(now), now)
	}
	// Drop just the expired windows so a reset of the short window does
	// not also invalidate a weekly window in the same cached response.
	if active.Status == "ok" {
		var current []Meter
		for _, meter := range active.Meters {
			if meter.ResetsAt == nil || meter.ResetsAt.After(now) {
				current = append(current, meter)
			}
		}
		if len(current) == 0 || now.Sub(*active.ObservedAt) >= claudeQuotaTTL {
			active.Status = "stale"
		}
		if len(current) > 0 {
			active.Meters = current
		}
	}
	winner := newerClaudeQuota(passive, active, now)
	if winner.ObservedAt == nil {
		return active
	}
	winner.Refreshing = active.Refreshing
	return winner
}

func (r *QuotaReader) readClaudeCLI(ctx context.Context, now time.Time) Quota {
	path, err := exec.LookPath(r.options.ClaudeBin)
	if err != nil {
		return unavailable("claude", "cli_missing")
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return unavailable("claude", "cli_missing")
	}

	// A release without the built-in print-mode handler could interpret
	// /usage as a model prompt. Both invocations use the same resolved path.
	version, err := runQuotaQuery(exec.CommandContext(ctx, path, "--version"))
	if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) {
		return unavailable("claude", "timeout")
	}
	if err != nil || !claudeSupportsHeadlessUsage(version) {
		return unavailable("claude", "claude_cli_version")
	}
	dir, err := os.MkdirTemp("", "terrace-claude-usage-")
	if err != nil {
		return unavailable("claude", "command_failed")
	}
	defer os.RemoveAll(dir)

	cmd := exec.CommandContext(ctx, path, "-p", "/usage", "--output-format", "json",
		"--no-session-persistence", "--safe-mode", "--strict-mcp-config", "--tools", "")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "TZ=UTC", "LC_ALL=C.UTF-8",
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
		"ENABLE_CLAUDEAI_MCP_SERVERS=false")
	output, err := runQuotaQuery(cmd)
	if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) {
		return unavailable("claude", "timeout")
	}
	if err != nil {
		return unavailable("claude", "command_failed")
	}
	meters := claudeCLIMeters(output, now)
	if len(meters) == 0 {
		return unavailable("claude", "unrecognized_response")
	}
	return observed("claude", "headless_cli", now, meters)
}

var claudeUsageLine = regexp.MustCompile(`^(Current session|Current week \((?:all models|Opus|Sonnet)\)): ([0-9]{1,3})% used(?: · resets ([^\r\n]+) \(UTC\))?$`)

func claudeCLIMeters(output []byte, now time.Time) []Meter {
	var result struct {
		Type        string   `json:"type"`
		Subtype     string   `json:"subtype"`
		Cost        *float64 `json:"total_cost_usd"`
		IsError     *bool    `json:"is_error"`
		Turns       *int64   `json:"num_turns"`
		APIDuration *int64   `json:"duration_api_ms"`
		Usage       struct {
			Input         *int64 `json:"input_tokens"`
			Output        *int64 `json:"output_tokens"`
			CacheCreation *int64 `json:"cache_creation_input_tokens"`
			CacheRead     *int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
		ModelUsage map[string]json.RawMessage `json:"modelUsage"`
		Text       string                     `json:"result"`
	}
	if json.Unmarshal(output, &result) != nil || result.Type != "result" || result.Subtype != "success" ||
		result.IsError == nil || *result.IsError || result.Cost == nil || *result.Cost != 0 || len(result.ModelUsage) != 0 {
		return nil
	}
	for _, n := range []*int64{result.Turns, result.APIDuration, result.Usage.Input, result.Usage.Output,
		result.Usage.CacheCreation, result.Usage.CacheRead} {
		if n == nil || *n != 0 {
			return nil
		}
	}
	names := map[string]string{
		"Current session":           "five_hour",
		"Current week (all models)": "seven_day",
		"Current week (Opus)":       "seven_day_opus",
		"Current week (Sonnet)":     "seven_day_sonnet",
	}
	lines := make(map[string][]string)
	for _, line := range strings.Split(result.Text, "\n") {
		if match := claudeUsageLine.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			name := names[match[1]]
			if _, seen := lines[name]; seen {
				lines[name] = nil
			} else {
				lines[name] = match
			}
		}
	}
	var meters []Meter
	for _, window := range claudeWindows {
		match := lines[window.name]
		if match == nil {
			continue
		}
		used, _ := strconv.ParseFloat(match[2], 64)
		if used > 100 {
			continue
		}
		var reset *time.Time
		if match[3] != "" {
			reset = claudeUsageReset(match[3], now, time.Duration(window.minutes)*time.Minute)
			if reset == nil {
				continue
			}
		}
		meters = append(meters, usageMeter(window.name, &used, window.minutes, reset))
	}
	return meters
}

// The CLI omits the year, and sometimes the date for the short window.
// Select only a future reset within the stated window, with one minute
// of allowance for the precision of the CLI text.
func claudeUsageReset(display string, now time.Time, window time.Duration) *time.Time {
	now = now.UTC()
	latest := now.Add(window + time.Minute)
	for _, clock := range []string{"3:04pm", "3pm"} {
		for _, year := range []int{now.Year(), now.Year() + 1} {
			at, err := time.Parse("2006 Jan 2, "+clock, strconv.Itoa(year)+" "+display)
			if err == nil && at.After(now) && !at.After(latest) {
				return &at
			}
		}
		if window == 5*time.Hour {
			for _, day := range []time.Time{now, now.AddDate(0, 0, 1)} {
				at, err := time.Parse("2006-01-02 "+clock, day.Format("2006-01-02")+" "+display)
				if err == nil && at.After(now) && !at.After(latest) {
					return &at
				}
			}
		}
	}
	return nil
}
