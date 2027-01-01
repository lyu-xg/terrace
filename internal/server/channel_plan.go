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

// The Web mux retains its SSO and transport checks. The dedicated operator
// listener authenticates before accepting a connection and exposes only these routes.
func (s *Server) bindingRoutes(mux *http.ServeMux, web bool) {
	wrap := func(h endpoint, local bool) endpoint {
		if !web {
			return h
		}
		return func(w http.ResponseWriter, r *http.Request) (any, error) {
			if local && !unixRequest(r) {
				return nil, forbidden("Local Web Unix socket required")
			}
			if err := s.authorizeChannelOperator(r); err != nil {
				return nil, err
			}
			return h(w, r)
		}
	}
	route(mux, "POST /api/channels/outbound/send", wrap(s.outboundAPI(true), !s.auth.requireSSO))
	route(mux, "POST /api/channels/outbound/record", wrap(s.outboundAPI(false), !s.auth.requireSSO))
	route(mux, "GET /api/channel-bindings", wrap(s.localChannelAPI, true))
	route(mux, "POST /api/channel-bindings/apply", wrap(s.localChannelAPI, true))
	// The dedicated operator listener authenticates root via Unix peer credentials.
	bindings := func(w http.ResponseWriter, r *http.Request) (any, error) { return s.bindingAPI(w, r, !web) }
	alerts := wrap(func(w http.ResponseWriter, r *http.Request) (any, error) {
		w.Header().Set("Cache-Control", "no-store")
		if web && !s.isInstanceOwner(r, instanceOwnerSubject()) {
			return nil, forbidden("Direct SSO as the instance owner is required")
		}
		if _, err := s.project(r); err != nil {
			return nil, err
		}
		if r.Method == http.MethodPost {
			ok, err := s.store.AckChannelOpsAlert(projectID(r), r.PathValue("alert_id"))
			if err == nil && !ok {
				return nil, notFound("Alert not found")
			}
			return response{"ok": ok}, err
		}
		rows, err := s.store.ListChannelOpsAlerts(projectID(r), r.URL.Query().Get("unacked") == "true")
		return response{"alerts": rows}, err
	}, false)
	route(mux, "GET /api/projects/{project_id}/channel-ops-alerts", alerts)
	route(mux, "POST /api/projects/{project_id}/channel-ops-alerts/{alert_id}/ack", alerts)
	route(mux, "GET /api/projects/{project_id}/channel-bindings", wrap(bindings, false))
	route(mux, "POST /api/projects/{project_id}/channel-bindings", wrap(bindings, false))
	route(mux, "PATCH /api/projects/{project_id}/channel-bindings/{binding_id}", wrap(bindings, false))
	route(mux, "DELETE /api/projects/{project_id}/channel-bindings/{binding_id}", wrap(bindings, false))
}

func (s *Server) OperatorHandler() http.Handler {
	mux := http.NewServeMux()
	s.bindingRoutes(mux, false)
	s.bridgeRoutes(mux, true)
	route(mux, "GET /ops/projects/{project_id}", s.operatorProjectPolicy)
	route(mux, "PATCH /ops/projects/{project_id}", s.operatorProjectPolicy)
	route(mux, "GET /ops/hygiene/report", s.hygieneReport)
	route(mux, "GET /ops/usage/efficiency", s.getUsageEfficiency)
	route(mux, "POST /ops/hygiene/resolve-done", s.resolutionAction(false, "operator-uds"))
	route(mux, "POST /ops/hygiene/resolve-stale-topics", s.resolutionAction(true, "operator-uds"))
	route(mux, "GET /ops/hygiene/retention", s.operatorRetention)
	route(mux, "POST /ops/hygiene/retention", s.operatorRetention)
	policy := func(w http.ResponseWriter, r *http.Request) (any, error) {
		adapter := r.PathValue("adapter")
		switch r.Method {
		case http.MethodPut:
			var p struct {
				model.AutoBindPolicy
				Outbound outboundModeInput `json:"outbound_mode"`
			}
			if err := decodeBody(w, r, &p, 32<<10, false); err != nil {
				return nil, err
			}
			if p.Outbound.value != nil {
				p.OutboundMode = *p.Outbound.value
			}
			return response{"ok": true}, channelError(s.store.SetAutoBindPolicy(adapter, &p.AutoBindPolicy))
		case http.MethodDelete:
			return response{"ok": true}, channelError(s.store.SetAutoBindPolicy(adapter, nil))
		default:
			p, err := s.store.AutoBindPolicy(adapter)
			return response{"policy": p}, err
		}
	}
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		route(mux, method+" /api/channel-autobind/{adapter}", policy)
		route(mux, method+" /ops/channel-autobind/{adapter}", policy)
	}
	return mux
}
