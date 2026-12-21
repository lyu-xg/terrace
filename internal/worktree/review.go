package worktree

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type BranchState struct {
	HeadSHA   string `json:"head_sha"`
	BaseSHA   string `json:"base_sha"`
	Ahead     int    `json:"ahead"`
	Behind    int    `json:"behind"`
	CanFF     bool   `json:"can_ff"`
	Rebase    string `json:"rebase"` // clean, conflict, unknown
	Dirty     bool   `json:"dirty"`
	BaseDirty bool   `json:"base_dirty"`
	Diffstat  string `json:"diffstat"`
	checkout  string
}

type ReviewError string

func (e ReviewError) Error() string { return string(e) }

const (
	ErrWorkerDirty  ReviewError = "worker_dirty"
	ErrBaseDirty    ReviewError = "base_dirty"
	ErrHeadChanged  ReviewError = "head_changed"
	ErrBaseChanged  ReviewError = "base_changed"
	ErrNeedsRebase  ReviewError = "needs_rebase"
	ErrMergeHistory ReviewError = "merge_history"
	ErrRebase       ReviewError = "rebase_conflict"
	ErrUnmerged     ReviewError = "unmerged"
	ErrGitState     ReviewError = "git_state"
)

func branchRef(branch string) string { return "refs/heads/" + branch }

func controlledGit(dir string, args ...string) (string, error) {
	return controlledGitContext(context.Background(), dir, args...)
}

func controlledGitContext(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitContext(ctx, dir, nil, nil, append([]string{"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgSign=false",
		"-c", "rerere.enabled=false", "-c", "rebase.updateRefs=false", "-c", "maintenance.auto=false"}, args...)...)
}

