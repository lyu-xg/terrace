package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// HygieneSkipReason inspects a registered checkout without fetching, refreshing
// its index or attempting cleanup. Unverifiable checkouts are never eligible.
func HygieneSkipReason(repo, dir, branch, base string) string {
	state, err := reviewRefs(repo, dir, branch, base)
	if err != nil {
		return "dirty_worktree"
	}
	gitDir, err := git(dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "dirty_worktree"
	}
	if _, err = os.Lstat(filepath.Join(strings.TrimSuffix(gitDir, "\n"), "locked")); !errors.Is(err, os.ErrNotExist) {
		return "locked"
	}
	if dirty, err := isDirty(dir); err != nil || dirty {
		return "dirty_worktree"
	}
	// Check local refs only. A pushed tip is recoverable even if the local
	// base has not yet advanced.
	if _, err := git(repo, "merge-base", "--is-ancestor", state.HeadSHA, state.BaseSHA); err == nil {
		return ""
	}
	refs, err := git(repo, "for-each-ref", "--count=1", "--format=%(objectname)", "--contains", state.HeadSHA, "refs/remotes/")
	if err != nil || refs == "" {
		return "unmerged_branch"
	}
	return ""
}
