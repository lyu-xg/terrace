package server

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

type tempSweep struct {
	Eligible     int   `json:"eligible"`
	Bytes        int64 `json:"bytes"`
	Skipped      int   `json:"skipped"`
	Removed      int   `json:"removed"`
	RemovedBytes int64 `json:"removed_bytes"`
}

var tempMarkers = []string{".lock", ".active", ".open", ".in-progress", ".inprogress", ".in_progress", ".in-use"}

type tempItem struct {
	name string
	info fs.FileInfo
}

// Check the entire entry before unlinking anything. A recent descendant,
// marker, link, special file, mount or different owner protects the whole tree.
func tempInventory(ctx context.Context, root *os.Root, name string, cutoff time.Time, system bool, uid uint32) ([]tempItem, int64) {
	for _, suffix := range tempMarkers {
		if _, err := root.Lstat(name + suffix); !os.IsNotExist(err) {
			return nil, 0
		}
	}
	top, err := root.Lstat(name)
	if err != nil || top.Mode()&os.ModeSymlink != 0 || system && !top.IsDir() || top.Sys().(*syscall.Stat_t).Uid != uid {
		return nil, 0
	}
	parent, err := root.Stat(".")
	if err != nil {
		return nil, 0
	}
	var items []tempItem
	var bytes int64
	err = fs.WalkDir(root.FS(), name, func(path string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil || d.Type()&os.ModeSymlink != 0 {
			return fs.ErrInvalid
		}
		info, err := d.Info()
		if err != nil || !info.ModTime().Before(cutoff) || (!info.IsDir() && !info.Mode().IsRegular()) {
			return fs.ErrInvalid
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Uid != uid || stat.Dev != parent.Sys().(*syscall.Stat_t).Dev || info.IsDir() && info.Mode().Perm()&0022 != 0 {
			return fs.ErrInvalid
		}
		for _, suffix := range tempMarkers {
			if strings.HasSuffix(d.Name(), suffix) {
				return fs.ErrInvalid
			}
		}
		if d.Name() == "projects.db" || d.Name() == ".git" && (system || !strings.HasPrefix(name, "terrace-rebase-")) {
			return fs.ErrInvalid
		}
		if info.Mode().IsRegular() {
			bytes += info.Size()
		}
		items = append(items, tempItem{path, info})
		return nil
	})
	if err != nil || len(items) == 0 || !os.SameFile(items[0].info, top) {
		return nil, 0
	}
	return items, bytes
}

// Never use recursive RemoveAll in shared storage. Delete only the audited
// names, in reverse order. New arrivals keep the parent directory nonempty.
func removeTemp(ctx context.Context, root *os.Root, items []tempItem) bool {
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		info, err := root.Lstat(item.name)
		if err != nil || ctx.Err() != nil || !os.SameFile(item.info, info) || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			return false
		}
		if !info.IsDir() && (info.Size() != item.info.Size() || !info.ModTime().Equal(item.info.ModTime())) {
			return false
		}
		if root.Remove(item.name) != nil {
			return false
		}
	}
	return true
}

func sweepTemp(ctx context.Context, dir string, system bool, cutoff time.Time, real bool, active activePaths, totals *tempSweep) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !filepath.IsAbs(dir) || filepath.Clean(dir) == "/" {
		return false
	}
	if system && info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return false
	}
	ok := true
	for _, entry := range entries {
		if ctx.Err() != nil {
			return false
		}
		name := entry.Name()
		if system && (!entry.IsDir() || !strings.HasPrefix(name, "terrace-") || strings.HasPrefix(name, "terrace-exec-")) {
			continue
		}
		path := filepath.Join(dir, name)
		if entry.Type()&os.ModeSymlink != 0 || active.busy(path) {
			totals.Skipped++
			continue
		}
		items, bytes := tempInventory(ctx, root, name, cutoff, system, uint32(os.Getuid()))
		if len(items) == 0 {
			totals.Skipped++
			continue
		}
		totals.Eligible++
		totals.Bytes += bytes
		if real {
			if !removeTemp(ctx, root, items) {
				ok = false
				continue
			}
			totals.Removed++
			totals.RemovedBytes += bytes
		}
	}
	return ok
}

// A project, repository, or another worker may point into a candidate tree.
// Protect these paths even when no agent currently has a file open.
func (s *Server) protectWorkspaces(active activePaths, findMissing bool) ([]model.Thread, bool) {
	if active == nil {
		return nil, false
	}
	var missing []model.Thread
	protect := func(path string) {
		active.add(path)
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			active.add(resolved)
		}
	}
	protect(s.cfg.DataDir)
	protect(s.cfg.WorktreesDir)
	projects, err := s.store.ListProjects()
	if err != nil {
		return nil, false
	}
	for _, p := range projects {
		protect(p.WorkspacePath)
		repos, err := s.store.ListProjectRepos(p.ID)
		if err != nil {
			return nil, false
		}
		for _, repo := range repos {
			protect(repo.Path)
		}
		threads, err := s.store.ListThreads(p.ID)
		if err != nil {
			return nil, false
		}
		for _, t := range threads {
			if t.WorkspaceMode != "worktree" || t.GitDir() != filepath.Join(s.cfg.WorktreesDir, p.ID, t.ID) {
				protect(t.GitDir())
				protect(t.Workdir)
			} else if findMissing && t.Status == "resolved" && !t.WorktreeCleaned {
				if _, err := os.Lstat(t.GitDir()); os.IsNotExist(err) {
					missing = append(missing, t)
				}
			}
		}
	}
	return missing, true
}

func (s *Server) scanTemp(ctx context.Context, p diskPolicy, archive string, real bool, active activePaths, run *diskRun) {
	if real {
		active = processPaths(ctx)
		if _, ok := s.protectWorkspaces(active, false); !ok || appendManifest(archive, manifestRow{At: run.At, diskRow: diskRow{Reason: "tmp_prepared"}}) != nil {
			run.Failed = true
			return
		}
	}
	cutoff := run.At.Add(-time.Duration(p.TempHours) * time.Hour)
	ok := sweepTemp(ctx, s.cfg.TempDir(), false, cutoff, real, active, &run.Temp)
	if p.SystemTemp {
		system, err := filepath.EvalSymlinks(os.TempDir())
		managed, managedErr := filepath.EvalSymlinks(s.cfg.TempDir())
		if err != nil || managedErr != nil {
			ok = false
		} else if system != managed {
			limit := run.At.Add(-time.Duration(max(24, p.TempHours)) * time.Hour)
			ok = sweepTemp(ctx, system, true, limit, real, active, &run.Temp) && ok
		}
	}
	if real {
		reason := "tmp_sweep"
		if !ok {
			reason = "tmp_failed"
		}
		if appendManifest(archive, manifestRow{At: run.At, diskRow: diskRow{Reason: reason}, Temp: &run.Temp}) != nil {
			ok = false
		}
	}
	run.Failed = run.Failed || !ok
}
