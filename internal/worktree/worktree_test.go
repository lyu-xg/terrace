package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(dir, args...)
	must(t, err)
	return strings.TrimSpace(out)
}

func write(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(content), 0600))
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func assertOK(t *testing.T, result model.GitActionResult) {
	t.Helper()
	if !result.OK {
		t.Fatal(result.Error)
	}
}

func gitTestConfig(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "0")
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_TEMPLATE_DIR"} {
		t.Setenv(name, "")
		must(t, os.Unsetenv(name))
	}
}

func makeRepo(t *testing.T) (*Manager, string, string) {
	t.Helper()
	gitTestConfig(t)
	m := &Manager{}
	parent := t.TempDir()
	repo, root := filepath.Join(parent, "repo"), filepath.Join(parent, "worktrees")
	must(t, os.Mkdir(repo, 0700))
	must(t, m.InitGitRepo(repo))
	gitOutput(t, repo, "config", "user.name", "Tester")
	gitOutput(t, repo, "config", "user.email", "tester@example.com")
	write(t, filepath.Join(repo, "tracked.txt"), "first\nsecond\n")
	assertOK(t, m.CommitWorktree(repo, "tracked file"))
	return m, repo, root
}

func newWorktree(t *testing.T, m *Manager, repo, root string) (workdir, branchName, baseBranch string) {
	t.Helper()
	dir, branch, base, err := m.CreateWorktree(repo, root, "thr_abcdef0123", "Add Feature X!")
	must(t, err)
	return dir, branch, base
}

func TestStaleWorktreeRecovery(t *testing.T) {
	for _, locked := range []bool{false, true} {
		name := "prunable"
		if locked {
			name = "locked"
		}
		t.Run(name, func(t *testing.T) {
			m, repo, root := makeRepo(t)
			dir, branch, _ := newWorktree(t, m, repo, root)
			if locked {
				gitOutput(t, repo, "worktree", "lock", "--", dir)
			}
			moved := filepath.Join(root, "moved")
			must(t, os.Rename(dir, moved))
			listing := gitOutput(t, repo, "worktree", "list", "--porcelain")
			if strings.Contains(listing, "prunable") == locked {
				t.Fatalf("unexpected Git pruning status: %s", listing)
			}
			_, originalErr := git(repo, "worktree", "add", "--detach", "--", dir, "HEAD")
			if originalErr == nil {
				t.Fatal("Git accepted the stale registered path without pruning")
			}
			gotDir, gotBranch, _, err := m.CreateWorktree(repo, root, "thr_abcdef0123", "Add Feature X!")
			if locked {
				if err == nil || !strings.Contains(err.Error(), "create Git worktree") {
					t.Fatalf("locked worktree was recovered: %q %q %v", gotDir, gotBranch, err)
				}
				if !strings.Contains(gitOutput(t, repo, "worktree", "list", "--porcelain"), "locked") {
					t.Fatal("locked registration was pruned")
				}
			} else {
				must(t, err)
				if gotDir != dir || gotBranch != branch+"-2" || m.GetCurrentBranch(gotDir) != gotBranch {
					t.Fatalf("unexpected recovered worktree: %q %q", gotDir, gotBranch)
				}
				if strings.Contains(gitOutput(t, repo, "worktree", "list", "--porcelain"), "prunable ") {
					t.Fatal("stale registration remained after recovery")
				}
			}
			if read(t, filepath.Join(moved, "tracked.txt")) != "first\nsecond\n" {
				t.Fatal("recovery modified the displaced files")
			}
			gitOutput(t, repo, "show-ref", "--verify", "refs/heads/"+branch)
		})
	}
}

func TestWorktreePreparationCopiesOnlyAllowedIgnoredFiles(t *testing.T) {
	m, repo, root := prepRepo(t)
	dir, branch, _ := newWorktree(t, m, repo, root)
	write(t, filepath.Join(dir, ".env.local"), "existing destination\n")
	must(t, os.Remove(filepath.Join(dir, "tracked.txt")))
	write(t, filepath.Join(repo, "tracked.txt"), "local tracked changes\n")
	paths := []string{".env", ".env.local", "config/local.yaml", "tracked.txt"}
	command := `test -f .env && printf '%s\n' "$PWD" "$TERRACE_SOURCE_DIR" "$TERRACE_WORKTREE_DIR" "$TERRACE_BRANCH" > setup-result`
	must(t, m.PrepareWorktree(repo, dir, branch, paths, command, nil))

	for name, expected := range map[string]string{
		".env": "test-only copied value\n", ".env.local": "existing destination\n",
		"config/local.yaml": "local option\n", "setup-result": strings.Join([]string{dir, repo, dir, branch, ""}, "\n"),
	} {
		if got := read(t, filepath.Join(dir, name)); got != expected {
			t.Fatalf("unexpected contents at %q", name)
		}
	}
	for _, name := range []string{"tracked.txt", ".env.extra"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected copy of %q: %v", name, err)
		}
	}
	info, err := os.Stat(filepath.Join(dir, ".env"))
	must(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatalf("copied file mode: %v", info.Mode().Perm())
	}
}

