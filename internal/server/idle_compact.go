package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

const idleCompactFile = "idle_compact.json"

type IdleCompactPolicy struct {
	Enabled         bool    `json:"enabled"`
	IdleMinutes     int     `json:"idle_minutes"`
	MinTokens       int     `json:"min_tokens"`
	MinRatio        float64 `json:"min_ratio"`
	CooldownMinutes int     `json:"cooldown_minutes"`
	WindowStart     string  `json:"window_start,omitempty"`
	WindowEnd       string  `json:"window_end,omitempty"`
}

var defaultIdleCompactPolicy = IdleCompactPolicy{
	IdleMinutes: 12, MinTokens: 150000, MinRatio: .40, CooldownMinutes: 60,
}

func (p IdleCompactPolicy) valid() bool {
	return p.IdleMinutes >= 5 && p.IdleMinutes <= 1440 &&
		p.MinTokens >= 10000 && p.MinTokens <= 2000000 &&
		p.MinRatio >= .10 && p.MinRatio <= .95 &&
		p.CooldownMinutes >= 5 && p.CooldownMinutes <= 1440 && p.validWindow()
}

func (p IdleCompactPolicy) validWindow() bool {
	if p.WindowStart == "" && p.WindowEnd == "" {
		return true
	}
	return p.WindowStart != p.WindowEnd && clockMinute(p.WindowStart) >= 0 && clockMinute(p.WindowEnd) >= 0
}

// Parse accepts single-digit hours, so check the width separately.
func clockMinute(value string) int {
	t, err := time.Parse("15:04", value)
	if len(value) != 5 || err != nil {
		return -1
	}
	return t.Hour()*60 + t.Minute()
}

func (p IdleCompactPolicy) inWindow(now time.Time, loc *time.Location) bool {
	if p.WindowStart == "" && p.WindowEnd == "" {
		return true
	}
	start, end := clockMinute(p.WindowStart), clockMinute(p.WindowEnd)
	if start < 0 || end < 0 {
		return false
	}
	local := now.In(loc)
	cur := local.Hour()*60 + local.Minute()
	if start > end {
		return cur >= start || cur < end
	}
	return cur >= start && cur < end
}

type idleCompactStatus struct {
	ServerTimezone  string            `json:"server_timezone,omitempty"`
	OutsideWindow   bool              `json:"outside_window,omitempty"`
	Policy          IdleCompactPolicy `json:"policy"`
	ActiveCompacts  int               `json:"active_compacts"`
	LastScanAt      *time.Time        `json:"last_scan_at"`
	LastCompactedAt *time.Time        `json:"last_compacted_at"`
	LastError       string            `json:"last_error"`
}

type idleCompactState struct {
	loc       *time.Location
	now       func() time.Time
	mu        sync.Mutex
	status    idleCompactStatus
	scanning  bool
	attempted map[string]time.Time
}

func (d *idleCompactState) location() *time.Location {
	if d.loc != nil {
		return d.loc
	}
	return time.Local
}

func idleCompactTimezone(local time.Time) string {
	name, offset := local.Zone()
	zone := "UTC"
	if offset != 0 {
		zone += local.Format("-07:00")
	}
	if name == "" || name == "Local" || name == zone || strings.Trim(name, "+-0123456789:") == "" {
		return zone
	}
	return name + " (" + zone + ")"
}

