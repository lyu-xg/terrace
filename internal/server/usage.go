package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/usage"
)

type usageStore interface {
	UsageLedger(context.Context, time.Time, time.Time) (usage.Ledger, error)
}

func hostQuotaReader(cfg *config.Config) *usage.QuotaReader {
	opts := usage.QuotaOptions{
		AgyBin:           cfg.AgyBin,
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
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		if opts.CodexSessions == "" {
			opts.CodexSessions = filepath.Join(home, ".codex", "sessions")
		}
		if opts.ClaudeProjects == "" {
			opts.ClaudeProjects = filepath.Join(home, ".claude", "projects")
		}
	}
	return usage.NewQuotaReader(opts)
}

func (s *Server) getUsage(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	query := r.URL.Query()
	window := usage.Window("7d")
	if query.Has("window") {
		window = usage.Window(query.Get("window"))
	}
	now := time.Now().UTC()
	since, ok := window.Bounds(now)
	if !ok || len(query["window"]) > 1 {
		return nil, badRequest("Usage window must be today, 7d, 30d, or all")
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
	store, ok := s.store.(usageStore)
	if !ok {
		return nil, failure(http.StatusServiceUnavailable, "Usage ledger is unavailable")
	}
	ledgerCtx, ledgerCancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer ledgerCancel()
	ledger, err := store.UsageLedger(ledgerCtx, since, now)
	if err != nil {
		return nil, err
	}
	quotaTimeout := 4 * time.Second
	if refreshQuota {
		quotaTimeout = max(quotaTimeout, s.quotas.AgyTimeout()+2*time.Second)
	}
	quotaCtx, quotaCancel := context.WithTimeout(r.Context(), quotaTimeout)
	defer quotaCancel()
	readQuotas := s.quotas.CachedSnapshots
	if allowProbe {
		readQuotas = func(ctx context.Context) []usage.Quota {
			return s.quotas.Snapshots(ctx, refreshQuota)
		}
	}
	return response{
		"window": window, "generated_at": now, "ledger": ledger,
		"quotas": readQuotas(quotaCtx),
	}, nil
}
