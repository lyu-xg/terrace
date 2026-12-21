package bridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const packLimit = 128 << 20

var component = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var sha = regexp.MustCompile(`^[a-f0-9]{40}$`)

func command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "protocol.ext.allow=never", "-c", "submodule.recurse=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1"}
	return cmd
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitOutput(command(ctx, dir, args...))
}

func gitOutput(cmd *exec.Cmd) (string, error) {
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func rejectGitFilters(ctx context.Context, dir string) error {
	// A remote .gitattributes change must not invoke a configured command.
	var exit *exec.ExitError
	err := command(ctx, dir, "config", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process)$`).Run()
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return errors.New("runner shadow must not use external Git filters")
	}
	return nil
}

func cleanHead(ctx context.Context, dir, branch string) (string, error) {
	if err := rejectGitFilters(ctx, dir); err != nil {
		return "", err
	}
	return checkCleanHead(branch, func(args ...string) (string, error) {
		return git(ctx, dir, args...)
	})
}

func checkCleanHead(branch string, run func(...string) (string, error)) (string, error) {
	name, err := run("symbolic-ref", "HEAD")
	if err != nil || name != "refs/heads/"+branch {
		return "", errors.New("worker branch changed")
	}
	status, err := run("status", "--porcelain", "--untracked-files=normal")
	if err != nil || status != "" {
		return "", errors.New("worker checkout must be clean")
	}
	head, err := run("rev-parse", "--verify", "HEAD")
	if err != nil || !sha.MatchString(head) {
		return "", errors.New("expected SHA-1 worker head")
	}
	return head, nil
}

// Accept exactly one create followed by flush. No deletes, push certificates,
// extra commands, alternate refs or updates to any existing ref.
func checkPush(r *bufio.Reader, ref string) error {
	invalid := errors.New("unexpected push command")
	b, err := r.Peek(4)
	if err != nil {
		return invalid
	}
	n, err := strconv.ParseUint(string(b), 16, 16)
	if err != nil || n < 5 || n > 2048 {
		return invalid
	}
	b, err = r.Peek(int(n) + 4)
	if err != nil || string(b[n:]) != "0000" {
		return invalid
	}
	cmd, _, _ := strings.Cut(string(b[4:n]), "\x00")
	fields := strings.Split(strings.TrimSuffix(cmd, "\n"), " ")
	if len(fields) != 3 || fields[0] != strings.Repeat("0", 40) || !sha.MatchString(fields[1]) || fields[1] == fields[0] || fields[2] != ref {
		return invalid
	}
	return nil
}

type Attachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size_bytes"`
	Hash string `json:"sha256"`
	Path string `json:"-"`
}
type Workspace struct {
	Mode        string `json:"mode,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	RepoName    string `json:"repo_name,omitempty"`
	Repo        string `json:"repo_id"`
	Branch      string `json:"branch"`
	Base        string `json:"base_sha"`
	Subdir      string `json:"subdir"`
	Ref         string `json:"push_ref"`
}
type Job struct {
	Workspace
	ReadOnly    bool
	Attachments []Attachment
	shadow      string
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	evidence    evidenceStage
	attempted   bool
	published   string
}

// Restore reuses the offered base and hashes. It cannot authorize a new base
// or trust a path supplied by a remote peer.
func Restore(ctx context.Context, t model.Thread, workspace Workspace, attachments []Attachment, files []model.Attachment) *Job {
	j := &Job{Workspace: workspace, ReadOnly: t.ReadOnly(), shadow: t.GitDir(), Attachments: attachments}
	for i, a := range j.Attachments {
		for _, file := range files {
			if a.ID == file.ID {
				j.Attachments[i].Path = file.FilePath
				break
			}
		}
	}
	j.initContext(ctx)
	return j
}

// SharedReadOnlyBranch verifies that the runner can receive exactly the
// comparison's pinned commit. A dirty shared checkout cannot be mirrored.
func SharedReadOnlyBranch(ctx context.Context, t model.Thread) (string, error) {
	if !t.ReadOnly() || !t.PinRuntime || t.WorkspaceMode != "shared" || !sha.MatchString(t.BaseSHA) {
		return "", errors.New("shared runner requires a pinned read-only Git checkout")
	}
	branch, err := git(ctx, t.GitDir(), "symbolic-ref", "--short", "HEAD")
	if err != nil || !validBranch(branch) {
		return "", errors.New("shared runner requires a named Git branch")
	}
	head, err := cleanHead(ctx, t.GitDir(), branch)
	if err != nil {
		return "", err
	}
	if head != t.BaseSHA {
		return "", errors.New("shared runner base_sha changed")
	}
	return branch, nil
}

// LocalWorkspace excludes pinned comparisons, which must mirror the exact Git base.
func LocalWorkspace(t model.Thread) bool {
	return t.WorkspaceMode == "shared" && !(t.ReadOnly() && t.PinRuntime && sha.MatchString(t.BaseSHA))
}

func Prepare(ctx context.Context, id, turn string, t model.Thread, attachments []model.Attachment) (*Job, error) {
	if !component.MatchString(id) || !component.MatchString(t.ID) || !component.MatchString(turn) {
		return nil, errors.New("invalid runner job identifiers")
	}
	j := &Job{ReadOnly: t.ReadOnly(), shadow: t.GitDir()}
	j.RepoName = t.Repo
	if t.RepoID != nil {
		j.Repo = *t.RepoID
	}
	subdir, err := filepath.Rel(j.shadow, t.Workdir)
	if err != nil || !filepath.IsLocal(subdir) {
		if !LocalWorkspace(t) {
			return nil, errors.New("invalid runner subdirectory")
		}
		subdir = "."
	}
	j.Subdir = subdir
	if LocalWorkspace(t) {
		j.Mode = "local"
	} else {
		j.Mode = "git"
		j.Ref = "refs/terrace/runners/" + id + "/" + t.ID + "/" + turn
		switch {
		case t.WorkspaceMode == "shared":
			j.Branch, err = SharedReadOnlyBranch(ctx, t)
			j.Base = t.BaseSHA
		case t.WorkspaceMode == "worktree" && t.BranchName != "":
			j.Branch = t.BranchName
			j.Base, err = cleanHead(ctx, j.shadow, j.Branch)
		default:
			return nil, errors.New("runner requires a worker worktree")
		}
		if err != nil {
			return nil, err
		}
	}
	for _, a := range attachments {
		if a.ProjectID != t.ProjectID || a.ThreadID != "" && a.ThreadID != t.ID {
			return nil, errors.New("invalid attachment scope")
		}
		data, err := os.ReadFile(a.FilePath)
		if err != nil {
			return nil, err
		}
		j.Attachments = append(j.Attachments, Attachment{a.ID, a.Filename, int64(len(data)), fmt.Sprintf("%x", sha256.Sum256(data)), a.FilePath})
	}
	j.initContext(ctx)
	return j, nil
}

// Finish fences further pushes and waits for any in-progress shadow mutation.
// A reported head alone cannot prove a successful receive-pack.
func (j *Job) Finish(snapshot *Snapshot) string {
	j.Close()
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.Mode == "local" {
		return "synced"
	}
	if snapshot == nil || j.attempted && j.published == "" {
		return "unknown"
	}
	if snapshot.Dirty || snapshot.Untracked || snapshot.GitOp != "" {
		return "unsynced"
	}
	expected := j.published
	if !j.attempted {
		expected = j.Base
	}
	if expected == "" || snapshot.Head != expected {
		return "unsynced"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	head, err := cleanHead(ctx, j.shadow, j.Branch)
	if err != nil || head != expected {
		return "unsynced"
	}
	return "synced"
}

func (s *Server) bulk(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("X-Terrace-Bridge-ID")
	c := s.Session(id)
	turn, action, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bridge/v1/turns/"), "/")
	if !ok || c == nil || c.Mode != "runner" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+c.token)) != 1 {
		w.WriteHeader(403)
		return
	}
	j := s.hooks.BridgeJob(c, turn)
	if j == nil || j.ctx.Err() != nil {
		w.WriteHeader(403)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	defer context.AfterFunc(j.ctx, cancel)()
	defer context.AfterFunc(c.ctx, cancel)()
	if aid, found := strings.CutPrefix(action, "attachments/"); found && r.Method == "GET" {
		for _, a := range j.Attachments {
			if a.ID != aid {
				continue
			}
			data, err := os.ReadFile(a.Path)
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != a.Hash {
				w.WriteHeader(409)
				return
			}
			w.Header().Set("X-Content-SHA256", a.Hash)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(data)
			return
		}
		w.WriteHeader(404)
		return
	}
	if action == "evidence" && r.Method == "POST" {
		j.uploadEvidence(ctx, w, r)
		return
	}
	if j.Mode == "local" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	service := strings.TrimPrefix(action, "git/")
	advertise := action == "git/info/refs" && r.Method == "GET"
	if advertise {
		service = r.URL.Query().Get("service")
	} else if r.Method != "POST" || !strings.HasPrefix(action, "git/") {
		w.WriteHeader(405)
		return
	}
	if service != "git-upload-pack" && service != "git-receive-pack" {
		w.WriteHeader(404)
		return
	}
	if service == "git-receive-pack" && j.ReadOnly {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if service == "git-receive-pack" && !advertise {
		encoding := strings.TrimSpace(strings.Join(r.Header.Values("Content-Encoding"), ","))
		if encoding != "" && !strings.EqualFold(encoding, "identity") {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
	}
	// Only the assigned history enters this temporary repository. Never run
	// receive-pack directly against the checkout, even for a validated ref.
	dir, err := os.MkdirTemp("", "terrace-quarantine-")
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer os.RemoveAll(dir)
	if _, err = git(ctx, dir, "init", "--bare", "--quiet"); err != nil {
		w.WriteHeader(500)
		return
	}
	const baseRef = "refs/terrace/base"
	ref := baseRef
	if service == "git-upload-pack" {
		ref = "refs/heads/" + j.Branch
	}
	if _, err = git(ctx, dir, "fetch", "--no-tags", "--no-write-fetch-head", j.shadow, j.Base+":"+ref); err != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if service == "git-upload-pack" {
		if _, err = git(ctx, dir, "symbolic-ref", "HEAD", "refs/heads/"+j.Branch); err != nil {
			w.WriteHeader(409)
			return
		}
	}
	args := []string{"-c", "uploadpack.hideRefs=refs/terrace/runners/", "-c", "receive.hideRefs=" + baseRef,
		"-c", "receive.fsckObjects=true", "-c", "receive.maxInputSize=128m"}
	if advertise && service == "git-receive-pack" {
		// A hidden ref alone is omitted entirely. Git advertises objects
		// outside this empty namespace as .have, without naming the ref.
		// Receive the validated create in the normal quarantine namespace.
		args = append(args, "--namespace=bridge")
	}
	args = append(args, service[4:], "--stateless-rpc")
	if advertise {
		w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
		line := "# service=" + service + "\n"
		fmt.Fprintf(w, "%04x%s0000", len(line)+4, line)
		args = append(args, "--advertise-refs")
	} else {
		w.Header().Set("Content-Type", "application/x-"+service+"-result")
	}
	cmd := command(ctx, dir, append(args, ".")...)
	in := bufio.NewReader(http.MaxBytesReader(w, r.Body, packLimit))
	if !advertise {
		cmd.Stdin = in
	}
	if advertise || service == "git-upload-pack" {
		cmd.Stdout = w
		if cmd.Run() != nil {
			cancel()
		}
		return
	}
	if checkPush(in, j.Ref) != nil {
		w.WriteHeader(403)
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.attempted || j.ctx.Err() != nil || s.Session(id) != c {
		w.WriteHeader(409)
		return
	}
	if err = s.db.BeginBridgePush(turn, id, c.Epoch); err != nil {
		w.WriteHeader(409)
		return
	}
	j.attempted = true
	var reply bytes.Buffer
	cmd.Stdout = &reply
	if cmd.Run() != nil {
		w.WriteHeader(400)
		return
	}
	head, err := git(ctx, dir, "rev-parse", "--verify", j.Ref+"^{commit}")
	if err != nil || !sha.MatchString(head) {
		w.WriteHeader(400)
		return
	}
	if _, err = git(ctx, dir, "merge-base", "--is-ancestor", j.Base, head); err != nil {
		w.WriteHeader(409)
		return
	}
	if _, err = git(ctx, j.shadow, "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", dir, j.Ref); err != nil {
		w.WriteHeader(409)
		return
	}
	current, err := cleanHead(ctx, j.shadow, j.Branch)
	if err != nil || current != j.Base || j.ctx.Err() != nil || s.Session(id) != c {
		w.WriteHeader(409)
		return
	}
	if _, err = git(ctx, j.shadow, "update-ref", j.Ref, head, strings.Repeat("0", 40)); err != nil {
		w.WriteHeader(409)
		return
	}
	if _, err = git(ctx, j.shadow, "merge", "--ff-only", "--no-autostash", "--no-overwrite-ignore", head); err != nil {
		w.WriteHeader(409)
		return
	}
	j.published = head
	w.Write(reply.Bytes())
}
