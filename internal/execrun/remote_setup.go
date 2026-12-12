package execrun

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func ensureRemoteProject(
	ctx context.Context,
	client *remoteClient,
	ep serverEndpoint,
	opts Options,
	approvalMode string,
	targetingCoordinator bool,
	loadCatalog func() (config.ModelCatalog, error),
	makeSetup func(config.ModelCatalog, string) projectSetup,
) (*model.Project, error) {
	projectKey := strings.TrimSpace(opts.ProjectKey)
	projects, err := client.listProjects(ctx)
	if err != nil {
		return nil, err
	}
	var existing *model.Project
	for i := range projects {
		if projects[i].ID == projectKey {
			existing = &projects[i]
			break
		}
	}
	if existing == nil {
		for i := range projects {
			if projects[i].Name == projectKey {
				existing = &projects[i]
				break
			}
		}
	}

	if existing == nil {
		cwd, err := resolveRemoteCwd(opts.Cwd, ep.isUnix, opts.ExplicitCwd)
		if err != nil {
			return nil, err
		}
		catalog, err := loadCatalog()
		if err != nil {
			return nil, err
		}
		setup := makeSetup(catalog, cwd)
		coordDriver, coordModel, err := resolveDriverAndModel(setup.driver, setup.modelName, true, setup)
		if err != nil {
			return nil, err
		}
		if targetingCoordinator && setup.effort != "" && !catalog.IsValidModelEffort(coordDriver, coordModel, setup.effort) {
			return nil, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
				setup.effort, coordDriver, formatEfforts(catalog.SupportedModelEfforts(coordDriver, coordModel)))
		}
		workerDriver := setup.workerDriver
		workerModel := setup.workerModel
		if workerDriver == "" && workerModel != "" {
			workerDriver = inferOrMatchDriver(workerModel, setup)
		}
		if workerDriver == "" {
			workerDriver = coordDriver
		}
		if !setup.isAvailable(workerDriver) {
			return nil, fmt.Errorf("worker agent driver is unavailable: %s", workerDriver)
		}
		if workerModel == "" {
			if workerDriver == coordDriver && setup.explicitModel {
				workerModel = coordModel
			} else {
				defaults := catalog.Defaults
				if workerDriver == defaults.WorkerDriver && defaults.WorkerModel != "" {
					workerModel = defaults.WorkerModel
				} else {
					workerModel = setup.defaultModel(workerDriver)
				}
				if workerModel == "" && workerDriver == coordDriver {
					workerModel = coordModel
				}
			}
		}

		body := map[string]any{
			"name":               projectKey,
			"workspace_path":     cwd,
			"coordinator_driver": coordDriver,
			"coordinator_model":  coordModel,
			"worker_driver":      workerDriver,
			"worker_model":       workerModel,
			"reuse_existing":     true,
		}
		if setup.systemPrompt != "" {
			body["custom_instructions"] = setup.systemPrompt
		}
		var createResp struct {
			Project model.Project `json:"project"`
			Reused  bool          `json:"reused"`
		}
		if err := client.doJSON(ctx, http.MethodPost, "/api/projects", body, &createResp); err != nil {
			return nil, fmt.Errorf("create remote project %q: %w", projectKey, err)
		}
		proj := createResp.Project
		if !createResp.Reused {
			if approvalMode != "" && approvalMode != proj.ApprovalMode {
				var patchResp struct {
					Project model.Project `json:"project"`
				}
				if err := client.doJSON(ctx, http.MethodPatch, "/api/projects/"+url.PathEscape(proj.ID),
					map[string]any{"approval_mode": approvalMode}, &patchResp); err != nil {
					return nil, fmt.Errorf("set remote project approval mode: %w", err)
				}
				proj = patchResp.Project
			}
			return &proj, nil
		}
		// Another concurrent caller created the project first; fall through to apply any
		// explicit project-level flags that differ from the existing project.
		existing = &proj
	}

	patch := map[string]any{}
	if opts.ExplicitCwd {
		cwd, err := resolveRemoteCwd(opts.Cwd, ep.isUnix, true)
		if err != nil {
			return nil, err
		}
		if cwd != existing.WorkspacePath {
			patch["workspace_path"] = cwd
		}
	}
	if opts.ExplicitSystemPrompt && opts.SystemPrompt != existing.CustomInstructions {
		patch["custom_instructions"] = opts.SystemPrompt
	}
	if opts.ExplicitApprovalMode && approvalMode != "" && approvalMode != existing.ApprovalMode {
		patch["approval_mode"] = approvalMode
	}

	needsRuntimePatch := (targetingCoordinator && (opts.ExplicitDriver || opts.ExplicitModel)) ||
		opts.ExplicitWorkerDriver || opts.ExplicitWorkerModel
	if needsRuntimePatch {
		catalog, err := loadCatalog()
		if err != nil {
			return nil, err
		}
		setup := makeSetup(catalog, existing.WorkspacePath)
		targetCoordDriver := existing.CoordinatorDriver
		if targetingCoordinator && (setup.explicitDriver || setup.explicitModel) {
			reqDriver := setup.driver
			if !setup.explicitDriver && setup.explicitModel {
				if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
					reqDriver = inferred
				} else {
					reqDriver = existing.CoordinatorDriver
				}
			}
			reqModel := setup.modelName
			if !setup.explicitModel && setup.explicitDriver && reqDriver == existing.CoordinatorDriver {
				reqModel = existing.CoordinatorModel
			}
			d, m, err := resolveDriverAndModel(reqDriver, reqModel, true, setup)
			if err != nil {
				return nil, err
			}
			targetCoordDriver = d
			if d != existing.CoordinatorDriver {
				patch["coordinator_driver"] = d
			}
			if m != existing.CoordinatorModel {
				patch["coordinator_model"] = m
			}
		}
		if setup.explicitWorkerDriver || setup.explicitWorkerModel {
			reqWDriver := setup.workerDriver
			if !setup.explicitWorkerDriver && setup.explicitWorkerModel {
				if inferred := inferOrMatchDriver(setup.workerModel, setup); inferred != "" {
					reqWDriver = inferred
				} else {
					reqWDriver = existing.WorkerDriver
				}
			}
			if reqWDriver == "" {
				reqWDriver = targetCoordDriver
			}
			reqWModel := setup.workerModel
			if !setup.explicitWorkerModel && reqWDriver == existing.WorkerDriver {
				reqWModel = existing.WorkerModel
			}
			wd, wm, err := resolveDriverAndModel(reqWDriver, reqWModel, false, setup)
			if err != nil {
				return nil, err
			}
			if wd != existing.WorkerDriver {
				patch["worker_driver"] = wd
			}
			if wm != existing.WorkerModel {
				patch["worker_model"] = wm
			}
		}
	}

	if len(patch) == 0 {
		return existing, nil
	}
	var patchResp struct {
		Project model.Project `json:"project"`
	}
	if err := client.doJSON(ctx, http.MethodPatch, "/api/projects/"+url.PathEscape(existing.ID), patch, &patchResp); err != nil {
		return nil, fmt.Errorf("update remote project %q: %w", existing.ID, err)
	}
	return &patchResp.Project, nil
}

