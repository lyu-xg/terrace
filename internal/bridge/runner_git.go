package bridge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func validWorkspace(f incoming, id string) bool {
	w := f.Workspace
	return sha.MatchString(w.Base) && filepath.IsLocal(w.Subdir) && w.Branch != "" && !strings.HasPrefix(w.Branch, "-") && w.Ref == "refs/terrace/runners/"+id+"/"+f.Thread+"/"+f.TurnID
}
func (s *connection) bulk(ctx context.Context, turn, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.url+"/bridge/v1/turns/"+turn+"/"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header = headers()
	req.Header.Set("X-Terrace-Bridge-ID", s.ID)
	req.Header.Set("Authorization", "Bearer "+s.welcome.Token)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/x-"+filepath.Base(path)+"-request")
	}
	return s.client.endpoint.client.Do(req)
}

// Give Git a short-lived, single-service loopback URL. The bearer token
// never enters argv, Git config, the checkout, or a child environment.
func (s *connection) transfer(ctx context.Context, f incoming, root string, push bool) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	prefix := "/" + randomSecret() + "/"
	service := "git-upload-pack"
	if push {
		service = "git-receive-pack"
	}
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, prefix)
		if !ok || !(r.Method == "GET" && path == "info/refs" && r.URL.Query().Get("service") == service || r.Method == "POST" && path == service) {
			w.WriteHeader(404)
			return
		}
		var body io.Reader
		if r.Method == "GET" {
			path += "?service=" + service
		} else {
			body = r.Body
		}
		res, err := s.bulk(ctx, f.TurnID, r.Method, "git/"+path, body)
		// HTTP admission can race the WS turn.accept. Only retry the
		// initial read-only advertisement, never a receive-pack request.
		for n := 0; n < 10 && !push && body == nil && err == nil && res.StatusCode == 403; n++ {
			res.Body.Close()
			time.Sleep(100 * time.Millisecond)
			res, err = s.bulk(ctx, f.TurnID, r.Method, "git/"+path, nil)
		}
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer res.Body.Close()
		w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
		w.WriteHeader(res.StatusCode)
		io.Copy(w, res.Body)
	})}
	go srv.Serve(listener)
	defer srv.Close()
	address := "http://" + listener.Addr().String() + strings.TrimSuffix(prefix, "/")
	args := []string{"-c", "http.followRedirects=false", "-c", "protocol.version=0", "-c", "http.proxy=", "-c", "http.extraHeader=", "-c", "credential.helper="}
	if push {
		args = append(args, "push", "--no-verify", address, "HEAD:"+f.Workspace.Ref)
	} else {
		args = append(args, "fetch", "--no-tags", address, "refs/heads/"+f.Workspace.Branch)
	}
	if _, err = git(ctx, root, args...); err != nil {
		return fmt.Errorf("%s failed: %w", service, err)
	}
	return nil
}

