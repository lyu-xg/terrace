package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

type Radar struct {
	Status      string   `json:"status"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	Peers       []string `json:"peers,omitempty"`
}

func CommonDirectory(dir string) (string, error) { return commonGitDir(dir) }

type boundedOutput struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, errors.New("Git output limit exceeded")
	}
	return b.buf.Write(p)
}

// Bound the process, not just the returned slice. No external diff, hooks,
// replace objects or optional index refreshes during evidence collection.
func evidenceGit(ctx context.Context, dir string, limit int, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "--no-replace-objects", "--git-dir=.git", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = localGitEnv(cmd.Environ())
	cmd.WaitDelay = time.Second
	buf := &boundedOutput{limit: limit}
	cmd.Stdout = buf
	if err := cmd.Run(); err != nil {
		return "", ErrGitState
	}
	return buf.buf.String(), nil
}
func PipelineBlob(ctx context.Context, repo, sha, name string) (string, error) {
	if !ValidBaseSHA(sha) || strings.ContainsAny(name, "/\\:") || strings.Contains(name, "..") || name == "" {
		return "", ErrGitState
	}
	path := ".terrace/pipelines/" + name + ".yaml"
	entry, err := evidenceGit(ctx, repo, 8192, "ls-tree", "-z", sha, "--", path)
	meta, file, ok := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if err != nil || !ok || file != path+"\x00" || len(fields) != 3 || (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" || !ValidBaseSHA(fields[2]) {
		return "", ErrGitState
	}
	return evidenceGit(ctx, repo, 32768, "cat-file", "blob", fields[2])
}
func VerifyCheckout(ctx context.Context, dir, head string) error {
	actual, err := CheckoutHead(ctx, dir)
	if err != nil || actual != head {
		return ErrHeadChanged
	}
	status, err := evidenceGit(ctx, dir, 1<<20, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil || status != "" {
		return ErrWorkerDirty
	}
	index, err := evidenceGit(ctx, dir, 8<<20, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(index, "\x00") {
		if entry != "" && (entry[0] == 'S' || entry[0] >= 'a' && entry[0] <= 'z') {
			return ErrWorkerDirty
		}
	}
	gitDir, err := evidenceGit(ctx, dir, 8192, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	busy, err := operationInProgress(strings.TrimSuffix(gitDir, "\n"))
	if err != nil || busy {
		return ErrWorkerDirty
	}
	return nil
}

// A review checkout has no setup or copy step. Ignored files appearing
// there also invalidate a cooperative review.
func VerifyReviewCheckout(ctx context.Context, dir, head string) error {
	if err := VerifyCheckout(ctx, dir, head); err != nil {
		return err
	}
	ignored, err := evidenceGit(ctx, dir, 1<<20, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil || ignored != "" {
		return ErrWorkerDirty
	}
	return nil
}
func DescendsFrom(ctx context.Context, dir, base, head string) bool {
	if !ValidBaseSHA(base) || !ValidBaseSHA(head) || base == head {
		return false
	}
	_, err := evidenceGit(ctx, dir, 128, "merge-base", "--is-ancestor", base, head)
	return err == nil
}

func radarInventory(ctx context.Context, w model.Thread, common string) (string, string, []string, string, error) {
	dir := w.GitDir()
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return "", "", nil, "", ErrGitState
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", "", nil, "", ErrGitState
	}
	actual, err := commonGitDir(dir)
	if err != nil || actual != common {
		return "", "", nil, "", ErrGitState
	}
	run := func(args ...string) (string, error) { return evidenceGit(ctx, dir, 1<<20, args...) }
	ref, err := run("symbolic-ref", "HEAD")
	if err != nil || strings.TrimSpace(ref) != branchRef(w.BranchName) {
		return "", "", nil, "", ErrGitState
	}
	head, err := CheckoutHead(ctx, dir)
	if err != nil {
		return "", "", nil, "", err
	}
	base, err := run("rev-parse", "--verify", "--end-of-options", branchRef(w.BaseBranch)+"^{commit}")
	base = strings.TrimSpace(base)
	if err != nil || !ValidBaseSHA(base) {
		return "", "", nil, "", ErrGitState
	}
	// --no-renames records both sides of every rename as deletion and addition.
	var paths []string
	h := sha256.New()
	fmt.Fprintf(h, "%q %d %d %s %s %q", w.ID, st.Dev, st.Ino, head, base, ref)
	for i, args := range [][]string{
		{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", base + "..." + head, "--"},
		{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", "--cached", "--"},
		{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", "--"},
		{"ls-files", "-z", "--others", "--exclude-standard"},
	} {
		out, err := run(args...)
		if err != nil {
			return "", "", nil, "", err
		}
		fmt.Fprintf(h, "%d:%d:%s", i, len(out), out)
		if out != "" {
			paths = append(paths, strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")...)
		}
		if len(paths) > 10000 {
			return "", "", nil, "", ErrGitState
		}
	}
	status, err := run("status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return "", "", nil, "", err
	}
	fmt.Fprint(h, status)
	return head, base, paths, fmt.Sprintf("%x", h.Sum(nil)), nil
}

func ConflictRadar(ctx context.Context, w model.Thread, head, base string, peers []model.Thread) Radar {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	unknown := Radar{Status: "unknown"}

	common, err := commonGitDir(w.GitDir())
	if err != nil {
		return unknown
	}
	actual, current, paths, key, err := radarInventory(ctx, w, common)
	if err != nil {
		return unknown
	}
	if actual != head || current != base || !DescendsFrom(ctx, w.GitDir(), base, head) {
		return Radar{Status: "drifted"}
	}
	if err := VerifyCheckout(ctx, w.GitDir(), head); err != nil {
		return Radar{Status: "dirty"}
	}
	touched := make(map[string]bool)
	for _, p := range paths {
		touched[p] = true
	}
	r := Radar{Status: "disjoint"}
	h := sha256.New()
	fmt.Fprint(h, key)
	roots := map[string]string{}
	matched := 0
	for _, p := range peers {
		if p.ID == w.ID {
			continue
		}
		if ctx.Err() != nil {
			return unknown
		}
		source := p.RepoPath
		if source == "" {
			source = p.GitDir()
		}
		repo, ok := roots[source]
		if !ok {
			repo, err = commonGitDir(source)
			if err != nil {
				return unknown
			}
			roots[source] = repo
		}
		if repo != common {
			continue
		}
		matched++
		if matched > 128 {
			return unknown
		}
		_, _, changed, fingerprint, err := radarInventory(ctx, p, common)
		if err != nil {
			return unknown
		}
		fmt.Fprint(h, fingerprint)
		overlap := false
		for _, path := range changed {
			if touched[path] {
				overlap = true
				r.Status = "overlap"
				if len(r.Paths) < 40 && !slices.Contains(r.Paths, path) {
					r.Paths = append(r.Paths, path)
				}
			}
		}
		if overlap && p.ProjectID == w.ProjectID {
			r.Peers = append(r.Peers, p.ID)
		}
	}
	r.Fingerprint = fmt.Sprintf("%x", h.Sum(nil))
	return r
}

func VerifyReservation(repo, root, dir, id, title, branch, base string) error {
	short := slug(id[strings.LastIndex(id, "_")+1:])
	expected := "terrace/" + slug(title) + "-" + short[:min(len(short), 6)]
	if branch != expected {
		return ErrGitState
	}
	if _, _, err := managedCheckout(repo, root, dir, branch); err != nil {
		return err
	}
	actual, err := commonGitDir(dir)
	want, e := commonGitDir(repo)
	if err != nil || e != nil || actual != want || !matchesCleanHead(dir, base) {
		return ErrGitState
	}
	return nil
}
