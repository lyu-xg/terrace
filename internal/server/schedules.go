package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/lyu-xg/terrace/internal/model"
)

func (s *Server) scheduleRoutes(mux *http.ServeMux) {
	const root = "/api/projects/{project_id}/schedules"
	for _, pattern := range []string{"GET " + root, "POST " + root, "PATCH " + root + "/{schedule}", "DELETE " + root + "/{schedule}", "POST " + root + "/{schedule}/run", "GET " + root + "/{schedule}/runs"} {
		route(mux, pattern, s.projectSchedules)
	}
}
func scheduleError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, model.ErrScheduleInvalid):
		return badRequest("Invalid schedule")
	case errors.Is(err, model.ErrScheduleMissing):
		return notFound("Schedule not found")
	case errors.Is(err, model.ErrScheduleConflict):
		return conflict("Schedule disabled, changed or already running")
	default:
		return failure(http.StatusInternalServerError, "Internal server error")
	}
}

func (s *Server) projectSchedules(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	read := r.Method == "GET" || r.Method == "HEAD"
	if !read {
		if err := s.authorizeProjectPolicyChange(r); err != nil {
			return nil, err
		}
		if err := s.requireReviewUser(r); err != nil {
			return nil, err
		}
	}
	if _, err := s.project(r); err != nil {
		return nil, err
	}
	store, ok := s.store.(model.ScheduleStore)
	if !ok {
		return nil, failure(500, "Schedules unavailable")
	}
	p, id := projectID(r), r.PathValue("schedule")
	var current *model.Schedule
	var err error
	if id != "" {
		current, err = store.Schedule(p, id)
		if err != nil {
			return nil, scheduleError(err)
		}
	}
	if read {
		if current != nil {
			rows, err := store.ScheduleRuns(p, id)
			return response{"runs": rows}, scheduleError(err)
		}
		items, err := store.Schedules(p)
		return response{"schedules": items}, scheduleError(err)
	}
	var body struct {
		model.ScheduleConfig
		Expected *int `json:"expected_revision"`
	}
	if current != nil {
		body.ScheduleConfig = current.ScheduleConfig
	}
	action := id != "" && r.Method != "PATCH"
	var raw json.RawMessage
	if err := decodeBody(w, r, &raw, jsonLimit, action); err != nil {
		return nil, err
	}
	if len(raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if action {
			var rev struct {
				Expected *int `json:"expected_revision"`
			}
			if dec.Decode(&rev) != nil {
				return nil, badRequest("Invalid schedule action")
			}
			body.Expected = rev.Expected
		} else {
			// On a trigger change neither old field is inherited. Explicitly
			// supplied incompatible fields still fail ScheduleConfig.Valid.
			if current != nil {
				var change struct {
					Trigger string `json:"trigger_kind"`
				}
				if json.Unmarshal(raw, &change) != nil {
					return nil, badRequest("Invalid schedule trigger")
				}
				if change.Trigger != "" && change.Trigger != current.Trigger {
					body.Interval, body.Event = nil, nil
				}
			}
			if dec.Decode(&body) != nil {
				return nil, badRequest("Invalid schedule fields")
			}
		}
	}
	rev := 0
	if current != nil {
		rev = current.Revision
	}
	if body.Expected != nil && *body.Expected != rev {
		return nil, scheduleError(model.ErrScheduleConflict)
	}
	if r.Method == "DELETE" {
		err = s.orch.DeleteSchedule(p, id, rev)
		return response{"deleted": err == nil}, scheduleError(err)
	}
	if action {
		run, err := s.orch.RunSchedule(*current)
		return response{"run": run}, scheduleError(err)
	}
	item, err := s.orch.SaveSchedule(p, id, rev, body.ScheduleConfig)
	return response{"schedule": item}, scheduleError(err)
}
