package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/usage"
)

const (
	defaultUsageLedgerTimeout  = 4 * time.Second
	usageLedgerFallbackTimeout = time.Second
)

type usageStore interface {
	UsageReport(context.Context, time.Time, time.Time) (usage.Ledger, usage.UsageEfficiency, error)
	UsageLedger(context.Context, time.Time, time.Time) (usage.Ledger, error)
}

func (s *Server) usageLedgerTimeout() time.Duration {
	if s.ledgerBudget > 0 {
		return s.ledgerBudget
	}
	return defaultUsageLedgerTimeout
}

func hostQuotaReader(cfg *config.Config) *usage.QuotaReader {
	opts := usage.QuotaOptions{
		DisabledDrivers:  cfg.DisabledDrivers,
		TempDir:          cfg.TempDir(),
		AgyBin:           cfg.AgyBin,
		PiBin:            cfg.PiBin,
		ClaudeBin:        cfg.ClaudeBin,
		CodexSessions:    os.Getenv("TERRACE_CODEX_SESSIONS"),
		ClaudeProjects:   os.Getenv("TERRACE_CLAUDE_PROJECTS"),
		ClaudeStatusFile: os.Getenv("TERRACE_CLAUDE_STATUS_FILE"),
		ClaudeQuotaDir:   cfg.DataDir,
	}
	if codexHome := os.Getenv("CODEX_HOME"); opts.CodexSessions == "" && filepath.IsAbs(codexHome) {
		opts.CodexSessions = filepath.Join(codexHome, "sessions")
	}
	if claudeHome := os.Getenv("CLAUDE_CONFIG_DIR"); opts.ClaudeProjects == "" && filepath.IsAbs(claudeHome) {
		opts.ClaudeProjects = filepath.Join(claudeHome, "projects")
	}
	if piDir := os.Getenv("PI_CODING_AGENT_DIR"); filepath.IsAbs(piDir) {
		opts.PiAgentDir = piDir
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		if opts.PiAgentDir == "" {
			opts.PiAgentDir = filepath.Join(home, ".pi", "agent")
		}
		if opts.CodexSessions == "" {
			opts.CodexSessions = filepath.Join(home, ".codex", "sessions")
		}
		if opts.ClaudeProjects == "" {
			opts.ClaudeProjects = filepath.Join(home, ".claude", "projects")
		}
	}
	return usage.NewQuotaReader(opts)
}

type usageWindow struct {
	window     usage.Window
	since, now time.Time
}

func parseUsageWindow(query url.Values) (usageWindow, error) {
	window := usage.Window("7d")
	if query.Has("window") {
		window = usage.Window(query.Get("window"))
	}
	now := time.Now().UTC()
	since, ok := window.Bounds(now)
	if !ok || len(query["window"]) > 1 {
		return usageWindow{}, badRequest("Usage window must be today, 7d, 30d, or all")
	}
	return usageWindow{window, since, now}, nil
}

func (s *Server) readUsage(ctx context.Context, period usageWindow, allowLedgerFallback bool) (*usage.Ledger, *usage.UsageEfficiency, string) {
	store, ok := s.store.(usageStore)
	if !ok {
		return nil, nil, "unavailable"
	}
	reportCtx, cancel := context.WithTimeout(ctx, s.usageLedgerTimeout())
	ledger, efficiency, err := store.UsageReport(reportCtx, period.since, period.now)
	cancel()
	if err == nil {
		return &ledger, &efficiency, ""
	}
	// Status and runtime notices can require overflow-page reads. The Web
	// ledger can still use covering indexes with the same bounds and a fresh budget.
	if allowLedgerFallback && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		fallbackCtx, cancel := context.WithTimeout(ctx, usageLedgerFallbackTimeout)
		ledger, err = store.UsageLedger(fallbackCtx, period.since, period.now)
		cancel()
		if err == nil {
			slog.Debug("usage efficiency timed out, returning ledger only", "window", period.window)
			return &ledger, nil, ""
		}
	}
	if ctx.Err() != nil {
		return nil, nil, "cancelled"
	}
	slog.Warn("usage ledger query failed", "window", period.window, "error", err)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, nil, "timeout"
	}
	return nil, nil, "unavailable"
}

// The operator report never reads provider quotas or starts provider CLIs.
func (s *Server) getUsageEfficiency(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) > 0 && (!query.Has("window") || len(query) != 1) {
		return nil, badRequest("Only the usage window is supported")
	}
	period, err := parseUsageWindow(query)
	if err != nil {
		return nil, err
	}
	_, efficiency, reason := s.readUsage(r.Context(), period, false)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if reason != "" {
		return nil, failure(http.StatusServiceUnavailable, "Usage report "+reason)
	}
	return usage.EfficiencyReport{Window: period.window, GeneratedAt: period.now, Efficiency: *efficiency}, nil
}

func (s *Server) getUsage(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, badRequest("Malformed usage query")
	}
	period, err := parseUsageWindow(query)
	if err != nil {
		return nil, err
	}
	refresh := query.Get("refresh_quota")
	if query.Has("refresh_quota") && (refresh != "0" && refresh != "1" || len(query["refresh_quota"]) > 1) {
		return nil, badRequest("refresh_quota must be 0 or 1")
	}
	// An embedded image from a different origin must not launch a provider
	// process. Plain HTTP clients without browser headers can still refresh.
	site := r.Header.Get("Sec-Fetch-Site")
	allowProbe := r.Method == http.MethodGet && s.auth.checkOrigin(r, false) &&
		(site == "" || site == "same-origin" || site == "none")
	refreshQuota := r.Method == http.MethodGet && refresh == "1"
	if refreshQuota && !allowProbe {
		return nil, forbidden("Origin is not allowed")
	}
	ledger, efficiency, ledgerError := s.readUsage(r.Context(), period, true)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	quotaTimeout := 4 * time.Second
	if refreshQuota {
		quotaTimeout = max(quotaTimeout, max(s.quotas.AgyTimeout(), s.quotas.PiTimeout())+2*time.Second)
	}
	quotaCtx, quotaCancel := context.WithTimeout(r.Context(), quotaTimeout)
	defer quotaCancel()
	readQuotas := s.quotas.CachedSnapshots
	if allowProbe {
		readQuotas = func(ctx context.Context) []usage.Quota {
			return s.quotas.Snapshots(ctx, refreshQuota)
		}
	}
	res := response{
		"window": period.window, "generated_at": period.now, "ledger": ledger, "efficiency": efficiency,
		"quotas": readQuotas(quotaCtx),
	}
	if ledgerError != "" {
		res["ledger_error"] = ledgerError
	}
	return res, nil
}