func prepRepo(t *testing.T) (*Manager, string, string) {
	t.Helper()
	m, repo, root := makeRepo(t)
	write(t, filepath.Join(repo, ".gitignore"), ".env*\nconfig/\n")
	assertOK(t, m.CommitWorktree(repo, "ignore local files"))
	write(t, filepath.Join(repo, ".env"), "test-only copied value\n")
	write(t, filepath.Join(repo, ".env.local"), "source local settings\n")
	write(t, filepath.Join(repo, ".env.extra"), "excluded local settings\n")
	must(t, os.Mkdir(filepath.Join(repo, "config"), 0700))
	write(t, filepath.Join(repo, "config/local.yaml"), "local option\n")
	return m, repo, root
}

func TestWorktreePreparationRejectsEscapesAndUnignoredFiles(t *testing.T) {
	m, repo, root := prepRepo(t)
	dir, branch, _ := newWorktree(t, m, repo, root)
	external := t.TempDir()
	write(t, filepath.Join(external, "private"), "outside test value")
	must(t, os.Symlink(filepath.Join(external, "private"), filepath.Join(repo, ".env.escape")))
	write(t, filepath.Join(repo, "unignored"), "unignored test value")
	must(t, os.Symlink(external, filepath.Join(dir, "config")))

	for _, path := range []string{"../escape", ".env*", ".git/config", "unignored", ".env.escape", "config/local.yaml"} {
		err := m.PrepareWorktree(repo, dir, branch, []string{path}, "touch should-not-run", nil)
		var step *PreparationError
		if !errors.As(err, &step) || step.Step != "copy" || step.Path != path ||
			strings.Contains(err.Error(), "test value") {
			t.Fatalf("unexpected error for %q: %v", path, err)
		}
	}
	for _, path := range []string{
		filepath.Join(external, "local.yaml"), filepath.Join(dir, ".env.escape"),
		filepath.Join(dir, "unignored"), filepath.Join(dir, "should-not-run"),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preparation wrote %q: %v", path, err)
		}
	}
}

func TestWorktreeSetupFailureIsRedactedAndKillsProcessGroupOnTimeout(t *testing.T) {
	m, repo, root := prepRepo(t)
	dir, branch, _ := newWorktree(t, m, repo, root)
	err := m.PrepareWorktree(repo, dir, branch, []string{".env"}, "cat .env; cat .env >&2; exit 17", nil)
	var step *PreparationError
	if !errors.As(err, &step) || step.Step != "setup" || !strings.Contains(err.Error(), "exit status 17") ||
		strings.Contains(err.Error(), "test-only copied value") {
		t.Fatalf("unexpected setup error: %v", err)
	}
	started := time.Now()
	err = runSetupCommand(repo, dir, branch, `(sleep 1; touch child-survived) & touch setup-started; wait`, 250*time.Millisecond, nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) >= time.Second {
		t.Fatalf("setup did not time out promptly: %v after %s", err, time.Since(started))
	}
	_, err = os.Stat(filepath.Join(dir, "setup-started"))
	must(t, err)
	time.Sleep(time.Until(started.Add(1100 * time.Millisecond)))
	if _, err := os.Stat(filepath.Join(dir, "child-survived")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("setup child survived the timeout: %v", err)
	}
}

