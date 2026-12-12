package server

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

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
		Role      string                `json:"role"`
		Driver    string                `json:"driver"`
		Model     *string               `json:"model"`
		Effort    *string               `json:"effort"`
		Confirmed []model.RuntimeTarget `json:"confirmed"`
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
	known := false
	for _, driver := range s.cfg.GetModelCatalog(false).Drivers {
		if driver.ID != runtime.Driver || !driver.Available {
			continue
		}
		for _, option := range driver.Models {
			if option.MatchesID(runtime.Model) {
				known = true
				break
			}
		}
	}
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
		result, err = s.orch.UpdateProjectRuntimeDefaults(runtime, body.Confirmed)
		if errors.Is(err, model.ErrRuntimeTargetsChanged) {
			return nil, conflict("Project list changed. Review the projects again.")
		}
		if err != nil {
			return nil, err
		}
	}
	if body.Confirmed != nil {
		slog.Info("Applied project runtime defaults", "role", runtime.Role, "changed", len(changed), "unchanged", result.Unchanged, "skipped", len(skipped))
	}
	return response{"changed": changed, "unchanged": result.Unchanged, "skipped": skipped, "projects": result.Projects}, nil
}
