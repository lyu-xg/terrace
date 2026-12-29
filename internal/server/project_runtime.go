package server

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

// Without confirmed this is a read-only preview. The client echoes the exact
// changed list to apply, and the store verifies it inside the write transaction.
func (s *Server) updateAllProjectsRuntime(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.authorizeProjectPolicyChange(r); err != nil {
		return nil, err
	}
	var body struct {
		Role       string                `json:"role"`
		Driver     string                `json:"driver"`
		Model      *string               `json:"model"`
		Effort     *string               `json:"effort"`
		SetDefault bool                  `json:"set_default"`
		Confirmed  []model.RuntimeTarget `json:"confirmed"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	runtime := model.ProjectRuntime{Role: body.Role, Driver: strings.TrimSpace(body.Driver)}
	if (runtime.Role != "coordinator" && runtime.Role != "worker") || runtime.Driver == "" || body.Model == nil || body.Effort == nil {
		return nil, badRequest("Select a role, driver, model and effort")
	}
	if s.cfg.IsDriverDisabled(runtime.Driver) {
		return nil, orchestrator.ErrDriverUnavailable
	}
	runtime.Model = strings.TrimSpace(*body.Model)
	runtime.Effort = strings.ToLower(strings.TrimSpace(*body.Effort))
	// The picker also offers the current saved model even when a CLI no
	// longer lists it. Allow copying such selections between existing projects.
	listed := s.cfg.HasCatalogModel(runtime.Driver, runtime.Model)
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	var projects []model.Project
	if !listed || body.Confirmed == nil {
		var err error
		projects, err = s.store.ListProjects()
		if err != nil {
			return nil, err
		}
	}
	known := listed
	if !listed && !body.SetDefault && s.cfg.IsDriverAvailable(runtime.Driver) {
		for _, p := range projects {
			if runtime.Role == "worker" && p.WorkerDriver == runtime.Driver && p.WorkerModel == runtime.Model ||
				runtime.Role == "coordinator" && p.CoordinatorDriver == runtime.Driver && p.CoordinatorModel == runtime.Model {
				known = true
				break
			}
		}
	}
	if known && !s.cfg.IsValidModelEffort(runtime.Driver, runtime.Model, runtime.Effort) {
		return nil, orchestrator.ErrInvalidEffort
	}
	changed := body.Confirmed
	skipped := []model.RuntimeTarget{}
	var result model.RuntimeUpdate
	if !known || body.Confirmed == nil {
		changed = runtime.Targets(projects)
		result.Unchanged = len(projects) - len(changed)
		if !known {
			skipped, changed = changed, []model.RuntimeTarget{}
		}
	} else {
		var err error
		result, err = s.orch.UpdateProjectRuntimeDefaults(runtime, body.Confirmed, body.SetDefault)
		if errors.Is(err, model.ErrRuntimeTargetsChanged) {
			return nil, conflict("Project list changed. Review the projects again.")
		}
		if err != nil {
			return nil, err
		}
	}
	res := response{"changed": changed, "unchanged": result.Unchanged, "skipped": skipped, "projects": result.Projects, "unavailable": !known, "saved_only": known && !listed}
	if body.Confirmed != nil {
		saved := known && body.SetDefault
		if saved {
			s.defaultWarnings.Delete(runtime.Role)
			res["default_runtime"] = runtime
		}
		slog.Info("Applied project runtime defaults", "role", runtime.Role, "changed", len(changed), "unchanged", result.Unchanged, "skipped", len(skipped), "set_default", saved)
	}
	return res, nil
}

// Each role falls back independently. Revalidate at read time because an
// installed CLI, its catalog or the available effort levels can change.
func (s *Server) projectDefaults(defaults config.CatalogDefaults, accepts func(string, string) bool) (config.CatalogDefaults, map[string]bool, error) {
	saved, err := s.store.ProjectRuntimeDefaults()
	if err != nil {
		return defaults, nil, err
	}
	unavailable := map[string]bool{"coordinator": false, "worker": false}
	for _, r := range saved {
		if !accepts(r.Driver, r.Model) || !s.cfg.IsValidModelEffort(r.Driver, r.Model, r.Effort) {
			unavailable[r.Role] = true
			if _, reported := s.defaultWarnings.LoadOrStore(r.Role, struct{}{}); !reported {
				slog.Warn("Saved runtime default is unavailable, using catalog defaults",
					"role", r.Role, "driver", r.Driver, "model", r.Model)
			}
			continue
		}
		switch r.Role {
		case "coordinator":
			defaults.CoordinatorDriver, defaults.CoordinatorModel, defaults.CoordinatorEffort = r.Driver, r.Model, r.Effort
		case "worker":
			defaults.WorkerDriver, defaults.WorkerModel, defaults.WorkerEffort = r.Driver, r.Model, r.Effort
		}
	}
	return defaults, unavailable, nil
}

func (s *Server) projectCatalog(refresh bool) (config.ModelCatalog, map[string]bool, error) {
	catalog := s.cfg.GetModelCatalog(refresh)
	defaults, unavailable, err := s.projectDefaults(catalog.Defaults, s.cfg.HasCatalogModel)
	// Only a full catalog check can confirm recovery. Creation may have a cold cache.
	for role, missing := range unavailable {
		if !missing {
			s.defaultWarnings.Delete(role)
		}
	}
	catalog.Defaults = defaults
	return catalog, unavailable, err
}
