package orchestrator

import (
	"strings"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

// UpdateProjectSettings synchronizes the Coordinator with project settings
// while holding the same lock used to start and finalize turns.
func (o *Orchestrator) UpdateProjectSettings(id string, patch model.ProjectPatch) (*model.Project, error) {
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

	coord, err := o.store.GetCoordinatorThread(id)
	if err != nil {
		return nil, err
	}
	coordinatorID := ""
	var changes model.ThreadPatch
	if coord != nil {
		changes.Driver, changes.Model = patch.CoordinatorDriver, patch.CoordinatorModel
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
		if patch.CoordinatorEffort != nil && o.isValidEffort(coordTargetDriver, coordTargetModel, *patch.CoordinatorEffort) {
			changes.Effort = patch.CoordinatorEffort
		}
		if changes.Workdir != nil || (changes.Driver != nil && *changes.Driver != coord.Driver) {
			empty := ""
			zero := 0
			changes.RemoteSessionID = &empty
			changes.ContextTokens = &zero
			if changes.Driver != nil {
				window := config.EstimateContextWindow(*changes.Driver, coordTargetModel)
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
			coordinatorID = coord.ID
		}
	}
	project, updated, err := o.store.UpdateProjectWithCoordinator(id, patch, coordinatorID, changes)
	if err != nil || project == nil {
		return project, err
	}
	if updated != nil {
		o.publishThread(updated)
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
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, err := o.availableProjectLocked(projectID); err != nil {
		return nil, err
	}
	coordinator, err := o.store.GetCoordinatorThread(projectID)
	if err != nil {
		return nil, err
	}
	idleID := ""
	if coordinator != nil && coordinator.Status != "running" {
		state := o.threads[coordinator.ID]
		if state == nil || state.active == nil {
			idleID = coordinator.ID
		}
	}
	repo, err := o.store.UpdateProjectRepo(projectID, repoID, patch, idleID)
	if err != nil || repo == nil || !repo.IsDefault {
		return repo, err
	}
	project, err := o.store.GetProject(projectID)
	if err != nil {
		return nil, err
	}
	if idleID != "" && coordinator.Workdir != repo.Path {
		updated, err := o.store.GetThread(idleID)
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
	if patch.Status != nil && *patch.Status != "resolved" && thread.WorktreeCleaned {
		return nil, ErrWorktreeCleaned
	}
	if patch.Status != nil && thread.PendingRequest != nil &&
		(*patch.Status == "resolved" || (thread.PendingRequest.NeedsUserInput() && *patch.Status != "waiting_user")) {
		return nil, ErrOpenRequest
	}
	targetDriver := thread.Driver
	if patch.Driver != nil && *patch.Driver != "" {
		targetDriver = *patch.Driver
	}
	if patch.Driver != nil && *patch.Driver != thread.Driver {
		empty := ""
		zero := 0
		patch.RemoteSessionID = &empty
		patch.ContextTokens = &zero
		if patch.Model == nil && o.defaultModelForDriver != nil {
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
		if !o.isValidEffort(targetDriver, targetModel, normalized) {
			return nil, ErrInvalidEffort
		}
		patch.Effort = &normalized
	}
	if patch.Driver != nil && *patch.Driver != thread.Driver {
		empty := ""
		window := config.EstimateContextWindow(*patch.Driver, targetModel)
		patch.ContextWindow = &window
		if patch.Effort == nil && !o.isValidEffort(*patch.Driver, targetModel, thread.Effort) {
			patch.Effort = &empty
		}
	} else if patch.Model != nil && *patch.Model != thread.Model {
		if thread.ContextWindow > 0 {
			window := config.EstimateContextWindow(targetDriver, *patch.Model)
			patch.ContextWindow = &window
			if thread.ContextTokens > window {
				zero := 0
				patch.ContextTokens = &zero
			}
		}
		if patch.Effort == nil && !o.isValidEffort(targetDriver, *patch.Model, thread.Effort) {
			empty := ""
			patch.Effort = &empty
		}
	}
	updated, err := o.store.UpdateThread(id, patch)
	if err == nil && updated != nil {
		o.publishThread(updated)
	}
	return updated, err
}
