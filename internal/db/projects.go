package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const projectColumns = `id, name, description, workspace_path, extra_dirs_json, custom_instructions,
    coordinator_driver, coordinator_model, worker_driver, worker_model, created_at, updated_at, sort_order,
    worktree_copy_paths_json, worktree_setup_cmd, pinned, check_cmd, worker_playbook, approval_mode, theme_color,
    coordinator_running_mode, coordinator_effort, worker_effort, coordinator_fallback, worker_fallback, allow_pipeline_checks,allow_cooperative_readonly_review,allow_repository_pipelines,exec_policy_json`

func scanProject(s scanner) (model.Project, error) {
	var p model.Project
	var extraDirs, worktreeCopyPaths, coordFallback, workerFallback, execPolicy string
	fields := []any{&p.ID, &p.Name, &p.Description, &p.WorkspacePath, &extraDirs, &p.CustomInstructions,
		&p.CoordinatorDriver, &p.CoordinatorModel, &p.WorkerDriver, &p.WorkerModel, &p.CreatedAt, &p.UpdatedAt, &p.SortOrder,
		&worktreeCopyPaths, &p.WorktreeSetupCmd, &p.Pinned, &p.CheckCmd, &p.WorkerPlaybook, &p.ApprovalMode, &p.ThemeColor,
		&p.CoordinatorRunningMode, &p.CoordinatorEffort, &p.WorkerEffort, &coordFallback, &workerFallback, &p.AllowPipelineChecks, &p.AllowCooperativeReadonlyReview, &p.AllowRepositoryPipelines, &execPolicy, &p.DefaultBridgeID, &p.WorkerCount, &p.RunningCount, &p.UnreadCount, &p.NeedsInputCount}
	if err := s.Scan(fields...); err != nil {
		return p, err
	}
	if err := decodeJSON(coordFallback, &p.CoordinatorFallback, model.FallbackPolicy{}); err != nil {
		return p, err
	}
	if err := decodeJSON(workerFallback, &p.WorkerFallback, model.FallbackPolicy{}); err != nil {
		return p, err
	}
	if !model.ValidCoordinatorRunningMode(p.CoordinatorRunningMode) {
		p.CoordinatorRunningMode = model.CoordinatorRunningModeSteer
	}
	if err := decodeJSON(extraDirs, &p.ExtraDirs, []string{}); err != nil {
		return p, err
	}
	var err error
	p.ExecPolicy, err = decodeExecPolicy(execPolicy)
	if err != nil {
		return p, err
	}
	err = decodeJSON(worktreeCopyPaths, &p.WorktreeCopyPaths, []string{})
	return p, err
}

func (d *Database) ListProjects() ([]model.Project, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return listProjects(d.conn)
}

const projectWithCounts = projectColumns + `,
    COALESCE(default_bridge_id,''),
	(SELECT COUNT(*) FROM threads WHERE id NOT GLOB 'thr_heartbeat_*' AND project_id=projects.id AND role='worker'),
	(SELECT COUNT(*) FROM threads WHERE id NOT GLOB 'thr_heartbeat_*' AND project_id=projects.id AND status='running'),
	COALESCE((SELECT SUM(unread_count) FROM threads WHERE project_id=projects.id AND role='coordinator' AND status!='resolved' AND unread_count>0), 0),
	(SELECT COUNT(*) FROM threads AS worker WHERE project_id=projects.id AND status!='resolved'
		AND ((role='worker' AND status='waiting_user') OR EXISTS (SELECT 1 FROM thread_requests
			WHERE thread_id=worker.id AND owner='user' AND status='pending')))`

func listProjects(q queryer) ([]model.Project, error) {
	return collect(q, scanProject,
		"SELECT "+projectWithCounts+" FROM projects WHERE kind='workspace' ORDER BY sort_order ASC, created_at ASC, id ASC")
}

func (d *Database) GetProject(projectID string) (*model.Project, error) {
	return d.GetWorkspaceProject(projectID)
}
func (d *Database) GetWorkspaceProject(projectID string) (*model.Project, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return getProject(d.conn, projectID)
}

