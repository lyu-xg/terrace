package server

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/orchestrator"
)

const globalInstructionsFile = "global_instructions.json"

type globalInstructionsState struct {
	mu   sync.Mutex
	text string
}

func parseGlobalInstructions(raw []byte) (string, error) {
	var body struct {
		Instructions *string `json:"instructions"`
	}
	// strictObject checks raw UTF-8 before encoding/json can replace invalid bytes.
	if !strictObject(raw, &body) || body.Instructions == nil {
		return "", badRequest("Expected an instructions string")
	}
	text := *body.Instructions
	if !utf8.ValidString(text) || strings.ContainsRune(text, '\x00') || utf8.RuneCountInString(text) > 16000 {
		return "", badRequest("Instructions must be valid UTF-8 with no NUL and at most 16,000 characters")
	}
	return orchestrator.TrimPromptWhitespace(text), nil
}

func loadGlobalInstructions(dataDir string) (string, error) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	// Root.Open follows in-root symlinks. Pin the directory and let openRegularAt
	// reject links and non-regular entries before reading any content.
	dir, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer dir.Close()
	f, _, err := openRegularAt(dir, globalInstructionsFile)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, jsonLimit+1))
	if err != nil {
		return "", err
	}
	if len(raw) > jsonLimit {
		return "", errors.New("global instructions file exceeds size limit")
	}
	return parseGlobalInstructions(raw)
}

func (s *Server) globalInstructionsRoutes(mux *http.ServeMux) {
	text, err := loadGlobalInstructions(s.cfg.DataDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("Cannot load global instructions, starting with empty instructions")
	}
	s.globalSettings.text = text
	s.orch.SetGlobalInstructions(text)
	route(mux, "GET /api/settings/global-instructions", s.globalInstructionsSettings)
	route(mux, "PUT /api/settings/global-instructions", s.globalInstructionsSettings)
}

func (s *Server) globalInstructionsSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	// Even without a configured owner, never expose the instructions anonymously.
	if owner := instanceOwnerSubject(); owner != "" {
		if !s.isInstanceOwner(r, owner) {
			return nil, forbidden("Global instructions are restricted to the instance owner")
		}
	} else if _, err := s.approvalActor(r); err != nil {
		return nil, err
	} else if !s.auth.checkOrigin(r, false) {
		return nil, forbidden("Origin is not allowed")
	}
	var text string
	if r.Method == http.MethodPut {
		var raw json.RawMessage
		if err := decodeBody(w, r, &raw, jsonLimit, false); err != nil {
			return nil, err
		}
		var err error
		text, err = parseGlobalInstructions(raw)
		if err != nil {
			return nil, err
		}
	}

	state := &s.globalSettings
	state.mu.Lock()
	defer state.mu.Unlock()
	if r.Method == http.MethodPut {
		if err := saveDiskJSON(s.cfg.DataDir, globalInstructionsFile, response{"instructions": text}); err != nil {
			return nil, err
		}
		state.text = text
		s.orch.SetGlobalInstructions(text)
	}
	return response{"instructions": state.text}, nil
}
