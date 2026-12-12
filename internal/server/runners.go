package server

import (
	"errors"
	"net/http"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
)

// Release builds are stamped with a plain tag; anything else is a preview build
// that a runner can only match by building the same source revision.
var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// All management operations (including status) require a direct approval
// actor and a browser request from the same origin. A hub token cannot pair.
// The route exists even with the listener off, so an operator can read how to
// enable it and move an assigned worker back to Local.
func (s *Server) runnerAction(w http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := s.approvalActor(r); err != nil {
		return nil, err
	}
	if err := s.requireReviewUser(r); err != nil {
		return nil, err
	}
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Name, Runner, Thread string
		Source               *string `json:"source"`
		AckUnsynced          bool    `json:"ack_unsynced"`
	}
	if err := decodeBody(w, r, &body, 4096, false); err != nil {
		return nil, err
	}
	action := r.PathValue("action")
	moveLocal := action == "place" && body.Runner == ""
	if s.remote == nil && action != "status" && !moveLocal {
		return nil, conflict("Remote runners are off on this server")
	}
	switch action {
	case "pair":
		code, expires, err := s.remote.Pairing(body.Name)
		if err != nil {
			return nil, badRequest("Cannot issue pairing code")
		}
		return response{"code": code, "expires": expires.Unix(), "now": time.Now().Unix()}, nil
	case "place":
		if body.Source == nil {
			return nil, badRequest("Refresh the page to review the current runner")
		}
		if err := s.orch.PlaceRunner(r.Context(), body.Thread, body.Runner, *body.Source, body.AckUnsynced); err != nil {
			if errors.Is(err, db.ErrRunnerPlacementChanged) {
				return nil, &apiError{status: http.StatusConflict, detail: err.Error(), fields: response{"code": "runner_changed"}}
			}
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
	if s.remote == nil {
		return s.disabledRunnerStatus(body.Thread)
	}
	status, err := s.remote.Status(body.Thread)
	if err != nil {
		return nil, err
	}
	return response{"enabled": true, "version": s.version, "revision": buildRevision(), "release": releaseTag.MatchString(s.version), "now": time.Now().Unix(), "status": status}, nil
}

type runnerRegistry interface {
	RunnerName(string) (string, error)
	RunnerPlacement(string) (string, bool, error)
}

func (s *Server) disabledRunnerStatus(thread string) (any, error) {
	out := response{"enabled": false, "version": s.version, "revision": buildRevision(), "release": releaseTag.MatchString(s.version)}
	if registry, ok := s.store.(runnerRegistry); ok && thread != "" {
		id, unsynced, err := registry.RunnerPlacement(thread)
		if err != nil {
			return nil, err
		}
		if id != "" {
			name, err := registry.RunnerName(id)
			if err != nil {
				return nil, err
			}
			out["assigned"] = response{"id": id, "name": name, "unsynced": unsynced}
		}
	}
	return out, nil
}

func buildRevision() string {
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range build.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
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
