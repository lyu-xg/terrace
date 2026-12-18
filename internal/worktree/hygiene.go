package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// HygieneSkipReason inspects a registered checkout without fetching, refreshing
// its index or attempting cleanup. Unverifiable checkouts are never eligible.
func HygieneSkipReason(repo, dir, branch, base string) string {
	gitDir, err := git(dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "dirty_worktree"
	}
	gitDir = strings.TrimSuffix(gitDir, "\n")
	for _, name := range []string{"locked", "index.lock", "HEAD.lock"} {
		if _, err = os.Lstat(filepath.Join(gitDir, name)); !errors.Is(err, os.ErrNotExist) {
			return "locked"
		}
	}
	// Rebase and bisect can detach HEAD, so check markers before reviewRefs.
	if busy, err := operationInProgress(gitDir); busy || err != nil {
		return "git_op_in_progress"
	}
	state, err := reviewRefs(repo, dir, branch, base)
	if err != nil {
		return "dirty_worktree"
	}
	if dirty, err := isDirty(dir); err != nil || dirty {
		return "dirty_worktree"
	}
	// Check local refs only. A pushed tip is recoverable even if the local
	// base has not yet advanced.
	if _, err := git(repo, "--no-replace-objects", "merge-base", "--is-ancestor", state.HeadSHA, state.BaseSHA); err != nil {
		refs, err := git(repo, "--no-replace-objects", "for-each-ref", "--count=1", "--format=%(objectname)", "--contains", state.HeadSHA, "refs/remotes/")
		if err != nil || refs == "" {
			return "unmerged_branch"
		}
	}
	// A commit made while status or the ancestry walk ran was never checked.
	if live, err := CheckoutHead(context.Background(), dir); err != nil || live != state.HeadSHA {
		return "locked"
	}
	return ""
}
