package server

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func (s *Server) createWorkspaceRoute(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Path    string `json:"path"`
		InitGit *bool  `json:"init_git"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	workspace, err := s.createWorkspace(body.Path, defaultBool(body.InitGit), nil)
	return response{"workspace": workspace}, err
}

type workspaceInfo struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsGit   bool   `json:"is_git"`
	Created bool   `json:"created"`
}

// A failed promotion owns only directories it actually created. Leave
// existing or replaced directories and any unrelated new files alone.
type workspaceRollback struct {
	dirs []createdDir
	git  string
}

type createdDir struct {
	path string
	info os.FileInfo
}

func (r *workspaceRollback) cleanup() {
	for i := len(r.dirs) - 1; i >= 0; i-- {
		dir := r.dirs[i]
		if !samePath(dir.path, dir.info) {
			continue
		}
		if r.git == dir.path {
			root, err := os.OpenRoot(dir.path)
			if err != nil {
				continue
			}
			if info, err := root.Stat("."); err == nil && os.SameFile(info, dir.info) {
				if err := root.RemoveAll(".git"); err != nil {
					slog.Warn("remove staged Git metadata", "error", err)
				}
			}
			root.Close()
		}
		if err := os.Remove(dir.path); err != nil && !os.IsNotExist(err) {
			slog.Warn("remove staged workspace", "error", err)
		}
	}
}

func (s *Server) createWorkspace(path string, initGit bool, rollback *workspaceRollback) (workspaceInfo, error) {
	var result workspaceInfo
	path = strings.TrimSpace(path)
	switch path {
	case "", ".", "..", "/":
		return result, badRequest("Enter a workspace folder name or path")
	}

	s.workspaceMu.Lock()
	defer s.workspaceMu.Unlock()
	root, err := canonicalPath(s.cfg.WorkspaceScanRoot)
	if err != nil {
		return result, fmt.Errorf("resolve workspace scan root: %w", err)
	}
	path = expandHome(path)
	if !filepath.IsAbs(path) {
		path = joinUnclean(root, path)
	}
	target, err := canonicalPath(path)
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, errDanglingSymlink) {
		return result, conflict("A file already exists at this path")
	}
	if err != nil {
		return result, badRequest("Invalid workspace path")
	}
	if privateChatPath(s.cfg.DataDir, target) {
		return result, forbidden("Cannot use private chat storage as a workspace")
	}
	if target == root || !inside(root, target) {
		return result, forbidden("Workspace must be inside " + root)
	}

	dir, created, err := walkDirectory(target, true, true, rollback)
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return result, conflict("A file already exists at this path")
	}
	if err != nil {
		return result, fmt.Errorf("could not create workspace: %w", err)
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return result, err
	}
	if !samePath(target, info) {
		return result, conflict("Workspace path changed during creation")
	}
	git, err := s.worktrees.IsGitRepoAt(dir)
	if err != nil {
		return result, fmt.Errorf("inspect workspace Git: %w", err)
	}
	if initGit && !git {
		_, err := dir.Readdirnames(1)
		if err != nil && !errors.Is(err, io.EOF) {
			return result, fmt.Errorf("inspect workspace directory: %w", err)
		}
		if created || errors.Is(err, io.EOF) {
			if rollback != nil && created {
				rollback.git = target
			}
			if err := s.worktrees.InitGitRepoAt(dir); err != nil {
				return result, failure(http.StatusInternalServerError, "Could not initialize workspace Git: "+err.Error())
			}
			git, err = s.worktrees.IsGitRepoAt(dir)
			if err != nil {
				return result, fmt.Errorf("verify workspace Git: %w", err)
			}
		}
	}
	if !samePath(target, info) {
		return result, conflict("Workspace path changed during creation")
	}
	return workspaceInfo{Name: filepath.Base(target), Path: target, IsGit: git, Created: created}, nil
}

func (s *Server) projectWorkspace(path string, create, initGit bool, rollback *workspaceRollback) (string, error) {
	if create {
		ws, err := s.createWorkspace(path, initGit, rollback)
		return ws.Path, err
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return "", badRequest("Workspace directory is required")
	}
	resolved, err := canonicalPath(expandHome(path))
	if err != nil {
		return "", badRequest("Invalid workspace path")
	}
	if privateChatPath(s.cfg.DataDir, resolved) {
		return "", forbidden("Cannot use private chat storage as a workspace")
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return "", badRequest("Workspace directory does not exist: " + resolved)
	}
	return resolved, nil
}

func (s *Server) suggestWorkspaces(_ http.ResponseWriter, _ *http.Request) (any, error) {
	root, err := canonicalPath(s.cfg.WorkspaceScanRoot)
	if err != nil {
		return nil, err
	}
	suggestions := make([]response, 0, 40)
	seen := map[string]bool{}
	add := func(name, path, source string, isGit bool) {
		path, err := canonicalPath(path)
		if err != nil || privateChatPath(s.cfg.DataDir, path) || s.validateRepoScope(path) != nil {
			return
		}
		if !seen[path] && len(suggestions) < 40 {
			seen[path] = true
			suggestions = append(suggestions, response{"name": name, "path": path, "source": source, "is_git": isGit})
		}
	}
	children, _ := os.ReadDir(root)
	for _, child := range children {
		if len(suggestions) == 40 {
			break
		}
		if strings.HasPrefix(child.Name(), ".") {
			continue
		}
		path := filepath.Join(root, child.Name())
		if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
			add(child.Name(), path, "git-repo", true)
		}
	}
	return response{"workspaces": suggestions, "default_root": root}, nil
}

func expandHome(path string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if path == "~" {
			return home
		}
		if suffix, ok := strings.CutPrefix(path, "~/"); ok {
			return joinUnclean(home, suffix)
		}
	}
	return path
}

var errDanglingSymlink = errors.New("dangling symbolic link")

// canonicalPath resolves existing links and allows a missing tail. A dangling
// link is distinct from a missing entry and is never used as a creation path.
func canonicalPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = joinUnclean(wd, path)
	}
	if strings.ContainsRune(path, 0) {
		return "", unix.EINVAL
	}
	resolved := "/"
	for component := range strings.SplitSeq(path, "/") {
		switch component {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, component)
		info, err := os.Lstat(next)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return "", err
		case info.Mode()&os.ModeSymlink != 0:
			next, err = filepath.EvalSymlinks(next)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
				return "", errDanglingSymlink
			}
			if err != nil {
				return "", err
			}
		}
		resolved = next
	}
	return resolved, nil
}

// Unlike filepath.Join, this preserves ".." until earlier symlinks resolve.
func joinUnclean(base, suffix string) string {
	return strings.TrimRight(base, "/") + "/" + suffix
}

func inside(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(relative)
}

// openDirectory walks an absolute canonical path one component at a time. Every
// open and mkdir is relative to the pinned parent and rejects replaced links.
func openDirectory(path string, create bool) (*os.File, bool, error) {
	return openDirectoryHandle(path, create, true)
}

func openDirectoryHandle(path string, create, readable bool) (*os.File, bool, error) {
	return walkDirectory(path, create, readable, nil)
}

func walkDirectory(path string, create, readable bool, rollback *workspaceRollback) (*os.File, bool, error) {
	if !filepath.IsAbs(path) {
		return nil, false, unix.EINVAL
	}
	flags := directorySearchFlag | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, false, err
	}
	created := false
	current := "/"
	for component := range strings.SplitSeq(strings.Trim(path, "/"), "/") {
		if component == "" {
			continue
		}
		created = false
		next, err := unix.Openat(fd, component, flags, 0)
		if create && errors.Is(err, unix.ENOENT) {
			makeErr := unix.Mkdirat(fd, component, 0777)
			if makeErr != nil && !errors.Is(makeErr, unix.EEXIST) {
				unix.Close(fd)
				return nil, false, makeErr
			}
			created = makeErr == nil
			next, err = unix.Openat(fd, component, flags, 0)
		}
		unix.Close(fd)
		if err != nil {
			return nil, false, err
		}
		fd = next
		if rollback != nil {
			current = filepath.Join(current, component)
			if created {
				// Record the pinned inode, even if the path is replaced.
				copyFD, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
				if err != nil {
					unix.Close(fd)
					return nil, false, err
				}
				pinned := os.NewFile(uintptr(copyFD), current)
				info, err := pinned.Stat()
				pinned.Close()
				if err != nil {
					unix.Close(fd)
					return nil, false, err
				}
				rollback.dirs = append(rollback.dirs, createdDir{current, info})
			}
		}
	}
	if !readable {
		return os.NewFile(uintptr(fd), path), created, nil
	}
	defer unix.Close(fd)
	// Use openat(".") to preserve the identity of the resolved directory.
	readFD, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, false, err
	}
	return os.NewFile(uintptr(readFD), path), created, nil
}

func samePath(path string, info os.FileInfo) bool {
	if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
		return false
	}
	current, err := os.Stat(path)
	return err == nil && os.SameFile(info, current)
}
