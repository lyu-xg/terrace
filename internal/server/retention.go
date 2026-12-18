package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"golang.org/x/sys/unix"
)

type retentionRequest struct {
	Apply   bool `json:"apply"`
	Compact bool `json:"compact"`
	Rotate  bool `json:"rotate_backups"`
	Vacuum  bool `json:"vacuum"`
}

type retentionReport struct {
	DryRun         bool            `json:"dry_run"`
	DBBytes        int64           `json:"db_bytes"`
	WALBytes       int64           `json:"wal_bytes"`
	FreelistBytes  int64           `json:"freelist_bytes"`
	FreeBytes      uint64          `json:"free_bytes"`
	VacuumRequired uint64          `json:"vacuum_required_bytes"`
	Busy           bool            `json:"active_turns"`
	VacuumReady    bool            `json:"vacuum_ready"`
	Vacuumed       bool            `json:"vacuumed"`
	CompactDays    int             `json:"compact_after_days"`
	Compact        db.CompactStats `json:"compact"`
	Backups        backupReport    `json:"backups"`
	Backup         string          `json:"backup,omitempty"`
}

func availableBytes(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}

// Only registered on the root-authenticated operator listener. The disk
// panel has a separate allowlist which deliberately excludes VACUUM.
func (s *Server) operatorRetention(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	var req retentionRequest
	if r.URL.RawQuery != "" {
		return nil, badRequest("Use a JSON request body for retention options")
	}
	if r.Method == http.MethodPost {
		if err := decodeBody(w, r, &req, 4096, false); err != nil {
			return nil, err
		}
	}
	if req.Apply && !req.Compact && !req.Rotate && !req.Vacuum {
		return nil, badRequest("Select a retention action to apply")
	}
	d := &s.disk
	d.retentionMu.Lock()
	defer d.retentionMu.Unlock()
	d.mu.Lock()
	p := d.policy
	d.mu.Unlock()
	return s.runRetention(r.Context(), p, req, "operator-uds")
}

func (s *Server) monitorRetention(ctx context.Context, p diskPolicy, req retentionRequest, actor string) (*retentionReport, error) {
	s.disk.retentionMu.Lock()
	defer s.disk.retentionMu.Unlock()
	if actor == "scheduled" {
		if store, ok := s.store.(*db.Database); ok {
			if err := store.PassiveCheckpoint(ctx); err != nil {
				return nil, err
			}
		}
	}
	if req.Apply {
		if _, err := s.runRetention(ctx, p, req, actor); err != nil {
			return nil, err
		}
	}
	return s.runRetention(ctx, p, retentionRequest{}, actor)
}

// Re-read all three sizes on each check. A backup uses free space, and
// compaction may grow the WAL or checkpoint it into the main database.
func (s *Server) vacuumPreflight(r *retentionReport, apply bool) error {
	info, err := os.Stat(s.cfg.DBPath)
	if err != nil {
		return err
	}
	r.DBBytes = info.Size()
	r.WALBytes = 0
	if wal, err := os.Stat(s.cfg.DBPath + "-wal"); err == nil {
		r.WALBytes = wal.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	free := s.disk.freeBytes
	if free == nil {
		free = availableBytes
	}
	r.FreeBytes, err = free(s.cfg.DBPath)
	if err != nil {
		return err
	}
	total := uint64(max(0, r.DBBytes) + max(0, r.WALBytes))
	r.VacuumRequired = (total*11 + 4) / 5
	r.VacuumReady = !r.Busy && r.FreeBytes >= r.VacuumRequired
	if apply && !r.VacuumReady {
		if r.Busy {
			return conflict(db.ErrActiveTurns.Error())
		}
		return conflict("VACUUM needs free space of at least 2.2 times the combined database and WAL size")
	}
	return nil
}

func (s *Server) runRetention(ctx context.Context, p diskPolicy, req retentionRequest, actor string) (*retentionReport, error) {
	store, ok := s.store.(*db.Database)
	if !ok {
		return nil, errors.New("retention requires SQLite")
	}
	now := time.Now().UTC()
	r := &retentionReport{DryRun: !req.Apply, CompactDays: p.CompactDays}
	var err error
	r.FreelistBytes, r.Busy, err = store.RetentionStats(ctx)
	if err != nil {
		return nil, err
	}
	var busy map[string]bool
	s.orch.WithTurnGuard(func(ids map[string]bool) error { busy = ids; return nil })
	r.Busy = r.Busy || len(busy) > 0
	if err := s.vacuumPreflight(r, req.Apply && req.Vacuum); err != nil {
		return nil, err
	}

	manifest := filepath.Join(s.cfg.DataDir, "housekeeping")
	logAction := func(action string, stats any) error {
		return appendManifest(manifest, response{"at": time.Now().UTC(), "actor": actor, "action": action, "backup": r.Backup, "stats": stats})
	}
	if req.Apply {
		if err := ensurePrivateDir(manifest); err != nil {
			return nil, err
		}
		if err := logAction("start", req); err != nil {
			return nil, err
		}
	}
	backup := func() error {
		if r.Backup != "" {
			return nil
		}
		dir := filepath.Join(s.cfg.DataDir, "backups")
		if err := ensurePrivateDir(dir); err != nil {
			return err
		}
		stamp := time.Now().UTC()
		name := "projects-" + stamp.Format(backupStamp) + ".db"
		// A compact and a VACUUM can be requested back-to-back. Keep the
		// backup-db naming convention without overwriting an earlier run.
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Until(stamp.Truncate(time.Second).Add(time.Second))):
				name = "projects-" + time.Now().UTC().Format(backupStamp) + ".db"
			}
		}
		result, err := db.HotBackup(ctx, s.cfg.DBPath, filepath.Join(dir, name))
		if err != nil {
			return err
		}
		r.Backup = name
		return logAction("backup", result.SizeBytes)
	}
	if !req.Apply || req.Compact {
		err = store.ScanToolBatches(ctx, now.AddDate(0, 0, -p.CompactDays), busy, func(batch db.ToolBatch) error {
			stats := batch.CompactStats
			if req.Apply {
				if err := backup(); err != nil {
					return err
				}
				err := s.orch.WithTurnGuard(func(ids map[string]bool) error {
					var err error
					stats, err = store.ApplyToolBatch(ctx, batch, ids)
					return err
				})
				if err != nil {
					return err
				}
				if err := logAction("compact", stats); err != nil {
					return err
				}
			}
			r.Compact.Messages += stats.Messages
			r.Compact.Bytes += stats.Bytes
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if req.Apply && req.Vacuum {
		if err := backup(); err != nil {
			return nil, err
		}
		err = s.orch.WithTurnGuard(func(ids map[string]bool) error {
			if len(ids) > 0 {
				return db.ErrActiveTurns
			}
			if err := s.vacuumPreflight(r, true); err != nil {
				return err
			}
			return store.VacuumIdle(ctx)
		})
		if errors.Is(err, db.ErrActiveTurns) {
			return nil, conflict(err.Error())
		}
		if err != nil {
			return nil, err
		}
		r.Vacuumed = true
		if err := logAction("vacuum", r.DBBytes); err != nil {
			return nil, err
		}
	}
	if !req.Apply || req.Rotate {
		r.Backups, err = rotateBackups(ctx, s.cfg.DataDir, p, time.Now().UTC(), req.Apply)
		if err != nil {
			return nil, err
		}
		if req.Apply {
			if err := logAction("rotate-backups", r.Backups); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}
