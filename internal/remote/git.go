package remote

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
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

func cleanHead(ctx context.Context, dir, branch string) (string, error) {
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

var errRunnerFilters = errors.New("Cannot use external Git filters on the runner. Preserve edits and review the runner repository's filter configuration")

// A runner cache is private and normally has no filter drivers. Check the
// trusted config before any conversion, including status and checkout. Checking
// only .gitattributes would let an editor switch drivers between Git commands.
func checkRunnerFilters(cmd *exec.Cmd) error {
	cmd.Args = append(cmd.Args, "config", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process)$`)
	var status *exec.ExitError
	if err := cmd.Run(); errors.As(err, &status) && status.ExitCode() == 1 {
		return nil // no matching keys
	}
	return errRunnerFilters
}

func (s *submission) cleanHead(ctx context.Context) (string, error) {
	if !s.paired() {
		return "", errStale
	}
	if err := checkRunnerFilters(s.cmd(ctx, "")); err != nil {
		return "", err
	}
	return checkCleanHead(s.offer.Branch, func(args ...string) (string, error) {
		return gitOutput(s.cmd(ctx, "", args...))
	})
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

func (m *Master) serveGit(w http.ResponseWriter, r *http.Request, j *job, action string) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if action == "seed" {
		head, err := cleanHead(ctx, j.shadow, j.Branch)
		if err != nil || head != j.Base {
			w.WriteHeader(409)
			return
		}
		// The only advertised history is that of the assigned checkout.
		cmd := command(ctx, j.shadow, "bundle", "create", "-", "HEAD")
		pipe, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			w.WriteHeader(500)
			return
		}
		_, _ = io.Copy(w, io.LimitReader(pipe, packLimit+1))
		_ = pipe.Close()
		_ = cmd.Wait()
		return
	}
	// Never expose receive-pack on the real repository, even after validation.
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
	if action == "git/info/refs" {
		if r.URL.Query().Get("service") != "git-receive-pack" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
		_, _ = io.WriteString(w, "001f# service=git-receive-pack\n0000")
		cmd := command(ctx, dir, "receive-pack", "--stateless-rpc", "--advertise-refs", ".")
		cmd.Stdout = w
		_ = cmd.Run()
		return
	}
	in := bufio.NewReader(http.MaxBytesReader(w, r.Body, packLimit))
	if checkPush(in, j.Ref) != nil {
		w.WriteHeader(403)
		return
	}
	cmd := command(ctx, dir, "-c", "receive.fsckObjects=true", "-c", "receive.maxInputSize=128m", "receive-pack", "--stateless-rpc", ".")
	cmd.Stdin = in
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
	if !m.publish(ctx, j, dir, head) {
		w.WriteHeader(409)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	_, _ = w.Write(reply.Bytes())
}

func (m *Master) publish(ctx context.Context, j *job, dir, head string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !m.assigned(j) {
		return false
	}
	// Explicit refspec, no auto-followed tags. Never trust a ref name from the wire.
	if _, err := git(ctx, j.shadow, "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", dir, j.Ref+":"+j.Ref); err != nil {
		return false
	}
	current, err := cleanHead(ctx, j.shadow, j.Branch)
	if err != nil || current != j.Base {
		return false
	}
	if !m.assigned(j) {
		return false
	}
	if _, err = git(ctx, j.shadow, "merge", "--ff-only", "--no-autostash", head); err != nil {
		return false
	}
	if err = m.db.SetRunnerUnsynced(j.Request.ThreadID, j.owner, false); err != nil {
		return false
	}
	j.synced = true
	return true
}

func (c *client) checkout(ctx context.Context, o *offer) (string, error) {
	if !component.MatchString(o.Request.ThreadID) || !sha.MatchString(o.Base) || !filepath.IsLocal(o.Subdir) {
		return "", errors.New("invalid checkout")
	}
	root := filepath.Join(c.dir, "worktrees", o.Request.ThreadID)
	cache := filepath.Join(c.dir, "repos", o.Request.ThreadID+".git")
	for _, path := range []string{filepath.Dir(root), filepath.Dir(cache), cache, root} {
		if info, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) && (err != nil || !info.IsDir()) {
			return "", errors.New("invalid runner repository or worktree")
		}
	}
	if _, err := git(ctx, c.dir, "init", "--bare", cache); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.url+o.ID+"/seed", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", errors.New("seed refused")
	}
	f, err := os.CreateTemp(c.dir, "seed-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, io.LimitReader(resp.Body, packLimit+1))
	if errors.Join(err, f.Close()) != nil || n > packLimit {
		return "", errors.New("invalid or oversized seed")
	}
	if _, err = git(ctx, cache, "fetch", "--no-tags", f.Name(), "HEAD"); err != nil {
		return "", err
	}
	if pinned, err := git(ctx, cache, "rev-parse", "FETCH_HEAD"); err != nil || pinned != o.Base {
		return "", errors.New("seed moved")
	}
	s := &submission{client: c, offer: o, root: root}
	if _, err = os.Stat(root); errors.Is(err, os.ErrNotExist) {
		if err := checkRunnerFilters(command(ctx, cache)); err != nil {
			return "", err
		}
		if _, err = git(ctx, cache, "worktree", "add", "-b", o.Branch, root, o.Base); err != nil {
			return "", err
		}
	} else {
		head, err := s.cleanHead(ctx)
		if err != nil {
			return "", err
		}
		if head != o.Base {
			if err = s.cmd(ctx, "", "merge", "--ff-only", "--no-autostash", o.Base).Run(); err != nil {
				return "", err
			}
		}
	}
	if head, err := s.cleanHead(ctx); err != nil || head != o.Base {
		return "", errors.New("worker diverged")
	}
	return root, nil
}

func (c *client) push(ctx context.Context, o *offer, root string) error {
	s := &submission{client: c, offer: o, root: root}
	head, err := s.cleanHead(ctx)
	if err != nil {
		return err
	}
	// Buffer up to the existing server limit. Git's chunked fallback sends
	// a standalone flush probe, which the one-create endpoint must reject.
	identity := filepath.Join(c.dir, "identity.pem")
	err = s.cmd(ctx, "", "-c", "http.postBuffer="+strconv.Itoa(packLimit), "-c", "http.sslVerify=true", "-c", "http.sslCAInfo="+filepath.Join(c.dir, "master.pem"),
		"-c", "http.sslCert="+identity, "-c", "http.sslKey="+identity, "-c", "http.followRedirects=false", "-c", "push.followTags=false",
		"push", "--no-verify", "--", c.url+o.ID+"/git", head+":"+o.Ref).Run()
	if err != nil {
		return fmt.Errorf("push runner branch: %w", err)
	}
	return nil
}