func TestInitGitRepoAndRetry(t *testing.T) {
	gitTestConfig(t)
	m := &Manager{}
	repo := t.TempDir()
	if m.IsGitRepo(repo) {
		t.Fatal("detected an ordinary directory as a Git worktree")
	}
	hooks := t.TempDir()
	hook := filepath.Join(hooks, "pre-commit")
	must(t, os.WriteFile(hook, []byte("#!/bin/sh\necho forced-hook-failure >&2\nexit 1\n"), 0700))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", hooks)
	if err := m.InitGitRepo(repo); err == nil || !strings.Contains(err.Error(), "forced-hook-failure") {
		t.Fatalf("expected forced commit failure, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(repo, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Git metadata left after failed initialization: %v", err)
	}

	must(t, os.Remove(hook))
	gitOutput(t, repo, "config", "--global", "user.name", "Configured Name")
	must(t, m.InitGitRepo(repo))
	if !m.IsGitRepo(repo) || m.GetCurrentBranch(repo) != "main" {
		t.Fatal("retry did not initialize the main branch")
	}
	if got := gitOutput(t, repo, "log", "-1", "--format=%s|%an|%ae"); got != "Initial commit|Configured Name|terrace@localhost" {
		t.Fatalf("initial commit: %q", got)
	}
	if got := gitOutput(t, repo, "ls-tree", "HEAD"); got != "" {
		t.Fatalf("initial tree is not empty: %q", got)
	}
	if _, err := git(repo, "config", "--get", "user.email"); !exitCode(err, 1) {
		t.Fatalf("fallback email was persisted: %v", err)
	}
	head := gitOutput(t, repo, "rev-parse", "HEAD")
	must(t, m.InitGitRepo(repo))
	if got := gitOutput(t, repo, "rev-parse", "HEAD"); got != head {
		t.Fatalf("reinitialization changed HEAD: %q", got)
	}
	gitOutput(t, repo, "checkout", "--detach")
	if got := m.GetCurrentBranch(repo); got != gitOutput(t, repo, "rev-parse", "--short", "HEAD") {
		t.Fatalf("detached HEAD: %q", got)
	}
}