func (s *connection) checkout(parent context.Context, f incoming) (model.TurnRequest, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	var req model.TurnRequest
	root := filepath.Join(s.Dir, "worktrees", f.Thread)
	w := f.Workspace
	if err := os.MkdirAll(root, 0700); err != nil {
		return req, err
	}
	if fi, e := os.Lstat(root); e != nil || !fi.IsDir() {
		return req, errors.New("invalid worker checkout")
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); errors.Is(err, os.ErrNotExist) {
		if _, err = git(ctx, root, "init", "--quiet", "--initial-branch="+w.Branch); err != nil {
			return req, err
		}
	}
	head, _ := git(ctx, root, "rev-parse", "--verify", "HEAD")
	if head != "" {
		if _, err := cleanHead(ctx, root, w.Branch); err != nil {
			return req, err
		}
	}
	if head != w.Base {
		if err := s.transfer(ctx, f, root, false); err != nil {
			if ctx.Err() != nil {
				return req, ctx.Err()
			}
			return req, err
		}
		fetched, err := git(ctx, root, "rev-parse", "FETCH_HEAD")
		if err != nil || fetched != w.Base {
			return req, errors.New("unexpected bridge base")
		}
		if head == "" {
			_, err = git(ctx, root, "checkout", "-b", w.Branch, w.Base)
		} else {
			_, err = git(ctx, root, "merge", "--ff-only", w.Base)
		}
		if err != nil {
			return req, err
		}
	}
	if h, e := cleanHead(ctx, root, w.Branch); e != nil || h != w.Base {
		return req, errors.New("worker checkout diverged from shadow")
	}
	dir := filepath.Join(root, w.Subdir)
	real, err := filepath.EvalSymlinks(dir)
	canonical, e := filepath.EvalSymlinks(root)
	rel, re := filepath.Rel(canonical, real)
	if err != nil || e != nil || re != nil || !filepath.IsLocal(rel) {
		return req, errors.New("invalid checkout subdirectory")
	}
	req = model.TurnRequest{ProjectID: f.Project, ThreadID: f.Thread, Role: "worker", Workdir: dir, Model: f.Model, Effort: f.Effort, Prompt: f.Prompt, TurnContext: f.Context,
		SystemContext: strings.NewReplacer("{{workspace}}", root, "{{workdir}}", dir).Replace(f.System), RemoteSessionID: f.Session, MCPToken: f.MCP,
		UnrestrictedMode: f.Unrestricted, ExternalReadOnly: f.ReadOnly, CtxDir: filepath.Join(s.Dir, "contexts", f.Thread)}
	for _, a := range f.Attachments {
		file, err := s.download(ctx, f.TurnID, a)
		if err != nil {
			return req, err
		}
		req.Attachments = append(req.Attachments, file)
		req.Prompt = strings.ReplaceAll(req.Prompt, "{{attachment:"+a.ID+"}}", file.FilePath)
	}
	return req, nil
}
func (s *connection) download(ctx context.Context, id string, a Attachment) (model.Attachment, error) {
	var out model.Attachment
	if !component.MatchString(a.ID) || a.Size < 0 || a.Size > packLimit {
		return out, errors.New("invalid bridge attachment")
	}
	r, err := s.bulk(ctx, id, "GET", "attachments/"+a.ID, nil)
	if err != nil {
		return out, err
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, a.Size+1))
	if err != nil || r.StatusCode != 200 || int64(len(data)) != a.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != a.Hash {
		return out, errors.New("bridge attachment integrity check failed")
	}
	dir := filepath.Join(s.Dir, "attachments", id)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return out, err
	}
	path := filepath.Join(dir, a.ID)
	mime := http.DetectContentType(data)
	return model.Attachment{ID: a.ID, Filename: a.Name, SizeBytes: a.Size, FilePath: path, MimeType: mime, IsImage: strings.HasPrefix(mime, "image/")}, os.WriteFile(path, data, 0600)
}

func (s *connection) publish(parent context.Context, f incoming) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	root := filepath.Join(s.Dir, "worktrees", f.Thread)
	var snap Snapshot
	head, err := git(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil || !sha.MatchString(head) {
		return snap, errors.New("missing worker HEAD")
	}
	snap.Head = head
	status, err := git(ctx, root, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return snap, err
	}
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "?? ") {
			snap.Untracked = true
		} else if line != "" {
			snap.Dirty = true
		}
	}
	for _, op := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-apply", "rebase-merge", "sequencer"} {
		if _, e := os.Stat(filepath.Join(root, ".git", op)); !errors.Is(e, os.ErrNotExist) {
			snap.GitOp = op
			break
		}
	}
	if name, e := git(ctx, root, "symbolic-ref", "HEAD"); e != nil || name != "refs/heads/"+f.Workspace.Branch {
		snap.GitOp = "branch changed"
	}
	if head != f.Workspace.Base && snap.GitOp == "" {
		err = s.transfer(ctx, f, root, true)
	}
	return snap, err
}
