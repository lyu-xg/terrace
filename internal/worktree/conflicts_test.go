package worktree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestConflictRadar(t *testing.T) {
	m, repo, root := makeRepo(t)
	base := CurrentCommit(repo)
	create := func(id string) model.Thread {
		dir, branch, b, err := m.CreateWorktree(repo, root, id, id)
		must(t, err)
		return model.Thread{ID: id, ProjectID: "project", Workdir: dir, RepoPath: repo, BranchName: branch, BaseBranch: b}
	}
	w, p := create("thr_writer"), create("thr_peer")
	name := "renamed\nfile"
	must(t, os.Rename(filepath.Join(w.Workdir, "tracked.txt"), filepath.Join(w.Workdir, name)))
	assertOK(t, m.CommitWorktree(w.Workdir, "rename"))
	head := CurrentCommit(w.Workdir)
	scan := func(want string) Radar {
		r := ConflictRadar(t.Context(), w, head, base, []model.Thread{w, p})
		if r.Status != want {
			t.Fatalf("want %s, got %+v", want, r)
		}
		return r
	}
	first := scan("disjoint")
	_, unrelated, _ := makeRepo(t)
	many := make([]model.Thread, 150)
	for i := range many {
		many[i] = model.Thread{RepoPath: unrelated}
	}
	if r := ConflictRadar(t.Context(), w, head, base, append(many, p)); r.Status != "disjoint" || r.Fingerprint != first.Fingerprint {
		t.Fatalf("unrelated inventory: %+v", r)
	}
	write(t, filepath.Join(p.Workdir, "other"), "x")
	if scan("disjoint").Fingerprint == first.Fingerprint {
		t.Fatal("missing untracked path")
	}
	write(t, filepath.Join(p.Workdir, name), "x")
	if len(scan("overlap").Peers) != 1 {
		t.Fatal("missing visible peer")
	}
	p.ProjectID = "private"
	if len(scan("overlap").Peers) != 0 {
		t.Fatal("private peer exposed")
	}
	must(t, os.Remove(filepath.Join(p.Workdir, name)))
	write(t, filepath.Join(p.Workdir, "tracked.txt"), "change")
	gitOutput(t, p.Workdir, "add", "tracked.txt")
	scan("overlap")
	write(t, filepath.Join(w.Workdir, "dirty"), "x")
	scan("dirty")
	must(t, os.Remove(filepath.Join(w.Workdir, "dirty")))
	p.Workdir = filepath.Join(root, "missing")
	scan("unknown")
	head = base
	scan("drifted")
}

func TestPipelineBlobAndReviewCheckout(t *testing.T) {
	m, repo, root := makeRepo(t)
	dir := filepath.Join(repo, ".terrace", "pipelines")
	must(t, os.MkdirAll(dir, 0700))
	file := filepath.Join(dir, "test.yaml")
	write(t, file, "pinned")
	must(t, os.Symlink("test.yaml", filepath.Join(dir, "link.yaml")))
	write(t, filepath.Join(repo, ".gitignore"), "ignored\n")
	assertOK(t, m.CommitWorktree(repo, "preset"))
	base := CurrentCommit(repo)
	write(t, file, "changed")
	blob, err := PipelineBlob(t.Context(), repo, base, "test")
	if err != nil || blob != "pinned" {
		t.Fatal(blob, err)
	}
	for _, name := range []string{"link", "../other", "/tmp", "a:b", "a\\b"} {
		if _, err := PipelineBlob(t.Context(), repo, base, name); err == nil {
			t.Fatal(name)
		}
	}
	checkout, _, _ := newWorktree(t, m, repo, root)
	must(t, VerifyReviewCheckout(t.Context(), checkout, base))
	write(t, filepath.Join(checkout, "ignored"), "untracked")
	if VerifyReviewCheckout(t.Context(), checkout, base) == nil {
		t.Fatal("ignored review write accepted")
	}
}
