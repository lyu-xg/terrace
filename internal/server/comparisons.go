package server

import (
	"net/http"
	"strings"

	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func (s *Server) listComparisons(_ http.ResponseWriter, r *http.Request) (any, error) {
	groups, err := s.orch.ListComparisons(projectID(r))
	return response{"comparisons": groups}, err
}

func (s *Server) createComparison(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	var body orchestrator.ComparisonRequest
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	for i, c := range body.Candidates {
		b := strings.TrimSpace(c.Bridge)
		if (b != "" && b != "local") || (b == "" && p.DefaultBridgeID != "") {
			if _, err := s.bridgeActor(r); err != nil {
				return nil, err
			}
			break
		}
		// CompareWorkers reloads the project. A concurrent default change
		// must not send a locally authorized request to a bridge.
		body.Candidates[i].Bridge = "local"
	}
	g, err := s.orch.CompareWorkers(r.Context(), p.ID, "", body)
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
