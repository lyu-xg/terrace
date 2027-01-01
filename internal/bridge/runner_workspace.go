package bridge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func validWorkspace(w Workspace) bool {
	return w.Mode == "local" && filepath.IsLocal(w.Subdir)
}

// Attachment requests can arrive before the server commits turn.accept.
func (s *connection) getAttachment(ctx context.Context, turn, id string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+"/bridge/v1/turns/"+turn+"/attachments/"+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header = headers()
	req.Header.Set("X-Terrace-Bridge-ID", s.ID)
	req.Header.Set("Authorization", "Bearer "+s.welcome.Token)
	for attempt := 0; ; attempt++ {
		res, err := s.client.endpoint.client.Do(req.Clone(ctx))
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

func (s *connection) checkout(parent context.Context, t *localTurn) (model.TurnRequest, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	f := t.offer
	var req model.TurnRequest
	w := f.Workspace

	if !validWorkspace(w) || !component.MatchString(f.Thread) {
		return req, errors.New("invalid worker workspace")
	}
	root, err := s.localRoot(f)
	if err != nil {
		return req, err
	}
	dir := filepath.Join(root, w.Subdir)
	real, err := filepath.EvalSymlinks(dir)
	canonical, e := filepath.EvalSymlinks(root)
	rel, re := filepath.Rel(canonical, real)
	if err != nil || e != nil || re != nil || !filepath.IsLocal(rel) {
		return req, errors.New("invalid workspace subdirectory")
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return req, errors.New("missing workspace subdirectory")
	}
	root, dir = canonical, real
	t.root, t.dir = root, dir
	if s.Sandbox == "bwrap" {
		t.root = t.dir
		root, dir = sandboxWork, sandboxWork
	}
	if f.Role == "" {
		f.Role = "worker"
	}
	replacements := []string{"{{workspace}}", root, "{{workdir}}", dir}
	req = model.TurnRequest{ExecPolicy: f.ExecPolicy, TurnIdentityToken: f.TurnIdentityToken, ProjectID: f.Project, ThreadID: f.Thread, Role: f.Role, Workdir: dir, BridgeRunner: true,
		ChannelBound: f.ChannelBound, CanForwardAsk: f.ForwardAsk, SVP: f.SVPRead, ScheduledBrief: f.SVPScheduled, FederationTools: f.FederationTools, PinRuntime: f.PinRuntime, Model: f.Model, Effort: f.Effort, Prompt: f.Prompt, TurnContext: f.Context,
		SystemContext: f.System, RemoteSessionID: f.Session, MCPToken: f.MCP,
		ReadOnly: f.AccessMode == model.AccessReadOnly, ExternalReadOnly: f.ExternalReadOnly,
		UnrestrictedMode: f.Unrestricted && !f.ExecPolicy.RestrictsExecution() && !f.ExternalReadOnly && f.AccessMode != model.AccessReadOnly, CtxDir: filepath.Join(s.Dir, "contexts", f.Thread)}
	if f.Driver == "agy" {
		s.resolveAgyModel(&req)
	}
	if s.Sandbox == "bwrap" && (!s.caps.SupportsBwrapSandbox || !s.caps.CanResume(f.Driver)) {
		req.RemoteSessionID = ""
	}
	if f.SVPScheduled {
		req.Scheduled = model.ScheduledBrief
	}
	for _, a := range f.Attachments {
		file, err := s.download(ctx, f.TurnID, a)
		if err != nil {
			return req, err
		}
		if s.Sandbox == "bwrap" {
			file.FilePath = filepath.Join(sandboxAttachments, a.ID)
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
	if !component.MatchString(a.ID) || a.Size < 0 || a.Size > attachmentLimit {
		return out, errors.New("invalid bridge attachment")
	}
	r, err := s.getAttachment(ctx, id, a.ID)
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
