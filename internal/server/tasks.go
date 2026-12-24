package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"path"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func decodeTaskBody(w http.ResponseWriter, r *http.Request, dst any) error {
	var raw json.RawMessage
	if err := decodeBody(w, r, &raw, jsonLimit, false); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return badRequest("Invalid task fields")
	}
	return nil
}

func (s *Server) projectTasks(w http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := s.project(r); err != nil {
		return nil, err
	}
	w.Header().Set("Cache-Control", "no-store")
	p, id := projectID(r), r.PathValue("task_id")
	var t *model.ProjectTask
	var err error
	if r.Method == http.MethodGet {
		if id == "" {
			tasks, err := s.orch.ListProjectTasks(p)
			return response{"tasks": tasks}, err
		}
		t, err = s.orch.GetProjectTask(p, id)
	} else {
		if err := s.requireReviewUser(r); err != nil {
			return nil, err
		}
		if id == "" {
			var req orchestrator.TaskRequest
			if err := decodeTaskBody(w, r, &req); err != nil {
				return nil, err
			}
			t, err = s.orch.CreateProjectTask(r.Context(), p, "", req)
		} else {
			var req struct {
				Revision int `json:"expected_revision"`
			}
			if err := decodeTaskBody(w, r, &req); err != nil {
				return nil, err
			}
			t, err = s.orch.MutateProjectTask(r.Context(), p, id, path.Base(r.URL.Path), req.Revision)
		}
	}
	if errors.Is(err, model.ErrTaskConflict) {
		return nil, conflict(err.Error())
	}
	if err != nil {
		return nil, badRequest(err.Error())
	}
	if t == nil {
		return nil, notFound("Project task not found")
	}
	return response{"task": t}, nil
}