func getProject(q queryer, projectID string) (*model.Project, error) {
	return one(q.QueryRow("SELECT "+projectWithCounts+" FROM projects WHERE kind='workspace' AND id=?", projectID), scanProject)
}

func (d *Database) CountProjectAssets(projectID string) (memoryCount, libraryCount int, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	err = d.conn.QueryRow(`SELECT
		(SELECT COUNT(*) FROM memory_items WHERE project_id=?),
		(SELECT COUNT(*) FROM library_items WHERE project_id=?)`,
		projectID, projectID).Scan(&memoryCount, &libraryCount)
	return memoryCount, libraryCount, err
}

type projectCreation struct {
	project     *model.Project
	coordinator *model.Thread
	reused      bool
}

func (d *Database) CreateProject(p model.Project) (*model.Project, *model.Thread, error) {
	project, thread, _, err := d.CreateOrReuseProject(p, false)
	return project, thread, err
}

func (d *Database) CreateOrReuseProject(p model.Project, reuse bool) (*model.Project, *model.Thread, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	saved, err := transaction(d.conn, func(tx *sql.Tx) (projectCreation, error) {
		if reuse {
			existing, err := projectNamed(tx, strings.TrimSpace(p.Name))
			if err != nil {
				return projectCreation{}, err
			}
			if existing != nil {
				thread, err := defaultCoordinator(tx, existing.ID)
				return projectCreation{existing, thread, true}, err
			}
		}
		project, thread, err := insertProject(tx, p, "shared", strings.TrimSpace(p.WorkspacePath))
		return projectCreation{project, thread, false}, err
	})
	return saved.project, saved.coordinator, saved.reused, err
}

// Match the exact-name selection and ordering used by exec --project.
func projectNamed(q queryer, name string) (*model.Project, error) {
	return one(q.QueryRow("SELECT "+projectWithCounts+" FROM projects WHERE kind='workspace' AND name=? ORDER BY sort_order,created_at,id LIMIT 1", name), scanProject)
}

func insertProject(tx *sql.Tx, p model.Project, workspaceMode, workdir string) (*model.Project, *model.Thread, error) {
	p.ID = defaultString(p.ID, newID("proj"))
	p.Name = strings.TrimSpace(p.Name)
	p.Description = strings.TrimSpace(p.Description)
	p.WorkspacePath = strings.TrimSpace(p.WorkspacePath)
	p.ExtraDirs = nonNil(p.ExtraDirs)
	p.WorktreeCopyPaths = nonNil(p.WorktreeCopyPaths)
	if p.CoordinatorDriver == "" {
		p.CoordinatorDriver = "claude"
	}
	if p.WorkerDriver == "" {
		p.WorkerDriver = "claude"
	}
	p.CreatedAt = now()
	p.UpdatedAt = p.CreatedAt
	p.WorkerCount = 0
	p.RunningCount = 0
	p.UnreadCount = 0
	if !model.ValidApprovalMode(p.ApprovalMode) {
		p.ApprovalMode = model.ApprovalModeStandard
	}
	if !model.ValidCoordinatorRunningMode(p.CoordinatorRunningMode) {
		p.CoordinatorRunningMode = model.CoordinatorRunningModeSteer
	}
	p.ThemeColor = strings.ToLower(strings.TrimSpace(p.ThemeColor))
	p.CoordinatorEffort = strings.ToLower(strings.TrimSpace(p.CoordinatorEffort))
	p.WorkerEffort = strings.ToLower(strings.TrimSpace(p.WorkerEffort))
	execPolicy, normalized, err := encodeExecPolicy(p.ExecPolicy)
	if err != nil {
		return nil, nil, err
	}
	p.ExecPolicy = normalized
	extraDirs, err := json.Marshal(p.ExtraDirs)
	if err != nil {
		return nil, nil, err
	}
	worktreeCopyPaths, err := json.Marshal(p.WorktreeCopyPaths)
	if err != nil {
		return nil, nil, err
	}

	coordinator := model.Thread{
		ID: newID("thr"), ProjectID: p.ID, IsDefault: true, Role: "coordinator", Title: "Coordinator",
		Status: "idle", Driver: p.CoordinatorDriver, Model: p.CoordinatorModel, Effort: p.CoordinatorEffort,
		WorkspaceMode: workspaceMode, Workdir: workdir,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}

	if err := tx.QueryRow("SELECT COALESCE(MAX(sort_order), 0) + 1 FROM projects WHERE kind='workspace'").Scan(&p.SortOrder); err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec("INSERT INTO projects ("+projectColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		p.ID, p.Name, p.Description, p.WorkspacePath, string(extraDirs), p.CustomInstructions,
		p.CoordinatorDriver, p.CoordinatorModel, p.WorkerDriver, p.WorkerModel, p.CreatedAt, p.UpdatedAt, p.SortOrder,
		string(worktreeCopyPaths), p.WorktreeSetupCmd, p.Pinned, p.CheckCmd, p.WorkerPlaybook, p.ApprovalMode, p.ThemeColor,
		p.CoordinatorRunningMode, p.CoordinatorEffort, p.WorkerEffort, policyJSON(p.CoordinatorFallback), policyJSON(p.WorkerFallback), p.AllowPipelineChecks, p.AllowCooperativeReadonlyReview, p.AllowRepositoryPipelines, execPolicy); err != nil {
		return nil, nil, err
	}
	if err := insertDefaultRepo(tx, p); err != nil {
		return nil, nil, err
	}
	if err := insertWebThread(tx, &coordinator); err != nil {
		return nil, nil, err
	}
	return &p, &coordinator, nil
}

