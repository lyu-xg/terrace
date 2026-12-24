package server

import (
	"encoding/json"
	"net/http"

	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func (s *Server) guardRoutes(mux *http.ServeMux) {
	s.orch.LoadGuards(s.cfg.DataDir)
	route(mux, "GET /api/settings/guardrails", s.guardSettings)
	route(mux, "PUT /api/settings/guardrails", s.guardSettings)
	route(mux, "POST /api/threads/{thread_id}/guardrail/resume", s.resumeGuard)
}

func (s *Server) guardSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.checkDiskAccess(r); err != nil {
		return nil, err
	}
	if r.Method == http.MethodPut {
		var raw json.RawMessage
		if err := decodeBody(w, r, &raw, jsonLimit, false); err != nil {
			return nil, err
		}
		p, err := orchestrator.ParseGuardPolicy(raw)
		if err != nil {
			return nil, badRequest("Invalid guardrail settings")
		}
		s.guardMu.Lock()
		defer s.guardMu.Unlock()
		if err := saveDiskJSON(s.cfg.DataDir, orchestrator.GuardFile, p); err != nil {
			return nil, err
		}
		s.orch.ConfigureGuards(p, "")
	}
	return s.orch.GuardStatus(), nil
}

func (s *Server) resumeGuard(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.checkDiskAccess(r); err != nil {
		return nil, err
	}
	var body struct {
		Incident string `json:"incident"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if body.Incident == "" {
		return nil, badRequest("Missing guardrail incident")
	}
	if err := s.orch.ResumeGuard(threadID(r), body.Incident); err != nil {
		return nil, err
	}
	return map[string]bool{"acknowledged": true}, nil
}
