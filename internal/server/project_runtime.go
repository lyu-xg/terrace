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
	runtime.Model = strings.TrimSpace(*body.Model)
	runtime.Effort = strings.ToLower(strings.TrimSpace(*body.Effort))
	// All projects share one catalog. Unknown models can otherwise inherit the
	// driver's effort list, so check membership even for the default effort.
	known := s.cfg.HasCatalogModel(runtime.Driver, runtime.Model)
	if known && !s.cfg.IsValidModelEffort(runtime.Driver, runtime.Model, runtime.Effort) {
		return nil, orchestrator.ErrInvalidEffort
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	changed := body.Confirmed
	skipped := []model.RuntimeTarget{}
	var result model.RuntimeUpdate
	if !known || body.Confirmed == nil {
		projects, err := s.store.ListProjects()
		if err != nil {
			return nil, err
		}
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
	res := response{"changed": changed, "unchanged": result.Unchanged, "skipped": skipped, "projects": result.Projects, "unavailable": !known}
	if body.Confirmed != nil {
		saved := known && body.SetDefault
		if saved {
			res["default_runtime"] = runtime
		}
		slog.Info("Applied project runtime defaults", "role", runtime.Role, "changed", len(changed), "unchanged", result.Unchanged, "skipped", len(skipped), "set_default", saved)
	}
	return res, nil
}

// Each role falls back independently. Revalidate at read time because an
// installed CLI, its catalog or the available effort levels can change.
func (s *Server) projectDefaults(defaults config.CatalogDefaults) (config.CatalogDefaults, error) {
	saved, err := s.store.ProjectRuntimeDefaults()
	if err != nil {
		return defaults, err
	}
	for _, r := range saved {
		if !s.cfg.HasCatalogModel(r.Driver, r.Model) || !s.cfg.IsValidModelEffort(r.Driver, r.Model, r.Effort) {
			continue
		}
		switch r.Role {
		case "coordinator":
			defaults.CoordinatorDriver, defaults.CoordinatorModel, defaults.CoordinatorEffort = r.Driver, r.Model, r.Effort
		case "worker":
			defaults.WorkerDriver, defaults.WorkerModel, defaults.WorkerEffort = r.Driver, r.Model, r.Effort
		}
	}
	return defaults, nil
}

func (s *Server) projectCatalog(refresh bool) (config.ModelCatalog, error) {
	catalog := s.cfg.GetModelCatalog(refresh)
	defaults, err := s.projectDefaults(catalog.Defaults)
	catalog.Defaults = defaults
	return catalog, err
}