func (d *Database) UpdateProject(projectID string, patch model.ProjectPatch) (*model.Project, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Project, error) {
		return updateProject(tx, projectID, patch)
	})
}

func (d *Database) UpdateAllProjectsApprovalMode(mode string) ([]model.Project, error) {
	if !model.ValidApprovalMode(mode) {
		return nil, fmt.Errorf("invalid approval mode %q", mode)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) ([]model.Project, error) {
		if _, err := tx.Exec("UPDATE projects SET approval_mode=?, updated_at=? WHERE kind='workspace' ", mode, now()); err != nil {
			return nil, err
		}
		return listProjects(tx)
	})
}

func updateProject(conn queryer, projectID string, patch model.ProjectPatch) (*model.Project, error) {
	if projectID == model.ChatProjectID {
		return nil, nil
	}
	if patch.WorkspacePath != nil {
		if err := syncDefaultRepoPath(conn, projectID, *patch.WorkspacePath); err != nil {
			return nil, err
		}
	}
	var fields patchFields
	if patch.ExecPolicy != nil {
		raw, _, err := encodeExecPolicy(patch.ExecPolicy)
		if err != nil {
			return nil, err
		}
		fields.add("exec_policy_json", raw)
	}
	if patch.DefaultBridgeID != nil {
		if *patch.DefaultBridgeID == "" {
			fields.add("default_bridge_id", nil)
		} else {
			fields.add("default_bridge_id", *patch.DefaultBridgeID)
		}
	}
	addOptional(&fields, "name", patch.Name)
	addOptional(&fields, "description", patch.Description)
	addOptional(&fields, "workspace_path", patch.WorkspacePath)
	addOptional(&fields, "custom_instructions", patch.CustomInstructions)
	addOptional(&fields, "worker_playbook", patch.WorkerPlaybook)
	addOptional(&fields, "coordinator_driver", patch.CoordinatorDriver)
	addOptional(&fields, "coordinator_model", patch.CoordinatorModel)
	if patch.CoordinatorEffort != nil {
		fields.add("coordinator_effort", strings.ToLower(strings.TrimSpace(*patch.CoordinatorEffort)))
	}
	addOptional(&fields, "worker_driver", patch.WorkerDriver)
	addOptional(&fields, "worker_model", patch.WorkerModel)
	if patch.CoordinatorFallback != nil {
		fields.add("coordinator_fallback", policyJSON(*patch.CoordinatorFallback))
	}
	if patch.WorkerFallback != nil {
		fields.add("worker_fallback", policyJSON(*patch.WorkerFallback))
	}
	if patch.WorkerEffort != nil {
		fields.add("worker_effort", strings.ToLower(strings.TrimSpace(*patch.WorkerEffort)))
	}
	addOptional(&fields, "worktree_setup_cmd", patch.WorktreeSetupCmd)
	addOptional(&fields, "allow_pipeline_checks", patch.AllowPipelineChecks)
	addOptional(&fields, "allow_cooperative_readonly_review", patch.AllowCooperativeReadonlyReview)
	addOptional(&fields, "allow_repository_pipelines", patch.AllowRepositoryPipelines)
	addOptional(&fields, "check_cmd", patch.CheckCmd)
	addOptional(&fields, "pinned", patch.Pinned)
	addOptional(&fields, "approval_mode", patch.ApprovalMode)
	addOptional(&fields, "coordinator_running_mode", patch.CoordinatorRunningMode)
	if patch.ThemeColor != nil {
		fields.add("theme_color", strings.ToLower(strings.TrimSpace(*patch.ThemeColor)))
	}
	if patch.ExtraDirs != nil {
		data, err := json.Marshal(nonNil(*patch.ExtraDirs))
		if err != nil {
			return nil, err
		}
		fields.add("extra_dirs_json", string(data))
	}
	if patch.WorktreeCopyPaths != nil {
		data, err := json.Marshal(nonNil(*patch.WorktreeCopyPaths))
		if err != nil {
			return nil, err
		}
		fields.add("worktree_copy_paths_json", string(data))
	}
	if len(fields.assignments) > 0 {
		fields.add("updated_at", now())
	}

	if err := fields.apply(conn, "projects", projectID); err != nil {
		return nil, err
	}
	return getProject(conn, projectID)
}

