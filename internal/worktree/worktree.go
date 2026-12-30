// Package worktree manages isolated worker checkouts and Git operations.
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

var _ model.WorktreeOps = (*Manager)(nil)

type gitRootCacheEntry struct {
	isRoot    bool
	expiresAt time.Time
}

// Manager serializes Git operations that change repositories. Its zero value is ready to use.
type Manager struct {
	TempDir      string
	mu           sync.Mutex
	gitRootMu    sync.RWMutex
	gitRootCache map[string]gitRootCacheEntry
	gitRootGen   uint64

	// Optional test hooks; zero values use real time.Now, gitRootCacheTTL, and git probe.
	now          func() time.Time
	gitRootTTL   time.Duration
	probeGitRoot func(path string) bool
}

const (
	gitTimeout             = 30 * time.Second
	gitRootCacheTTL        = 30 * time.Second
	gitRootCacheMaxEntries = 512
)

func git(dir string, args ...string) (string, error) {
	return gitWithInput(dir, nil, args...)
}

func gitWithInput(dir string, input io.Reader, args ...string) (string, error) {
	return runGit(dir, input, nil, args...)
}

func runGit(dir string, input io.Reader, extraEnv []string, args ...string) (string, error) {
	return runGitContext(context.Background(), dir, input, extraEnv, args...)
}