func TestGitInitializationUsesPinnedDirectory(t *testing.T) {
	gitTestConfig(t)
	parent := t.TempDir()
	original, moved := filepath.Join(parent, "original"), filepath.Join(parent, "moved")
	outside := t.TempDir()
	must(t, os.Mkdir(original, 0700))
	dir, err := os.Open(original)
	must(t, err)
	defer dir.Close()
	must(t, os.Rename(original, moved))
	must(t, os.Symlink(outside, original))

	m := &Manager{}
	must(t, m.InitGitRepoAt(dir))
	isGit, err := m.IsGitRepoAt(dir)
	must(t, err)
	if !isGit || m.GetCurrentBranch(moved) != "main" {
		t.Fatal("the open directory was not initialized")
	}
	gitOutput(t, moved, "rev-parse", "--verify", "HEAD^{commit}")
	if _, err := os.Lstat(filepath.Join(outside, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initialization touched the replacement directory: %v", err)
	}
}

func TestCreateWorktreeFailuresAndBranchCollision(t *testing.T) {
	m, repo, root := makeRepo(t)
	if dir, _, _, err := m.CreateWorktree(t.TempDir(), root, "thr_example", "Task"); err == nil || dir != "" {
		t.Fatalf("non-Git workspace returned %q, %v", dir, err)
	}

	blocked := filepath.Join(root, "thr_occupied")
	must(t, os.MkdirAll(blocked, 0700))
	write(t, filepath.Join(blocked, "keep.txt"), "keep")
	if _, _, _, err := m.CreateWorktree(repo, root, "thr_occupied", "Task"); err == nil {
		t.Fatal("accepted an occupied checkout path")
	}
	if got := read(t, filepath.Join(blocked, "keep.txt")); got != "keep" {
		t.Fatalf("occupied checkout mutated: %q", got)
	}
	if _, _, _, err := m.CreateWorktree(repo, root, "../escape", "Task"); err == nil {
		t.Fatal("accepted a thread ID that escapes the root")
	}

	gitOutput(t, repo, "branch", "terrace/add-feature-x-abcdef")
	dir, branch, base := newWorktree(t, m, repo, root)
	if dir != filepath.Join(root, "thr_abcdef0123") || branch != "terrace/add-feature-x-abcdef-2" || base != "main" {
		t.Fatalf("checkout: dir=%q, branch=%q, base=%q", dir, branch, base)
	}
	if got := m.GetCurrentBranch(dir); got != branch {
		t.Fatalf("checkout branch: %q", got)
	}

	gitTestConfig(t)
	unborn := t.TempDir()
	gitOutput(t, unborn, "init", "-q", "-b", "main")
	if dir, _, _, err := m.CreateWorktree(unborn, root, "thr_unborn", "Task"); err == nil || dir != "" || !strings.Contains(err.Error(), "create Git worktree") {
		t.Fatalf("unborn Git worktree returned %q, %v", dir, err)
	}
}

func TestWorktreeDiffCommitMergeAndRemove(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	gitOutput(t, repo, "config", "status.showUntrackedFiles", "no")
	write(t, filepath.Join(dir, "new.txt"), "new\n")
	untracked := m.GetDiffSummary(dir, base, model.DiffOptions{MaxChars: 40000})
	if !untracked.Dirty || len(untracked.Files) != 1 || untracked.Files[0].Path != "new.txt" {
		t.Fatalf("untracked-only diff: %+v", untracked)
	}
	gitOutput(t, repo, "config", "--unset", "status.showUntrackedFiles")
	gitOutput(t, repo, "config", "diff.noprefix", "true")
	gitOutput(t, repo, "config", "color.diff", "always")
	write(t, filepath.Join(dir, "tracked.txt"), "first\n修改\n")
	diff := m.GetDiffSummary(dir, base, model.DiffOptions{MaxChars: 40000})
	if !diff.IsGit || !diff.Dirty || diff.Branch != branch || diff.BaseBranch != base || diff.AheadCommits != 0 ||
		diff.Additions != 1 || diff.Deletions != 1 || diff.Status != " M tracked.txt\n?? new.txt" {
		t.Fatalf("diff summary: %+v", diff)
	}
	if len(diff.Files) != 2 || diff.Files[0].Path != "tracked.txt" || !diff.Files[1].Untracked ||
		!strings.Contains(diff.Diff, "--- a/tracked.txt\n+++ b/tracked.txt\n") ||
		!strings.Contains(diff.Diff, "+修改") || !strings.Contains(diff.Diff, "### Untracked files\n+ new.txt") ||
		strings.ContainsRune(diff.Diff, '\x1b') {
		t.Fatalf("diff contents: %+v", diff)
	}
	prefix := strings.SplitN(diff.Diff, "+修改", 2)[0] + "+修"
	short := m.GetDiffSummary(dir, base, model.DiffOptions{MaxChars: len([]rune(prefix))})
	if !short.Truncated || short.Diff != prefix+"\n\n... [diff truncated] ..." {
		t.Fatalf("Unicode truncation: %q", short.Diff)
	}
	assertOK(t, m.CommitWorktree(dir, "worker changes"))
	clean := m.CommitWorktree(dir, "")
	assertOK(t, clean)
	if !strings.Contains(clean.Message, "nothing new") {
		t.Fatalf("no-op commit: %+v", clean)
	}
	diff = m.GetDiffSummary(dir, base, model.DiffOptions{MaxChars: 40000})
	if diff.Dirty || diff.AheadCommits != 1 || !strings.Contains(diff.Diff, "### Committed changes (1 commit(s) ahead of main)") {
		t.Fatalf("committed diff summary: %+v", diff)
	}
	if before := read(t, filepath.Join(repo, "tracked.txt")); before != "first\nsecond\n" {
		t.Fatalf("base checkout changed before merge: %q", before)
	}

	write(t, filepath.Join(dir, "pending.txt"), "pending\n")
	assertOK(t, m.CommitWorktree(dir, "Commit pending work"))
	gitOutput(t, repo, "merge", "--no-ff", "-m", "Merge work", branch)
	if after := read(t, filepath.Join(repo, "tracked.txt")); after != "first\n修改\n" {
		t.Fatalf("base checkout after merge: %q", after)
	}
	if pending := read(t, filepath.Join(repo, "pending.txt")); pending != "pending\n" {
		t.Fatalf("pending file after merge: %q", pending)
	}
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, root, dir, branch, base))
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree remains: %v", err)
	}
	if _, err := git(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); !exitCode(err, 1) {
		t.Fatalf("worktree branch remains: %v", err)
	}
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, root, dir, branch, base))

	plain := m.GetDiffSummary(t.TempDir(), "", model.DiffOptions{MaxChars: 40000})
	if plain.IsGit || plain.Files == nil || len(plain.Files) != 0 {
		t.Fatalf("non-Git diff: %+v", plain)
	}
}