func (s *Server) idleCompactRoutes(mux *http.ServeMux) {
	d := &s.idleCompact
	d.attempted = make(map[string]time.Time)
	d.status.Policy = defaultIdleCompactPolicy
	p := defaultIdleCompactPolicy
	if b, err := os.ReadFile(filepath.Join(s.cfg.DataDir, idleCompactFile)); err == nil {
		if json.Unmarshal(b, &p) == nil && p.valid() {
			d.status.Policy = p
		} else {
			d.status.LastError = "Invalid idle compact policy"
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		d.status.LastError = "Cannot read idle compact policy"
	}
	route(mux, "GET /api/settings/idle-compact", s.idleCompactSettings)
	route(mux, "PUT /api/settings/idle-compact", s.idleCompactSettings)
}

func (s *Server) idleCompactSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.checkDiskAccess(r); err != nil {
		return nil, err
	}
	var policy IdleCompactPolicy
	if r.Method == http.MethodPut {
		if err := decodeBody(w, r, &policy, jsonLimit, false); err != nil {
			return nil, err
		}
		if !policy.valid() {
			return nil, badRequest("Expected 5–1440 idle and cooldown minutes, 10000–2000000 tokens and a ratio of 0.10–0.95. Leave both window times empty or provide two distinct 24-hour times (HH:MM).")
		}
	}
	d := &s.idleCompact
	d.mu.Lock()
	defer d.mu.Unlock()
	if r.Method == http.MethodPut {
		if err := saveDiskJSON(s.cfg.DataDir, idleCompactFile, policy); err != nil {
			return nil, err
		}
		d.status.Policy = policy
		d.status.LastError = ""
	}
	now := time.Now
	if d.now != nil {
		now = d.now
	}
	at, loc := now(), d.location()
	status := d.status
	status.ServerTimezone = idleCompactTimezone(at.In(loc))
	status.OutsideWindow = status.Policy.Enabled && status.Policy.WindowStart != "" && !status.Policy.inWindow(at, loc)
	return status, nil
}

func (s *Server) MonitorIdleCompact(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.ScanIdleCompactOnce(ctx, now)
		}
	}
}

// ScanIdleCompactOnce reserves at most one turn. Check policy again after
// the read-only scan so a concurrent Settings change takes effect immediately.
func (s *Server) ScanIdleCompactOnce(ctx context.Context, now time.Time) {
	d := &s.idleCompact
	d.mu.Lock()
	p := d.status.Policy
	if !p.Enabled || d.scanning || d.status.ActiveCompacts != 0 || ctx.Err() != nil || !p.inWindow(now, d.location()) {
		d.mu.Unlock()
		return
	}
	d.scanning = true
	d.status.LastScanAt = &now
	d.mu.Unlock()

	guard := model.IdleCompactGuard{
		IdleBefore: now.Add(-time.Duration(p.IdleMinutes) * time.Minute),
		MinTokens:  p.MinTokens, MinRatio: p.MinRatio,
	}
	ids, err := s.store.IdleCompactCandidates(ctx, guard)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scanning = false
	if ctx.Err() != nil || p != d.status.Policy {
		return
	}
	if err != nil {
		d.status.LastError = "Idle compact scan failed"
		return
	}
	for id, at := range d.attempted {
		if now.Sub(at) >= 24*time.Hour {
			delete(d.attempted, id)
		}
	}
	for _, id := range ids {
		if now.Sub(d.attempted[id]) < time.Duration(p.CooldownMinutes)*time.Minute {
			continue
		}
		err := s.orch.StartIdleCompact(ctx, id, guard, d.finished)
		if errors.Is(err, orchestrator.ErrDriverUnavailable) || errors.Is(err, orchestrator.ErrGuardPaused) || errors.Is(err, model.ErrCompactConflict) || errors.Is(err, orchestrator.ErrThreadNotFound) {
			continue
		}
		d.attempted[id] = now
		if err != nil {
			d.status.LastError = "Cannot start idle compact"
			return
		}
		d.status.ActiveCompacts = 1
		return
	}
}

func (d *idleCompactState) finished(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.ActiveCompacts = 0
	switch {
	case err == nil:
		now := time.Now().UTC()
		d.status.LastCompactedAt = &now
		d.status.LastError = ""
	case !errors.Is(err, context.Canceled) && !errors.Is(err, model.ErrCompactConflict):
		// Do not expose driver stderr or transcript content in Settings.
		d.status.LastError = "Idle compact failed"
	}
}
