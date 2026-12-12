package server

import (
	"net/http"
	"regexp"
	"runtime/debug"
	"time"
)

// Release builds are stamped with a plain tag; anything else is a preview build
// that a runner can only match by building the same source revision.
var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// All management operations (including status) require a direct approval
// actor and a browser request from the same origin. A hub token cannot pair.
// The route exists even with the listener off, so an operator can read how to
// enable it; every other action then fails.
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
	action := r.PathValue("action")
	if s.remote == nil {
		return s.disabledRunnerAction(r, action, body.Thread, body.Runner)
	}
	switch action {
	case "pair":
		code, expires, err := s.remote.Pairing(body.Name)
		if err != nil {
			return nil, badRequest("Cannot issue pairing code")
		}
		return response{"code": code, "expires": expires.Unix(), "now": time.Now().Unix()}, nil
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
	status, err := s.remote.Status(body.Thread)
	if err != nil {
		return nil, err
	}
	return response{"enabled": true, "version": s.version, "revision": buildRevision(), "release": releaseTag.MatchString(s.version), "now": time.Now().Unix(), "status": status}, nil
}

type runnerRegistry interface {
	Runners() (map[string]string, error)
	RunnerPlacement(string) (string, bool, error)
}

// disabledRunnerAction serves setup guidance and the one recovery a disabled
// listener allows: moving an assigned worker back to Local.
func (s *Server) disabledRunnerAction(r *http.Request, action, thread, runner string) (any, error) {
	if action == "place" && runner == "" {
		if err := s.orch.PlaceRunner(r.Context(), thread, ""); err != nil {
			return nil, conflict(err.Error())
		}
	} else if action != "status" {
		return nil, conflict("Remote runners are off on this server")
	}
	out := response{"enabled": false, "version": s.version, "revision": buildRevision(), "release": releaseTag.MatchString(s.version)}
	if registry, ok := s.store.(runnerRegistry); ok && thread != "" {
		id, unsynced, err := registry.RunnerPlacement(thread)
		if err != nil {
			return nil, err
		}
		if id != "" {
			names, err := registry.Runners()
			if err != nil {
				return nil, err
			}
			out["assigned"] = response{"id": id, "name": names[id], "unsynced": unsynced}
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
