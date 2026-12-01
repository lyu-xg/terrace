package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFinishLandConcurrentBaseCheckout(t *testing.T) {
	for _, change := range []string{"switch", "advance", "symbolic-ref", "ref-advance", "dirty"} {
		t.Run(change, func(t *testing.T) {
			m, repo, root := makeRepo(t)
			dir, branch, base := newWorktree(t, m, repo, root)
			baseSHA := gitOutput(t, repo, "rev-parse", "HEAD")
			gitOutput(t, repo, "branch", "other", baseSHA)
			write(t, filepath.Join(dir, "tracked.txt"), "intermediate\n")
			assertOK(t, m.CommitWorktree(dir, "Intermediate"))
			mid := gitOutput(t, dir, "rev-parse", "HEAD")
			write(t, filepath.Join(dir, "tracked.txt"), "reviewed\n")
			assertOK(t, m.CommitWorktree(dir, "Reviewed changes"))
			head := gitOutput(t, dir, "rev-parse", "HEAD")

			bin := t.TempDir()
			realGit, err := exec.LookPath("git")
			must(t, err)
			realGit, err = filepath.Abs(realGit)
			must(t, err)
			ready, release := filepath.Join(bin, "ready"), filepath.Join(bin, "release")
			write(t, filepath.Join(bin, "git"), `#!/bin/sh
if [ "$(pwd -P)" = "$LAND_CHECKOUT" ]; then
	case " $* " in
		*" merge --ff-only "*|*" update-ref --stdin "*)
			touch "$LAND_READY"
			while [ ! -f "$LAND_RELEASE" ]; do sleep 0.01; done
			;;
	esac
fi
exec "$LAND_REAL_GIT" "$@"
`)
			must(t, os.Chmod(filepath.Join(bin, "git"), 0700))
			canonical, err := canonicalPath(repo)
			must(t, err)
			t.Setenv("LAND_CHECKOUT", canonical)
			t.Setenv("LAND_READY", ready)
			t.Setenv("LAND_RELEASE", release)
			t.Setenv("LAND_REAL_GIT", realGit)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			attempt := make(chan error, 1)
			go func() {
				defer func() { _ = os.WriteFile(release, nil, 0600) }()
				tick := time.NewTicker(5 * time.Millisecond)
				defer tick.Stop()
				for {
					if _, err := os.Stat(ready); err == nil {
						break
					}
					select {
					case <-ctx.Done():
						attempt <- ctx.Err()
						return
					case <-tick.C:
					}
				}
				if change == "dirty" {
					attempt <- os.WriteFile(filepath.Join(repo, "untracked"), []byte("external edit"), 0600)
					return
				}
				var args []string
				switch change {
				case "switch":
					args = []string{"switch", "other"}
				case "advance":
					args = []string{"reset", "--hard", mid}
				case "symbolic-ref":
					args = []string{"symbolic-ref", "HEAD", "refs/heads/other"}
				case "ref-advance":
					// An empty commit changes the validated SHA without making
					// the index or checkout dirty.
					empty := exec.CommandContext(ctx, realGit, "-C", repo, "commit-tree", baseSHA+"^{tree}", "-p", baseSHA, "-m", "External ref advance")
					out, err := empty.Output()
					if err != nil {
						attempt <- err
						return
					}
					args = []string{"update-ref", branchRef(base), strings.TrimSpace(string(out)), baseSHA}
				}
				out, err := exec.CommandContext(ctx, realGit, append([]string{"-C", repo}, args...)...).CombinedOutput()
				if err != nil {
					if strings.Contains(string(out), "index.lock") {
						err = os.ErrExist
					} else {
						err = errors.New(string(out))
					}
				}
				attempt <- err
			}()

			reviewed, err := m.InspectBranch(repo, dir, branch, base)
			must(t, err)
			landErr := m.FinishLand(repo, dir, branch, base, reviewed)
			changeErr := <-attempt
			if ctx.Err() != nil {
				t.Fatalf("did not reach the land update: %v", changeErr)
			}
			if changeErr != nil && changeErr != os.ErrExist {
				t.Fatalf("external Git command failed outside the index lock: %v", changeErr)
			}
			if change == "dirty" {
				must(t, changeErr)
				if !errors.Is(landErr, ErrBaseDirty) {
					t.Errorf("land error after external edit = %v, want %v", landErr, ErrBaseDirty)
				}
				if got := gitOutput(t, repo, "rev-parse", branchRef(base)); got != baseSHA {
					t.Errorf("dirty checkout was advanced to %s", got)
				}
				if got := read(t, filepath.Join(repo, "tracked.txt")); got != "first\nsecond\n" {
					t.Errorf("refused land changed the tracked file to %q", got)
				}
			} else if changeErr == nil {
				if landErr == nil || gitOutput(t, repo, "rev-parse", "HEAD") == head {
					t.Errorf("land mutated the checkout after external %s: land error = %v", change, landErr)
				}
			} else {
				must(t, landErr)
				if got := gitOutput(t, repo, "rev-parse", "HEAD"); got != head {
					t.Errorf("land got %s, want %s", got, head)
				}
				if got := read(t, filepath.Join(repo, "tracked.txt")); got != "reviewed\n" {
					t.Errorf("completed land left the tracked file at %q", got)
				}
			}
			if got := gitOutput(t, repo, "rev-parse", "refs/heads/other"); got != baseSHA {
				t.Errorf("land moved the other branch to %s", got)
			}
			status := gitOutput(t, repo, "status", "--porcelain")
			if change == "dirty" {
				if status != "?? untracked" {
					t.Errorf("base checkout status = %q, want only the external change", status)
				}
			} else if status != "" {
				t.Errorf("base checkout is out of sync after land: %s", status)
			}
		})
	}
}

