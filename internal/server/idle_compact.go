package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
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
}

var defaultIdleCompactPolicy = IdleCompactPolicy{
	IdleMinutes: 12, MinTokens: 150000, MinRatio: .40, CooldownMinutes: 60,
}

func (p IdleCompactPolicy) valid() bool {
	return p.IdleMinutes >= 5 && p.IdleMinutes <= 1440 &&
		p.MinTokens >= 10000 && p.MinTokens <= 2000000 &&
		p.MinRatio >= .10 && p.MinRatio <= .95 &&
		p.CooldownMinutes >= 5 && p.CooldownMinutes <= 1440
}

type idleCompactStatus struct {
	Policy          IdleCompactPolicy `json:"policy"`
	ActiveCompacts  int               `json:"active_compacts"`
	LastScanAt      *time.Time        `json:"last_scan_at"`
	LastCompactedAt *time.Time        `json:"last_compacted_at"`
	LastError       string            `json:"last_error"`
}

type idleCompactState struct {
	mu        sync.Mutex
	status    idleCompactStatus
	scanning  bool
	attempted map[string]time.Time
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
			return nil, badRequest("Expected 5–1440 idle and cooldown minutes, 10000–2000000 tokens and a ratio of 0.10–0.95")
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
	return d.status, nil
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
	if !p.Enabled || d.scanning || d.status.ActiveCompacts != 0 || ctx.Err() != nil {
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
		if errors.Is(err, orchestrator.ErrGuardPaused) || errors.Is(err, model.ErrCompactConflict) || errors.Is(err, orchestrator.ErrThreadNotFound) {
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
