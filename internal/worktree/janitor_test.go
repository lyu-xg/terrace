package worktree

import (
	"archive/tar"
	"crypto/rand"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestJanitorArchive(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(repo, ".git", "info", "exclude"), "out/\n.venv/\n.cache/\n.env\n")
	for _, d := range []string{"out", ".venv", ".cache"} {
		must(t, os.Mkdir(filepath.Join(dir, d), 0700))
		write(t, filepath.Join(dir, d, "a.log"), "sample")
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "external")
	write(t, target, "untouched")
	must(t, os.Symlink(outside, filepath.Join(dir, "out/shared")))
	must(t, os.Symlink(target, filepath.Join(dir, "out/file")))
	must(t, os.Symlink(target+".missing", filepath.Join(dir, "out/dangling")))
	write(t, filepath.Join(dir, "out/cache.pyc"), "discard")
	dest := filepath.Join(t.TempDir(), "a.tar.zst")
	plan := model.JanitorPlan{Archive: dest, DryRun: true, BeforeRemove: func() error { return nil }}
	run := func() model.WorktreeCleanup { return m.JanitorCleanup(repo, root, dir, branch, base, plan) }
	if r := run(); r.Reason != "eligible" {
		t.Fatal(r)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	plan.DryRun = false
	write(t, filepath.Join(dir, ".env"), "synthetic")
	if r := run(); r.Reason != "protected" {
		t.Fatal(r)
	}
	must(t, os.Remove(filepath.Join(dir, ".env")))
	assertCheckoutRemoved(t, run())
	if read(t, target) != "untouched" {
		t.Fatal("symlink target was modified")
	}
	assertSingleOutput(t, dest, "out/a.log", "sample")
}

func TestJanitorTrackedVenv(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := trackedVenvWorktree(t, m, repo, root)
	plan := model.JanitorPlan{Archive: filepath.Join(t.TempDir(), "a.tar.zst"), BeforeRemove: func() error { return nil }}
	assertCheckoutRemoved(t, m.JanitorCleanup(repo, root, dir, branch, base, plan))
	assertSingleOutput(t, plan.Archive, "pkg/venv/results.csv", "keep\n")
}

func assertSingleOutput(t *testing.T, dest, name, contents string) {
	t.Helper()
	f, err := os.Open(dest)
	must(t, err)
	defer f.Close()
	dec, err := zstd.NewReader(f)
	must(t, err)
	defer dec.Close()
	tr := tar.NewReader(dec)
	h, err := tr.Next()
	must(t, err)
	b, err := io.ReadAll(tr)
	must(t, err)
	if h.Name != name || string(b) != contents {
		t.Fatal(h)
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Fatal(err)
	}
}

func TestJanitorBranch(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	plan := model.JanitorPlan{Archive: filepath.Join(t.TempDir(), "a.tar.zst"), BeforeRemove: func() error { return nil }}
	run := func() model.WorktreeCleanup { return m.JanitorCleanup(repo, root, dir, branch, base, plan) }
	write(t, filepath.Join(dir, "tracked.txt"), "new")
	if r := run(); r.Removed {
		t.Fatal(r)
	}
	assertOK(t, m.CommitWorktree(dir, "synthetic"))
	if r := run(); r.Reason != "local" {
		t.Fatal(r)
	}
	gitOutput(t, dir, "update-ref", "refs/remotes/origin/example", "HEAD")
	assertCheckoutRemoved(t, run())
	gitOutput(t, repo, "show-ref", "--verify", branchRef(branch))
}

func TestJanitorIgnoresReplacementAncestry(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(dir, "tracked.txt"), "local")
	assertOK(t, m.CommitWorktree(dir, "local"))
	gitOutput(t, repo, "commit", "--allow-empty", "-qm", "independent base")
	gitOutput(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	// Only the replacement history makes the local commit appear merged and pushed.
	gitOutput(t, repo, "replace", "--graft", "HEAD", branchRef(branch))
	plan := model.JanitorPlan{Archive: filepath.Join(t.TempDir(), "a.tar.zst"), DryRun: true}
	if r := m.JanitorCleanup(repo, root, dir, branch, base, plan); r.Reason != "local" {
		t.Fatal(r)
	}
	if r := m.CleanupWorktree(repo, root, dir, branch, base); r.Removed || !strings.Contains(r.Reason, "merged") {
		t.Fatal(r)
	}
}

func TestJanitorMissingDetachedRegistrationViaSymlink(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, _ := newWorktree(t, m, repo, root)
	gitOutput(t, dir, "checkout", "--detach")
	alias := filepath.Join(t.TempDir(), "alias")
	must(t, os.Symlink(root, alias))
	must(t, os.Rename(dir, filepath.Join(root, "moved")))
	path := filepath.Join(alias, filepath.Base(dir))
	if CheckoutAbsent(repo, path, branch) {
		t.Fatal("detached registration missed through symlinked parent")
	}
	gitOutput(t, repo, "worktree", "prune")
	if !CheckoutAbsent(repo, path, branch) {
		t.Fatal("checkout still present after pruning the registration")
	}
}

func TestJanitorRefusesUnsafeArchives(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(repo, ".git", "info", "exclude"), "out/\n")
	dest := filepath.Join(t.TempDir(), "a.tar.zst")
	plan := model.JanitorPlan{Archive: dest, BeforeRemove: func() error { return nil }}
	check := func(reason string) {
		t.Helper()
		if r := m.JanitorCleanup(repo, root, dir, branch, base, plan); r.Removed || r.Reason != reason {
			t.Fatal(r)
		}
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	gitOutput(t, repo, "worktree", "lock", dir)
	check("protected")
	gitOutput(t, repo, "worktree", "unlock", dir)
	out := filepath.Join(dir, "out")
	must(t, os.Mkdir(out, 0700))
	file := filepath.Join(out, "checkpoint")
	write(t, file, "sample")
	must(t, os.Truncate(file, maxFile+1))
	check("oversized")
	must(t, os.Remove(file))
	must(t, os.Symlink(repo, filepath.Join(out, ".env")))
	check("protected")
}

func TestJanitorResolvedBundle(t *testing.T) {
	m, repo, root := makeRepo(t)
	// The base contains incompressible history that must not enter the bundle.
	data := make([]byte, 1<<20)
	_, err := rand.Read(data)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(repo, "large"), data, 0600))
	assertOK(t, m.CommitWorktree(repo, "large base"))
	restore := t.TempDir()
	gitOutput(t, repo, "clone", "--no-local", "--quiet", repo, restore)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(dir, "tracked.txt"), "local")
	assertOK(t, m.CommitWorktree(dir, "local"))
	tip := gitOutput(t, dir, "rev-parse", "HEAD")
	dest := t.TempDir()
	plan := model.JanitorPlan{Archive: filepath.Join(dest, "a.tar.zst"), Bundle: filepath.Join(dest, "a.bundle"),
		DryRun: true, AllowResolvedLocal: true, BeforeRemove: func() error { return nil }}
	run := func() model.WorktreeCleanup { return m.JanitorCleanup(repo, root, dir, branch, base, plan) }
	if r := run(); r.Reason != "eligible" || r.Removed {
		t.Fatal(r)
	}
	entries, err := os.ReadDir(dest)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	plan.DryRun = false
	write(t, plan.Bundle, "previous")
	if r := run(); r.Reason != "archive" || r.Removed || read(t, plan.Bundle) != "previous" {
		t.Fatal(r)
	}
	must(t, os.Remove(plan.Bundle))
	assertCheckoutRemoved(t, run())
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	info, err := os.Stat(plan.Bundle)
	must(t, err)
	if info.Size() == 0 || info.Size() > 64<<10 || info.Mode().Perm() != 0600 {
		t.Fatal(info)
	}
	gitOutput(t, restore, "bundle", "verify", plan.Bundle)
	gitOutput(t, restore, "fetch", plan.Bundle, branchRef(branch))
	if gitOutput(t, restore, "rev-parse", "FETCH_HEAD") != tip || gitOutput(t, repo, "rev-parse", branchRef(branch)) != tip {
		t.Fatal("lost worker tip")
	}
	entries, err = os.ReadDir(dest)
	must(t, err)
	if len(entries) != 2 {
		t.Fatal(entries)
	}
}