func TestCleanupWorktreeCanonicalContainment(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	outsideRoot := root + "-sibling"
	outside, outsideBranch, _, err := m.CreateWorktree(repo, outsideRoot, "thr_other", "Keep")
	must(t, err)
	private := filepath.Join(outside, "private.txt")
	write(t, private, "keep\n")

	link := filepath.Join(root, "escape")
	must(t, os.Symlink(outside, link))
	for _, path := range []string{root, outside, link} {
		if outcome := m.CleanupWorktree(repo, root, path, outsideBranch, base); outcome.Removed {
			t.Fatalf("removal accepted %q", path)
		}
	}
	if got := read(t, private); got != "keep\n" {
		t.Fatalf("outside file changed: %q", got)
	}
	if outcome := m.CleanupWorktree(repo, root, dir, outsideBranch, base); outcome.Removed {
		t.Fatal("removal accepted an unrelated branch")
	}
	if branch := m.GetCurrentBranch(outside); branch != outsideBranch {
		t.Fatalf("removed outside branch: %q", branch)
	}
	rootLink := filepath.Join(filepath.Dir(root), "root-link")
	must(t, os.Symlink(root, rootLink))
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, rootLink, filepath.Join(rootLink, filepath.Base(dir)), branch, base))
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canonical worktree still exists: %v", err)
	}
}

func TestCleanupWorktreeAfterWorkspaceChange(t *testing.T) {
	m, original, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, original, root)
	replacement := t.TempDir()
	must(t, m.InitGitRepo(replacement))
	assertCheckoutRemoved(t, m.CleanupWorktree(replacement, root, dir, branch, base))
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old worktree remains: %v", err)
	}
	if _, err := git(original, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); !exitCode(err, 1) {
		t.Fatalf("original worktree branch remains: %v", err)
	}
}

func assertCheckoutRemoved(t *testing.T, result model.WorktreeCleanup) {
	t.Helper()
	if !result.Removed || result.Reason != "" {
		t.Fatalf("worktree cleanup: %+v", result)
	}
}

func TestDiscardUnpublishedWorktreePreservesCommits(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(dir, "setup-output.txt"), "configured")
	assertOK(t, m.CommitWorktree(dir, "Setup produced a commit"))
	if err := m.DiscardUnpublishedWorktree(repo, root, dir, branch, base); err == nil {
		t.Fatal("discard accepted a worktree with an unmerged commit")
	}
	if got := read(t, filepath.Join(dir, "setup-output.txt")); got != "configured" {
		t.Fatalf("worktree content after discard: %q", got)
	}
	gitOutput(t, repo, "show-ref", "--verify", "refs/heads/"+branch)
}

func TestRemoteDefaultWorktreeCanMergeIntoLocalBase(t *testing.T) {
	m, repo, root := makeRepo(t)
	gitOutput(t, repo, "switch", "-c", "remote-release")
	write(t, filepath.Join(repo, "release.txt"), "release base")
	assertOK(t, m.CommitWorktree(repo, "Remote release base"))
	gitOutput(t, repo, "update-ref", "refs/remotes/origin/release", "HEAD")
	gitOutput(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/release")
	gitOutput(t, repo, "switch", "main")
	gitOutput(t, repo, "branch", "-D", "remote-release")

	dir, branch, base := newWorktree(t, m, repo, root)
	if base != "release" || read(t, filepath.Join(dir, "release.txt")) != "release base" {
		t.Fatalf("checkout did not use the remote default: %q", base)
	}
	gitOutput(t, repo, "switch", "-c", base, "refs/remotes/origin/release")
	write(t, filepath.Join(dir, "worker.txt"), "worker result")
	assertOK(t, m.CommitWorktree(dir, "Commit remote-based worker"))
	gitOutput(t, repo, "merge", "--no-ff", "-m", "Merge remote-based worker", branch)
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, root, dir, branch, base))
}

func TestCleanupRetainsEditsHiddenByIndexFlags(t *testing.T) {
	for _, flag := range []string{"assume-unchanged", "skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			m, repo, root := makeRepo(t)
			write(t, filepath.Join(repo, "tracked.txt"), "original")
			assertOK(t, m.CommitWorktree(repo, "Track local file"))
			dir, branch, base := newWorktree(t, m, repo, root)
			gitOutput(t, dir, "update-index", "--"+flag, "tracked.txt")
			write(t, filepath.Join(dir, "tracked.txt"), "local edit")
			if result := m.CleanupWorktree(repo, root, dir, branch, base); result.Removed {
				t.Fatalf("removed checkout containing a hidden edit: %+v", result)
			}
			if got := read(t, filepath.Join(dir, "tracked.txt")); got != "local edit" {
				t.Fatalf("local edit changed: %q", got)
			}
		})
	}
}

