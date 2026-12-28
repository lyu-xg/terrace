package server

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
)

type promoteInput struct {
	Name            string  `json:"name"`
	WorkspacePath   string  `json:"workspace_path"`
	CreateWorkspace *bool   `json:"create_workspace"`
	InitGit         *bool   `json:"init_git"`
	Description     *string `json:"description"`
	Driver          *string `json:"coordinator_driver"`
	Model           *string `json:"coordinator_model"`
	Effort          *string `json:"coordinator_effort"`
	DeleteChat      bool    `json:"delete_chat"`
}

func (s *Server) promoteChat(w http.ResponseWriter, r *http.Request) (any, error) {
	var in promoteInput
	if err := decodeBody(w, r, &in, jsonLimit, true); err != nil {
		return nil, err
	}
	var result model.PromotedChat
	err := s.orch.WithChatPromotion(r.PathValue("chat_id"), in.DeleteChat, func(t model.ChatThread) error {
		var err error
		result, err = s.createChatProject(t, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	writeJSON(w, http.StatusCreated, result)
	return nil, nil
}

func (s *Server) createChatProject(t model.ChatThread, in promoteInput) (model.PromotedChat, error) {
	var empty model.PromotedChat
	title := strings.TrimSpace(t.Title)
	if title == "" {
		title = "Promoted chat"
	}
	if strings.TrimSpace(in.Name) == "" {
		in.Name = truncateRunes(title, 120)
	}
	id := db.NewProjectID()
	if in.WorkspacePath == "" && defaultBool(in.CreateWorkspace) {
		in.WorkspacePath = id
		in.CreateWorkspace = new(true)
	}
	if in.Driver == nil && s.cfg.IsDriverAvailable(t.Driver) {
		in.Driver = &t.Driver
	}
	if value(in.Driver) == t.Driver {
		if in.Model == nil && t.Model != "" {
			in.Model = &t.Model
		}
		if in.Effort == nil && value(in.Model) == t.Model && t.Effort != "" && s.cfg.IsValidModelEffort(t.Driver, t.Model, t.Effort) {
			in.Effort = &t.Effort
		}
	}
	path := expandHome(strings.TrimSpace(in.WorkspacePath))
	if value(in.CreateWorkspace) && !filepath.IsAbs(path) {
		path = joinUnclean(s.cfg.WorkspaceScanRoot, path)
	}
	resolved, err := canonicalPath(path)
	if err != nil {
		return empty, badRequest("Invalid workspace path")
	}
	if privateChatPath(s.cfg.DataDir, resolved) {
		return empty, forbidden("Cannot use private chat storage as a workspace")
	}
	project, err := s.prepareProject(projectInput{
		Name: &in.Name, Description: in.Description,
		WorkspacePath: &in.WorkspacePath, CreateWorkspace: value(in.CreateWorkspace), InitGit: in.InitGit,
		CoordinatorDriver: in.Driver, CoordinatorModel: in.Model, CoordinatorEffort: in.Effort,
	})
	if err != nil {
		return empty, err
	}
	if privateChatPath(s.cfg.DataDir, project.WorkspacePath) {
		return empty, forbidden("Cannot use private chat storage as a workspace")
	}
	project.ID = id
	messages, err := s.store.ListMessagesSummary(t.ID, -1)
	if err != nil {
		return empty, err
	}
	note := promotedTranscript(title, messages)

	// Match the upload/delete handlers' lock so even unsent uploads belong
	// to one consistent snapshot. Copy files before opening the DB transaction.
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	files, err := s.store.ListChatAttachments(t.ID)
	if err != nil {
		return empty, err
	}
	var staged []string
	defer func() {
		for _, path := range staged {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				slog.Warn("remove staged promotion file", "error", err)
			}
		}
	}()
	for i, a := range files {
		dest, err := s.copyChatUpload(id, a)
		if err != nil {
			return empty, err
		}
		files[i].FilePath = dest
		staged = append(staged, dest)
	}
	result, err := s.store.PromoteChat(t.ID, project, note, files, in.DeleteChat)
	if err != nil {
		return empty, err
	}
	staged = nil
	s.bus.Publish("project.created", response{"project": *result.Project})
	return result, nil
}

func promotedTranscript(title string, messages []model.Message) model.LibraryItem {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", title)
	for _, m := range messages {
		if m.Status != "done" || m.Role != "user" && m.Role != "assistant" {
			continue
		}
		role := "User"
		if m.Role == "assistant" {
			role = "Assistant"
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", role, m.Content)
		for _, a := range m.Attachments {
			fmt.Fprintf(&b, "\n- Attachment: %s (%s)\n", a.Filename, a.MimeType)
		}
	}
	return model.LibraryItem{Title: "Promoted chat: " + truncateRunes(title, 185), Kind: "note", MimeType: "text/markdown", Filename: "promoted-chat.md", Tags: []string{"chat"}, ContentText: b.String()}
}

func (s *Server) copyChatUpload(project string, a model.Attachment) (string, error) {
	path := storedFilePath(a.FilePath, projectStorage(s.cfg.UploadsDir, a.ThreadID))
	if path == "" {
		return "", conflict("A chat attachment is missing")
	}
	src, info, err := openRegular(path)
	if err != nil {
		return "", fileAccessError(err)
	}
	defer src.Close()
	if info.Size() != a.SizeBytes || a.SizeBytes > maxUploadBytes {
		return "", conflict("A chat attachment has changed")
	}
	u, err := newStagedUpload(projectStorage(s.cfg.UploadsDir, project), a.Filename)
	if err != nil {
		return "", err
	}
	defer u.close()
	n, err := io.Copy(u.file, io.LimitReader(src, a.SizeBytes+1))
	if err != nil {
		return "", err
	}
	if n != a.SizeBytes {
		return "", errors.New("incomplete attachment copy")
	}
	if err = u.checkLocation(); err != nil {
		return "", err
	}
	u.persisted = true
	return u.path, nil
}
