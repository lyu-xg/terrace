package server

import "net/http"

// All management operations (including status) require a direct approval
// actor and a browser request from the same origin. A hub token cannot pair.
func (s *Server) runnerAction(w http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := s.approvalActor(r); err != nil {
		return nil, err
	}
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	w.Header().Set("Cache-Control", "no-store")
	var body struct{ Name, Runner, Thread string }
	if err := decodeBody(w, r, &body, 4096, false); err != nil {
		return nil, err
	}
	switch r.PathValue("action") {
	case "pair":
		code, err := s.remote.Pairing(body.Name)
		if err != nil {
			return nil, badRequest("Cannot issue pairing code")
		}
		return response{"code": code}, nil
	case "place":
		if err := s.orch.PlaceRunner(r.Context(), body.Thread, body.Runner); err != nil {
			return nil, conflict(err.Error())
		}
	case "revoke":
		if err := s.remote.Revoke(body.Runner); err != nil {
			return nil, err
		}
	case "status":
	default:
		return nil, notFound("Unknown runner action")
	}
	return s.remote.Status(body.Thread)
}

func (s *Server) validateWorkerDriver(thread, driver string) error {
	if s.remote != nil {
		if placed, err := s.remote.Placed(thread); err != nil {
			return err
		} else if placed {
			if driver == "claude" || driver == "codex" {
				return nil
			}
			return badRequest("Remote runners support Claude and Codex")
		}
	}
	return s.validateDriver(driver)
}