func TestCleanupRetainsIgnoredOrMovedCheckout(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(repo, ".git", "info", "exclude"), "local-only.txt\n")
	write(t, filepath.Join(dir, "local-only.txt"), "only copy")
	if result := m.CleanupWorktree(repo, root, dir, branch, base); result.Removed || !strings.Contains(result.Reason, "ignored") {
		t.Fatalf("cleanup accepted a worktree with ignored files: %+v", result)
	}
	moved := filepath.Join(root, "renamed")
	gitOutput(t, repo, "worktree", "move", "--", dir, moved)
	if result := m.CleanupWorktree(repo, root, dir, branch, base); result.Removed || !strings.Contains(result.Reason, moved) {
		t.Fatalf("cleanup accepted a moved worktree: %+v", result)
	}
	if got := read(t, filepath.Join(moved, "local-only.txt")); got != "only copy" {
		t.Fatalf("ignored content after cleanup: %q", got)
	}
}

func TestCleanupPreservesBranchCheckedOutElsewhere(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	other := filepath.Join(root, "other")
	gitOutput(t, repo, "worktree", "add", "--force", "--", other, branch)
	if result := m.CleanupWorktree(repo, root, dir, branch, base); !result.Removed || !strings.Contains(result.Reason, other) {
		t.Fatalf("cleanup did not preserve a branch checked out elsewhere: %+v", result)
	}
	gitOutput(t, other, "show-ref", "--verify", "refs/heads/"+branch)
}

func TestManagedWorktreesCanUseIgnoredStorageWithinRepo(t *testing.T) {
	m, repo, _ := makeRepo(t)
	visible := filepath.Join(repo, "unignored")
	if _, _, _, err := m.CreateWorktree(repo, visible, "thr_visible", "Visible"); err == nil {
		t.Fatal("created a managed checkout at an unignored path in the repository")
	}
	write(t, filepath.Join(repo, ".gitignore"), "data/\n")
	assertOK(t, m.CommitWorktree(repo, "Ignore the runtime data directory"))
	root := filepath.Join(repo, "data", "worktrees")
	dir, branch, base := newWorktree(t, m, repo, root)
	if gitOutput(t, repo, "status", "--porcelain") != "" {
		t.Fatal("managed checkout appeared in the source worktree status")
	}
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, root, dir, branch, base))
}

func TestIsGitRootCacheAndInvalidation(t *testing.T) {
	gitTestConfig(t)
	var clockMu sync.Mutex
	current := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	var probes atomic.Int32

	m := &Manager{
		now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return current
		},
		probeGitRoot: func(path string) bool {
			probes.Add(1)
			return probeGitRootDefault(path)
		},
	}

	if m.IsGitRoot("") {
		t.Fatal("empty path must not be a Git root")
	}
	if got := probes.Load(); got != 0 {
		t.Fatalf("empty path probed git %d times", got)
	}

	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	must(t, os.Mkdir(repo, 0700))

	// First check misses cache and caches negative result across equivalent cleaned paths.
	if m.IsGitRoot(repo) {
		t.Fatal("uninitialized directory reported as Git root")
	}
	if got := probes.Load(); got != 1 {
		t.Fatalf("expected 1 probe, got %d", got)
	}
	for _, variant := range []string{repo, repo + string(filepath.Separator), filepath.Join(repo, ".")} {
		if m.IsGitRoot(variant) {
			t.Fatalf("cached negative entry failed for %q", variant)
		}
	}
	if got := probes.Load(); got != 1 {
		t.Fatalf("expected cache hit with 1 total probe, got %d", got)
	}

	// InitGitRepo immediately invalidates the cached negative entry without waiting for TTL.
	must(t, m.InitGitRepo(repo))
	if !m.IsGitRoot(repo) {
		t.Fatal("IsGitRoot remained stale false after InitGitRepo")
	}
	if got := probes.Load(); got != 2 {
		t.Fatalf("expected 2 probes after InitGitRepo invalidation, got %d", got)
	}
	if !m.IsGitRoot(repo) {
		t.Fatal("cached positive entry failed")
	}
	if got := probes.Load(); got != 2 {
		t.Fatalf("expected cache hit on positive entry, got %d", got)
	}

	// Subdirectory inside repo is not a Git root and caches independently.
	sub := filepath.Join(repo, "sub")
	must(t, os.Mkdir(sub, 0700))
	if m.IsGitRoot(sub) {
		t.Fatal("subdirectory reported as Git root")
	}
	if m.IsGitRoot(sub) {
		t.Fatal("cached subdirectory reported as Git root")
	}
	if got := probes.Load(); got != 3 {
		t.Fatalf("expected 3 probes including subdirectory, got %d", got)
	}

	// Advancing clock past TTL forces a fresh probe.
	clockMu.Lock()
	current = current.Add(gitRootCacheTTL + time.Second)
	clockMu.Unlock()
	if !m.IsGitRoot(repo) {
		t.Fatal("repo should remain Git root after TTL expiry")
	}
	if got := probes.Load(); got != 4 {
		t.Fatalf("expected 4 probes after TTL expiry, got %d", got)
	}

	// CreateWorktree invalidates the newly created checkout path, and CleanupWorktree invalidates on removal.
	worktreesRoot := filepath.Join(parent, "worktrees")
	predictedWorktree := filepath.Join(worktreesRoot, "thr_cache1")
	if m.IsGitRoot(predictedWorktree) {
		t.Fatal("nonexistent worktree path reported as Git root")
	}
	wtDir, branch, base, err := m.CreateWorktree(repo, worktreesRoot, "thr_cache1", "Cache test")
	must(t, err)
	if !m.IsGitRoot(wtDir) {
		t.Fatal("new worktree path remained stale false after CreateWorktree")
	}
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, worktreesRoot, wtDir, branch, base))
	if m.IsGitRoot(wtDir) {
		t.Fatal("removed worktree path remained stale true after CleanupWorktree")
	}

	// InitGitRepoAt also invalidates cached entries immediately.
	pinnedPath := filepath.Join(parent, "pinned")
	must(t, os.Mkdir(pinnedPath, 0700))
	if m.IsGitRoot(pinnedPath) {
		t.Fatal("uninitialized pinned dir reported as Git root")
	}
	dirHandle, err := os.Open(pinnedPath)
	must(t, err)
	defer dirHandle.Close()
	must(t, m.InitGitRepoAt(dirHandle))
	if !m.IsGitRoot(pinnedPath) {
		t.Fatal("IsGitRoot remained stale false after InitGitRepoAt")
	}
}

