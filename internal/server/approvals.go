package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func (s *Server) approvalActor(r *http.Request) (model.ApprovalActor, error) {
	name, subject := s.auth.identity(r)
	// Local-mode fallback labels are for display and confer no approval authority.
	if !s.auth.requireSSO || !s.auth.trustedApprovalProxy(r) || name == "" || subject == "" ||
		(!s.auth.allowLocalSSO && strings.HasPrefix(subject, "local:")) {
		return model.ApprovalActor{}, forbidden("A direct SSO user is required for approvals")
	}
	return model.ApprovalActor{Name: name, Subject: subject, FederationEnabled: s.federation != nil}, nil
}

func (s *Server) decideApproval(w http.ResponseWriter, r *http.Request) (any, error) {
	actor, err := s.approvalActor(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Decision         string `json:"decision"`
		AlwaysAllow      bool   `json:"always_allow"`
		AcknowledgeStale bool   `json:"acknowledge_stale"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	switch body.Decision {
	case "approved":
		actor.AcknowledgeStale = body.AcknowledgeStale
	case "denied":
		if body.AlwaysAllow {
			return nil, badRequest("A denial cannot create a standing rule")
		}
	default:
		return nil, badRequest("Decision must be approved or denied")
	}
	approval, err := s.orch.DecideApproval(r.Context(), threadID(r), r.PathValue("request_id"), body.Decision, body.AlwaysAllow, actor)
	return response{"approval": approval}, err
}

func (s *Server) listApprovalRules(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := s.approvalActor(r); err != nil {
		return nil, err
	}
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	rules, err := s.store.ListApprovalRules(project.ID)
	if err != nil {
		return nil, err
	}
	return response{"rules": append([]model.ApprovalRule{}, rules...)}, nil
}

func (s *Server) createApprovalRule(w http.ResponseWriter, r *http.Request) (any, error) {
	actor, err := s.approvalActor(r)
	if err != nil {
		return nil, err
	}
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Category      string `json:"category"`
		TargetPattern string `json:"target_pattern"`
		MatchMode     string `json:"match_mode"`
		ExpiresAt     string `json:"expires_at"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	rule := model.ApprovalRule{ProjectID: project.ID, Category: body.Category,
		TargetPattern: body.TargetPattern, MatchMode: body.MatchMode, ExpiresAt: body.ExpiresAt}
	if err := rule.Normalize(time.Now()); err != nil {
		return nil, badRequest(err.Error())
	}
	saved, err := s.store.CreateApprovalRule(rule, actor)
	if err == nil {
		s.bus.Publish("approval.rules.updated", map[string]any{"project_id": project.ID})
	}
	return response{"rule": saved}, err
}

func (s *Server) revokeApprovalRule(_ http.ResponseWriter, r *http.Request) (any, error) {
	actor, err := s.approvalActor(r)
	if err != nil {
		return nil, err
	}
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	rule, err := s.store.RevokeApprovalRule(project.ID, r.PathValue("rule_id"), actor)
	if err == nil {
		s.bus.Publish("approval.rules.updated", map[string]any{"project_id": project.ID})
	}
	return response{"rule": rule}, err
}
