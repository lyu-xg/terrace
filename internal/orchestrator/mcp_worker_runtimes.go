package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

func driverReadOnlyHardness(driver string) string {
	switch driver {
	case "codex", "pi", "claude":
		return "strict"
	case "agy":
		return "plan_only"
	default:
		return "unknown"
	}
}

// Inventory must not populate a cold cache by probing driver binaries.
func (o *Orchestrator) listWorkerRuntimes(ctx context.Context, project *model.Project, args map[string]any) (map[string]any, error) {
	filter, ok := args["driver"].(string)
	if _, supplied := args["driver"]; supplied && !ok {
		return nil, errors.New("driver must be a string")
	}
	all, ok := args["include_unavailable"].(bool)
	if _, supplied := args["include_unavailable"]; supplied && !ok {
		return nil, errors.New("include_unavailable must be a boolean")
	}
	repos, err := o.store.ListProjectRepos(project.ID)
	if err != nil {
		return nil, err
	}
	drivers := []config.DriverOption{}
	if o.cachedDrivers != nil {
		for _, d := range o.cachedDrivers() {
			if (filter == "" || d.ID == filter) && (all || d.Available) {
				d.ReadOnlySandbox = driverReadOnlyHardness(d.ID)
				drivers = append(drivers, d)
			}
		}
	}
	result := map[string]any{
		"drivers": drivers, "repos": repos,
		"project_defaults": map[string]any{
			"worker_driver": project.WorkerDriver, "worker_model": project.WorkerModel,
			"worker_effort": project.WorkerEffort, "worker_fallback_enabled": project.WorkerFallback.Enabled,
			"check_cmd_configured": strings.TrimSpace(project.CheckCmd) != "",
		},
	}
	if snapshots := o.limits.snapshots(ctx); snapshots != nil {
		quota := []usage.Quota{}
		for _, q := range snapshots {
			if slices.ContainsFunc(drivers, func(d config.DriverOption) bool { return d.ID == q.Driver }) {
				quota = append(quota, q)
			}
		}
		result["quota"] = quota
	}
	return result, nil
}