func TestIsGitRootCacheConcurrentRace(t *testing.T) {
	gitTestConfig(t)
	m := &Manager{gitRootTTL: 5 * time.Millisecond}
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	plain := filepath.Join(parent, "plain")
	must(t, os.Mkdir(repo, 0700))
	must(t, os.Mkdir(plain, 0700))
	must(t, m.InitGitRepo(repo))

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				if !m.IsGitRoot(repo) {
					t.Errorf("expected %q to be a Git root", repo)
				}
				if m.IsGitRoot(plain) {
					t.Errorf("expected %q not to be a Git root", plain)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			m.invalidateGitRoot(repo, plain)
			time.Sleep(time.Millisecond)
		}
	}()
	wg.Wait()
}

func TestGetDiffStat(t *testing.T) {
	m, repo, wtRoot := makeRepo(t)
	base := m.GetCurrentBranch(repo)

	// Non-git directory returns is_git=false.
	nonGit := m.GetDiffStat(t.TempDir(), "")
	if nonGit.IsGit || nonGit.Additions != 0 || nonGit.Deletions != 0 || nonGit.FilesChanged != 0 {
		t.Fatalf("unexpected non-git diff stat: %+v", nonGit)
	}

	clean := m.GetDiffStat(repo, "")
	if !clean.IsGit || clean.Branch != base || clean.Dirty || clean.Additions != 0 || clean.Deletions != 0 || clean.FilesChanged != 0 {
		t.Fatalf("unexpected clean shared diff stat: %+v", clean)
	}

	// Shared repo modifications + untracked file.
	write(t, filepath.Join(repo, "tracked.txt"), "line 1\nline 2\nline 3\n")
	write(t, filepath.Join(repo, "untracked.txt"), "brand new\n")
	sharedStat := m.GetDiffStat(repo, "")
	if !sharedStat.IsGit || !sharedStat.Dirty || sharedStat.Additions != 3 || sharedStat.Deletions != 2 || sharedStat.FilesChanged != 2 {
		t.Fatalf("unexpected dirty shared diff stat: %+v", sharedStat)
	}

	// Clean repo before creating a worktree branch.
	gitOutput(t, repo, "checkout", "--", "tracked.txt")
	must(t, os.Remove(filepath.Join(repo, "untracked.txt")))

	wtDir, branch, wtBase, err := m.CreateWorktree(repo, wtRoot, "thr_stat", "Diff stat test")
	must(t, err)
	write(t, filepath.Join(wtDir, "feature.go"), "package main\nfunc hi() {}\n")
	assertOK(t, m.CommitWorktree(wtDir, "add feature"))
	write(t, filepath.Join(wtDir, "tracked.txt"), "updated line\n")
	wtStat := m.GetDiffStat(wtDir, wtBase)
	if !wtStat.IsGit || wtStat.Branch != branch || wtStat.BaseBranch != wtBase || !wtStat.Dirty ||
		wtStat.AheadCommits != 1 || wtStat.Additions != 3 || wtStat.Deletions != 2 || wtStat.FilesChanged != 2 || wtStat.Error != "" {
		t.Fatalf("unexpected worktree diff stat: %+v", wtStat)
	}
}

