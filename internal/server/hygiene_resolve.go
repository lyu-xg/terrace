package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"golang.org/x/sys/unix"
)

const hygieneFile = "hygiene-policy.json"

func instanceOwnerSubject() string {
	return strings.TrimSpace(os.Getenv("TERRACE_OWNER_SUBJECT"))
}

func (s *Server) isInstanceOwner(r *http.Request, owner string) bool {
	if owner == "" || strings.HasPrefix(owner, "local:") {
		return false
	}
	actor, err := s.approvalActor(r)
	return err == nil && actor.Subject == owner && s.auth.checkOrigin(r, false)
}

func (s *Server) hygieneRoutes(mux *http.ServeMux) {
	owner := func(h endpoint) endpoint {
		return func(w http.ResponseWriter, r *http.Request) (any, error) {
			w.Header().Set("Cache-Control", "no-store")
			if !s.isInstanceOwner(r, instanceOwnerSubject()) {
				return nil, forbidden("Direct SSO as the instance owner is required")
			}
			return h(w, r)
		}
	}
	route(mux, "GET /api/hygiene/policy", owner(s.hygieneSettings))
	route(mux, "PATCH /api/hygiene/policy", owner(s.hygieneSettings))
	route(mux, "POST /api/hygiene/resolve-done", owner(s.doneWorkerAction("owner-sso")))
}

func validHygienePolicy(p model.HygienePolicy) bool {
	if !p.DoneWorkers.Valid() {
		return false
	}
	for id := range p.Projects {
		if strings.TrimSpace(id) == "" || id != strings.TrimSpace(id) || !p.ForProject(id).Valid() {
			return false
		}
	}
	return true
}

// Keep unrelated policy sections intact when updating done-worker settings.
func (s *Server) readHygienePolicy() (model.HygienePolicy, map[string]json.RawMessage, error) {
	p := model.HygienePolicy{DoneWorkers: model.DefaultDoneWorkerPolicy()}
	doc := map[string]json.RawMessage{}
	data, err := os.ReadFile(filepath.Join(s.cfg.DataDir, hygieneFile))
	if errors.Is(err, os.ErrNotExist) {
		return p, doc, nil
	}
	if err != nil {
		return p, nil, err
	}
	if json.Unmarshal(data, &doc) != nil || doc == nil || json.Unmarshal(data, &p) != nil || !validHygienePolicy(p) {
		return p, nil, errors.New("invalid hygiene policy")
	}
	return p, doc, nil
}

func (s *Server) hygieneSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method == http.MethodGet {
		p, _, err := s.readHygienePolicy()
		return p, err
	}
	if !s.hygieneMu.TryLock() {
		return nil, failure(http.StatusConflict, "Housekeeping in progress")
	}
	defer s.hygieneMu.Unlock()
	p, doc, err := s.readHygienePolicy()
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := decodeBody(w, r, &raw, jsonLimit, false); err != nil {
		return nil, err
	}
	// A partial done_workers patch preserves untouched defaults. An explicit
	// projects object replaces the set of overrides ({} clears them).
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, badRequest("Invalid policy")
	}
	if _, ok := fields["projects"]; ok {
		p.Projects = nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || !validHygienePolicy(p) {
		return nil, badRequest("Expected 1–3650 days and 1–10000 workers per run")
	}
	doc["done_workers"], err = json.Marshal(p.DoneWorkers)
	if err != nil {
		return nil, err
	}
	delete(doc, "projects")
	if len(p.Projects) > 0 {
		doc["projects"], err = json.Marshal(p.Projects)
		if err != nil {
			return nil, err
		}
	}
	return p, saveDiskJSON(s.cfg.DataDir, hygieneFile, doc)
}

type doneWorkerRequest struct {
	Apply     bool     `json:"apply"`
	ProjectID *string  `json:"project_id,omitempty"`
	OlderThan *int     `json:"older_than_days,omitempty"`
	ThreadIDs []string `json:"thread_ids,omitempty"`
}

func (s *Server) doneWorkerAction(actor string) endpoint {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		w.Header().Set("Cache-Control", "no-store")
		var raw json.RawMessage
		if err := decodeBody(w, r, &raw, jsonLimit, false); err != nil {
			return nil, err
		}
		// A null filter must never silently broaden an apply to the instance.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, badRequest("Invalid done worker options")
		}
		for key, value := range fields {
			if string(value) == "null" {
				return nil, badRequest("Missing value for " + key)
			}
		}
		var req doneWorkerRequest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || r.URL.RawQuery != "" {
			return nil, badRequest("Invalid done worker options")
		}
		opts := orchestrator.DoneWorkerOptions{}
		if req.ProjectID != nil {
			opts.ProjectID = strings.TrimSpace(*req.ProjectID)
			if opts.ProjectID == "" {
				return nil, badRequest("Missing project ID")
			}
		}
		if req.OlderThan != nil {
			if actor != "operator-uds" || *req.OlderThan < 1 || *req.OlderThan > 3650 {
				return nil, badRequest("Expected 1–3650 days on the operator socket")
			}
			opts.OlderThan = *req.OlderThan
		}
		if req.ThreadIDs != nil {
			opts.Selected = map[string]bool{}
			for _, id := range req.ThreadIDs {
				opts.Selected[id] = true
			}
		}
		return s.runDoneWorkers(r.Context(), opts, actor, req.Apply)
	}
}

func (s *Server) autoResolveDone(ctx context.Context) {
	_, err := s.runDoneWorkers(ctx, orchestrator.DoneWorkerOptions{Automatic: true}, "auto", true)
	if err != nil && ctx.Err() == nil {
		slog.Warn("done worker housekeeping", "error", err)
	}
}

func (s *Server) runDoneWorkers(ctx context.Context, opts orchestrator.DoneWorkerOptions, actor string, apply bool) (any, error) {
	if !s.hygieneMu.TryLock() {
		return nil, failure(http.StatusConflict, "Housekeeping in progress")
	}
	defer s.hygieneMu.Unlock()
	p, _, err := s.readHygienePolicy()
	if err != nil {
		return nil, err
	}
	opts.Policy = p
	if opts.Automatic && !p.DoneWorkers.Auto {
		enabled := false
		for id := range p.Projects {
			enabled = enabled || p.ForProject(id).Auto
		}
		if !enabled {
			return nil, nil
		}
	}
	if apply {
		// Fail before touching any worker if the audit file cannot be opened.
		root := filepath.Join(s.cfg.DataDir, "housekeeping")
		if err := ensurePrivateDir(root); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(filepath.Join(root, "manifest.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return nil, errors.New("unsafe housekeeping manifest")
		}
		enc := json.NewEncoder(f)
		opts.Record = func(d model.DoneWorkerDecision) error {
			if err := enc.Encode(response{"timestamp": time.Now().UTC(), "actor": actor, "project_id": d.ProjectID,
				"thread_id": d.ThreadID, "decision": d.Decision, "reason": d.Reason}); err != nil {
				return err
			}
			return f.Sync()
		}
	}
	return s.orch.ResolveDoneWorkers(ctx, opts)
}
