package orchestrator

import (
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

// UpdateProjectSettings synchronizes the Coordinator with project settings
// while holding the same lock used to start and finalize turns.
func (o *Orchestrator) UpdateProjectSettings(id string, patch model.ProjectPatch) (*model.Project, error) {
	o.tasks.policy.Lock()
	defer o.tasks.policy.Unlock()
	if patch.CoordinatorRunningMode != nil && !model.ValidCoordinatorRunningMode(*patch.CoordinatorRunningMode) {
		return nil, ErrInvalidMode
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	existing, err := o.availableProjectLocked(id)
	if err != nil {
		return nil, err
	}
	targetCoordDriver := existing.CoordinatorDriver
	if patch.CoordinatorDriver != nil {
		targetCoordDriver = *patch.CoordinatorDriver
	}
	targetCoordModel := existing.CoordinatorModel
	if patch.CoordinatorModel != nil {
		targetCoordModel = *patch.CoordinatorModel
	}
	if (patch.CoordinatorDriver != nil || patch.CoordinatorModel != nil || patch.CoordinatorEffort != nil) && o.driverDisabled(targetCoordDriver) {
		return nil, ErrDriverUnavailable
	}
	if patch.CoordinatorEffort != nil {
		normalized := strings.ToLower(strings.TrimSpace(*patch.CoordinatorEffort))
		if !o.isValidEffort(targetCoordDriver, targetCoordModel, normalized) {
			return nil, ErrInvalidEffort
		}
		patch.CoordinatorEffort = &normalized
	} else if ((patch.CoordinatorDriver != nil && *patch.CoordinatorDriver != existing.CoordinatorDriver) ||
		(patch.CoordinatorModel != nil && *patch.CoordinatorModel != existing.CoordinatorModel)) &&
		!o.isValidEffort(targetCoordDriver, targetCoordModel, existing.CoordinatorEffort) {
		empty := ""
		patch.CoordinatorEffort = &empty
	}

	targetWorkerDriver := existing.WorkerDriver
	if patch.WorkerDriver != nil {
		targetWorkerDriver = *patch.WorkerDriver
	}
	targetWorkerModel := existing.WorkerModel
	if patch.WorkerModel != nil {
		targetWorkerModel = *patch.WorkerModel
	}
	if (patch.WorkerDriver != nil || patch.WorkerModel != nil || patch.WorkerEffort != nil) && o.driverDisabled(targetWorkerDriver) {
		return nil, ErrDriverUnavailable
	}
	if patch.WorkerEffort != nil {
		normalized := strings.ToLower(strings.TrimSpace(*patch.WorkerEffort))
		if !o.isValidEffort(targetWorkerDriver, targetWorkerModel, normalized) {
			return nil, ErrInvalidEffort
		}
		patch.WorkerEffort = &normalized
	} else if ((patch.WorkerDriver != nil && *patch.WorkerDriver != existing.WorkerDriver) ||
		(patch.WorkerModel != nil && *patch.WorkerModel != existing.WorkerModel)) &&
		!o.isValidEffort(targetWorkerDriver, targetWorkerModel, existing.WorkerEffort) {
		empty := ""
		patch.WorkerEffort = &empty
	}

	coords, err := o.store.ListCoordinatorThreads(id)
	if err != nil {
		return nil, err
	}
	patches := make(map[string]model.ThreadPatch)
	for _, coord := range coords {
		var changes model.ThreadPatch
		if coord.IsDefault || (coord.Driver == existing.CoordinatorDriver && coord.Model == existing.CoordinatorModel && coord.Effort == existing.CoordinatorEffort) {
			changes.Driver, changes.Model, changes.Effort = patch.CoordinatorDriver, patch.CoordinatorModel, patch.CoordinatorEffort
		}
		active := o.threads[coord.ID] != nil && o.threads[coord.ID].active != nil
		if patch.WorkspacePath != nil && coord.Status != "running" && !active && coord.Workdir != *patch.WorkspacePath {
			changes.Workdir = patch.WorkspacePath
		}
		coordTargetDriver := coord.Driver
		if changes.Driver != nil {
			coordTargetDriver = *changes.Driver
		}
		coordTargetModel := coord.Model
		if changes.Model != nil {
			coordTargetModel = *changes.Model
		}
		if changes.Effort != nil && !o.isValidEffort(coordTargetDriver, coordTargetModel, *changes.Effort) {
			changes.Effort = nil
		}
		if changes.Workdir != nil || (changes.Driver != nil && *changes.Driver != coord.Driver) {
			empty := ""
			zero := 0
			changes.RemoteSessionID = &empty
			changes.ContextTokens = &zero
			if changes.Driver != nil {
				window := o.estimateContextWindow(*changes.Driver, coordTargetModel)
				changes.ContextWindow = &window
			}
		}
		if changes.Effort == nil &&
			((changes.Driver != nil && *changes.Driver != coord.Driver) || (changes.Model != nil && *changes.Model != coord.Model)) &&
			!o.isValidEffort(coordTargetDriver, coordTargetModel, coord.Effort) {
			empty := ""
			changes.Effort = &empty
		}
		if changes.Driver != nil || changes.Model != nil || changes.Effort != nil || changes.Workdir != nil {
			patches[coord.ID] = changes
		}
	}
	project, updated, err := o.store.UpdateProjectWithCoordinators(id, patch, patches)
	if err != nil || project == nil {
		return project, err
	}
	for i := range updated {
		o.publishThreadWithRunningStateLocked(&updated[i])
	}
	o.bus.Publish("project.updated", map[string]any{"project": *project})
	return project, nil
}

// UpdateAllProjectsApprovalMode updates every project's approval mode and
// broadcasts the updated projects so open clients stay synchronized.
func (o *Orchestrator) UpdateAllProjectsApprovalMode(mode string) ([]model.Project, error) {
	if !model.ValidApprovalMode(mode) {
		return nil, ErrInvalidMode
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil, ErrClosed
	}
	projects, err := o.store.UpdateAllProjectsApprovalMode(mode)
	if err != nil {
		return nil, err
	}
	o.bus.Publish("projects.updated", map[string]any{
		"projects":      projects,
		"approval_mode": mode,
	})
	return projects, nil
}

// UpdateProjectRepository keeps a change of default serialized with Coordinator turns.
func (o *Orchestrator) UpdateProjectRepository(projectID, repoID string, patch model.ProjectRepoPatch) (*model.ProjectRepo, error) {
	o.tasks.policy.Lock()
	defer o.tasks.policy.Unlock()
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, err := o.availableProjectLocked(projectID); err != nil {
		return nil, err
	}
	coordinators, err := o.store.ListCoordinatorThreads(projectID)
	if err != nil {
		return nil, err
	}
	idle := slices.DeleteFunc(coordinators, func(coordinator model.Thread) bool {
		state := o.threads[coordinator.ID]
		return coordinator.Status == "running" || state != nil && state.active != nil
	})
	idleIDs := make([]string, len(idle))
	for i := range idle {
		idleIDs[i] = idle[i].ID
	}
	repo, err := o.store.UpdateProjectRepo(projectID, repoID, patch, idleIDs)
	if err != nil || repo == nil || !repo.IsDefault {
		return repo, err
	}
	project, err := o.store.GetProject(projectID)
	if err != nil {
		return nil, err
	}
	for _, thread := range idle {
		if thread.Workdir == repo.Path {
			continue
		}
		updated, err := o.store.GetThread(thread.ID)
		if err != nil {
			return nil, err
		}
		if updated != nil {
			o.publishThread(updated)
		}
	}
	if project != nil {
		o.bus.Publish("project.updated", map[string]any{"project": *project})
	}
	return repo, nil
}

// MarkThreadRead serializes the persisted watermark and its event with turn updates.
func (o *Orchestrator) MarkThreadRead(id string, messageID *string, force bool) (*model.Thread, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	thread, err := o.store.MarkThreadRead(id, messageID, force)
	if err == nil && thread != nil {
		o.PublishThreadRead(thread)
	}
	return thread, err
}

// PatchThreadSettings applies browser edits with the active turn's session updates.
func (o *Orchestrator) PatchThreadSettings(id string, patch model.ThreadPatch) (*model.Thread, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	thread, err := o.requireThreadLocked(id)
	if err != nil {
		return nil, err
	}
	if thread.Role == "coordinator" && patch.Status != nil && *patch.Status == "resolved" {
		if state := o.threads[id]; state != nil && (state.active != nil || state.settling != nil) {
			return nil, model.ErrCoordinatorInUse
		}
		if err := o.checkCoordinatorLifecycleLocked(thread); err != nil {
			return nil, err
		}
	}
	if patch.Status != nil && *patch.Status != "resolved" && thread.WorktreeCleaned {
		return nil, ErrWorktreeCleaned
	}
	if patch.Status != nil && thread.PendingRequest != nil &&
		(*patch.Status == "resolved" || (thread.PendingRequest.NeedsUserInput() && *patch.Status != "waiting_user")) {
		return nil, ErrOpenRequest
	}
	remote, err := o.ThreadBridge(id)
	if err != nil {
		return nil, err
	}
	targetDriver := thread.Driver
	if patch.Driver != nil && *patch.Driver != "" {
		targetDriver = *patch.Driver
	}
	if (patch.Driver != nil || patch.Model != nil || patch.Effort != nil) && o.driverDisabled(targetDriver) {
		return nil, ErrDriverUnavailable
	}
	if patch.Driver != nil && *patch.Driver != thread.Driver {
		empty := ""
		zero := 0
		patch.RemoteSessionID = &empty
		patch.ContextTokens = &zero
		if patch.Model == nil && remote != nil {
			empty := ""
			patch.Model = &empty
		} else if patch.Model == nil && o.defaultModelForDriver != nil {
			selected := o.defaultModelForDriver(*patch.Driver)
			patch.Model = &selected
		}
	}
	targetModel := thread.Model
	if patch.Model != nil {
		targetModel = *patch.Model
	}
	if patch.Effort != nil {
		normalized := strings.ToLower(strings.TrimSpace(*patch.Effort))
		if !o.validThreadEffort(thread.ID, targetDriver, targetModel, normalized) {
			return nil, ErrInvalidEffort
		}
		patch.Effort = &normalized
	}
	if patch.Driver != nil && *patch.Driver != thread.Driver {
		empty := ""
		window := o.estimateContextWindow(*patch.Driver, targetModel)
		patch.ContextWindow = &window
		if patch.Effort == nil && !o.validThreadEffort(thread.ID, *patch.Driver, targetModel, thread.Effort) {
			patch.Effort = &empty
		}
	} else if patch.Model != nil && *patch.Model != thread.Model {
		if thread.ContextWindow > 0 {
			window := o.estimateContextWindow(targetDriver, *patch.Model)
			patch.ContextWindow = &window
			if thread.ContextTokens > window {
				zero := 0
				patch.ContextTokens = &zero
			}
		}
		if patch.Effort == nil && !o.validThreadEffort(thread.ID, targetDriver, *patch.Model, thread.Effort) {
			empty := ""
			patch.Effort = &empty
		}
	}
	if remote != nil && (patch.Driver != nil || patch.Model != nil || patch.Effort != nil) {
		effort := thread.Effort
		if patch.Effort != nil {
			effort = *patch.Effort
		}
		if !o.bridgeCapabilities(remote).Supports(targetDriver, targetModel, effort) {
			return nil, ErrBridgeRuntime
		}
	}
	updated, err := o.store.UpdateThread(id, patch)
	if err == nil && updated != nil {
		o.publishThreadWithRunningStateLocked(updated)
	}
	return updated, err
}

// CreateCoordinator takes the same settings snapshot used by project updates.
func (o *Orchestrator) CreateCoordinator(projectID, title string) (*model.Thread, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	project, err := o.availableProjectLocked(projectID)
	if err != nil {
		return nil, err
	}
	if o.driverDisabled(project.CoordinatorDriver) {
		return nil, ErrDriverUnavailable
	}
	thread, err := o.store.CreateThread(model.Thread{Role: "coordinator", Title: title, ProjectID: project.ID,
		WorkspaceMode: "shared", Workdir: project.WorkspacePath, Driver: project.CoordinatorDriver,
		Model: project.CoordinatorModel, Effort: project.CoordinatorEffort})
	if err == nil {
		o.bus.Publish("thread.created", map[string]any{"project_id": project.ID, "thread": *thread})
	}
	return thread, err
}

func (o *Orchestrator) UpdateProjectRuntimeDefaults(runtime model.ProjectRuntime, confirmed []model.RuntimeTarget, setDefault bool) (model.RuntimeUpdate, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return model.RuntimeUpdate{}, ErrClosed
	}
	if o.driverDisabled(runtime.Driver) {
		return model.RuntimeUpdate{}, ErrDriverUnavailable
	}
	for _, target := range confirmed {
		if o.deletingProjects[target.ID] {
			return model.RuntimeUpdate{}, model.ErrRuntimeTargetsChanged
		}
	}
	result, err := o.store.UpdateProjectRuntimeDefaults(runtime, confirmed, setDefault)
	if err != nil {
		return model.RuntimeUpdate{}, err
	}
	if len(result.Projects) > 0 || setDefault {
		data := map[string]any{"projects": result.Projects, "runtime_role": runtime.Role}
		if setDefault {
			data["default_runtime"] = runtime
		}
		o.bus.Publish("projects.updated", data)
	}
	return result, nil
}
