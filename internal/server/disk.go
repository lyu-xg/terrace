package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

type diskPolicy struct {
	Enabled           bool `json:"enabled"`
	TempEnabled       bool `json:"tmp_enabled"`
	SystemTemp        bool `json:"system_tmp"`
	TempHours         int  `json:"tmp_hours"`
	ResolvedIdleHours int  `json:"resolved_idle_hours"`
	Idle              int  `json:"idle_days"`
	Retention         int  `json:"retention_days"`
	Warning           int  `json:"warning_percent"`
	CompactEnabled    bool `json:"compact_enabled"`
	CompactDays       int  `json:"compact_after_days"`
	RotateEnabled     bool `json:"backup_rotate_enabled"`
	KeepPre           int  `json:"backup_keep_pre_upgrade"`
	KeepDaily         int  `json:"backup_keep_daily"`
	KeepWeekly        int  `json:"backup_keep_weekly"`
}

func (p *diskPolicy) defaultResolvedHours() {
	if p.ResolvedIdleHours == 0 {
		p.ResolvedIdleHours = defaultDiskPolicy.ResolvedIdleHours
	}
}

func (p diskPolicy) valid() bool {
	if p.ResolvedIdleHours < 1 || p.ResolvedIdleHours > 8760 {
		return false
	}
	if p.CompactDays < 1 || p.CompactDays > 3650 || p.KeepPre < 0 || p.KeepPre > 3650 ||
		p.KeepDaily < 0 || p.KeepDaily > 3650 || p.KeepWeekly < 0 || p.KeepWeekly > 3650 {
		return false
	}
	return p.TempHours >= 1 && p.TempHours <= 8760 && p.Idle >= 1 && p.Idle <= 3650 && p.Retention >= 1 && p.Retention <= 3650 && p.Warning >= 1 && p.Warning <= 99
}

var defaultDiskPolicy = diskPolicy{Idle: 3, ResolvedIdleHours: 24, Retention: 30, Warning: 10, TempEnabled: true, TempHours: 24,
	CompactDays: 7, KeepPre: 3, KeepDaily: 7, KeepWeekly: 4}

