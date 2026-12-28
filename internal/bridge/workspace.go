package bridge

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const attachmentLimit = 128 << 20

var component = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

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
	Subdir      string `json:"subdir"`
}
type Job struct {
	Workspace
	ReadOnly    bool
	Attachments []Attachment
	ctx         context.Context
	cancel      context.CancelFunc
	evidence    evidenceStage
}

// Restore binds the offered attachment hashes to server-side file paths.
func Restore(ctx context.Context, t model.Thread, workspace Workspace, attachments []Attachment, files []model.Attachment) *Job {
	j := &Job{Workspace: workspace, ReadOnly: t.ReadOnly(), Attachments: attachments}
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

func Prepare(ctx context.Context, id, turn string, t model.Thread, attachments []model.Attachment) (*Job, error) {
	if !component.MatchString(id) || !component.MatchString(t.ID) || !component.MatchString(turn) {
		return nil, errors.New("invalid runner job identifiers")
	}
	subdir, err := filepath.Rel(t.GitDir(), t.Workdir)
	if err != nil || !filepath.IsLocal(subdir) {
		subdir = "."
	}
	j := &Job{Workspace: Workspace{Mode: "local", RepoName: t.Repo, Subdir: subdir}, ReadOnly: t.ReadOnly()}
	if t.RepoID != nil {
		j.Repo = *t.RepoID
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
	w.WriteHeader(http.StatusNotFound)
}
