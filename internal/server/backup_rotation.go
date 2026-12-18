package server

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Match backup-db's UTC format exactly. Version directories use release tags.
// Sidecars are managed only as part of a regular primary file's group.
const backupStamp = "20060102-150405Z"

var preUpgrade = regexp.MustCompile(`^pre-v?[0-9]+\.[0-9]+\.[0-9]+-([0-9]{8}-[0-9]{6}Z)$`)

type backupReport struct {
	ManagedBytes     int64 `json:"managed_bytes"`
	UnmanagedBytes   int64 `json:"unmanaged_bytes"`
	ReclaimableBytes int64 `json:"reclaimable_bytes"`
	Kept             int   `json:"kept"`
	Candidates       int   `json:"candidates"`
	Removed          int   `json:"removed"`
}

type backupGroup struct {
	at    time.Time
	dir   string
	files []string
}

// Use disjoint UTC slots: today's daily slot and preceding days, then
// seven-day windows before the daily horizon. Pre-upgrade copies have their
// own quota. Protect future timestamps in case of a clock correction.
func rotationPlan(groups []backupGroup, p diskPolicy, now time.Time) []backupGroup {
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].at.Equal(groups[j].at) {
			return groups[i].files[0] > groups[j].files[0]
		}
		return groups[i].at.After(groups[j].at)
	})
	var obsolete []backupGroup
	slots := map[int]bool{}
	pre := 0
	for i, g := range groups {
		age := int(now.UTC().Truncate(24*time.Hour).Sub(g.at.Truncate(24*time.Hour)) / (24 * time.Hour))
		keep := i == 0 || g.at.After(now)
		if g.dir != "" {
			pre++
			keep = keep || pre <= p.KeepPre
		} else if age >= 0 && age < p.KeepDaily+7*p.KeepWeekly {
			slot := age
			if age >= p.KeepDaily {
				slot = p.KeepDaily + (age-p.KeepDaily)/7
			}
			keep = keep || !slots[slot]
			slots[slot] = true
		}
		if !keep {
			obsolete = append(obsolete, g)
		}
	}
	return obsolete
}

func rotateBackups(ctx context.Context, dir string, p diskPolicy, now time.Time, apply bool) (backupReport, error) {
	var r backupReport
	path := filepath.Join(dir, "backups")
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if !info.IsDir() {
		return r, errors.New("unsafe backups directory")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return r, err
	}
	defer root.Close()
	files := map[string]fs.FileInfo{}
	children := map[string]int{}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		children[filepath.Dir(name)]++
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		r.UnmanagedBytes += fi.Size()
		if strings.Count(name, "/") <= 1 {
			files[name] = fi
		}
		return nil
	})
	if err != nil {
		return r, err
	}
	var groups []backupGroup
	for name := range files {
		var g backupGroup
		var stamp string
		switch {
		case filepath.Dir(name) == "." && strings.HasPrefix(name, "projects-") && strings.HasSuffix(name, ".db"):
			stamp = strings.TrimSuffix(strings.TrimPrefix(name, "projects-"), ".db")
		case filepath.Base(name) == "projects.db":
			g.dir = filepath.Dir(name)
			m := preUpgrade.FindStringSubmatch(g.dir)
			if m == nil {
				continue
			}
			stamp = m[1]
		default:
			continue
		}
		g.at, err = time.Parse(backupStamp, stamp)
		if err != nil || g.at.Format(backupStamp) != stamp {
			continue
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if files[name+suffix] != nil {
				g.files = append(g.files, name+suffix)
			}
		}
		// Leave the entire directory alone when other entries coexist.
		if g.dir != "" && children[g.dir] != len(g.files) {
			continue
		}
		for _, file := range g.files {
			r.ManagedBytes += files[file].Size()
			r.UnmanagedBytes -= files[file].Size()
		}
		groups = append(groups, g)
	}
	obsolete := rotationPlan(groups, p, now)
	r.Kept = len(groups) - len(obsolete)
	r.Candidates = len(obsolete)
	for _, g := range obsolete {
		for _, name := range g.files {
			r.ReclaimableBytes += files[name].Size()
		}
		if !apply {
			continue
		}
		if err := ctx.Err(); err != nil {
			return r, err
		}
		for _, name := range g.files {
			current, err := root.Lstat(name)
			if err != nil || !os.SameFile(current, files[name]) || current.Size() != files[name].Size() || !current.ModTime().Equal(files[name].ModTime()) {
				return r, errors.New("backup changed during rotation")
			}
		}
		// Never recurse on removal, including if a new file has appeared.
		for _, name := range g.files {
			if err := root.Remove(name); err != nil {
				return r, err
			}
		}
		if g.dir != "" {
			if err := root.Remove(g.dir); err != nil {
				return r, err
			}
		}
		r.Removed++
	}
	return r, nil
}