type diskRow struct {
	Project string `json:"project"`
	Thread  string `json:"thread"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Bytes   int64  `json:"bytes"`
	Reason  string `json:"reason"`
}

type diskSnapshot struct {
	Temp    tempSweep        `json:"tmp"`
	At      time.Time        `json:"at"`
	Free    uint64           `json:"free"`
	Used    uint64           `json:"used"`
	Sizes   map[string]int64 `json:"sizes"`
	Rows    []diskRow        `json:"rows"`
	Partial bool             `json:"partial"`
}

type diskRun struct {
	Temp       tempSweep      `json:"tmp"`
	Skipped    int            `json:"skipped"`
	Orphans    int            `json:"orphans"`
	Reasons    map[string]int `json:"skipped_reasons"`
	At         time.Time      `json:"at"`
	Mode       string         `json:"mode"`
	Removed    int            `json:"removed"`
	Eligible   int            `json:"eligible"`
	Reconciled int            `json:"reconciled"`
	Expired    int            `json:"expired"`
	Failed     bool           `json:"failed"`
}

type diskState struct {
	retentionMu     sync.Mutex
	retention       *retentionReport
	retentionFailed bool
	freeBytes       func(string) (uint64, error)
	mu              sync.Mutex
	policy          diskPolicy
	snapshot        *diskSnapshot
	last            *diskRun
	running         bool
	requests        chan string
	warned          bool
}

func (s *Server) diskRoutes(mux *http.ServeMux) {
	d := &s.disk
	d.requests = make(chan string, 1)
	d.policy = defaultDiskPolicy
	saved := defaultDiskPolicy
	if b, e := os.ReadFile(filepath.Join(s.cfg.DataDir, "janitor.json")); e == nil && json.Unmarshal(b, &saved) == nil {
		saved.defaultResolvedHours()
		if saved.valid() {
			d.policy = saved
		}
	}
	var last diskRun
	if b, e := os.ReadFile(filepath.Join(s.cfg.DataDir, "janitor-last.json")); e == nil && json.Unmarshal(b, &last) == nil {
		d.last = &last
	}
	route(mux, "GET /api/disk", func(w http.ResponseWriter, r *http.Request) (any, error) {
		w.Header().Set("Cache-Control", "no-store")
		if err := s.checkDiskAccess(r); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		return response{"policy": d.policy, "snapshot": d.snapshot, "last": d.last, "running": d.running,
			"retention": d.retention, "retention_failed": d.retentionFailed}, nil
	})
	route(mux, "POST /api/disk", s.diskAction)
}

func saveDiskJSON(dir, name string, value any) error {
	f, err := os.CreateTemp(dir, ".janitor-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(value)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// With no configured owner, keep the existing read-only panel and require
// a direct SSO approval actor for every action. A configured owner gates both.
func (s *Server) checkDiskAccess(r *http.Request) error {
	if owner := instanceOwnerSubject(); owner != "" {
		if !s.isInstanceOwner(r, owner) {
			return forbidden("Disk usage is restricted to the instance owner")
		}
		return nil
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	_, err := s.approvalActor(r)
	return err
}

func (s *Server) diskAction(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.checkDiskAccess(r); err != nil {
		return nil, err
	}
	var req struct {
		Mode   string     `json:"mode"`
		Policy diskPolicy `json:"policy"`
	}
	req.Policy = diskPolicy{TempHours: defaultDiskPolicy.TempHours, CompactDays: defaultDiskPolicy.CompactDays,
		KeepPre: defaultDiskPolicy.KeepPre, KeepDaily: defaultDiskPolicy.KeepDaily, KeepWeekly: defaultDiskPolicy.KeepWeekly}
	if err := decodeBody(w, r, &req, jsonLimit, false); err != nil {
		return nil, err
	}
	d := &s.disk
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.running {
		return nil, failure(http.StatusConflict, "Disk scan in progress")
	}
	switch req.Mode {
	case "settings":
		req.Policy.defaultResolvedHours()
		if !req.Policy.valid() {
			return nil, badRequest("Expected 1–3650 days, 0–3650 backups per tier, 1–8760 hours for resolved workers and temporary files and a warning threshold of 1–99")
		}
		if err := saveDiskJSON(s.cfg.DataDir, "janitor.json", req.Policy); err != nil {
			return nil, err
		}
		d.policy = req.Policy
	case "dry", "real", "retention", "compact", "rotate-backups":
	default:
		return nil, badRequest("Unknown disk action")
	}
	d.running = true
	d.requests <- req.Mode
	return response{"running": true}, nil
}

// MonitorDisk serializes background scans and manual runs. HTTP only reads
// immutable snapshots. An operator preview never writes the manifest or policy.
func (s *Server) MonitorDisk(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	s.monitorDisk(ctx, ticker.C)
}

func (s *Server) monitorDisk(ctx context.Context, ticks <-chan time.Time) {
	d := &s.disk
	mode := "scheduled"
	for ctx.Err() == nil {
		d.mu.Lock()
		policy := d.policy
		if mode == "scheduled" && d.running {
			mode = <-d.requests
		}
		d.running = true
		d.mu.Unlock()
		var options retentionRequest
		actor := "direct-sso"
		switch mode {
		case "scheduled":
			s.autoResolveDone(ctx)
			s.autoResolveStaleTopics(ctx)
			actor = "scheduled"
			options.Compact, options.Rotate = policy.CompactEnabled, policy.RotateEnabled
		case "compact":
			options.Compact = true
		case "rotate-backups":
			options.Rotate = true
		}
		options.Apply = options.Compact || options.Rotate
		retention, retentionErr := s.monitorRetention(ctx, policy, options, actor)
		if retentionErr != nil && ctx.Err() == nil {
			slog.Warn("disk retention", "error", retentionErr)
		}
		real := mode == "real" || mode == "scheduled" && policy.Enabled
		snap, run := s.scanDisk(ctx, policy, real)
		if real {
			run.Mode = "real"
			if saveDiskJSON(s.cfg.DataDir, "janitor-last.json", run) != nil {
				run.Failed = true
			}
			snap, _ = s.scanDisk(ctx, policy, false)
		}
		if mode == "scheduled" && snap.Free+snap.Used > 0 {
			low := float64(snap.Free)*100 < float64(snap.Free+snap.Used)*float64(policy.Warning)
			if !low {
				d.warned = false
			} else if !d.warned && s.notify != nil {
				d.warned = s.notify.LowDisk(ctx, policy.Warning)
			}
		}
		d.mu.Lock()
		d.snapshot = snap
		d.retention, d.retentionFailed = retention, retentionErr != nil
		if real || mode == "dry" {
			d.last = run
		}
		d.running = false
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			mode = "scheduled"
		case mode = <-d.requests:
		}
	}
}

func treeSize(ctx context.Context, path string, newest *time.Time) (int64, bool) {
	var bytes int64
	partial := false
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			partial = true
			return nil
		}
		if newest != nil || d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				partial = true
			} else {
				if newest != nil && info.ModTime().After(*newest) {
					*newest = info.ModTime()
				}
				if info.Mode().IsRegular() {
					bytes += info.Size()
				}
			}
		}
		return nil
	})
	return bytes, partial || err != nil
}

type checkoutSize struct {
	bytes   int64
	newest  time.Time
	partial bool
}

// Count each managed checkout once and reuse the same measurement for its
// row, the worktree subtotal and (for default storage) the data total.
func (s *Server) measure(ctx context.Context, real bool) (*diskSnapshot, map[string]checkoutSize) {
	snap := &diskSnapshot{At: time.Now().UTC(), Sizes: map[string]int64{"tmp": 0}}
	checkouts := map[string]checkoutSize{}
	root := s.cfg.WorktreesDir
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			snap.Partial = true
			return nil
		}
		if d.IsDir() && filepath.Dir(filepath.Dir(path)) == root {
			var newest time.Time
			size, partial := treeSize(ctx, path, &newest)
			checkouts[path] = checkoutSize{size, newest, partial}
			snap.Partial = snap.Partial || partial
			snap.Sizes["worktrees"] += size
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				snap.Sizes["worktrees"] += info.Size()
			} else {
				snap.Partial = true
			}
		}
		return nil
	})
	snap.Partial = snap.Partial || err != nil
	if real {
		return snap, checkouts
	}
	var stat unix.Statfs_t
	if unix.Statfs("/", &stat) == nil {
		snap.Free = uint64(stat.Bavail) * uint64(stat.Bsize)
		snap.Used = uint64(stat.Blocks-stat.Bfree) * uint64(stat.Bsize)
	} else {
		snap.Partial = true
	}
	entries, err := os.ReadDir(s.cfg.DataDir)
	if err != nil {
		snap.Partial = true
	}
	for _, e := range entries {
		path := filepath.Join(s.cfg.DataDir, e.Name())
		if path == root {
			snap.Sizes["total"] += snap.Sizes["worktrees"]
			continue
		}
		size, partial := treeSize(ctx, path, nil)
		snap.Partial = snap.Partial || partial
		snap.Sizes["total"] += size
		switch e.Name() {
		case "archive", "backups", "uploads", "tmp":
			snap.Sizes[e.Name()] += size
		case "projects.db", "projects.db-wal", "projects.db-shm":
			snap.Sizes["db"] += size
		}
	}
	return snap, checkouts
}

var archiveID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

type manifestRow struct {
	Temp *tempSweep `json:"tmp,omitempty"`
	diskRow
	At      time.Time `json:"at"`
	Path    string    `json:"path"`
	Archive string    `json:"archive"`
	Bundle  string    `json:"bundle,omitempty"`
}

func appendManifest(root string, row any) error {
	f, err := os.OpenFile(filepath.Join(root, "manifest.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = json.NewEncoder(f).Encode(row); err != nil {
		return err
	}
	return f.Sync()
}

func ensurePrivateDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return errors.New("unsafe archive path")
	}
	return nil
}

func (s *Server) scanDisk(ctx context.Context, p diskPolicy, real bool) (*diskSnapshot, *diskRun) {
	snap, checkouts := s.measure(ctx, real)
	run := &diskRun{At: snap.At, Mode: "dry", Reasons: map[string]int{}}
	root := filepath.Join(s.cfg.DataDir, "archive")
	if real {
		if ensurePrivateDir(root) != nil {
			run.Failed = true
			return snap, run
		}
		run.Expired, run.Failed = expireArchives(ctx, root, snap.At.AddDate(0, 0, -p.Retention))
	}
	// Walk the measured directories, including those whose thread or project
	// was deleted. A failed database read must never imply an orphan.
	active := processPaths(ctx)
	missing, ok := s.protectWorkspaces(active, real)
	if !ok {
		snap.Partial, run.Failed = true, true
		return snap, run
	}
	for _, t := range missing {
		if ctx.Err() != nil {
			run.Failed = true
			return snap, run
		}
		// busy resolves symlinks and treats every absent path as busy.
		if active[t.GitDir()] {
			continue
		}
		updated, err := s.orch.JanitorMissing(ctx, t)
		if err != nil {
			run.Failed = true
		} else if updated {
			run.Reconciled++
			entry := manifestRow{
				diskRow: diskRow{Project: t.ProjectID, Thread: t.ID, Status: t.Status, Reason: "reconciled"},
				At:      snap.At, Path: t.GitDir(),
			}
			if appendManifest(root, entry) != nil {
				run.Failed = true
				return snap, run
			}
		}
	}
	cutoff := snap.At.AddDate(0, 0, -p.Idle)
	resolvedCutoff := snap.At.Add(-time.Duration(p.ResolvedIdleHours) * time.Hour)
	for path, size := range checkouts {
		if ctx.Err() != nil {
			run.Failed = true
			return snap, run
		}
		id, project := filepath.Base(path), filepath.Base(filepath.Dir(path))
		if !archiveID.MatchString(project) || !archiveID.MatchString(id) {
			continue
		}
		dir := filepath.Join(root, project)
		entry := manifestRow{diskRow: diskRow{Project: project, Thread: id, Bytes: size.bytes}, At: snap.At, Path: path, Archive: filepath.Join(dir, id+".tar.zst")}
		t, err := s.store.GetThread(id)
		if err == nil && t == nil {
			entry.Status = "orphan"
			run.Orphans++
		} else if t != nil && t.ProjectID == project {
			entry.Status, entry.Title = t.Status, t.Title
		}
		bundle := filepath.Join(dir, id+".bundle")
		recordBundle := func() {
			if info, err := os.Lstat(bundle); err == nil && info.Mode().IsRegular() {
				entry.Bundle = bundle
			}
		}
		plan := model.JanitorPlan{DryRun: !real, Archive: entry.Archive, Bundle: bundle, BeforeRemove: func() error {
			if processPaths(ctx).busy(path) || ctx.Err() != nil {
				return errors.New("checkout in use")
			}
			if t == nil {
				// Recheck the orphan grace period after the archive build.
				var newest time.Time
				if _, partial := treeSize(ctx, path, &newest); partial || newest != size.newest {
					return errors.New("orphan changed")
				}
			}
			recordBundle()
			entry.Reason = "prepared"
			entry.Title = ""
			return appendManifest(root, entry)
		}}
		switch {
		case err != nil || size.partial:
			entry.Reason = "unverified"
		case t != nil && (t.ProjectID != project || t.WorkspaceMode != "worktree" || t.GitDir() != path || t.WorktreeCleaned):
			entry.Reason = "protected"
		case t == nil && (!strings.HasPrefix(project, "proj_") || !strings.HasPrefix(id, "thr_")):
			entry.Reason = "protected"
		case active.busy(path):
			entry.Reason = "busy"
		case t == nil && (size.newest.IsZero() || !size.newest.Before(cutoff)):
			entry.Reason = "recent"
		case real && ensurePrivateDir(dir) != nil:
			entry.Reason = "unverified"
		case t == nil:
			entry.Reason = s.orch.JanitorOrphan(ctx, project, id, plan)
		default:
			entry.Reason = s.orch.Janitor(ctx, *t, cutoff, resolvedCutoff, plan)
		}
		switch entry.Reason {
		case "removed", "record", "prune":
			run.Removed++
			run.Failed = run.Failed || entry.Reason != "removed"
		case "eligible":
			run.Eligible++
		default:
			run.Skipped++
			run.Reasons[entry.Reason]++
			switch entry.Reason {
			case "archive", "audit", "unverified", "changed":
				run.Failed = true
			}
		}
		if real {
			entry.Title = ""
			recordBundle()
			if _, err := os.Lstat(entry.Archive); err != nil {
				entry.Archive = ""
			}
			if appendManifest(root, entry) != nil {
				run.Failed = true
				return snap, run
			}
		}
		snap.Rows = append(snap.Rows, entry.diskRow)
	}
	if p.TempEnabled && ctx.Err() == nil {
		s.scanTemp(ctx, p, root, real, active, run)
		snap.Temp = run.Temp
	}
	sort.Slice(snap.Rows, func(i, j int) bool { return snap.Rows[i].Bytes > snap.Rows[j].Bytes })
	return snap, run
}

func expireArchives(ctx context.Context, root string, cutoff time.Time) (int, bool) {
	count := 0
	failed := false
	dirs, err := os.ReadDir(root)
	if err != nil {
		return 0, true
	}
	for _, dir := range dirs {
		if !dir.IsDir() || !strings.HasPrefix(dir.Name(), "proj_") || !archiveID.MatchString(dir.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, dir.Name()))
		if err != nil {
			failed = true
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return count, true
			}
			id, ok := strings.CutSuffix(entry.Name(), ".tar.zst")
			if !ok {
				id, ok = strings.CutSuffix(entry.Name(), ".bundle")
			}
			if !ok || !strings.HasPrefix(id, "thr_") || !archiveID.MatchString(id) || !entry.Type().IsRegular() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				failed = true
				continue
			}
			if !info.ModTime().Before(cutoff) {
				continue
			}
			path := filepath.Join(root, dir.Name(), entry.Name())
			if os.Remove(path) != nil {
				failed = true
				continue
			}
			count++
			if appendManifest(root, manifestRow{diskRow: diskRow{Thread: id, Project: dir.Name(), Bytes: info.Size(), Reason: "expired"}, At: time.Now().UTC(), Path: path, Archive: path}) != nil {
				failed = true
			}
		}
	}
	return count, failed
}