func TestDiffPropagatesGitErrorsAndClampsNegativeMaxChars(t *testing.T) {
	m, repo, _ := makeRepo(t)
	write(t, filepath.Join(repo, "tracked.txt"), "changed line\n")

	// Negative maxDiffChars must clamp to 0 rather than slicing from the end.
	neg := m.GetDiffSummary(repo, "", model.DiffOptions{MaxChars: -5})
	if neg.Error != "" || !neg.Truncated || neg.Diff != "\n\n... [diff truncated] ..." {
		t.Fatalf("negative maxDiffChars summary: %+v", neg)
	}

	// Unborn repo (git init with zero commits) with untracked files must report dirty + untracked without error.
	unborn := t.TempDir()
	gitOutput(t, unborn, "init", "-q", "-b", "main")
	write(t, filepath.Join(unborn, "draft.txt"), "hello\n")
	unbornStat := m.GetDiffStat(unborn, "")
	if !unbornStat.IsGit || !unbornStat.Dirty || unbornStat.FilesChanged != 1 || unbornStat.Error != "" {
		t.Fatalf("unborn repo diff stat: %+v", unbornStat)
	}
	unbornSummary := m.GetDiffSummary(unborn, "", model.DiffOptions{MaxChars: 4000})
	if !unbornSummary.IsGit || !unbornSummary.Dirty || len(unbornSummary.Files) != 1 || !unbornSummary.Files[0].Untracked || unbornSummary.Error != "" {
		t.Fatalf("unborn repo diff summary: %+v", unbornSummary)
	}

	// An invalid commit ref passed to GetDiffSummaryAt must propagate an error
	// instead of silently returning a clean summary.
	badAt := m.GetDiffSummaryAt(repo, "main", "", BranchState{HeadSHA: strings.Repeat("0", 40)}, model.DiffOptions{MaxChars: 4000})
	if badAt.Error == "" {
		t.Fatalf("expected GetDiffSummaryAt error for invalid ref, got: %+v", badAt)
	}

	// Corrupting .git/index causes git status to fail; both GetDiffStat and GetDiffSummary must report Error.
	write(t, filepath.Join(repo, ".git", "index"), "corrupt-index-bytes")
	badStat := m.GetDiffStat(repo, "")
	if badStat.Error == "" {
		t.Fatalf("expected GetDiffStat error on corrupt index, got: %+v", badStat)
	}
	badSummary := m.GetDiffSummary(repo, "", model.DiffOptions{MaxChars: 4000})
	if badSummary.Error == "" {
		t.Fatalf("expected GetDiffSummary error on corrupt index, got: %+v", badSummary)
	}
}

func TestCreateWorktreePinnedBaseSHA(t *testing.T) {
	m, repo, root := makeRepo(t)
	first := CurrentCommit(repo)
	write(t, filepath.Join(repo, "later"), "new tip")
	assertOK(t, m.CommitWorktree(repo, "Advance main"))
	dir, _, base, sha, err := m.CreateWorktreeAt(repo, root, "thr_pinned", "Review", "main", strings.ToUpper(first))
	if err != nil || base != "main" || sha != first || CurrentCommit(dir) != first || CurrentCommit(repo) == first {
		t.Fatalf("base=%s sha=%s start=%s err=%v", base, sha, first, err)
	}
	for _, invalid := range []string{"HEAD", first[:8], strings.Repeat("a", 40), strings.Repeat("g", 64), gitOutput(t, repo, "rev-parse", "HEAD^{tree}")} {
		if _, _, _, err := m.CreateWorktree(repo, root, "thr_invalid", "Invalid", "", invalid); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	if !ValidBaseSHA(strings.Repeat("f", 64)) {
		t.Fatal("SHA-256 commit IDs should be accepted")
	}
}