func commitAt(dir, ref string) (string, error) {
	out, err := git(dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(out), err
}

// CheckoutHead reads the live commit, bypassing the review cache. An explicit
// Git directory prevents a removed checkout from resolving to its parent repo.
func CheckoutHead(ctx context.Context, dir string) (string, error) {
	out, err := controlledGitContext(ctx, dir, "--git-dir=.git", "--no-replace-objects", "-c", "core.fsmonitor=false",
		"rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	return strings.TrimSpace(out), err
}

// StatusFingerprint records HEAD and porcelain state without storing filenames.
// A shared checkout can also change through another process during the turn.
func StatusFingerprint(dir string) string {
	out, err := git(dir, "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(out)))
}

func isDirty(dir string) (bool, error) {
	out, err := git(dir, "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil || out != "" {
		return out != "", err
	}
	// Status omits modifications behind skip-worktree and assume-unchanged.
	// Refuse these index states before running a check or removing a checkout.
	index, err := git(dir, "ls-files", "-v", "-z")
	if err != nil {
		return false, err
	}
	for entry := range strings.SplitSeq(index, "\x00") {
		if len(entry) != 0 && (entry[0] == 'S' || (entry[0] >= 'a' && entry[0] <= 'z')) {
			return true, nil
		}
	}
	gitDir, err := git(dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false, err
	}
	return operationInProgress(strings.TrimSuffix(gitDir, "\n"))
}

func operationInProgress(gitDir string) (bool, error) {
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer", "BISECT_START"} {
		if _, err := os.Lstat(filepath.Join(gitDir, marker)); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// reviewRefs verifies the worker checkout against the project Git registry and
// captures both commit IDs. Subsequent commands use the IDs instead of ref names.
func reviewRefs(repo, dir, branch, base string) (BranchState, error) {
	var state BranchState
	if branch == "" || base == "" || branch == base {
		return state, ErrGitState
	}
	path, err := canonicalPath(dir)
	if err != nil {
		return state, err
	}
	registry, err := listWorktrees(repo)
	if err != nil {
		return state, err
	}
	registered := false
	for _, entry := range registry {
		if entry.branch == branch && sameWorktreePath(entry.path, path) && !entry.prunable {
			registered = true
		}
		ownsBase := entry.branch == base
		if entry.branch == "" && !entry.prunable {
			ownsBase, err = operationOwnsBranch(entry.path, base)
			if err != nil {
				return state, err
			}
		}
		if ownsBase {
			if state.checkout != "" {
				return state, ErrGitState
			}
			state.checkout = entry.path
		}
	}
	if !registered {
		return state, ErrGitState
	}
	common, err := commonGitDir(repo)
	if err != nil {
		return state, err
	}
	for _, checkout := range []string{dir, state.checkout} {
		if checkout != "" {
			actual, err := commonGitDir(checkout)
			if err != nil || actual != common {
				return state, ErrGitState
			}
		}
	}
	actual, err := git(dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || strings.TrimSpace(actual) != branchRef(branch) {
		return state, ErrGitState
	}
	state.HeadSHA, err = commitAt(dir, "HEAD")
	if err != nil {
		return state, err
	}
	if _, err := git(repo, "symbolic-ref", "--quiet", branchRef(base)); !exitCode(err, 1) {
		return state, ErrGitState
	}
	state.BaseSHA, err = commitAt(repo, branchRef(base))
	return state, err
}

// Git's worktree list reports a detached HEAD during a paused rebase or
// bisect. The original branch remains owned by that checkout until it ends.
func operationOwnsBranch(dir, branch string) (bool, error) {
	out, err := git(dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false, err
	}
	gitDir := strings.TrimSuffix(out, "\n")
	for _, marker := range []string{"rebase-merge/head-name", "rebase-apply/head-name", "BISECT_START"} {
		data, err := os.ReadFile(filepath.Join(gitDir, marker))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		name := strings.TrimSpace(string(data))
		if name == branchRef(branch) || name == branch {
			return true, nil
		}
	}
	return false, nil
}

func commonGitDir(dir string) (string, error) {
	out, err := git(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return canonicalPath(strings.TrimSuffix(out, "\n"))
}

func reviewStatus(dir string, state BranchState) (BranchState, error) {
	counts, err := git(dir, "rev-list", "--left-right", "--count", state.BaseSHA+"..."+state.HeadSHA)
	if err != nil {
		return state, err
	}
	fields := strings.Fields(counts)
	if len(fields) != 2 {
		return state, ErrGitState
	}
	state.Behind, err = strconv.Atoi(fields[0])
	if err != nil {
		return state, err
	}
	state.Ahead, err = strconv.Atoi(fields[1])
	state.CanFF = state.Behind == 0
	if err != nil {
		return state, err
	}
	state.Dirty, err = isDirty(dir)
	if err == nil && state.checkout != "" {
		state.BaseDirty, err = isDirty(state.checkout)
	}
	return state, err
}

func (m *Manager) InspectBranch(repo, dir, branch, base string) (BranchState, error) {
	state, err := reviewRefs(repo, dir, branch, base)
	if err != nil {
		return state, err
	}
	return reviewStatus(dir, state)
}

func (m *Manager) ReviewBranch(repo, dir, branch, base string) (BranchState, error) {
	state, err := m.InspectBranch(repo, dir, branch, base)
	if err != nil {
		return state, err
	}
	diff, err := git(dir, "diff", "--shortstat", "--no-ext-diff", state.BaseSHA+"..."+state.HeadSHA, "--")
	if err != nil {
		return state, err
	}
	state.Diffstat = strings.TrimSpace(diff)
	state.Rebase = "clean"
	if state.Ahead > 0 && state.Behind > 0 {
		state.Rebase = m.previewRebase(repo, dir, state)
	}
	return state, nil
}

func rebaseOnto(dir, base string) error {
	_, err := controlledGit(dir, "rebase", "--merge", "--no-rebase-merges", "--no-autosquash", "--no-autostash",
		"--reapply-cherry-picks", "--empty=keep", "--onto", base, base)
	return err
}

// Git versions predating merge-tree --write-tree can still replay the actual
// commits in a scratch repository. Shared objects avoid copying repository data.
func (m *Manager) previewRebase(repo, dir string, state BranchState) string {
	if err := rebaseHistory(dir, state); errors.Is(err, ErrMergeHistory) {
		return "merge_history"
	} else if err != nil {
		return "unknown"
	}
	// A preview must not run custom merge or checkout programs, and cannot
	// predict how repository-local attributes or external drivers will behave.
	if _, err := git(dir, "config", "--get-regexp", `^(merge\..+\.driver|filter\..+\.(process|clean|smudge))$`); !exitCode(err, 1) {
		return "unknown"
	}
	scratch, err := os.MkdirTemp(m.TempDir, "terrace-rebase-")
	if err != nil {
		return "unknown"
	}
	defer os.RemoveAll(scratch)
	source, err := canonicalPath(repo)
	if err != nil {
		return "unknown"
	}
	if _, err := controlledGit(scratch, "clone", "--local", "--shared", "--no-checkout", "--template=", "--", source, "."); err != nil {
		return "unknown"
	}
	if _, err := controlledGit(scratch, "checkout", "--detach", "--quiet", state.HeadSHA); err != nil {
		return "unknown"
	}
	if _, err := controlledGit(scratch, "config", "user.name", "Terrace"); err != nil {
		return "unknown"
	}
	if _, err := controlledGit(scratch, "config", "user.email", "terrace@localhost"); err != nil {
		return "unknown"
	}
	if err := rebaseOnto(scratch, state.BaseSHA); err != nil {
		if unmerged, err := git(scratch, "ls-files", "-u"); err == nil && unmerged != "" {
			return "conflict"
		}
		return "unknown"
	}
	return "clean"
}

func rebaseHistory(dir string, state BranchState) error {
	if _, err := git(dir, "merge-base", state.BaseSHA, state.HeadSHA); err != nil {
		return ErrGitState
	}
	merge, err := git(dir, "rev-list", "--merges", "--max-count=1", state.BaseSHA+".."+state.HeadSHA)
	if err == nil && merge != "" {
		return ErrMergeHistory
	}
	return err
}

func verifyLand(repo, dir, branch, base, head, baseSHA string) (BranchState, error) {
	state, err := reviewRefs(repo, dir, branch, base)
	if err != nil {
		return state, err
	}
	switch {
	case state.HeadSHA != head:
		return state, ErrHeadChanged
	case state.BaseSHA != baseSHA:
		return state, ErrBaseChanged
	}
	state, err = reviewStatus(dir, state)
	if err != nil {
		return state, err
	}
	switch {
	case state.Dirty:
		return state, ErrWorkerDirty
	case state.BaseDirty:
		return state, ErrBaseDirty
	}
	return state, nil
}

// PrepareLand validates the reviewed refs and rewrites a diverged worker only
// in rebase mode. The caller can check the resulting commit before landing it.
func (m *Manager) PrepareLand(repo, dir, branch, base, head, baseSHA, mode string) (BranchState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, err := verifyLand(repo, dir, branch, base, head, baseSHA)
	if err != nil || state.Ahead == 0 || state.CanFF {
		return state, err
	}
	if mode != "rebase" {
		return state, ErrNeedsRebase
	}
	if err := rebaseHistory(dir, state); err != nil {
		return state, err
	}
	// A rebase checks out intermediate trees, so inspect every touched path.
	if err := protectIgnored(dir, ErrWorkerDirty, "log", "-m", "--format=", "--name-only",
		"--no-renames", "-z", state.HeadSHA+"..."+state.BaseSHA, "--"); err != nil {
		return state, err
	}
	state.HeadSHA, err = rebaseReviewedHead(dir, branch, state.HeadSHA, state.BaseSHA)
	return state, err
}

func rebaseReviewedHead(dir, branch, expectedHead, base string) (head string, err error) {
	// Replay the confirmed commit even if another Git client changes the named
	// worker branch between the preflight and the start of the rebase.
	if _, err := controlledGit(dir, "checkout", "--detach", "--no-overwrite-ignore", expectedHead); err != nil {
		return "", err
	}
	defer func() {
		if _, checkoutErr := controlledGit(dir, "checkout", "--no-overwrite-ignore", branch); checkoutErr != nil {
			err = errors.Join(err, fmt.Errorf("restore worker checkout after rebase: %w", checkoutErr))
		}
	}()
	if err := rebaseOnto(dir, base); err != nil {
		return "", abortRebase(dir, err)
	}
	head, err = commitAt(dir, "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := controlledGit(dir, "update-ref", "--no-deref", branchRef(branch), head, expectedHead); err != nil {
		if live, readErr := commitAt(dir, branchRef(branch)); readErr == nil && live != expectedHead {
			return "", ErrHeadChanged
		}
		return "", err
	}
	return head, nil
}

func abortRebase(dir string, rebaseErr error) error {
	for _, name := range []string{"rebase-merge", "rebase-apply"} {
		path, err := git(dir, "rev-parse", "--path-format=absolute", "--git-path", name)
		if err != nil {
			return errors.Join(rebaseErr, err)
		}
		if _, err := os.Stat(strings.TrimSuffix(path, "\n")); err == nil {
			if _, err := controlledGit(dir, "rebase", "--abort"); err != nil {
				return fmt.Errorf("rebase and abort failed: %w", errors.Join(rebaseErr, err))
			}
			return ErrRebase
		}
	}
	return rebaseErr
}

// Refuse an ignored file or directory that intersects paths Git will change.
func protectIgnored(dir string, collision ReviewError, changes ...string) error {
	ignored, err := git(dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil || ignored == "" {
		return err
	}
	names, err := git(dir, changes...)
	if err != nil {
		return err
	}
	for path := range strings.SplitSeq(names, "\x00") {
		if path == "" {
			continue
		}
		for file := range strings.SplitSeq(ignored, "\x00") {
			file = strings.TrimSuffix(file, "/")
			if file == path || strings.HasPrefix(file, path+"/") || strings.HasPrefix(path, file+"/") {
				return collision
			}
		}
	}
	return nil
}

func (m *Manager) FinishLand(repo, dir, branch, base string, reviewed BranchState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	head := reviewed.HeadSHA
	state, err := verifyLand(repo, dir, branch, base, head, reviewed.BaseSHA)
	if err != nil {
		return err
	}
	if state.checkout != reviewed.checkout {
		return ErrBaseChanged
	}
	if state.Ahead == 0 {
		return err
	}
	if !state.CanFF {
		return ErrNeedsRebase
	}
	if state.checkout != "" {
		return fastForwardCheckout(state.checkout, branchRef(base), state.BaseSHA, head)
	}
	_, err = controlledGit(repo, "update-ref", "--no-deref", branchRef(base), head, state.BaseSHA)
	return err
}

func (m *Manager) CleanupLanded(repo, root, dir, branch, base, landedHead string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	root, err := canonicalPath(root)
	if err != nil {
		return err
	}
	path := filepath.Join(root, filepath.Base(dir))
	if !sameWorktreePath(dir, path) {
		return ErrGitState
	}
	baseSHA, err := commitAt(repo, branchRef(base))
	if err != nil {
		return err
	}
	if _, err := git(repo, "merge-base", "--is-ancestor", landedHead, baseSHA); err != nil {
		return ErrUnmerged
	}
	head, err := commitAt(repo, branchRef(branch))
	if err != nil {
		// A prior cleanup may have removed both the worktree and the ref.
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			if _, refErr := git(repo, "show-ref", "--verify", "--quiet", branchRef(branch)); exitCode(refErr, 1) {
				return nil
			}
		}
		return err
	}
	if head != landedHead {
		return ErrHeadChanged
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		actualPath, pathErr := canonicalPath(path)
		if pathErr != nil || actualPath != path {
			return ErrGitState
		}
		state, err := reviewRefs(repo, path, branch, base)
		if err != nil || state.HeadSHA != head {
			return ErrGitState
		}
		dirty, err := isDirty(path)
		if err != nil {
			return err
		}
		if dirty {
			return ErrWorkerDirty
		}
		ignored, err := m.HasIgnoredFiles(path)
		if err != nil {
			return err
		}
		if ignored {
			return ErrWorkerDirty
		}
		if _, err := controlledGit(repo, "worktree", "remove", "--", path); err != nil {
			return err
		}
		m.invalidateGitRoot(dir, path)
	}
	registry, err := listWorktrees(repo)
	if err != nil {
		return err
	}
	for _, entry := range registry {
		if entry.branch == branch {
			return ErrGitState
		}
	}
	// Check the base and delete the reviewed branch in one ref transaction.
	updates := fmt.Sprintf("verify %s %s\ndelete %s %s\n", branchRef(base), baseSHA, branchRef(branch), head)
	_, err = gitWithInput(repo, strings.NewReader(updates), "-c", "core.hooksPath=/dev/null", "update-ref", "--stdin")
	return err
}

func (m *Manager) HasIgnoredFiles(dir string) (bool, error) {
	ignored, err := git(dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	return ignored != "", err
}

func (m *Manager) BranchCommitsAhead(repo, branch, base string) (bool, error) {
	head, err := commitAt(repo, branchRef(branch))
	if err != nil {
		return false, err
	}
	baseSHA, err := commitAt(repo, branchRef(base))
	if err != nil {
		return false, err
	}
	if _, err := git(repo, "merge-base", "--is-ancestor", head, baseSHA); err != nil {
		if exitCode(err, 1) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}
