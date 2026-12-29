package orchestrator

import (
	"context"
	"errors"
	"fmt"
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
			if !o.driverDisabled(d.ID) && (filter == "" || d.ID == filter) && (all || d.Available) {
				d.ReadOnlySandbox = driverReadOnlyHardness(d.ID)
				drivers = append(drivers, d)
			}
		}
	}
	bridges := []map[string]any{}
	if o.bridgeDB != nil {
		list, err := o.bridgeDB.ListBridges()
		if err != nil {
			return nil, err
		}
		for i := range list {
			b := &list[i]
			if b.Status == "revoked" || !allowedProject(b, project.ID) {
				continue
			}
			caps := []model.BridgeDriverCapability{}
			for _, d := range b.Capabilities.Drivers {
				if !o.driverDisabled(d.Name) && (filter == "" || filter == d.Name) {
					caps = append(caps, d)
				}
			}
			bridges = append(bridges, map[string]any{"id": b.ID, "name": b.Name, "status": b.Status, "mode": b.Mode, "supports_local_workspace": b.Capabilities.SupportsLocalWorkspace, "drivers": caps})
		}
	}
	driver, name, effort := project.WorkerDriver, project.WorkerModel, project.WorkerEffort
	if o.driverDisabled(driver) {
		driver, name, effort = "", "", ""
	}
	result := map[string]any{
		"bridges": bridges,
		"drivers": drivers, "repos": repos,
		"project_defaults": map[string]any{
			"default_bridge_id": project.DefaultBridgeID, "worker_driver": driver, "worker_model": name,
			"worker_effort": effort, "worker_fallback_enabled": project.WorkerFallback.Enabled,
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

func (o *Orchestrator) workerBridge(p *model.Project, selector string) (string, error) {
	switch selector {
	case "":
		return p.DefaultBridgeID, nil
	case "local":
		return "", nil
	}
	if o.bridgeDB == nil {
		return "", ErrBridgeRuntime
	}
	list, err := o.bridgeDB.ListBridges()
	if err != nil {
		return "", err
	}
	var matches []string
	for i := range list {
		b := &list[i]
		if b.Status == "revoked" || !allowedProject(b, p.ID) {
			continue
		}
		if selector == b.ID {
			return b.ID, nil
		}
		if selector == b.Name {
			matches = append(matches, b.ID)
		}
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("%w: ambiguous bridge name, specify a bridge ID", ErrBridgeRuntime)
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("%w: bridge unavailable, see list_worker_runtimes", ErrBridgeRuntime)
	}
	return matches[0], nil
}

// The stdio schema is built before the Coordinator chooses a host. Keep
// remote drivers selectable even when the local binary is missing.
func (o *Orchestrator) workerDriverChoices(projectID string) []string {
	choices := o.availableDrivers()
	if o.bridgeDB != nil {
		list, _ := o.bridgeDB.ListBridges()
		for _, b := range list {
			if b.Status == "revoked" || !allowedProject(&b, projectID) {
				continue
			}
			for _, d := range b.Capabilities.Drivers {
				if d.LoggedIn && !o.driverDisabled(d.Name) && !slices.Contains(choices, d.Name) {
					choices = append(choices, d.Name)
				}
			}
		}
	}
	return choices
}
