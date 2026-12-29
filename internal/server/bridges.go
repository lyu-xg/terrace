package server

import (
	"net/http"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

type bridgeAdmin interface {
	GetBridge(string) (*model.AgentBridge, error)
	ListBridges() ([]model.AgentBridge, error)
	UpdateBridge(string, string, []string, model.BridgePolicy) error
	GetBridgeWorker(string) (*model.BridgeWorker, error)
}

func (s *Server) bridgeActor(r *http.Request) (model.ApprovalActor, error) {
	actor, err := s.approvalActor(r)
	if err == nil && r.Method != "GET" {
		err = s.requireReviewUser(r)
	}
	return actor, err
}
func (s *Server) filterBridgeDrivers(b *model.AgentBridge) {
	drivers := make([]model.BridgeDriverCapability, 0, len(b.Capabilities.Drivers))
	for _, d := range b.Capabilities.Drivers {
		if !s.cfg.IsDriverDisabled(d.Name) {
			drivers = append(drivers, d)
		}
	}
	b.Capabilities.Drivers = drivers
}

func (s *Server) lookupBridge(id string) (*model.AgentBridge, error) {
	store, ok := s.store.(bridgeAdmin)
	if !ok {
		return nil, conflict("Bridge storage unavailable")
	}
	b, err := store.GetBridge(id)
	if err == nil && b == nil {
		return nil, notFound("Bridge not found")
	}
	if b != nil {
		s.filterBridgeDrivers(b)
	}
	return b, err
}
func (s *Server) bridgeRoutes(mux *http.ServeMux, operator bool) {
	prefix := "/api"
	if operator {
		prefix = "/ops"
	}
	register := func(method, path string, handle func(http.ResponseWriter, *http.Request, bridgeAdmin, string) (any, error)) {
		route(mux, method+" "+prefix+path, func(w http.ResponseWriter, r *http.Request) (any, error) {
			actor := "operator"
			if !operator {
				a, err := s.bridgeActor(r)
				if err != nil {
					return nil, err
				}
				actor = a.Subject
				if id := threadID(r); id != "" {
					labels, err := s.orch.BlindComparisonLabels("", id)
					if err != nil {
						return nil, err
					}
					if labels[id] != "" {
						return nil, forbidden("Reveal comparison models first")
					}
				}
			}
			store, ok := s.store.(bridgeAdmin)
			if !ok {
				return nil, conflict("Bridge storage unavailable")
			}
			w.Header().Set("Cache-Control", "no-store")
			return handle(w, r, store, actor)
		})
	}
	register("GET", "/bridges", func(_ http.ResponseWriter, _ *http.Request, d bridgeAdmin, _ string) (any, error) {
		list, err := d.ListBridges()
		for i := range list {
			s.filterBridgeDrivers(&list[i])
		}
		return response{"bridges": list}, err
	})
	register("POST", "/bridges/pairings", func(w http.ResponseWriter, r *http.Request, _ bridgeAdmin, actor string) (any, error) {
		if s.bridges == nil {
			return nil, conflict("Bridge listener disabled")
		}
		var p model.BridgePairing
		if err := decodeBody(w, r, &p, jsonLimit, false); err != nil {
			return nil, err
		}
		p.CreatedBy = actor
		ticket, err := s.bridges.Pairing(p)
		if err != nil {
			return nil, badRequest("Invalid pairing request")
		}
		return response{"ticket": ticket}, nil
	})
	register("POST", "/bridges/{bridge_id}/revoke", func(_ http.ResponseWriter, r *http.Request, _ bridgeAdmin, _ string) (any, error) {
		id := r.PathValue("bridge_id")
		if _, err := s.lookupBridge(id); err != nil {
			return nil, err
		}
		if err := s.orch.RevokeBridge(id); err != nil {
			return nil, conflict("Bridge revocation failed")
		}
		return response{"ok": true}, nil
	})
	if operator {
		return
	}
	register("GET", "/bridges/{bridge_id}", func(_ http.ResponseWriter, r *http.Request, _ bridgeAdmin, _ string) (any, error) {
		b, err := s.lookupBridge(r.PathValue("bridge_id"))
		return response{"bridge": b}, err
	})
	register("PATCH", "/bridges/{bridge_id}", func(w http.ResponseWriter, r *http.Request, d bridgeAdmin, _ string) (any, error) {
		b, err := s.lookupBridge(r.PathValue("bridge_id"))
		if err != nil {
			return nil, err
		}
		patch := struct {
			Name   string             `json:"name"`
			Labels []string           `json:"labels"`
			Policy model.BridgePolicy `json:"policy"`
		}{b.Name, b.Labels, b.Policy}
		if err = decodeBody(w, r, &patch, jsonLimit, false); err != nil {
			return nil, err
		}
		patch.Name = strings.TrimSpace(patch.Name)
		if patch.Name == "" || len(patch.Name) > 128 || patch.Policy.MaxTurns < 0 {
			return nil, badRequest("Invalid bridge settings")
		}
		if err = d.UpdateBridge(b.ID, patch.Name, patch.Labels, patch.Policy); err != nil {
			return nil, conflict("Cannot update bridge")
		}
		if b.Policy.MaxTurns > 0 && (patch.Policy.MaxTurns == 0 || patch.Policy.MaxTurns > b.Policy.MaxTurns) {
			s.orch.BridgeCapacityChanged(b.ID)
		}
		s.orch.BridgeUpdated(b.ID)
		b, err = s.lookupBridge(b.ID)
		return response{"bridge": b}, err
	})
	register("GET", "/threads/{thread_id}/bridge", func(_ http.ResponseWriter, r *http.Request, d bridgeAdmin, _ string) (any, error) {
		worker, err := d.GetBridgeWorker(threadID(r))
		return response{"worker": worker}, err
	})
	assign := func(w http.ResponseWriter, r *http.Request, d bridgeAdmin, _ string) (any, error) {
		var input struct {
			ID *string `json:"bridge_id"`
		}
		if err := decodeBody(w, r, &input, jsonLimit, false); err != nil {
			return nil, err
		}
		if input.ID == nil {
			return nil, badRequest("Specify bridge_id (empty to clear)")
		}
		worker, err := s.orch.AssignBridge(threadID(r), *input.ID)
		if err != nil {
			return nil, conflict(err.Error())
		}
		return response{"worker": worker}, nil
	}
	register("PATCH", "/threads/{thread_id}/bridge", assign)
	register("POST", "/threads/{thread_id}/bridge", assign)
}
