package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

func TestCleanupDisposableCaches(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(repo, ".git/info/exclude"), "*\n")
	for _, name := range []string{".venv", "venv", "__pycache__", ".cache", ".pytest_cache", ".ruff_cache", ".mypy_cache", "node_modules", ".venv-cache",
		".tox", ".next", ".nuxt", ".vite", ".turbo", ".parcel-cache", ".gradle", "htmlcov", "python", "conda"} {
		path := filepath.Join(dir, name)
		must(t, os.Mkdir(path, 0700))
		cache := filepath.Join(path, "read-only")
		write(t, cache, "cache")
		must(t, os.Chmod(cache, 0444))
	}
	write(t, filepath.Join(dir, "python/pyvenv.cfg"), "test")
	must(t, os.Mkdir(filepath.Join(dir, "conda/conda-meta"), 0700))
	for _, name := range []string{"code.pyc", "code.pyo", ".DS_Store", ".coverage", "coverage.xml"} {
		write(t, filepath.Join(dir, name), "cache")
	}
	must(t, os.Symlink(repo, filepath.Join(dir, ".venv/bin")))
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, root, dir, branch, base))
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("checkout retained", err)
	}
	gitOutput(t, repo, "status", "--porcelain")
}

func trackedVenvWorktree(t *testing.T, m *Manager, repo, root string) (string, string, string) {
	t.Helper()
	write(t, filepath.Join(repo, ".gitignore"), "*.csv\n/.venv/\n/venv/\n")
	must(t, os.MkdirAll(filepath.Join(repo, "pkg/venv"), 0700))
	write(t, filepath.Join(repo, "pkg/venv/manager.py"), "# tracked\n")
	assertOK(t, m.CommitWorktree(repo, "Track the environment manager"))
	dir, branch, base := newWorktree(t, m, repo, root)
	for _, cache := range []string{".venv", "venv"} {
		must(t, os.Mkdir(filepath.Join(dir, cache), 0700))
		write(t, filepath.Join(dir, cache, "cache.dat"), "discard")
	}
	write(t, filepath.Join(dir, "pkg/venv/results.csv"), "keep\n")
	return dir, branch, base
}

func TestCleanupTrackedVenv(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := trackedVenvWorktree(t, m, repo, root)
	retained, err := m.HasRetainedIgnoredFiles(repo, dir, nil)
	must(t, err)
	if !retained {
		t.Error("ignored output under tracked pkg/venv was classified as cache")
	}
	if r := m.CleanupWorktree(repo, root, dir, branch, base); r.Removed || !strings.Contains(r.Reason, "ignored") {
		t.Fatal(r)
	}
	output := filepath.Join(dir, "pkg/venv/results.csv")
	if read(t, output) != "keep\n" {
		t.Fatal("ignored output changed")
	}
	must(t, os.Remove(output))
	assertCheckoutRemoved(t, m.CleanupWorktree(repo, root, dir, branch, base))
}

func TestCleanupOversizedCopy(t *testing.T) {
	m, repo, root := prepRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	for _, parent := range []string{repo, dir} {
		path := filepath.Join(parent, ".env")
		write(t, path, "")
		must(t, os.Truncate(path, maxFile+1))
	}
	if r := m.CleanupWorktree(repo, root, dir, branch, base, ".env"); r.Removed || !strings.Contains(r.Reason, "ignored") {
		t.Fatal(r)
	}
}

func TestCleanupProtectedIgnoredEntries(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	write(t, filepath.Join(repo, ".git/info/exclude"), "*\n")
	must(t, os.Mkdir(filepath.Join(dir, ".cache"), 0700))
	plan := model.JanitorPlan{DryRun: true, Archive: filepath.Join(t.TempDir(), "outputs.tar.zst")}
	for _, name := range []string{"output.log", "notes.txt", ".env", ".cache/.env.test", ".cache/cert.pem", ".cache/id_rsa", ".cache/.git", ".cache/repo/.git", "pipe", ".cache/pipe", "shared", ".cache/.aws"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name)
			switch name {
			case ".cache/repo/.git":
				must(t, os.MkdirAll(path, 0700))
			case "pipe", ".cache/pipe":
				must(t, unix.Mkfifo(path, 0600))
			case "shared", ".cache/.aws":
				must(t, os.Symlink(repo, path))
			default:
				write(t, path, "keep")
			}
			defer os.Remove(path)
			if r := m.CleanupWorktree(repo, root, dir, branch, base); r.Removed || !strings.Contains(r.Reason, "ignored") {
				t.Fatal(r)
			}
			want := "protected"
			if name == "shared" || name == "output.log" || name == "notes.txt" {
				want = "eligible"
			}
			if r := m.JanitorCleanup(repo, root, dir, branch, base, plan); r.Removed || r.Reason != want {
				t.Fatal(r)
			}
		})
	}
}

func TestCleanupPreparedCopies(t *testing.T) {
	m, repo, root := prepRepo(t)
	dir, branch, base := newWorktree(t, m, repo, root)
	paths := []string{".env", "config/local.yaml"}
	must(t, m.PrepareWorktree(repo, dir, branch, paths, "", nil))
	cleanup := func() model.WorktreeCleanup {
		return m.CleanupWorktree(repo, root, dir, branch, base, paths...)
	}
	blocked := func() {
		t.Helper()
		if r := cleanup(); r.Removed || !strings.Contains(r.Reason, "ignored") {
			t.Fatal(r)
		}
	}
	if r := m.CleanupWorktree(repo, root, dir, branch, base); r.Removed {
		t.Fatal("unconfigured copy was discarded")
	}
	dst := filepath.Join(dir, ".env")
	value := read(t, dst)
	write(t, dst, strings.ToUpper(value))
	blocked()
	must(t, os.Remove(dst))
	must(t, os.Symlink(filepath.Join(repo, ".env"), dst))
	blocked()
	must(t, os.Remove(dst))
	write(t, dst, value)
	parent := filepath.Join(repo, "config")
	must(t, os.Rename(parent, parent+".orig"))
	must(t, os.Symlink(parent+".orig", parent))
	blocked()
	must(t, os.Remove(parent))
	must(t, os.Rename(parent+".orig", parent))
	assertCheckoutRemoved(t, cleanup())
}
