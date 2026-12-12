package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/runner"
	"github.com/lyu-xg/terrace/internal/worktree"
)

const runnerGuidance = `## Remote worker delivery
This is a remote worker checkout. When a commit is requested or appropriate, review your changes, then call project_hub submit_worktree with a short message and an explicit list of your file paths relative to the checkout root, including deletions. Leave the index unstaged. Never include secrets or unrelated files. The tool creates a local commit. Only a clean checkout syncs to the master for review after the turn. If the tool is unavailable, ordinary Git requires an existing author identity and permission to write Git metadata outside the checkout. Editing files alone may be permitted. Do not widen permissions, change Git configuration or push. Report any unsynced work and its paths.`

func recovery(o *offer) string {
	return "On the runner inspect git status and git log in worktrees/" + o.Request.ThreadID +
		". Save local commits, edits and untracked files before reconciling with the master worker branch and retrying. Switching hosts does not recover files."
}

// One per supervisor, never shared between turns. A successful submit advances
// the expected parent. Concurrent calls cannot borrow a different worker's HEAD.
type submission struct {
	mu         sync.Mutex
	client     *client
	offer      *offer
	root, head string
	files      runner.Turn
}

type submitArgs struct {
	Paths   []string `json:"paths"`
	Message string   `json:"message"`
}

func (s *submission) call(ctx context.Context, token string, raw json.RawMessage) map[string]string {
	if token == "" || token != s.offer.Request.MCPToken {
		return map[string]string{"error": "Invalid turn capability"}
	}
	var args submitArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&args) != nil || len(args.Paths) == 0 || len(args.Paths) > 128 ||
		strings.TrimSpace(args.Message) == "" || utf8.RuneCountInString(args.Message) > 200 ||
		strings.ContainsFunc(args.Message, unicode.IsControl) || sensitiveData.MatchString(args.Message) {
		return map[string]string{"error": "Supply 1–128 file paths and a single non-sensitive commit subject up to 200 characters"}
	}
	if !s.mu.TryLock() {
		return map[string]string{"error": "A submit is already running or this turn is ending"}
	}
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.commit(ctx, args); err != nil {
		return map[string]string{"error": err.Error()}
	}
	return map[string]string{"commit": s.head, "status": "Committed on runner. Check for remaining edits before ending the turn."}
}

func (s *submission) active(ctx context.Context) bool {
	if ctx.Err() != nil || s.client.post(ctx, s.offer.ID+"/submit-check", map[string]string{"token": s.offer.Request.MCPToken}, nil) != nil {
		return false
	}
	alive, err := s.files.Alive()
	return err == nil && alive && s.files.StopReason() == "" && ctx.Err() == nil
}

// The Git directory is outside the editor's workspace. Never take its
// location from an editable .git file or from the tool arguments.
func (s *submission) gitDir() string {
	id := s.offer.Request.ThreadID
	return filepath.Join(s.client.dir, "repos", id+".git", "worktrees", id)
}

func (s *submission) paired() bool {
	id := s.offer.Request.ThreadID
	if !component.MatchString(id) || s.root != filepath.Join(s.client.dir, "worktrees", id) {
		return false
	}
	for _, path := range []string{s.root, s.gitDir(), filepath.Join(s.gitDir(), "index")} {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || real != path {
			return false
		}
	}
	dot := filepath.Join(s.root, ".git")
	return metadataMatches(dot, "gitdir: "+s.gitDir()) &&
		metadataMatches(filepath.Join(s.gitDir(), "gitdir"), dot) &&
		metadataMatches(filepath.Join(s.gitDir(), "commondir"), "../..")
}

func metadataMatches(path, want string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSuffix(string(data), "\n") == want
}

