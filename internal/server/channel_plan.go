package server

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/lyu-xg/terrace/internal/model"
)

func (s *Server) authorizeChannelOperator(r *http.Request) error {
	if s.auth.requireSSO {
		_, err := s.approvalActor(r)
		return err
	}
	return nil
}

func (s *Server) localChannelAPI(w http.ResponseWriter, r *http.Request) (any, error) {
	if !unixRequest(r) {
		return nil, forbidden("Local Web Unix socket required")
	}
	if err := s.authorizeChannelOperator(r); err != nil {
		return nil, err
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return s.store.ChannelInventory("")
	}
	var body struct {
		Bindings []model.ChannelBindEntry `json:"bindings"`
		DryRun   bool                     `json:"dry_run"`
	}
	var raw json.RawMessage
	if err := decodeBody(w, r, &raw, jsonLimit, false); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return nil, badRequest("Invalid binding plan: " + err.Error())
	}
	results, err := s.orch.ApplyChannelBindings(body.Bindings, body.DryRun)
	if err != nil {
		mapped := channelError(err)
		if api, ok := mapped.(*apiError); ok && len(results) > 0 {
			api.fields = response{"results": results}
		}
		return nil, mapped
	}
	return response{"results": results}, nil
}