func (d *Database) UpdateProjectWithCoordinators(projectID string, patch model.ProjectPatch, changes map[string]model.ThreadPatch) (*model.Project, []model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	type result struct {
		project      *model.Project
		coordinators []model.Thread
	}
	saved, err := transaction(d.conn, func(tx *sql.Tx) (result, error) {
		project, err := updateProject(tx, projectID, patch)
		if err != nil || project == nil {
			return result{project: project}, err
		}
		var updated []model.Thread
		for id, change := range changes {
			coordinator, err := updateThread(tx, id, change)
			if err != nil {
				return result{}, err
			}
			if coordinator == nil || coordinator.Role != "coordinator" || coordinator.ProjectID != projectID {
				return result{}, errors.New("coordinator does not belong to project")
			}
			updated = append(updated, *coordinator)
		}
		return result{project, updated}, nil
	})
	return saved.project, saved.coordinators, err
}

func (d *Database) DeleteProject(projectID string) (bool, error) {
	if projectID == model.ChatProjectID {
		return false, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		if _, err := tx.Exec("DELETE FROM project_task_deps WHERE project_id=?", projectID); err != nil {
			return false, err
		}
		if _, err := tx.Exec("DELETE FROM memory_fts WHERE project_id=?", projectID); err != nil {
			return false, err
		}
		if _, err := tx.Exec("DELETE FROM library_fts WHERE project_id=?", projectID); err != nil {
			return false, err
		}
		return affected(tx.Exec("DELETE FROM projects WHERE kind='workspace' AND id=?", projectID))
	})
}

var ErrInvalidProjectOrder = errors.New("invalid project order")

func migrateProjectOrder(tx *sql.Tx) error {
	if err := addColumn(tx, "projects", "sort_order", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	var ordered bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM projects WHERE sort_order <> 0)").Scan(&ordered); err != nil {
		return err
	}
	if ordered {
		return nil
	}
	_, err := tx.Exec(`WITH ranked AS (
		SELECT id, ROW_NUMBER() OVER (ORDER BY created_at ASC, id ASC) AS position FROM projects
	)
	UPDATE projects SET sort_order = (SELECT position FROM ranked WHERE ranked.id = projects.id)`)
	return err
}

