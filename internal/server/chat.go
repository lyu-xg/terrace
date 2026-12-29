package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/driver/chatsandbox"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func (s *Server) chatCapabilities() map[string]chatsandbox.Capability {
	caps := chatsandbox.Capabilities()
	for name := range caps {
		if s.cfg.IsDriverDisabled(name) {
			delete(caps, name)
			continue
		}
		if !s.cfg.IsDriverAvailable(name) {
			caps[name] = chatsandbox.Capability{Reason: "Local CLI is not installed"}
		}
	}
	return caps
}

func (s *Server) chatRoutes(mux *http.ServeMux) {
	route(mux, "GET /api/chat/capabilities", func(http.ResponseWriter, *http.Request) (any, error) { return s.chatCapabilities(), nil })
	route(mux, "GET /api/chats/search", s.searchGlobal)
	route(mux, "GET /api/chats", func(http.ResponseWriter, *http.Request) (any, error) {
		threads, err := s.store.ListChatThreads()
		caps := chatsandbox.Capabilities()
		for i := range threads {
			threads[i].WebSearch = caps[threads[i].Driver].Web
		}
		return response{"threads": threads}, err
	})
	route(mux, "POST /api/chats", s.editChat)
	route(mux, "PATCH /api/chats/{chat_id}", s.editChat)
	route(mux, "GET /api/chats/{chat_id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		t, err := s.chat(r)
		if err != nil {
			return nil, err
		}
		queue, err := s.orch.ListQueuePublic(t.ID)
		return response{"thread": t, "queue": queue}, err
	})
	route(mux, "DELETE /api/chats/{chat_id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		s.projectMu.Lock()
		defer s.projectMu.Unlock()
		return response{"ok": true}, s.orch.DeleteChat(r.PathValue("chat_id"))
	})
	route(mux, "GET /api/chats/{chat_id}/messages", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		t, err := s.chat(r)
		if err != nil {
			return nil, err
		}
		return s.messagePage(r, t.ID)
	})
	route(mux, "POST /api/chats/{chat_id}/messages", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in orchestrator.ChatInput
		if err := decodeBody(w, r, &in, jsonLimit, false); err != nil {
			return nil, err
		}
		return s.orch.SubmitChat(r.PathValue("chat_id"), in, false)
	})
	route(mux, "DELETE /api/chats/{chat_id}/queue/{qid}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return response{"ok": true}, s.orch.DeleteChatQueueItem(r.PathValue("chat_id"), r.PathValue("qid"))
	})
	route(mux, "POST /api/chats/{chat_id}/cancel", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		id := r.PathValue("chat_id")
		if at := r.URL.Query().Get("observed_at"); at != "" {
			return response{"ok": true}, s.orch.CancelChatAt(id, at)
		}
		return response{"ok": true}, s.orch.CancelChat(id)
	})
	route(mux, "POST /api/chats/{chat_id}/compact", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.orch.SubmitChat(r.PathValue("chat_id"), orchestrator.ChatInput{}, true)
	})
	route(mux, "POST /api/chats/{chat_id}/promote", s.promoteChat)
	route(mux, "GET /api/chats/{chat_id}/export", s.exportChat)
	route(mux, "POST /api/chats/{chat_id}/uploads", s.uploadChat)
	route(mux, "GET /api/chats/{chat_id}/uploads/{attachment_id}", s.chatAttachment)
	route(mux, "DELETE /api/chats/{chat_id}/uploads/{attachment_id}", s.chatAttachment)
}

func (s *Server) chat(r *http.Request) (*model.ChatThread, error) {
	t, err := s.store.GetChatThread(r.PathValue("chat_id"))
	if t != nil {
		t.WebSearch = chatsandbox.Capabilities()[t.Driver].Web
	}
	return require(t, err, "Chat not found")
}

func (s *Server) editChat(w http.ResponseWriter, r *http.Request) (any, error) {
	var p orchestrator.ChatPatch
	if err := decodeBody(w, r, &p, jsonLimit, r.Method == "POST"); err != nil {
		return nil, err
	}
	if r.Method == "POST" && p.Driver == nil {
		caps := s.chatCapabilities()
		for _, name := range []string{"codex", "claude", "agy", "pi"} {
			if caps[name].Supported {
				p.Driver = &name
				break
			}
		}
	}
	t, err := s.orch.EditChat(r.PathValue("chat_id"), p)
	return response{"thread": t}, err
}

func (s *Server) exportChat(w http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.chat(r)
	if err != nil {
		return nil, err
	}
	messages, err := s.store.ListMessagesSummary(t.ID, -1)
	if err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="chat.md"`)
	fmt.Fprintf(w, "# %s\n\n", t.Title)
	for _, m := range messages {
		if m.Role == "assistant" || m.Role == "user" {
			fmt.Fprintf(w, "## %s\n\n%s\n\n", m.Role, m.Content)
		}
	}
	return nil, nil
}

func (s *Server) uploadChat(w http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.chat(r)
	if err != nil {
		return nil, err
	}
	name := uploadFilename(r, "upload.bin")
	u, err := stageUpload(w, r, projectStorage(s.cfg.UploadsDir, t.ID), name, false)
	if err != nil {
		return nil, err
	}
	defer u.close()
	extracted, err := u.extracted(r.Context(), name, false)
	if err != nil {
		return nil, err
	}
	if !u.image && extracted == "" {
		return nil, failure(422, "Upload an image, PDF or UTF-8 text file")
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	t, err = s.chat(r)
	if err != nil {
		return nil, err
	}
	if u.image && (!chatsandbox.Capabilities()[t.Driver].Images || !chatImageMIME(u.mime)) {
		return nil, orchestrator.ErrChatImages
	}
	if err = u.checkLocation(); err != nil {
		return nil, err
	}
	a, err := s.store.AddAttachment(model.Attachment{ProjectID: model.ChatProjectID, ThreadID: t.ID, Filename: name, MimeType: u.mime, SizeBytes: u.size, FilePath: u.path, IsImage: u.image, ExtractedText: extracted})
	if err != nil {
		return nil, err
	}
	u.persisted = true
	public := a.Public()
	public.URL = a.ChatURL()
	return response{"attachment": public}, nil
}

func chatImageMIME(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return true
	}
	return false
}

func (s *Server) chatAttachment(w http.ResponseWriter, r *http.Request) (any, error) {
	id, aid := r.PathValue("chat_id"), r.PathValue("attachment_id")
	if r.Method == "DELETE" {
		s.projectMu.Lock()
		defer s.projectMu.Unlock()
		a, err := s.orch.DeleteChatAttachment(id, aid)
		if err != nil {
			return nil, err
		}
		if path := storedFilePath(a.FilePath, projectStorage(s.cfg.UploadsDir, id)); path != "" {
			if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
		return response{"ok": true}, nil
	}
	if _, err := s.chat(r); err != nil {
		return nil, err
	}
	files, err := s.store.GetChatAttachments(id, []string{aid})
	if errors.Is(err, db.ErrAttachmentUnavailable) || err == nil && len(files) != 1 {
		return nil, notFound("Chat attachment not found")
	}
	if err != nil {
		return nil, err
	}
	a := files[0]
	path := storedFilePath(a.FilePath, projectStorage(s.cfg.UploadsDir, id))
	if path == "" {
		return nil, notFound("File missing")
	}
	file, info, err := openRegular(path)
	if err != nil {
		return nil, fileAccessError(err)
	}
	defer file.Close()
	download := strings.TrimSpace(r.URL.Query().Get("download"))
	return nil, serveSafeFile(w, r, file, info, a.Filename, a.MimeType, download != "" && download != "0", false)
}
