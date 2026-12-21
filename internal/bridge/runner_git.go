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
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
)

func validWorkspace(f incoming, id string) bool {
	w := f.Workspace
	if w.Mode == "local" {
		return filepath.IsLocal(w.Subdir)
	}
	return (w.Mode == "" || w.Mode == "git") && sha.MatchString(w.Base) && filepath.IsLocal(w.Subdir) && validBranch(w.Branch) &&
		w.Ref == "refs/terrace/runners/"+id+"/"+f.Thread+"/"+f.TurnID
}

// The branch becomes the source of a fetch refspec. Accept a literal
// branch name only, with no destination, patterns or revision operators.
func validBranch(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.ContainsAny(name, ":~^?*[\\") {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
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

// HTTP requests can arrive before the server commits the WS turn.accept.
// An attachment can be the first request when the checkout is up to date.
// Retry only preparation GETs, never a receive-pack operation.
func (s *connection) prepareGET(ctx context.Context, turn, path string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		res, err := s.bulk(ctx, turn, http.MethodGet, path, nil)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		if res.StatusCode != http.StatusForbidden || attempt == 10 {
			return res, nil
		}
		res.Body.Close()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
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
		if r.Method == "GET" {
			path += "?service=" + service
		}
		var res *http.Response
		var err error
		if !push && r.Method == http.MethodGet {
			res, err = s.prepareGET(ctx, f.TurnID, "git/"+path)
		} else {
			res, err = s.bulk(ctx, f.TurnID, r.Method, "git/"+path, r.Body)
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

func (s *connection) localRoot(f incoming) (string, error) {
	path := s.DefaultWorkdir
	for _, key := range []string{f.Project, f.Workspace.ProjectName, f.Workspace.Repo, f.Workspace.RepoName} {
		if mapped, ok := s.Workspaces[key]; key != "" && ok {
			if mapped == "" {
				return "", errors.New("empty mapped workspace")
			}
			path = mapped
			break
		}
	}
	if path != "" {
		info, err := os.Stat(path)
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || err != nil || !info.IsDir() {
			return "", errors.New("configured workspace must be an existing absolute directory")
		}
		return path, nil
	}
	path = s.Dir
	for _, part := range []string{"workspaces", f.Thread} {
		path = filepath.Join(path, part)
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		if info, err := os.Lstat(path); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return "", errors.New("invalid private scratch directory")
		}
	}
	return path, nil
}

// A canceled Git process may report an exit error. Preserve cancellation
// so advance can retry preparation after the connection is restored.
func preserveCancellation(ctx context.Context, err *error) {
	if *err != nil && ctx.Err() != nil {
		*err = ctx.Err()
	}
}

func (s *connection) checkoutGit(ctx context.Context, f incoming, root string) (err error) {
	defer preserveCancellation(ctx, &err)
	w := f.Workspace
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	if fi, e := os.Lstat(root); e != nil || !fi.IsDir() {
		return errors.New("invalid worker checkout")
	}
	if info, err := os.Lstat(filepath.Join(root, ".git")); errors.Is(err, os.ErrNotExist) {
		if _, err = git(ctx, root, "init", "--quiet", "--template=", "--initial-branch="+w.Branch); err != nil {
			return err
		}
	} else if err != nil || !info.IsDir() {
		return errors.New("invalid worker Git directory")
	}
	head, _ := git(ctx, root, "rev-parse", "--verify", "HEAD")
	if head != "" {
		if _, err := cleanHead(ctx, root, w.Branch); err != nil {
			return err
		}
	} else if err := rejectGitFilters(ctx, root); err != nil {
		// An interrupted checkout can have local config but no commit yet.
		return err
	}
	objects, err := s.prepareMirror(ctx, f, root, head)
	if err != nil {
		return err
	}
	if err := addAlternate(root, objects); err != nil {
		return err
	}
	if head != w.Base {
		if head == "" {
			_, err = git(ctx, root, "checkout", "-B", w.Branch, w.Base)
		} else {
			_, err = git(ctx, root, "merge", "--ff-only", w.Base)
		}
		if err != nil {
			return err
		}
	}
	if h, e := cleanHead(ctx, root, w.Branch); e != nil || h != w.Base {
		return errors.New("worker checkout diverged from shadow")
	}
	return nil
}

func (s *connection) checkout(parent context.Context, t *localTurn) (model.TurnRequest, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	f := t.offer
	var req model.TurnRequest
	root := filepath.Join(s.Dir, "worktrees", f.Thread)
	w := f.Workspace

	if !validWorkspace(f, s.ID) || !component.MatchString(f.Thread) {
		return req, errors.New("invalid worker workspace")
	}
	var err error
	if w.Mode == "local" {
		root, err = s.localRoot(f)
	} else {
		err = s.checkoutGit(ctx, f, root)
	}
	if err != nil {
		return req, err
	}
	dir := filepath.Join(root, w.Subdir)
	real, err := filepath.EvalSymlinks(dir)
	canonical, e := filepath.EvalSymlinks(root)
	rel, re := filepath.Rel(canonical, real)
	if err != nil || e != nil || re != nil || !filepath.IsLocal(rel) {
		return req, errors.New("invalid checkout subdirectory")
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return req, errors.New("missing workspace subdirectory")
	}
	root, dir = canonical, real
	t.root, t.dir = root, dir
	replacements := []string{"{{workspace}}", root, "{{workdir}}", dir}
	req = model.TurnRequest{ProjectID: f.Project, ThreadID: f.Thread, Role: "worker", Workdir: dir, Model: f.Model, Effort: f.Effort, Prompt: f.Prompt, TurnContext: f.Context,
		SystemContext: f.System, RemoteSessionID: f.Session, MCPToken: f.MCP,
		ReadOnly: f.AccessMode == model.AccessReadOnly, ExternalReadOnly: f.ExternalReadOnly,
		UnrestrictedMode: f.Unrestricted && f.AccessMode != model.AccessReadOnly, CtxDir: filepath.Join(s.Dir, "contexts", f.Thread)}
	for _, a := range f.Attachments {
		file, err := s.download(ctx, f.TurnID, a)
		if err != nil {
			return req, err
		}
		req.Attachments = append(req.Attachments, file)
		replacements = append(replacements, "{{attachment:"+a.ID+"}}", file.FilePath)
	}
	replace := strings.NewReplacer(replacements...).Replace
	req.Prompt, req.SystemContext, req.TurnContext = replace(req.Prompt), replace(req.SystemContext), replace(req.TurnContext)
	return req, nil
}

func (c *client) attachmentDir(id string) string {
	return filepath.Join(c.Dir, "attachments", id)
}

func (s *connection) download(ctx context.Context, id string, a Attachment) (model.Attachment, error) {
	var out model.Attachment
	if !component.MatchString(a.ID) || a.Size < 0 || a.Size > packLimit {
		return out, errors.New("invalid bridge attachment")
	}
	r, err := s.prepareGET(ctx, id, "attachments/"+a.ID)
	if err != nil {
		return out, err
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, a.Size+1))
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if err != nil || r.StatusCode != 200 || int64(len(data)) != a.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != a.Hash {
		return out, errors.New("bridge attachment integrity check failed")
	}
	dir := s.attachmentDir(id)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return out, err
	}
	path := filepath.Join(dir, a.ID)
	mime := http.DetectContentType(data)
	return model.Attachment{ID: a.ID, Filename: a.Name, SizeBytes: a.Size, FilePath: path, MimeType: mime, IsImage: strings.HasPrefix(mime, "image/")}, os.WriteFile(path, data, 0600)
}

func (s *connection) publish(parent context.Context, f incoming) (Snapshot, error) {
	if f.Workspace.Mode == "local" {
		return Snapshot{}, nil
	}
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
	// Even without a push, turn.pushed must report the actual checkout state
	// so the server can detect divergence before accepting turn.finished.
	if f.AccessMode != model.AccessReadOnly && head != f.Workspace.Base && snap.GitOp == "" {
		err = s.transfer(ctx, f, root, true)
	}
	return snap, err
}