var (
	errStale      = errors.New("Runner assignment, lease or branch changed. Leave the checkout intact and report unsynced work")
	errIndex      = errors.New("Cannot prepare a private Git index. Check git status and leave staged work intact")
	errUnsafe     = errors.New("Use only literal, non-ignored regular files or tracked deletions. Links, nested repositories and sensitive files are excluded")
	sensitivePath = regexp.MustCompile(`(?i)^(\.env($|\.|rc$)|\.ssh$|\.aws$|\.kube$|\.docker$|\.gnupg$|\.netrc$|\.npmrc$|\.pypirc$|\.git-credentials$|id_(rsa|dsa|ecdsa|ed25519)($|\.)|secrets?($|\.)|credentials?($|\.)|.*\.(pem|p12|pfx|key|jks)$)`)
	sensitiveData = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{60,}|AKIA[A-Z0-9]{16}|sk-[A-Za-z0-9_-]{32,}`)
)

// Use the pinned Git directory and a private index. Neither git add nor a
// checkout runs against the agent's paths. Blob bytes bypass clean filters.
func (s *submission) cmd(ctx context.Context, index string, args ...string) *exec.Cmd {
	cmd := command(ctx, s.root, args...)
	cmd.Env = append(cmd.Env, "GIT_DIR="+s.gitDir(), "GIT_WORK_TREE="+s.root,
		"GIT_AUTHOR_NAME=Terrace Runner", "GIT_AUTHOR_EMAIL=runner@terrace.invalid",
		"GIT_COMMITTER_NAME=Terrace Runner", "GIT_COMMITTER_EMAIL=runner@terrace.invalid")
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	return cmd
}

func (s *submission) ready(ctx context.Context) bool {
	if !s.paired() {
		return false
	}
	ref, err := s.cmd(ctx, "", "symbolic-ref", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(ref)) != "refs/heads/"+s.offer.Branch {
		return false
	}
	head, err := s.cmd(ctx, "", "rev-parse", "--verify", "HEAD").Output()
	return err == nil && strings.TrimSpace(string(head)) == s.head
}

func (s *submission) commit(ctx context.Context, args submitArgs) error {
	if !s.active(ctx) || !s.ready(ctx) {
		return errStale
	}
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return errStale
	}
	defer root.Close()
	dir, err := os.MkdirTemp(s.gitDir(), "submit-")
	if err != nil {
		return errIndex
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	if s.cmd(ctx, index, "read-tree", s.head).Run() != nil {
		return errIndex
	}
	var entries bytes.Buffer
	left := int64(packLimit)
	seen := make(map[string]bool)
	for _, path := range args.Paths {
		if seen[path] || !worktree.ValidCopyPath(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return errUnsafe
		}
		seen[path] = true
		mode, oid, err := s.entry(ctx, root, index, path, &left)
		if err != nil {
			return err
		}
		fmt.Fprintf(&entries, "%s %s\t%s\x00", mode, oid, path)
	}
	update := s.cmd(ctx, index, "update-index", "-z", "--index-info")
	update.Stdin = &entries
	if update.Run() != nil {
		return errIndex
	}
	diff, err := s.cmd(ctx, index, "diff-index", "--cached", "--no-renames", "--name-only", "-z", s.head, "--").Output()
	if err != nil {
		return errIndex
	}
	if len(diff) == 0 {
		return errors.New("No changes to commit at the requested paths")
	}
	for _, name := range strings.Split(strings.TrimSuffix(string(diff), "\x00"), "\x00") {
		if !seen[name] {
			return errUnsafe
		}
	}
	tree, err := s.cmd(ctx, index, "write-tree").Output()
	if err != nil {
		return errIndex
	}
	commit, err := s.cmd(ctx, index, "commit-tree", strings.TrimSpace(string(tree)), "-p", s.head, "-m", args.Message).Output()
	next := strings.TrimSpace(string(commit))
	if err != nil || !sha.MatchString(next) {
		return errors.New("Cannot create runner commit")
	}
	// Reserve the normal Git index lock before checking for staged changes.
	// Publish only if the lease and the exact parent still match.
	lock := filepath.Join(s.gitDir(), "index.lock")
	if os.Link(index, lock) != nil {
		return errIndex
	}
	published := false
	defer func() {
		if !published {
			_ = os.Remove(lock)
		}
	}()
	if s.cmd(ctx, "", "diff-index", "--cached", "--quiet", s.head, "--").Run() != nil {
		return errors.New("The index has staged changes. Leave them intact and inspect git status")
	}
	if !s.active(ctx) || !s.ready(ctx) ||
		s.cmd(ctx, "", "update-ref", "--no-deref", "refs/heads/"+s.offer.Branch, next, s.head).Run() != nil {
		return errStale
	}
	s.head = next
	if os.Rename(lock, filepath.Join(s.gitDir(), "index")) != nil {
		return errors.New("Committed locally but could not refresh the index. Report unsynced work and inspect git status")
	}
	published = true
	return nil
}

func (s *submission) entry(ctx context.Context, root *os.Root, index, path string, left *int64) (string, string, error) {
	for part := range strings.SplitSeq(path, "/") {
		if sensitivePath.MatchString(part) || sensitiveData.MatchString(part) {
			return "", "", errUnsafe
		}
	}
	var prefix string
	for part := range strings.SplitSeq(path, "/") {
		prefix = filepath.Join(prefix, part)
		if prefix != path {
			info, err := root.Lstat(prefix)
			if errors.Is(err, os.ErrNotExist) {
				break // A tracked deletion may also remove its parent directory.
			}
			if err != nil || !info.IsDir() {
				return "", "", errUnsafe
			}
			if _, err := root.Lstat(filepath.Join(prefix, ".git")); !errors.Is(err, os.ErrNotExist) {
				return "", "", errUnsafe
			}
		}
	}
	var status *exec.ExitError
	if err := s.cmd(ctx, index, "check-ignore", "--no-index", "-q", "--", path).Run(); !errors.As(err, &status) || status.ExitCode() != 1 {
		return "", "", errUnsafe
	}
	old, err := s.cmd(ctx, index, "ls-tree", "-z", s.head, "--", path).Output()
	if err != nil || len(old) > 0 && !bytes.HasPrefix(old, []byte("100")) {
		return "", "", errUnsafe
	}
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && len(old) > 0 {
		return "0", strings.Repeat("0", 40), nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > *left {
		return "", "", errUnsafe
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", "", errUnsafe
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !os.SameFile(info, fi) || fi.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", "", errUnsafe
	}
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() || sensitiveData.Match(data) {
		return "", "", errUnsafe
	}
	*left -= info.Size()
	hash := s.cmd(ctx, index, "hash-object", "-w", "--no-filters", "--stdin")
	hash.Stdin = bytes.NewReader(data)
	out, err := hash.Output()
	oid := strings.TrimSpace(string(out))
	if err != nil || !sha.MatchString(oid) {
		return "", "", errIndex
	}
	mode := "100644"
	if fi.Mode()&0100 != 0 {
		mode = "100755"
	}
	return mode, oid, nil
}