func TestJanitorBundleFailureKeepsCheckout(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(dir, "tracked.txt"), "local")
	assertOK(t, m.CommitWorktree(dir, "local"))
	dest := t.TempDir()
	plan := model.JanitorPlan{Archive: filepath.Join(dest, "a.tar.zst"), Bundle: filepath.Join(dest, "missing", "a.bundle"),
		AllowResolvedLocal: true, BeforeRemove: func() error { t.Fatal("removal attempted"); return nil }}
	if r := m.JanitorCleanup(repo, root, dir, branch, base, plan); r.Removed || r.Reason != "archive" {
		t.Fatal(r)
	}
	baseSHA := gitOutput(t, repo, "rev-parse", "HEAD")
	tip := gitOutput(t, dir, "rev-parse", "HEAD")
	if _, err := writeBundle(repo, dest, baseSHA, branchRef(branch), tip, 16); err != oversized {
		t.Fatalf("expected pack size limit, got %v", err)
	}
	if _, err := writeBundle(repo, dest, baseSHA, branchRef(branch), strings.Repeat("0", 40), maxArchive); err == nil {
		t.Fatal("bundle with unexpected tip accepted")
	}
	entries, err := os.ReadDir(dest)
	must(t, err)
	if len(entries) != 0 || read(t, filepath.Join(dir, "tracked.txt")) != "local" {
		t.Fatal(entries)
	}
}

