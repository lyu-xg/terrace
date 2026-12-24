package server

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/worktree"
)

var gitObjectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func (s *Server) threadReview(_ http.ResponseWriter, r *http.Request) (any, error) {
	review, err := s.orch.ReviewThread(threadID(r), r.URL.Query().Get("refresh") == "1")
	return response{"review": review}, err
}

func (s *Server) projectReviews(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := s.project(r); err != nil {
		return nil, err
	}
	reviews, err := s.orch.ProjectReviews(r.Context(), projectID(r))
	return response{"reviews": reviews}, err
}

func (s *Server) requireReviewUser(r *http.Request) error {
	// Review actions use the same authenticated ingress as approval decisions
	// in SSO deployments. Local mode still supports the loopback browser.
	if r.Header.Get("Sec-Fetch-Site") != "same-origin" || r.Header.Get("Origin") == "" {
		return forbidden("Review actions must come from the Terrace app")
	}
	if s.auth.requireSSO {
		if _, err := s.approvalActor(r); err != nil {
			return forbidden("A direct SSO user is required for review actions")
		}
	}
	return nil
}

func branchActionError(err error) error {
	if err == nil {
		return nil
	}
	var action orchestrator.BranchActionError
	var git worktree.ReviewError
	code, detail := "git_state", "Git could not complete the branch operation"
	switch {
	case errors.Is(err, model.ErrTaskConflict):
		code, detail = "task_conflict", err.Error()
	case errors.Is(err, model.ErrBridgeSync):
		code, detail = "bridge_not_synced", err.Error()
	case errors.As(err, &action):
		code, detail = string(action), err.Error()
	case errors.As(err, &git):
		code, detail = string(git), err.Error()
	case errors.Is(err, orchestrator.ErrOpenRequest):
		code, detail = "open_request", err.Error()
	case errors.Is(err, orchestrator.ErrThreadNotFound), errors.Is(err, orchestrator.ErrProjectNotFound),
		errors.Is(err, orchestrator.ErrClosed), errors.Is(err, model.ErrRequestUnavailable):
		return err
	default:
		slog.Warn("Branch action failed", "error", err)
	}
	return &apiError{status: http.StatusConflict, detail: detail, fields: response{"code": code}}
}

func (s *Server) runBranchCheck(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	var input struct {
		Head string `json:"expected_head"`
	}
	if err := decodeBody(w, r, &input, jsonLimit, false); err != nil {
		return nil, err
	}
	if !gitObjectID.MatchString(input.Head) {
		return nil, badRequest("expected_head must be a full Git commit ID")
	}
	check, err := s.orch.RunReviewCheck(r.Context(), threadID(r), input.Head)
	return response{"check": check}, branchActionError(err)
}

func (s *Server) landThread(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	var input orchestrator.LandOptions
	if err := decodeBody(w, r, &input, jsonLimit, false); err != nil {
		return nil, err
	}
	if input.Mode != "ff" && input.Mode != "rebase" {
		return nil, badRequest("mode must be ff or rebase")
	}
	if !gitObjectID.MatchString(input.ExpectedHead) ||
		!gitObjectID.MatchString(input.ExpectedBase) {
		return nil, badRequest("expected_head and expected_base must be full Git commit IDs")
	}
	user, _ := s.auth.identity(r)
	if user == "" {
		user = "local-dev"
	}
	thread, err := s.orch.LandThread(r.Context(), threadID(r), user, input)
	return response{"thread": thread}, branchActionError(err)
}

func (s *Server) cleanupLanded(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	thread, err := s.orch.CleanupLanded(r.Context(), threadID(r))
	return response{"thread": thread}, branchActionError(err)
}
