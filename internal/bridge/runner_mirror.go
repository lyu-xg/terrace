package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// LocalGitDir resolves both normal and linked checkouts, without running
// status (which could refresh the user's index) or changing any refs.
func LocalGitDir(ctx context.Context, path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.New("expected a clean absolute repository path")
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", errors.New("expected an existing repository directory")
	}
	common, err := git(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || !filepath.IsAbs(common) {
		return "", errors.New("expected a Git repository")
	}
	// Don't silently discover a parent repository for a mistyped mapping.
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		bare, err := os.Stat(common)
		if err != nil || !os.SameFile(info, bare) {
			return "", errors.New("expected a repository root or bare Git directory")
		}
	}
	return common, nil
}

func (c *client) localRepo(ctx context.Context, f incoming) string {
	for _, key := range []string{f.Workspace.Repo, f.Workspace.RepoName, f.Project, f.Workspace.ProjectName} {
		if path, ok := c.Repos[key]; key != "" && ok {
			common, err := LocalGitDir(ctx, path)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Bridge warning: mapped repo %q unavailable (%v), using cache or server\n", key, err)
				return ""
			}
			// A partial clone can lazily fetch into the user's repository.
			promisors, err := os.ReadDir(filepath.Join(common, "objects/pack"))
			if err != nil {
				fmt.Fprintln(os.Stderr, "Bridge warning: cannot read mapped repo packs, using cache or server")
				return ""
			}
			for _, file := range promisors {
				if strings.HasSuffix(file.Name(), ".promisor") {
					fmt.Fprintln(os.Stderr, "Bridge warning: skipping partial clone, using cache or server")
					return ""
				}
			}
			return common
		}
	}
	return ""
}

func (c *client) mirrorLock(path string) *sync.Mutex {
	c.mirrorMu.Lock()
	defer c.mirrorMu.Unlock()
	if c.mirrors == nil {
		c.mirrors = make(map[string]*sync.Mutex)
	}
	if c.mirrors[path] == nil {
		c.mirrors[path] = new(sync.Mutex)
	}
	return c.mirrors[path]
}

func createMirror(ctx context.Context, path, common string) error {
	parent := filepath.Dir(path)
	tmp, err := os.MkdirTemp(parent, ".seed-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if common == "" {
		if _, err := git(ctx, tmp, "init", "--bare", "--template=", "--quiet"); err != nil {
			return err
		}
	} else {
		// A local clone normally hardlinks immutable objects. For a shared
		// source, transfer reachable objects instead of inheriting its lenders.
		mode := "--local"
		if _, err := os.Lstat(filepath.Join(common, "objects/info/alternates")); !errors.Is(err, os.ErrNotExist) {
			mode = "--no-local"
		}
		if _, err := git(ctx, parent, "clone", "--bare", mode, "--template=", "--reject-shallow", "--no-tags", "--quiet", common, tmp); err != nil {
			return err
		}
		if _, err := git(ctx, tmp, "remote", "remove", "origin"); err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Join(tmp, "objects/info/alternates")); !errors.Is(err, os.ErrNotExist) {
			return errors.New("mirror cannot depend on another object store")
		}
	}
	return os.Rename(tmp, path)
}

func hasCommit(ctx context.Context, dir, base string) bool {
	_, err := git(ctx, dir, "cat-file", "-e", base+"^{commit}")
	return err == nil
}

// Serialize writes (including FETCH_HEAD) across connections. Release the
// lock before checking out files, so same-branch workers can run in parallel.
func (s *connection) prepareMirror(ctx context.Context, f incoming, root, head string) (objects string, err error) {
	w := f.Workspace
	key := w.Repo
	if key == "" {
		key = f.Project
	}
	dir := filepath.Join(s.Dir, "mirrors")
	path := filepath.Join(dir, fmt.Sprintf("%x.git", sha256.Sum256([]byte(key))))
	lock := s.mirrorLock(path)
	lock.Lock()
	defer lock.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	defer preserveCancellation(ctx, &err)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("invalid private mirror directory")
	}
	info, err := os.Lstat(path)
	missing := errors.Is(err, os.ErrNotExist)
	var common string
	if missing {
		common = s.localRepo(ctx, f)
		if err := createMirror(ctx, path, common); err != nil {
			if common == "" || ctx.Err() != nil {
				return "", err
			}
			fmt.Fprintf(os.Stderr, "Bridge warning: cannot seed from mapped repo (%v), using server\n", err)
			common = ""
			if err := createMirror(ctx, path, ""); err != nil {
				return "", err
			}
		}
	} else if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("invalid private Git mirror")
	}

	if !hasCommit(ctx, path, w.Base) {
		// Upgrade old checkouts and reuse commits published by this worker.
		if head != "" && !hasCommit(ctx, path, head) {
			_, _ = git(ctx, path, "fetch", "--no-tags", "--quiet", root, "+"+head+":refs/terrace/threads/"+f.Thread)
		}
		if !missing {
			common = s.localRepo(ctx, f)
		}
		if common != "" && !hasCommit(ctx, path, w.Base) {
			if _, err := git(ctx, path, "fetch", "--no-tags", "--prune", "--quiet", common, "+refs/heads/*:refs/remotes/local/*"); err != nil {
				fmt.Fprintln(os.Stderr, "Bridge warning: could not refresh mapped repo, using cache or server")
			}
			_, _ = git(ctx, path, "fetch", "--no-tags", "--quiet", common, "+HEAD:refs/remotes/local/HEAD")
		}
		if !hasCommit(ctx, path, w.Base) {
			if err := s.transfer(ctx, f, path, false); err != nil {
				return "", err
			}
			if fetched, err := git(ctx, path, "rev-parse", "FETCH_HEAD"); err != nil || fetched != w.Base {
				return "", errors.New("unexpected bridge base")
			}
		}
	}
	if _, err := git(ctx, path, "update-ref", "refs/terrace/threads/"+f.Thread, w.Base); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(filepath.Join(path, "objects"))
}

// Each checkout owns its index and branch refs. Only object reads are shared.
func addAlternate(root, objects string) error {
	if !filepath.IsAbs(objects) || strings.ContainsAny(objects, "\r\n") {
		return errors.New("invalid mirror object path")
	}
	dir := root
	for _, part := range []string{".git", "objects", "info"} {
		dir = filepath.Join(dir, part)
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return errors.New("invalid checkout object directory")
		}
	}
	path := filepath.Join(dir, "alternates")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("invalid checkout alternates")
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for line := range bytes.Lines(data) {
		if string(bytes.TrimSuffix(line, []byte("\n"))) == objects {
			return nil
		}
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	tmp, err := os.CreateTemp(dir, "alternates-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, objects+"\n"...)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
