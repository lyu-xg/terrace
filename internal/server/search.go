package server

import (
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

func (s *Server) searchProjectMessages(_ http.ResponseWriter, r *http.Request) (any, error) {
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	params := r.URL.Query()
	query := strings.TrimSpace(params.Get("q"))
	if utf8.RuneCountInString(query) > 256 {
		return nil, badRequest("Search query must contain at most 256 characters")
	}
	resolved := params.Get("include_resolved")
	if resolved != "" && resolved != "0" && resolved != "1" {
		return nil, badRequest("include_resolved must be 0 or 1")
	}
	limit := 20
	if raw := params.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			return nil, badRequest("Search limit must be between 1 and 100")
		}
	}
	results, err := s.store.SearchMessages(project.ID, query, resolved == "1", limit)
	if err != nil {
		return nil, err
	}
	labels, err := s.orch.BlindComparisonLabels(project.ID, "")
	if err != nil {
		return nil, err
	}
	for i, m := range results {
		if label := labels[m.ThreadID]; label != "" {
			results[i].ThreadTitle, results[i].AuthorLabel = label, ""
		}
	}
	return response{"results": results}, nil
}

func (s *Server) searchGlobal(_ http.ResponseWriter, r *http.Request) (any, error) {
	params := r.URL.Query()
	query := strings.TrimSpace(params.Get("q"))
	if utf8.RuneCountInString(query) > 256 {
		return nil, badRequest("Search query must contain at most 256 characters")
	}
	resolved := params.Get("include_resolved")
	if resolved != "" && resolved != "0" && resolved != "1" {
		return nil, badRequest("include_resolved must be 0 or 1")
	}
	limit := 25
	if raw := params.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			return nil, badRequest("Search limit must be between 1 and 100")
		}
		limit = parsed
	}
	excludeProjectID := strings.TrimSpace(params.Get("exclude_project_id"))
	scope := params.Get("scope")
	if scope == "" {
		scope = "workspace"
	}
	if r.URL.Path == "/api/chats/search" {
		scope = "chat"
	}
	if scope != "workspace" && scope != "chat" && scope != "all" {
		return nil, badRequest("Invalid search scope")
	}
	results, err := s.store.SearchGlobalScope(query, excludeProjectID, resolved == "1", limit, scope)
	if err != nil {
		return nil, err
	}
	if scope == "chat" {
		return response{"threads": results.Threads, "messages": results.Messages}, nil
	}
	labels, err := s.orch.BlindComparisonLabels("", "")
	if err != nil {
		return nil, err
	}
	maskRecent(results.Threads, labels)
	for i, m := range results.Messages {
		if label := labels[m.ThreadID]; label != "" {
			results.Messages[i].ThreadTitle, results.Messages[i].AuthorLabel = label, ""
		}
	}
	return response{"threads": results.Threads, "messages": results.Messages}, nil
}