func ensureRemoteThread(
	ctx context.Context,
	client *remoteClient,
	proj *model.Project,
	threadKey, workspaceMode string,
	opts Options,
	loadCatalog func() (config.ModelCatalog, error),
	makeSetup func(config.ModelCatalog, string) projectSetup,
) (*model.Thread, *remoteProjectDetailResponse, string, string, string, bool, error) {
	detail, err := client.getProjectSummary(ctx, proj.ID)
	if err != nil {
		return nil, nil, "", "", "", false, fmt.Errorf("read remote project %q: %w", proj.ID, err)
	}

	flagEffort := strings.ToLower(strings.TrimSpace(opts.Effort))
	hasExplicitEffort := opts.ExplicitEffort || flagEffort != ""
	var turnDriver, turnModel, turnEffort string
	var turnEffortSet bool

	var target *model.Thread
	if threadKey == "" {
		target = model.IndexCoordinators(detail.Threads)[""]
		if target == nil {
			return nil, nil, "", "", "", false, fmt.Errorf("remote project %q has no default coordinator thread", proj.ID)
		}
	} else {
		target = matchThreadByKey(detail.Threads, threadKey)
		if target == nil {
			wsMode := workspaceMode
			if wsMode == "" {
				wsMode = "shared"
			}
			createDriver := proj.WorkerDriver
			createModel := proj.WorkerModel
			hasCustomRuntime := false
			var remoteCatalog config.ModelCatalog
			var catalogLoaded bool
			if opts.ExplicitDriver || opts.ExplicitModel || hasExplicitEffort {
				var err error
				remoteCatalog, err = loadCatalog()
				if err != nil {
					return nil, nil, "", "", "", false, err
				}
				catalogLoaded = true
			}
			if opts.ExplicitDriver || opts.ExplicitModel {
				setup := makeSetup(remoteCatalog, proj.WorkspacePath)
				reqDriver := setup.driver
				if !setup.explicitDriver && setup.explicitModel {
					if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
						reqDriver = inferred
					} else {
						reqDriver = proj.WorkerDriver
					}
				}
				reqModel := setup.modelName
				if !setup.explicitModel && setup.explicitDriver && reqDriver == proj.WorkerDriver {
					reqModel = proj.WorkerModel
				}
				d, m, err := resolveDriverAndModel(reqDriver, reqModel, false, setup)
				if err != nil {
					return nil, nil, "", "", "", false, err
				}
				createDriver, createModel, hasCustomRuntime = d, m, true
				turnDriver, turnModel = d, m
			}
			// Validate --effort against the remote server's catalog BEFORE creating the thread so invalid effort never leaves orphan threads/worktrees.
			if hasExplicitEffort && catalogLoaded && !remoteCatalog.IsValidModelEffort(createDriver, createModel, flagEffort) {
				return nil, nil, "", "", "", false, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
					opts.Effort, createDriver, formatEfforts(remoteCatalog.SupportedModelEfforts(createDriver, createModel)))
			}

			autoStart := false
			body := map[string]any{
				"title":          threadKey,
				"workspace_mode": wsMode,
				"auto_start":     autoStart,
				"reuse_existing": true,
			}
			if hasCustomRuntime {
				body["driver"] = createDriver
				body["model"] = createModel
			}
			var createResp struct {
				Thread model.Thread `json:"thread"`
				Reused bool         `json:"reused"`
			}
			if err := client.doJSON(ctx, http.MethodPost, "/api/projects/"+url.PathEscape(proj.ID)+"/threads", body, &createResp); err != nil {
				return nil, nil, "", "", "", false, fmt.Errorf("create remote thread %q: %w", threadKey, err)
			}
			created := createResp.Thread
			target = &created
		}
	}

	// Resolve explicit driver/model overrides for the turn (including when --thread selects the
	// Coordinator ID directly). Pass them atomically on POST /messages.
	targetDriver := target.Driver
	targetModel := target.Model
	var remoteCatalog config.ModelCatalog
	if opts.ExplicitDriver || opts.ExplicitModel || hasExplicitEffort {
		var err error
		remoteCatalog, err = loadCatalog()
		if err != nil {
			return nil, nil, "", "", "", false, err
		}
	}
	if opts.ExplicitDriver || opts.ExplicitModel {
		setup := makeSetup(remoteCatalog, proj.WorkspacePath)
		reqDriver := setup.driver
		if !setup.explicitDriver && setup.explicitModel {
			if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
				reqDriver = inferred
			} else {
				reqDriver = target.Driver
			}
		}
		reqModel := setup.modelName
		if !setup.explicitModel && setup.explicitDriver && reqDriver == target.Driver {
			reqModel = target.Model
		}
		d, m, err := resolveDriverAndModel(reqDriver, reqModel, target.Role == "coordinator", setup)
		if err != nil {
			return nil, nil, "", "", "", false, err
		}
		targetDriver = d
		targetModel = m
		turnDriver, turnModel = d, m
	}

	if hasExplicitEffort {
		if !remoteCatalog.IsValidModelEffort(targetDriver, targetModel, flagEffort) {
			return nil, nil, "", "", "", false, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
				opts.Effort, targetDriver, formatEfforts(remoteCatalog.SupportedModelEfforts(targetDriver, targetModel)))
		}
		if opts.ExplicitDriver || opts.ExplicitModel {
			// Model/driver override is applied atomically on POST /messages, so carry effort
			// on the same request instead of PATCHing effort against the thread's previous model.
			turnEffort, turnEffortSet = flagEffort, true
		} else if flagEffort != target.Effort {
			var patchResp struct {
				Thread model.Thread `json:"thread"`
			}
			if err := client.doJSON(ctx, http.MethodPatch, "/api/threads/"+url.PathEscape(target.ID), map[string]any{"effort": flagEffort}, &patchResp); err != nil {
				return nil, nil, "", "", "", false, fmt.Errorf("update remote thread %q: %w", target.ID, err)
			}
			updated := patchResp.Thread
			target = &updated
		}
	}

	return target, detail, turnDriver, turnModel, turnEffort, turnEffortSet, nil
}

func resolveRemoteCwd(raw string, isUnix, explicit bool) (string, error) {
	cwd := strings.TrimSpace(raw)
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("determine working directory: %w", err)
		}
	}
	// When targeting a remote HTTP(S) server with an explicit --cwd, pass the remote path
	// through without requiring it to exist on the client's local filesystem.
	if !isUnix && explicit {
		return cwd, nil
	}
	cwd, err := resolvePath(cwd)
	if err != nil {
		return "", fmt.Errorf("resolve --cwd: %w", err)
	}
	if info, err := os.Stat(cwd); err != nil {
		return "", fmt.Errorf("inspect --cwd %q: %w", cwd, err)
	} else if !info.IsDir() {
		return "", fmt.Errorf("--cwd %q is not a directory", cwd)
	}
	return cwd, nil
}