func TestFinishLandPreservesCheckedOutGitPolicy(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	baseSHA := gitOutput(t, repo, "rev-parse", "HEAD")
	gitOutput(t, repo, "update-ref", "ORIG_HEAD", "HEAD^")
	gitOutput(t, repo, "config", "merge.verifySignatures", "true")
	gitOutput(t, dir, "-c", "commit.gpgSign=false", "commit", "--allow-empty", "-m", "Unsigned fixture")
	reviewed, err := m.InspectBranch(repo, dir, branch, base)
	must(t, err)
	if err := m.FinishLand(repo, dir, branch, base, reviewed); err == nil {
		t.Fatal("land accepted an unsigned commit despite merge.verifySignatures")
	}
	if got := gitOutput(t, repo, "rev-parse", "HEAD"); got != baseSHA {
		t.Fatalf("refused land moved the base to %s", got)
	}
	gitOutput(t, repo, "config", "merge.verifySignatures", "false")
	must(t, m.FinishLand(repo, dir, branch, base, reviewed))
	if got := gitOutput(t, repo, "rev-parse", "ORIG_HEAD"); got != baseSHA {
		t.Fatalf("ORIG_HEAD = %s, want pre-land commit %s", got, baseSHA)
	}
}

func TestFinishLandPreservesIgnoredBaseFiles(t *testing.T) {
	m, repo, root := makeRepo(t)
	write(t, filepath.Join(repo, ".gitignore"), "local.cache\n")
	assertOK(t, m.CommitWorktree(repo, "Ignore local cache"))
	baseSHA := gitOutput(t, repo, "rev-parse", "HEAD")
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(repo, "local.cache"), "private local data\n")
	write(t, filepath.Join(dir, "local.cache"), "worker data\n")
	gitOutput(t, dir, "add", "-f", "local.cache")
	gitOutput(t, dir, "commit", "-m", "Track cache file")
	reviewed, err := m.InspectBranch(repo, dir, branch, base)
	must(t, err)
	if err := m.FinishLand(repo, dir, branch, base, reviewed); err == nil {
		t.Error("land accepted a collision with a local ignored file")
	}
	if got := read(t, filepath.Join(repo, "local.cache")); got != "private local data\n" {
		t.Errorf("land overwrote ignored contents: %q", got)
	}
	if got := gitOutput(t, repo, "rev-parse", "HEAD"); got != baseSHA {
		t.Errorf("land advanced the base on collision: %s", got)
	}
}