func runGitContext(ctx context.Context, dir string, input io.Reader, extraEnv []string, args ...string) (string, error) {
	if dir == "" {
		return "", errors.New("Git working directory is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Stdin = input
	cmd.WaitDelay = time.Second

	cmd.Env = append(localGitEnv(cmd.Environ()), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("git %s: %w", args[0], ctx.Err())
	}
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		detail = fallback(detail, strings.TrimSpace(stdout.String()))
		if detail != "" {
			return "", fmt.Errorf("%s: %w", detail, err)
		}
		return "", err
	}
	return stdout.String(), nil
}

func localGitEnv(environ []string) []string {
	// Repository-scoped overrides inherited from a Git hook can redirect commands
	// away from the directory passed by the caller.
	var filtered []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
			"GIT_PREFIX", "GIT_IMPLICIT_WORK_TREE", "GIT_QUARANTINE_PATH":
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func exitCode(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

func fallback(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}

func (m *Manager) IsGitRepo(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	out, err := git(path, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

func gitRootCacheKey(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}

func (m *Manager) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Manager) cacheTTL() time.Duration {
	if m.gitRootTTL > 0 {
		return m.gitRootTTL
	}
	return gitRootCacheTTL
}

func probeGitRootDefault(path string) bool {
	out, err := git(path, "rev-parse", "--is-inside-work-tree", "--show-prefix")
	return err == nil && strings.TrimRight(out, "\n") == "true"
}

func (m *Manager) checkGitRoot(path string) bool {
	if m.probeGitRoot != nil {
		return m.probeGitRoot(path)
	}
	return probeGitRootDefault(path)
}

func (m *Manager) invalidateGitRoot(paths ...string) {
	keys := make([]string, 0, len(paths)*2)
	for _, path := range paths {
		if path == "" {
			continue
		}
		key := gitRootCacheKey(path)
		if key != "" {
			keys = append(keys, key)
		}
		if resolved, err := canonicalPath(path); err == nil && resolved != "" && resolved != key {
			keys = append(keys, resolved)
		}
	}
	if len(keys) == 0 {
		return
	}
	m.gitRootMu.Lock()
	m.gitRootGen++
	for _, key := range keys {
		delete(m.gitRootCache, key)
	}
	m.gitRootMu.Unlock()
}

func (m *Manager) invalidateAllGitRoots() {
	m.gitRootMu.Lock()
	m.gitRootGen++
	clear(m.gitRootCache)
	m.gitRootMu.Unlock()
}

func (m *Manager) pruneGitRootCacheLocked(now time.Time) {
	for key, entry := range m.gitRootCache {
		if !now.Before(entry.expiresAt) {
			delete(m.gitRootCache, key)
		}
	}
	if len(m.gitRootCache) >= gitRootCacheMaxEntries {
		clear(m.gitRootCache)
	}
}

func (m *Manager) IsGitRoot(path string) bool {
	if path == "" {
		return false
	}
	key := gitRootCacheKey(path)
	now := m.currentTime()
	m.gitRootMu.RLock()
	gen := m.gitRootGen
	if entry, ok := m.gitRootCache[key]; ok && now.Before(entry.expiresAt) {
		m.gitRootMu.RUnlock()
		return entry.isRoot
	}
	m.gitRootMu.RUnlock()

	isRoot := m.checkGitRoot(path)
	expiresAt := m.currentTime().Add(m.cacheTTL())

	m.gitRootMu.Lock()
	if m.gitRootGen == gen {
		if m.gitRootCache == nil {
			m.gitRootCache = make(map[string]gitRootCacheEntry)
		} else if _, exists := m.gitRootCache[key]; !exists && len(m.gitRootCache) >= gitRootCacheMaxEntries {
			m.pruneGitRootCacheLocked(now)
		}
		m.gitRootCache[key] = gitRootCacheEntry{isRoot: isRoot, expiresAt: expiresAt}
	}
	m.gitRootMu.Unlock()
	return isRoot
}

func (m *Manager) InitGitRepo(path string) (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.invalidateGitRoot(path)

	gitDir := filepath.Join(path, ".git")
	_, statErr := os.Lstat(gitDir)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if errors.Is(statErr, os.ErrNotExist) {
		defer func() {
			if err != nil {
				if cleanupErr := os.RemoveAll(gitDir); cleanupErr != nil {
					err = errors.Join(err, fmt.Errorf("roll back initial Git metadata: %w", cleanupErr))
				}
			}
		}()
	}
	if _, err := git(path, "init", "-q", "-b", "main"); err != nil {
		return fmt.Errorf("initialize Git repository: %w", err)
	}
	if _, err := git(path, "rev-parse", "--verify", "HEAD"); err == nil {
		return nil
	}

	var args []string
	for _, identity := range []struct{ key, value string }{
		{"user.name", "Terrace"},
		{"user.email", "terrace@localhost"},
	} {
		_, err := git(path, "config", "--get", identity.key)
		if exitCode(err, 1) {
			args = append(args, "-c", identity.key+"="+identity.value)
		} else if err != nil {
			return fmt.Errorf("read Git configuration %s: %w", identity.key, err)
		}
	}
	_, err = git(path, append(args, "commit", "--allow-empty", "-qm", "Initial commit")...)
	if err != nil {
		return fmt.Errorf("create initial Git commit: %w", err)
	}
	return nil
}

func (m *Manager) GetCurrentBranch(repoPath string) string {
	if out, err := git(repoPath, "symbolic-ref", "--quiet", "HEAD"); err == nil {
		return strings.TrimPrefix(strings.TrimSpace(out), "refs/heads/")
	}
	if out, err := git(repoPath, "rev-parse", "--short", "HEAD"); err == nil {
		return strings.TrimSpace(out)
	}
	return "main"
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)
var legacyBaseCommit = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

func slug(title string) string {
	ascii := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	return fallback(strings.TrimRight(ascii[:min(len(ascii), 28)], "-"), "worker")
}

var fullCommitID = regexp.MustCompile(`^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

func ValidBaseSHA(sha string) bool { return fullCommitID.MatchString(sha) }

// CurrentCommit also works in a shared subdirectory or outside Git (empty).
func CurrentCommit(dir string) string {
	sha, err := commitAt(dir, "HEAD")
	if err != nil {
		return ""
	}
	return sha
}

// CreateWorktree accepts an optional base branch and optional starting commit.
func (m *Manager) CreateWorktree(repoPath, worktreesRoot, threadID, titleHint string, requested ...string) (string, string, string, error) {
	var branch, sha string
	if len(requested) > 0 {
		branch = requested[0]
	}
	if len(requested) > 1 {
		sha = requested[1]
	}
	dir, name, base, _, err := m.CreateWorktreeAt(repoPath, worktreesRoot, threadID, titleHint, branch, sha)
	return dir, name, base, err
}

// CreateWorktreeAt also returns the exact starting commit for persistence.
func (m *Manager) CreateWorktreeAt(repoPath, worktreesRoot, threadID, titleHint, baseBranch, baseSHA string) (string, string, string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.invalidateGitRoot(repoPath)
	if !m.IsGitRoot(repoPath) {
		return "", "", "", "", errors.New("selected directory is not a Git repository root; choose shared mode or select the repository root")
	}
	if worktreesRoot == "" || !filepath.IsLocal(threadID) || filepath.Base(threadID) != threadID || threadID == "." {
		return "", "", "", "", errors.New("a worktree root and a single-component thread ID are required")
	}
	root, err := filepath.Abs(worktreesRoot)
	if err != nil {
		return "", "", "", "", err
	}
	top, err := git(repoPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", "", "", err
	}
	if err := verifyWorktreeStorage(repoPath, strings.TrimSuffix(top, "\n"), filepath.Join(root, threadID)); err != nil {
		return "", "", "", "", err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", "", "", "", err
	}
	root, err = canonicalPath(root)
	if err != nil {
		return "", "", "", "", err
	}
	if err := verifyWorktreeStorage(repoPath, strings.TrimSuffix(top, "\n"), filepath.Join(root, threadID)); err != nil {
		return "", "", "", "", err
	}
	path := filepath.Join(root, threadID)
	if _, err := os.Lstat(path); err == nil {
		return "", "", "", "", fmt.Errorf("worktree path already exists: %s", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", "", "", err
	}
	shortID := threadID[strings.LastIndex(threadID, "_")+1:]
	shortID = slug(shortID)
	baseName := "terrace/" + slug(titleHint) + "-" + shortID[:min(len(shortID), 6)]
	branch := baseName
	for suffix := 2; ; suffix++ {
		_, err := git(repoPath, "show-ref", "--verify", "--quiet", branchRef(branch))
		if exitCode(err, 1) {
			break
		}
		if err != nil {
			return "", "", "", "", fmt.Errorf("check worktree branch %s: %w", branch, err)
		}
		branch = baseName + "-" + strconv.Itoa(suffix)
	}
	base, ref, err := worktreeBase(repoPath, baseBranch)
	if err != nil {
		return "", "", "", "", fmt.Errorf("create Git worktree: %w", err)
	}
	// Resolve the mutable branch once. Even retries must use this exact object.
	if baseSHA != "" {
		if !ValidBaseSHA(baseSHA) {
			return "", "", "", "", errors.New("invalid base_sha")
		}
		ref = strings.ToLower(baseSHA)
	}
	sha, err := commitAt(repoPath, ref)
	if err != nil || (baseSHA != "" && sha != ref) {
		return "", "", "", "", fmt.Errorf("create Git worktree: %q is not an available commit", ref)
	}
	if err := addWorktree(repoPath, path, branch, sha); err != nil {
		m.invalidateGitRoot(path)
		creationErr := fmt.Errorf("create Git worktree: %w", err)
		// A failing checkout hook can leave a registered checkout behind.
		if _, registered, _ := registeredWorktree(repoPath, path, branch); registered {
			return path, branch, base, sha, creationErr
		}
		return "", "", "", "", creationErr
	}
	m.invalidateGitRoot(path)
	return path, branch, base, sha, nil
}

func verifyWorktreeStorage(repo, topLevel, path string) error {
	relative, err := filepath.Rel(topLevel, path)
	if err != nil {
		return err
	}
	if !filepath.IsLocal(relative) {
		return nil
	}
	if relative != "." {
		if _, err := git(repo, "check-ignore", "--quiet", "--", filepath.ToSlash(relative)+"/"); err == nil {
			return nil
		}
	}
	return errors.New("managed worktree storage must be outside the selected Git checkout or Git-ignored")
}

func worktreeBase(repo string, name string) (string, string, error) {
	if name != "" {
		ref := branchRef(name)
		if _, err := git(repo, "show-ref", "--verify", "--quiet", ref); err != nil {
			return "", "", fmt.Errorf("base branch %q does not exist locally", name)
		}
		return name, ref, nil
	}
	if out, err := git(repo, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		if remote, ok := strings.CutPrefix(strings.TrimSpace(out), "refs/remotes/origin/"); ok {
			local := branchRef(remote)
			if _, err := git(repo, "show-ref", "--verify", "--quiet", local); err == nil {
				return remote, local, nil
			}
			if _, err := git(repo, "show-ref", "--verify", "--quiet", strings.TrimSpace(out)); err == nil {
				return remote, strings.TrimSpace(out), nil
			}
		}
	}
	for _, name := range []string{"main", "master"} {
		ref := branchRef(name)
		if _, err := git(repo, "show-ref", "--verify", "--quiet", ref); err == nil {
			return name, ref, nil
		}
	}
	if out, err := git(repo, "symbolic-ref", "--quiet", "HEAD"); err == nil {
		ref := strings.TrimSpace(out)
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			return name, ref, nil
		}
	}
	return "", "", errors.New("could not determine a default branch; specify base_branch")
}

func resolveBaseCommit(repo, base string) string {
	refs := []string{branchRef(base), "refs/remotes/origin/" + base}
	if legacyBaseCommit.MatchString(base) {
		refs = append(refs, base)
	}
	for _, ref := range refs {
		if sha, err := commitAt(repo, ref); err == nil {
			return sha
		}
	}
	return ""
}

func addWorktree(repo, path, branch, baseRef string) error {
	args := []string{"worktree", "add", "-b", branch, "--", path, baseRef}
	_, err := git(repo, args...)
	if err == nil {
		return nil
	}
	registry, listErr := listWorktrees(repo)
	if listErr != nil {
		// The failed add is the primary error and lists the problem Git hit.
		return err
	}
	for _, entry := range registry {
		if !entry.prunable || (entry.branch != branch && !sameWorktreePath(entry.path, path)) {
			continue
		}
		if _, pruneErr := git(repo, "worktree", "prune"); pruneErr != nil {
			return errors.Join(err, fmt.Errorf("prune stale Git worktree: %w", pruneErr))
		}
		// Some Git versions create the new branch before detecting a stale
		// checkout path. Reuse that branch only if it points to the intended base.
		ref := branchRef(branch)
		if created, refErr := git(repo, "show-ref", "--verify", "--hash", ref); refErr == nil {
			head, headErr := git(repo, "rev-parse", baseRef)
			if headErr != nil || strings.TrimSpace(created) != strings.TrimSpace(head) {
				return err
			}
			args = []string{"worktree", "add", "--", path, branch}
		}
		_, retryErr := git(repo, args...)
		return retryErr
	}
	return err
}

func sameWorktreePath(registered, path string) bool {
	if registered == path {
		return true
	}
	// A prunable checkout may be missing. Resolve only the parents.
	if filepath.Base(registered) != filepath.Base(path) {
		return false
	}
	registeredParent, err := canonicalPath(filepath.Dir(registered))
	if err != nil {
		return false
	}
	parent, err := canonicalPath(filepath.Dir(path))
	return err == nil && registeredParent == parent
}

func gitFailure(err error) model.GitActionResult {
	return model.GitActionResult{Error: err.Error()}
}

func (m *Manager) CommitWorktree(workdir, message string) model.GitActionResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.IsGitRepo(workdir) {
		return gitFailure(errors.New("not a Git repository"))
	}
	return commitWorktree(workdir, message)
}

func commitWorktree(workdir, message string) model.GitActionResult {
	if _, err := git(workdir, "add", "-A"); err != nil {
		return gitFailure(err)
	}
	status, err := git(workdir, "status", "--porcelain")
	if err != nil {
		return gitFailure(err)
	}
	if strings.TrimSpace(status) == "" {
		return model.GitActionResult{OK: true, Message: "Working tree clean; nothing new to commit."}
	}
	out, err := git(workdir, "commit", "-m", fallback(message, "Worker thread changes"))
	if err != nil {
		return gitFailure(err)
	}
	return model.GitActionResult{OK: true, Message: strings.TrimSpace(out)}
}

func canonicalPath(path string) (string, error) {
	if path == "" {
		return "", errors.New("path is empty")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

// DiscardUnpublishedWorktree rolls back files created during failed worker provisioning.
func (m *Manager) DiscardUnpublishedWorktree(baseRepo, worktreesRoot, worktreeDir, branchName, baseBranch string) error {
	outcome := m.cleanupWorktree(baseRepo, worktreesRoot, worktreeDir, branchName, baseBranch, true, nil, nil)
	if outcome.Reason != "" {
		return errors.New(outcome.Reason)
	}
	return nil
}

// CleanupWorktree removes only a clean checkout whose branch is contained in its base.
func (m *Manager) CleanupWorktree(baseRepo, worktreesRoot, worktreeDir, branchName, baseBranch string, copyPaths ...string) model.WorktreeCleanup {
	return m.cleanupWorktree(baseRepo, worktreesRoot, worktreeDir, branchName, baseBranch, false, nil, copyPaths)
}

func (m *Manager) cleanupWorktree(baseRepo, worktreesRoot, worktreeDir, branchName, baseBranch string, unpublished bool, plan *model.JanitorPlan, copyPaths []string) model.WorktreeCleanup {
	m.mu.Lock()
	defer m.mu.Unlock()

	keep := func(reason string) model.WorktreeCleanup { return model.WorktreeCleanup{Reason: reason} }
	if plan != nil && plan.Orphan {
		// A directory name alone cannot establish that Terrace made this checkout.
		info, err := os.Lstat(filepath.Join(worktreeDir, ".git"))
		if err != nil || !info.Mode().IsRegular() {
			return keep("protected")
		}
		branchName = m.GetCurrentBranch(worktreeDir)
		if !strings.HasPrefix(branchName, "terrace/") {
			return keep("protected")
		}
	}
	repo, path, err := managedCheckout(baseRepo, worktreesRoot, worktreeDir, branchName)
	if err != nil {
		return keep(err.Error())
	}
	if path == "" {
		if plan != nil {
			return keep("missing")
		}
		registry, err := listWorktrees(baseRepo)
		if err != nil {
			return keep("The original checkout path is missing and its repository could not be verified.")
		}
		for _, entry := range registry {
			if entry.branch == branchName {
				return keep("The worker branch still has a registered checkout at " + entry.path)
			}
		}
		if _, err := git(baseRepo, "show-ref", "--verify", "--quiet", branchRef(branchName)); exitCode(err, 1) {
			return model.WorktreeCleanup{Removed: true}
		}
		return keep("The original checkout path is missing and its branch was kept.")
	}
	if plan != nil && plan.Orphan {
		// Require the main repository to confirm the registration in both
		// directions. Never infer a base from an orphan's own HEAD.
		if _, found, err := registeredWorktree(repo, path, branchName); err != nil || !found {
			return keep("unverified")
		}
		baseBranch, _, err = worktreeBase(repo, "")
		if err != nil || baseBranch == branchName {
			return keep("unverified")
		}
	}
	if branchName == "" || baseBranch == "" || branchName == baseBranch {
		return keep("The worker branch or its base could not be verified.")
	}
	if !unpublished {
		dirty, err := isDirty(path)
		if err != nil {
			return keep("Could not check whether the worktree is clean: " + err.Error())
		}
		if dirty {
			if plan != nil {
				return keep("dirty")
			}
			return keep("The worktree has uncommitted changes or an unfinished Git operation.")
		}
		if plan == nil {
			ignored, err := m.HasRetainedIgnoredFiles(repo, path, copyPaths)
			if err != nil {
				return keep("Could not check for ignored files: " + err.Error())
			}
			if ignored {
				return keep("The worktree contains ignored files.")
			}
		}
	}
	ref := branchRef(branchName)
	tip, err := commitAt(path, ref)
	if err != nil {
		return keep("The worker branch could not be verified.")
	}
	baseRef := resolveBaseCommit(repo, baseBranch)
	_, mergeErr := git(repo, "--no-replace-objects", "merge-base", "--is-ancestor", tip, baseRef)
	if plan != nil {
		local := false
		if mergeErr != nil {
			refs, err := git(repo, "--no-replace-objects", "for-each-ref", "--format=%(refname)", "--contains="+tip, "refs/remotes/")
			if !exitCode(mergeErr, 1) || err != nil {
				return keep("local")
			}
			local = strings.TrimSpace(refs) == ""
			if local && (plan.Orphan || !plan.AllowResolvedLocal || plan.Bundle == "") {
				return keep("local")
			}
		}
		if !local {
			plan.Bundle = ""
		}
		gitDir, err := git(path, "rev-parse", "--absolute-git-dir")
		if err != nil {
			return keep("unverified")
		}
		if _, err = os.Lstat(filepath.Join(strings.TrimSuffix(gitDir, "\n"), "locked")); !os.IsNotExist(err) {
			return keep("protected")
		}
		if err := prepareArchive(repo, path, m.TempDir, *plan, baseRef, ref, tip); err != nil {
			return keep(err.Error())
		}
		if plan.DryRun {
			return keep("eligible")
		}
		if plan.BeforeRemove == nil || plan.BeforeRemove() != nil {
			return keep("audit")
		}
		// Revalidate after compression and the process/manifest checks. Never
		// force Git past a dirty or locked checkout.
		_, current, err := managedCheckout(repo, worktreesRoot, path, branchName)
		head, headErr := commitAt(path, "HEAD")
		dirty, dirtyErr := isDirty(path)
		if err != nil || current != path || headErr != nil || head != tip || dirtyErr != nil || dirty {
			return keep("changed")
		}
		if resolveBaseCommit(repo, baseBranch) != baseRef {
			return keep("changed")
		}
	} else if mergeErr != nil {
		return keep(fmt.Sprintf("The worker branch is not verified as merged into %s.", baseBranch))
	}
	args := []string{"worktree", "remove"}
	if unpublished {
		args = append(args, "--force")
	}
	if _, err := git(repo, append(args, "--", path)...); err != nil {
		return keep("Git could not remove the worktree: " + err.Error())
	}
	m.invalidateGitRoot(worktreeDir, path)
	if plan != nil {
		if _, err := git(repo, "worktree", "prune"); err != nil {
			return model.WorktreeCleanup{Removed: true, Reason: "prune"}
		}
		// The historical base of an orphan is unknown. Keep its branch even
		// when its tip is reachable from the current default branch.
		if plan.Orphan || mergeErr != nil {
			return model.WorktreeCleanup{Removed: true}
		}
	}
	registry, err := listWorktrees(repo)
	if err != nil {
		return model.WorktreeCleanup{Removed: true, Reason: "The worktree was removed and Git could not verify that its branch was unused."}
	}
	for _, entry := range registry {
		if entry.branch == branchName {
			return model.WorktreeCleanup{Removed: true, Reason: "The worktree was removed and its branch is checked out at " + entry.path}
		}
	}
	// Keep the branch ref if it moved after the ancestry check.
	if _, err := git(repo, "update-ref", "-d", ref, tip); err != nil {
		return model.WorktreeCleanup{Removed: true, Reason: "The worktree was removed and its branch was retained: " + err.Error()}
	}
	return model.WorktreeCleanup{Removed: true}
}

func managedCheckout(baseRepo, worktreesRoot, worktreeDir, branchName string) (repo, path string, err error) {
	root, err := canonicalPath(worktreesRoot)
	if err != nil {
		return "", "", fmt.Errorf("resolve worktree root: %w", err)
	}
	path, err = canonicalPath(worktreeDir)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("resolve worktree path: %w", err)
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", "", fmt.Errorf("worktree %q is outside the worktree root %q", path, root)
	}

	if baseRepo != "" {
		if main, found, err := registeredWorktree(baseRepo, path, branchName); found && main != path {
			return baseRepo, path, err
		}
	}
	// Legacy workers can predate a project workspace change. Trust the
	// original Git registry only if it confirms this checkout and branch.
	originalRepo, found, err := registeredWorktree(path, path, branchName)
	if err != nil {
		return "", "", err
	}
	if !found || originalRepo == "" || originalRepo == path {
		return "", "", fmt.Errorf("worktree %q is not registered with a base repository", path)
	}
	return originalRepo, path, nil
}

// CheckoutAbsent requires a readable primary registry. A prunable registration
// or the branch checked out at a different path still counts as present.
func CheckoutAbsent(repo, path, branch string) bool {
	if !probeGitRootDefault(repo) {
		return false
	}
	registry, err := listWorktrees(repo)
	if err != nil || len(registry) == 0 {
		return false
	}
	for _, entry := range registry {
		if sameWorktreePath(entry.path, path) || entry.branch == branch {
			return false
		}
	}
	_, err = os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func registeredWorktree(baseRepo, path, branchName string) (string, bool, error) {
	registry, err := listWorktrees(baseRepo)
	if err != nil {
		return "", false, err
	}
	if len(registry) == 0 {
		return "", false, nil
	}
	main := registry[0].path
	for _, entry := range registry {
		if entry.path != path {
			continue
		}
		if branchName != "" && entry.branch != branchName {
			return "", false, fmt.Errorf("worktree %q is not on branch %q", path, branchName)
		}
		return main, true, nil
	}
	return main, false, nil
}

type worktreeRegistration struct {
	path     string
	branch   string
	prunable bool
}

func listWorktrees(baseRepo string) ([]worktreeRegistration, error) {
	worktrees, err := git(baseRepo, "worktree", "list", "--porcelain", "-z")
	separator := "\x00"
	if exitCode(err, 129) {
		// Git 2.34 supports porcelain output but predates its NUL-delimited form.
		worktrees, err = git(baseRepo, "worktree", "list", "--porcelain")
		separator = "\n"
	}
	if err != nil {
		return nil, fmt.Errorf("list Git worktrees: %w", err)
	}
	var registry []worktreeRegistration
	for entry := range strings.SplitSeq(worktrees, separator+separator) {
		fields := strings.Split(entry, separator)
		pathField, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok {
			continue
		}
		if separator == "\n" && strings.HasPrefix(pathField, `"`) {
			pathField, err = strconv.Unquote(pathField)
			if err != nil {
				continue
			}
		}
		entry := worktreeRegistration{path: pathField}
		for _, field := range fields[1:] {
			if branch, ok := strings.CutPrefix(field, "branch refs/heads/"); ok {
				entry.branch = branch
			}
			// Git omits the reason when it cannot determine one.
			if field == "prunable" || strings.HasPrefix(field, "prunable ") {
				entry.prunable = true
			}
		}
		registry = append(registry, entry)
	}
	return registry, nil
}