func migrateWorktreeSettings(tx *sql.Tx) error {
	if err := addColumn(tx, "projects", "worktree_copy_paths_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	return addColumn(tx, "projects", "worktree_setup_cmd", "TEXT NOT NULL DEFAULT ''")
}

func (d *Database) ReorderProjects(projectIDs []string) ([]model.Project, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) ([]model.Project, error) {
		projects, err := listProjects(tx)
		if err != nil {
			return nil, err
		}
		remaining := make(map[string]model.Project, len(projects))
		for _, project := range projects {
			remaining[project.ID] = project
		}
		ordered := make([]model.Project, 0, len(projects))
		for _, id := range projectIDs {
			project, ok := remaining[id]
			if !ok {
				return nil, fmt.Errorf("%w: unknown or repeated project %q", ErrInvalidProjectOrder, id)
			}
			ordered = append(ordered, project)
			delete(remaining, id)
		}
		for _, project := range projects {
			if _, ok := remaining[project.ID]; ok {
				ordered = append(ordered, project)
			}
		}
		for i := range ordered {
			ordered[i].SortOrder = i + 1
			if _, err := tx.Exec("UPDATE projects SET sort_order=? WHERE id=? AND kind='workspace'", i+1, ordered[i].ID); err != nil {
				return nil, err
			}
		}
		return ordered, nil
	})
}

const runtimeDefaultsVersion = 38

func migrateRuntimeDefaults(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE project_runtime_defaults (
 role TEXT PRIMARY KEY CHECK(role IN ('coordinator','worker')),
 runtime_json TEXT NOT NULL
 )`)
	return err
}

// Store the complete runtime for each role as one value, so future role
// settings can be copied together with the primary driver, model and effort.
func (d *Database) ProjectRuntimeDefaults() ([]model.ProjectRuntime, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(row scanner) (model.ProjectRuntime, error) {
		var role, raw string
		if err := row.Scan(&role, &raw); err != nil {
			return model.ProjectRuntime{}, err
		}
		var runtime model.ProjectRuntime
		if err := json.Unmarshal([]byte(raw), &runtime); err != nil {
			// Let the caller report a fallback for this role.
			return model.ProjectRuntime{Role: role}, nil
		}
		runtime.Role = role
		return runtime, nil
	}, "SELECT role,runtime_json FROM project_runtime_defaults")
}

// UpdateProjectRuntimeDefaults commits the optional instance default together
// with the confirmed project changes.
// In particular, it never synchronizes an existing Coordinator thread.
func (d *Database) UpdateProjectRuntimeDefaults(runtime model.ProjectRuntime, confirmed []model.RuntimeTarget, setDefault bool) (model.RuntimeUpdate, error) {
	var patch model.ProjectPatch
	switch runtime.Role {
	case "coordinator":
		patch.CoordinatorDriver, patch.CoordinatorModel, patch.CoordinatorEffort = &runtime.Driver, &runtime.Model, &runtime.Effort
	case "worker":
		patch.WorkerDriver, patch.WorkerModel, patch.WorkerEffort = &runtime.Driver, &runtime.Model, &runtime.Effort
	default:
		return model.RuntimeUpdate{}, fmt.Errorf("invalid runtime role %q", runtime.Role)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.RuntimeUpdate, error) {
		projects, err := listProjects(tx)
		if err != nil {
			return model.RuntimeUpdate{}, err
		}
		if !slices.Equal(runtime.Targets(projects), confirmed) {
			return model.RuntimeUpdate{}, model.ErrRuntimeTargetsChanged
		}
		if setDefault {
			raw, err := json.Marshal(runtime)
			if err != nil {
				return model.RuntimeUpdate{}, err
			}
			if _, err := tx.Exec(`INSERT INTO project_runtime_defaults(role,runtime_json) VALUES(?,?)
   ON CONFLICT(role) DO UPDATE SET runtime_json=excluded.runtime_json`, runtime.Role, string(raw)); err != nil {
				return model.RuntimeUpdate{}, err
			}
		}
		updated := make([]model.Project, 0, len(confirmed))
		for _, target := range confirmed {
			p, err := updateProject(tx, target.ID, patch)
			if err != nil {
				return model.RuntimeUpdate{}, err
			}
			updated = append(updated, *p)
		}
		return model.RuntimeUpdate{Projects: updated, Unchanged: len(projects) - len(updated)}, nil
	})
}