func TestJanitorRollsBackBundleOnArchiveCollision(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(dir, "tracked.txt"), "local")
	assertOK(t, m.CommitWorktree(dir, "local"))
	dest := t.TempDir()
	plan := model.JanitorPlan{Archive: filepath.Join(dest, "a.tar.zst"), Bundle: filepath.Join(dest, "a.bundle"),
		AllowResolvedLocal: true, BeforeRemove: func() error { return nil }}
	run := func() model.WorktreeCleanup { return m.JanitorCleanup(repo, root, dir, branch, base, plan) }

	// Occupy the tar path after prepareArchive's initial existence check.
	realGit, err := exec.LookPath("git")
	must(t, err)
	bin := t.TempDir()
	write(t, filepath.Join(bin, "git"), `#!/bin/sh
case " $* " in
    *" bundle verify "*) printf previous > "$TEST_ARCHIVE" || exit 1 ;;
esac
exec "$TEST_GIT" "$@"
`)
	must(t, os.Chmod(filepath.Join(bin, "git"), 0700))
	t.Setenv("TEST_GIT", realGit)
	t.Setenv("TEST_ARCHIVE", plan.Archive)
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+path)
	if r := run(); r.Removed || r.Reason != "archive" {
		t.Fatal(r)
	}
	if read(t, filepath.Join(dir, "tracked.txt")) != "local" || read(t, plan.Archive) != "previous" {
		t.Fatal("checkout or competing archive changed")
	}
	if _, err := os.Lstat(plan.Bundle); !os.IsNotExist(err) {
		t.Fatalf("orphaned bundle after failed tar publication: %v", err)
	}
	t.Setenv("PATH", path)
	must(t, os.Remove(plan.Archive))
	assertCheckoutRemoved(t, run())
	gitOutput(t, repo, "bundle", "verify", plan.Bundle)
}

func TestJanitorRechecksHeadAfterAudit(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	plan := model.JanitorPlan{
		Archive: filepath.Join(t.TempDir(), "outputs.tar.zst"),
		BeforeRemove: func() error {
			gitOutput(t, dir, "commit", "--allow-empty", "-qm", "concurrent commit")
			return nil
		},
	}
	if r := m.JanitorCleanup(repo, root, dir, branch, base, plan); r.Removed || r.Reason != "changed" {
		t.Fatal(r)
	}
	if got := gitOutput(t, dir, "log", "-1", "--format=%s"); got != "concurrent commit" {
		t.Fatal(got)
	}
}
