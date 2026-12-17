package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Keep paths in memory only. A process may hold an output open long after
// the last write, or use a checkout as its working directory without a turn.
type activePaths map[string]bool

func (paths activePaths) add(path string) {
	if !filepath.IsAbs(path) {
		return
	}
	for path != "/" && !paths[path] {
		paths[path] = true
		path = filepath.Dir(path)
	}
}

func (paths activePaths) busy(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return paths == nil || err != nil || paths[resolved]
}

func processPaths(ctx context.Context) activePaths {
	paths := activePaths{}
	if runtime.GOOS != "linux" {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "lsof", "-nP", "-F0n", "-u", strconv.Itoa(os.Getuid())).Output()
		if err != nil {
			return nil
		}
		for field := range strings.SplitSeq(string(out), "\x00") {
			if name, ok := strings.CutPrefix(field, "n"); ok {
				paths.add(name)
			}
		}
		return paths
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, p := range procs {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		// A process can exit or close a descriptor between listing and
		// readlink. Only paths visible to the service can be inspected.
		dir := filepath.Join("/proc", p.Name())
		for _, name := range []string{"cwd", "exe"} {
			path, _ := os.Readlink(filepath.Join(dir, name))
			paths.add(path)
		}
		fds, _ := os.ReadDir(filepath.Join(dir, "fd"))
		for _, fd := range fds {
			path, _ := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			paths.add(path)
		}
	}
	return paths
}
