package server

import (
	"errors"
	"net/http"

	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func (s *Server) listComparisons(_ http.ResponseWriter, r *http.Request) (any, error) {
	groups, err := s.orch.ListComparisons(projectID(r))
	return response{"comparisons": groups}, err
}

func (s *Server) createComparison(w http.ResponseWriter, r *http.Request) (any, error) {
	var body orchestrator.ComparisonRequest
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	g, err := s.orch.CompareWorkers(r.Context(), projectID(r), "", body)
	if err != nil && !errors.Is(err, orchestrator.ErrProjectNotFound) {
		return nil, badRequest(err.Error())
	}
	return response{"comparison": g}, err
}

func (s *Server) getComparison(_ http.ResponseWriter, r *http.Request) (any, error) {
	g, err := s.orch.GetComparison("", r.PathValue("id"), true)
	return response{"comparison": g}, err
}

func (s *Server) revealComparison(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	g, err := s.orch.RevealComparison(r.PathValue("id"))
	return response{"comparison": g}, err
}

func (s *Server) resolveComparison(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	var body orchestrator.ComparisonResolution
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	g, err := s.orch.ResolveComparison("", r.PathValue("id"), body)
	return response{"comparison": g}, err
}

func (s *Server) cancelComparison(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	g, err := s.orch.CancelComparison(r.PathValue("id"))
	return response{"comparison": g}, err
}
