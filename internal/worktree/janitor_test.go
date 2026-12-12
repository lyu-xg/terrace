package worktree

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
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
	if h.Name != "out/a.log" || string(b) != "sample" {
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
	must(t, os.Symlink(repo, file))
	check("protected")
}
