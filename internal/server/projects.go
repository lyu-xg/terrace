package server

import (
	"crypto/sha256"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/worktree"
)

// Keep omission distinct from null and {} on PATCH.
type execPolicyInput struct{ policy *model.ExecutionPolicy }

func (in *execPolicyInput) UnmarshalJSON(data []byte) error {
	in.policy = &model.ExecutionPolicy{}
	return json.Unmarshal(data, in.policy)
}

func (s *Server) authorizeExecPolicy(r *http.Request, policy *model.ExecutionPolicy) error {
	if policy != nil && !s.isInstanceOwner(r, instanceOwnerSubject()) {
		return forbidden("Direct SSO as the instance owner is required for exec_policy")
	}
	return nil
}

type projectInput struct {
	ExecPolicy                     execPolicyInput       `json:"exec_policy"`
	CoordinatorFallback            *model.FallbackPolicy `json:"coordinator_fallback"`
	WorkerFallback                 *model.FallbackPolicy `json:"worker_fallback"`
	Name                           *string               `json:"name"`
	Description                    *string               `json:"description"`
	WorkspacePath                  *string               `json:"workspace_path"`
	ExtraDirs                      *[]string             `json:"extra_dirs"`
	CustomInstructions             *string               `json:"custom_instructions"`
	WorkerPlaybook                 *string               `json:"worker_playbook"`
	CoordinatorDriver              *string               `json:"coordinator_driver"`
	CoordinatorModel               *string               `json:"coordinator_model"`
	CoordinatorEffort              *string               `json:"coordinator_effort"`
	WorkerDriver                   *string               `json:"worker_driver"`
	WorkerModel                    *string               `json:"worker_model"`
	WorkerEffort                   *string               `json:"worker_effort"`
	WorktreeCopyPaths              *[]string             `json:"worktree_copy_paths"`
	WorktreeSetupCmd               *string               `json:"worktree_setup_cmd"`
	AllowPipelineChecks            *bool                 `json:"allow_pipeline_checks"`
	AllowCooperativeReadonlyReview *bool                 `json:"allow_cooperative_readonly_review"`
	AllowRepositoryPipelines       *bool                 `json:"allow_repository_pipelines"`
	CheckCmd                       *string               `json:"check_cmd"`
	Pinned                         *bool                 `json:"pinned"`
	CoordinatorRunningMode         json.RawMessage       `json:"coordinator_running_mode"`
	ThemeColor                     *string               `json:"theme_color"`
	CreateWorkspace                bool                  `json:"create_workspace"`
	InitGit                        *bool                 `json:"init_git"`
	ReuseExisting                  bool                  `json:"reuse_existing"`
}

func normalizeCoordinatorRunningMode(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil || !model.ValidCoordinatorRunningMode(mode) {
		return nil, badRequest("Coordinator running mode must be steer or queue")
	}
	return &mode, nil
}

func normalizeThemeColor(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	color := strings.ToLower(strings.TrimSpace(*raw))
	if !model.ValidProjectThemeColor(color) {
		return nil, badRequest("Theme color must be empty, a preset, or a hex color (#RRGGBB)")
	}
	return &color, nil
}

func (s *Server) listProjects(http.ResponseWriter, *http.Request) (any, error) {
	projects, err := s.store.ListProjects()
	result := response{"projects": projects}
	if id := model.SVPID(); id != "" {
		if t, e := s.store.GetThread(id); e == nil && t.IsSVP() {
			result["svp"] = response{"project_id": t.ProjectID, "thread_id": id}
		}
	}
	return result, err
}

func (s *Server) projectRuntime(driver, selectedModel, effort *string, defaultDriver, defaultModel, defaultEffort string) (string, string, string, error) {
	name := strings.TrimSpace(value(driver))
	if name == "" {
		name = defaultDriver
	}
	if err := s.validateDriver(name); err != nil {
		return "", "", "", err
	}
	selected := defaultModel
	if selectedModel != nil {
		selected = *selectedModel
	} else if name != defaultDriver {
		selected = s.cfg.DefaultModelForDriver(name)
	}
	level := strings.ToLower(strings.TrimSpace(value(effort)))
	if effort == nil && name == defaultDriver && selected == defaultModel {
		level = defaultEffort
	}
	if !s.cfg.IsValidModelEffort(name, selected, level) {
		return "", "", "", orchestrator.ErrInvalidEffort
	}
	return name, selected, level, nil
}

func (s *Server) validateDriver(name string) error {
	if name == "" {
		return badRequest("No supported agent CLI is available")
	}
	if !s.cfg.IsDriverAvailable(name) {
		return badRequest("Agent driver is unavailable: " + name)
	}
	return nil
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) (any, error) {
	key, bodyHash, err := s.projectCreateKey(r)
	if err != nil {
		return nil, err
	}
	var body projectInput
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if err := s.authorizeExecPolicy(r, body.ExecPolicy.policy); err != nil {
		return nil, err
	}
	if err := s.authorizePipelineSettings(r, body); err != nil {
		return nil, err
	}
	if key == "" {
		res, _, err := s.insertNewProject(body)
		return res, err
	}
	var sum [sha256.Size]byte
	copy(sum[:], bodyHash.Sum(nil))
	for {
		claim, owner, err := s.createKeys.claim(key, sum, time.Now())
		if err != nil {
			return nil, err
		}
		if owner {
			return s.insertClaimedProject(key, claim, body)
		}
		select {
		case <-claim.done:
		case <-r.Context().Done():
			return nil, failure(statusClientClosedRequest, "Request canceled")
		}
		if claim.projectID == "" {
			continue // The first request failed and released the key.
		}
		// The project, or its Coordinator, may have been deleted since.
		project, err := s.store.GetProject(claim.projectID)
		if err != nil {
			return nil, err
		}
		var coordinator *model.Thread
		if project != nil {
			if coordinator, err = s.store.GetCoordinatorThread(project.ID); err != nil {
				return nil, err
			}
		}
		if coordinator == nil {
			s.createKeys.forget(key, claim)
			continue
		}
		return response{"project": project, "coordinator": coordinator, "reused": true}, nil
	}
}

func (s *Server) insertClaimedProject(key string, claim *projectCreateClaim, body projectInput) (res any, err error) {
	var projectID string
	defer func() { s.createKeys.finish(key, claim, projectID, time.Now()) }()
	res, projectID, err = s.insertNewProject(body)
	return res, err
}

// insertNewProject validates body and creates the project with its default
// Coordinator. It returns the new project's ID for the idempotency record.
func (s *Server) validateFallback(body projectInput) error {
	for _, p := range []*model.FallbackPolicy{body.CoordinatorFallback, body.WorkerFallback} {
		if p == nil {
			continue
		}
		for i := range p.Runtimes {
			r := &p.Runtimes[i]
			r.Driver = strings.TrimSpace(r.Driver)
			r.Model = strings.TrimSpace(r.Model)
			r.Effort = strings.ToLower(strings.TrimSpace(r.Effort))
			if s.cfg.IsDriverDisabled(r.Driver) {
				return orchestrator.ErrDriverUnavailable
			}
			switch r.Driver {
			case "codex", "claude", "pi", "agy":
			default:
				return badRequest("Unknown fallback driver")
			}
			if strings.ContainsAny(r.Model, "\x00\r\n") || strings.HasPrefix(r.Model, "-") {
				return badRequest("Invalid fallback model")
			}
			if !s.cfg.IsValidModelEffort(r.Driver, r.Model, r.Effort) {
				return orchestrator.ErrInvalidEffort
			}
		}
	}
	return nil
}

func (s *Server) prepareProject(body projectInput, rollback *workspaceRollback) (model.Project, error) {
	if err := s.validateFallback(body); err != nil {
		return model.Project{}, err
	}
	if body.CoordinatorFallback == nil {
		body.CoordinatorFallback = &model.FallbackPolicy{Enabled: true}
	}
	if body.WorkerFallback == nil {
		body.WorkerFallback = &model.FallbackPolicy{Enabled: true}
	}
	name := strings.TrimSpace(value(body.Name))
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return model.Project{}, badRequest("Project name must contain 1 to 120 characters")
	}
	if err := validateWorktreeSettings(body); err != nil {
		return model.Project{}, err
	}
	themeColor, err := normalizeThemeColor(body.ThemeColor)
	if err != nil {
		return model.Project{}, err
	}
	coordRunningMode, err := normalizeCoordinatorRunningMode(body.CoordinatorRunningMode)
	if err != nil {
		return model.Project{}, err
	}
	defaults, _, err := s.projectDefaults(s.cfg.ModelCatalogDefaults(), s.cfg.AllowsSavedModel)
	if err != nil {
		return model.Project{}, err
	}
	cd, cm, ce, err := s.projectRuntime(body.CoordinatorDriver, body.CoordinatorModel, body.CoordinatorEffort,
		defaults.CoordinatorDriver, defaults.CoordinatorModel, defaults.CoordinatorEffort)
	if err != nil {
		return model.Project{}, err
	}
	wd, wm, we, err := s.projectRuntime(body.WorkerDriver, body.WorkerModel, body.WorkerEffort,
		defaults.WorkerDriver, defaults.WorkerModel, defaults.WorkerEffort)
	if err != nil {
		return model.Project{}, err
	}
	extra, err := s.canonicalExtraDirs(value(body.ExtraDirs))
	if err != nil {
		return model.Project{}, err
	}
	workspace, err := s.projectWorkspace(value(body.WorkspacePath), body.CreateWorkspace, defaultBool(body.InitGit), rollback)
	if err != nil {
		return model.Project{}, err
	}
	if err := s.validateRepoScope(workspace); err != nil {
		return model.Project{}, err
	}
	return model.Project{
		ExecPolicy: body.ExecPolicy.policy, Name: name, Description: value(body.Description), WorkspacePath: workspace,
		ExtraDirs: extra, CustomInstructions: value(body.CustomInstructions), WorkerPlaybook: value(body.WorkerPlaybook),
		CoordinatorDriver: cd, CoordinatorModel: cm, CoordinatorEffort: ce,
		WorkerDriver: wd, WorkerModel: wm, WorkerEffort: we,
		CoordinatorFallback: *body.CoordinatorFallback, WorkerFallback: *body.WorkerFallback,
		WorktreeCopyPaths: value(body.WorktreeCopyPaths), WorktreeSetupCmd: value(body.WorktreeSetupCmd),
		AllowPipelineChecks:            value(body.AllowPipelineChecks),
		AllowCooperativeReadonlyReview: value(body.AllowCooperativeReadonlyReview),
		AllowRepositoryPipelines:       value(body.AllowRepositoryPipelines),
		Pinned:                         value(body.Pinned), CheckCmd: strings.TrimSpace(value(body.CheckCmd)),
		CoordinatorRunningMode: value(coordRunningMode),
		ThemeColor:             value(themeColor),
	}, nil
}

func (s *Server) insertNewProject(body projectInput) (any, string, error) {
	draft, err := s.prepareProject(body, nil)
	if err != nil {
		return nil, "", err
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	project, coordinator, reused, err := s.store.CreateOrReuseProject(draft, body.ReuseExisting)
	if err != nil {
		return nil, "", err
	}
	if reused {
		return response{"project": project, "coordinator": coordinator, "reused": true}, project.ID, nil
	}
	s.bus.Publish("project.created", response{"project": *project})
	return response{"project": project, "coordinator": coordinator}, project.ID, nil
}

func (s *Server) reorderProjects(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		ProjectIDs *[]string `json:"project_ids"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if body.ProjectIDs == nil {
		return nil, badRequest("project_ids is required")
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	projects, err := s.store.ReorderProjects(*body.ProjectIDs)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(projects))
	for i, p := range projects {
		ids[i] = p.ID
	}
	s.bus.Publish("projects.reordered", response{"projects": projects, "project_ids": ids})
	return response{"projects": projects}, nil
}

type projectAssetCounter interface {
	CountProjectAssets(projectID string) (memoryCount, libraryCount int, err error)
}

type threadSummaryView struct {
	threadView
	Brief       string `json:"brief,omitempty"`
	LastSummary string `json:"last_summary,omitempty"`
}

func (s *Server) getProject(_ http.ResponseWriter, r *http.Request) (any, error) {
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	threads, err := s.store.ListThreads(project.ID)
	if err != nil {
		return nil, err
	}
	if err := s.maskThreadList(project.ID, threads); err != nil {
		return nil, err
	}
	summary := r.URL.Query().Get("summary") == "1"
	var projectTotalTokens int64
	res := response{
		"project": project,
		"is_git":  s.worktrees.IsGitRoot(project.WorkspacePath),
	}
	if summary {
		slim := make([]threadSummaryView, 0, len(threads))
		for _, thread := range threads {
			projectTotalTokens += int64(thread.TotalInputTokens) + int64(thread.TotalOutputTokens)
			lastSummary := thread.LastSummary
			if thread.Status == "resolved" {
				lastSummary = ""
				thread.Plan = nil
			}
			thread.Brief = ""
			thread.LastSummary = ""
			slim = append(slim, threadSummaryView{
				threadView:  s.threadView(thread),
				LastSummary: lastSummary,
			})
		}
		res["threads"] = slim
		res["project_total_tokens"] = projectTotalTokens
		var memoryCount, libraryCount int
		if counter, ok := s.store.(projectAssetCounter); ok {
			memoryCount, libraryCount, err = counter.CountProjectAssets(project.ID)
			if err != nil {
				return nil, err
			}
		} else {
			memory, err := s.store.ListMemory(project.ID, "")
			if err != nil {
				return nil, err
			}
			library, err := s.store.ListLibrary(project.ID)
			if err != nil {
				return nil, err
			}
			memoryCount, libraryCount = len(memory), len(library)
		}
		res["memory_count"] = memoryCount
		res["library_count"] = libraryCount
		return res, nil
	}
	live := make([]threadView, 0, len(threads))
	for _, thread := range threads {
		projectTotalTokens += int64(thread.TotalInputTokens) + int64(thread.TotalOutputTokens)
		live = append(live, s.threadView(thread))
	}
	res["threads"] = live
	res["project_total_tokens"] = projectTotalTokens
	memory, err := s.store.ListMemory(project.ID, "")
	if err != nil {
		return nil, err
	}
	library, err := s.store.ListLibrary(project.ID)
	if err != nil {
		return nil, err
	}
	res["memory"] = memory
	res["library"] = library
	res["memory_count"] = len(memory)
	res["library_count"] = len(library)
	return res, nil
}

func (s *Server) getProjectActivity(_ http.ResponseWriter, r *http.Request) (any, error) {
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	if id := r.URL.Query().Get("coordinator_id"); id != "" {
		thread, err := s.store.GetThread(id)
		if err != nil {
			return nil, err
		}
		if thread == nil || thread.ProjectID != project.ID || thread.Role != "coordinator" {
			return nil, notFound("Coordinator not found in this project")
		}
		return s.orch.CoordinatorActivity(id)
	}
	return s.orch.ProjectActivity(project.ID)
}

func (s *Server) authorizePipelineSettings(r *http.Request, body projectInput) error {
	if body.AllowPipelineChecks != nil || body.AllowCooperativeReadonlyReview != nil || body.AllowRepositoryPipelines != nil {
		return s.authorizeProjectPolicyChange(r)
	}
	return nil
}

func (s *Server) authorizeProjectPolicyChange(r *http.Request) error {
	if s.auth.requireSSO {
		_, err := s.approvalActor(r)
		return err
	}
	if !unixRequest(r) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return forbidden("A local connection is required to change project policies without SSO")
		}
	}
	return nil
}

func (s *Server) updateAllProjectsApprovalMode(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		ApprovalMode json.RawMessage `json:"approval_mode"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if err := s.authorizeProjectPolicyChange(r); err != nil {
		return nil, err
	}
	var mode string
	if body.ApprovalMode == nil || json.Unmarshal(body.ApprovalMode, &mode) != nil || !model.ValidApprovalMode(mode) {
		return nil, badRequest("Approval mode must be standard, auto_local, or auto_all")
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	projects, err := s.orch.UpdateAllProjectsApprovalMode(mode)
	if err != nil {
		return nil, err
	}
	return response{
		"projects":      projects,
		"approval_mode": mode,
		"updated_count": len(projects),
	}, nil
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		projectInput
		ApprovalMode    json.RawMessage `json:"approval_mode"`
		DefaultBridgeID json.RawMessage `json:"default_bridge_id"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if err := s.authorizeExecPolicy(r, body.ExecPolicy.policy); err != nil {
		return nil, err
	}
	var defaultBridge *string
	if body.DefaultBridgeID != nil {
		if _, err := s.bridgeActor(r); err != nil {
			return nil, err
		}
		var id string
		if json.Unmarshal(body.DefaultBridgeID, &id) != nil {
			return nil, badRequest("Invalid default bridge ID")
		}
		if id != "" {
			b, err := s.lookupBridge(id)
			if err != nil {
				return nil, err
			}
			if b.Status == "revoked" {
				return nil, conflict("Bridge revoked")
			}
		}
		defaultBridge = &id
	}
	if err := s.validateFallback(body.projectInput); err != nil {
		return nil, err
	}
	if err := validateWorktreeSettings(body.projectInput); err != nil {
		return nil, err
	}
	themeColor, err := normalizeThemeColor(body.ThemeColor)
	if err != nil {
		return nil, err
	}
	coordRunningMode, err := normalizeCoordinatorRunningMode(body.CoordinatorRunningMode)
	if err != nil {
		return nil, err
	}
	if err := s.authorizePipelineSettings(r, body.projectInput); err != nil {
		return nil, err
	}
	var approvalMode *string
	if body.ApprovalMode != nil {
		if err := s.authorizeProjectPolicyChange(r); err != nil {
			return nil, err
		}
		var mode string
		if err := json.Unmarshal(body.ApprovalMode, &mode); err != nil || !model.ValidApprovalMode(mode) {
			return nil, badRequest("Approval mode must be standard, auto_local, or auto_all")
		}
		approvalMode = &mode
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || utf8.RuneCountInString(name) > 120 {
			return nil, badRequest("Project name must contain 1 to 120 characters")
		}
		body.Name = &name
	}
	if err := s.patchRuntime(body.CoordinatorDriver, &body.CoordinatorModel, project.CoordinatorDriver); err != nil {
		return nil, err
	}
	if err := s.patchRuntime(body.WorkerDriver, &body.WorkerModel, project.WorkerDriver); err != nil {
		return nil, err
	}
	targetCoordDriver := project.CoordinatorDriver
	if body.CoordinatorDriver != nil {
		targetCoordDriver = *body.CoordinatorDriver
	}
	targetCoordModel := project.CoordinatorModel
	if body.CoordinatorModel != nil {
		targetCoordModel = *body.CoordinatorModel
	}
	var coordEffort *string
	if body.CoordinatorEffort != nil {
		normalized := strings.ToLower(strings.TrimSpace(*body.CoordinatorEffort))
		if !s.cfg.IsValidModelEffort(targetCoordDriver, targetCoordModel, normalized) {
			return nil, orchestrator.ErrInvalidEffort
		}
		coordEffort = &normalized
	}
	targetWorkerDriver := project.WorkerDriver
	if body.WorkerDriver != nil {
		targetWorkerDriver = *body.WorkerDriver
	}
	targetWorkerModel := project.WorkerModel
	if body.WorkerModel != nil {
		targetWorkerModel = *body.WorkerModel
	}
	var workerEffort *string
	if body.WorkerEffort != nil {
		normalized := strings.ToLower(strings.TrimSpace(*body.WorkerEffort))
		if !s.cfg.IsValidModelEffort(targetWorkerDriver, targetWorkerModel, normalized) {
			return nil, orchestrator.ErrInvalidEffort
		}
		workerEffort = &normalized
	}
	if body.ExtraDirs != nil {
		extra, err := s.canonicalExtraDirs(*body.ExtraDirs)
		if err != nil {
			return nil, err
		}
		body.ExtraDirs = &extra
	}
	if body.WorkspacePath != nil {
		path, err := s.projectWorkspace(*body.WorkspacePath, body.CreateWorkspace, defaultBool(body.InitGit), nil)
		if err != nil {
			return nil, err
		}
		if path != project.WorkspacePath {
			if err := s.validateRepoScope(path); err != nil {
				return nil, err
			}
		}
		body.WorkspacePath = &path
	}
	updated, err := s.orch.UpdateProjectSettings(project.ID, model.ProjectPatch{
		ExecPolicy: body.ExecPolicy.policy, DefaultBridgeID: defaultBridge,
		Name: body.Name, Description: body.Description, WorkspacePath: body.WorkspacePath,
		ExtraDirs: body.ExtraDirs, CustomInstructions: body.CustomInstructions, WorkerPlaybook: body.WorkerPlaybook,
		CoordinatorDriver: body.CoordinatorDriver, CoordinatorModel: body.CoordinatorModel, CoordinatorEffort: coordEffort,
		WorkerDriver: body.WorkerDriver, WorkerModel: body.WorkerModel, WorkerEffort: workerEffort,
		CoordinatorFallback: body.CoordinatorFallback, WorkerFallback: body.WorkerFallback,
		WorktreeCopyPaths: body.WorktreeCopyPaths, WorktreeSetupCmd: body.WorktreeSetupCmd,
		AllowPipelineChecks:            body.AllowPipelineChecks,
		AllowCooperativeReadonlyReview: body.AllowCooperativeReadonlyReview,
		AllowRepositoryPipelines:       body.AllowRepositoryPipelines,
		Pinned:                         body.Pinned, CheckCmd: body.CheckCmd, ApprovalMode: approvalMode,
		CoordinatorRunningMode: coordRunningMode, ThemeColor: themeColor,
	})
	return response{"project": updated}, err
}

func validateWorktreeSettings(body projectInput) error {
	if err := validateCheckCmd(body.CheckCmd); err != nil {
		return err
	}
	for _, path := range value(body.WorktreeCopyPaths) {
		if !worktree.ValidCopyPath(path) {
			return badRequest("Worktree copy paths must be literal repository-relative file paths")
		}
	}
	if strings.ContainsRune(value(body.WorktreeSetupCmd), 0) {
		return badRequest("Worktree setup command contains an invalid character")
	}
	return nil
}

func (s *Server) patchRuntime(driver *string, model **string, previousDriver string) error {
	if driver == nil {
		return nil
	}
	*driver = strings.TrimSpace(*driver)
	if err := s.validateDriver(*driver); err != nil {
		return err
	}
	if *driver != previousDriver && *model == nil {
		fallback := s.cfg.DefaultModelForDriver(*driver)
		*model = &fallback
	}
	return nil
}

func (s *Server) deleteProject(_ http.ResponseWriter, r *http.Request) (any, error) {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	ok, err := s.orch.DeleteProject(r.Context(), projectID(r))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, notFound("Project not found")
	}
	s.threadMu.Lock()
	delete(s.projectThreadMu, projectID(r))
	s.threadMu.Unlock()
	return response{"ok": true}, nil
}

func value[T any](v *T) T {
	if v == nil {
		var zero T
		return zero
	}
	return *v
}

func (s *Server) canonicalExtraDirs(paths []string) ([]string, error) {
	resolved := make([]string, 0, len(paths))
	for _, path := range paths {
		if path = strings.TrimSpace(path); path == "" {
			return nil, badRequest("Extra directories must have non-empty paths")
		}
		dir, err := canonicalPath(expandHome(path))
		if err != nil {
			return nil, badRequest("Invalid extra directory: " + path)
		}
		if privateChatPath(s.cfg.DataDir, dir) {
			return nil, forbidden("Cannot use private chat storage as an extra directory")
		}
		resolved = append(resolved, dir)
	}
	return resolved, nil
}

func (s *Server) operatorProjectPolicy(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	if r.Method == http.MethodPatch {
		var fields map[string]json.RawMessage
		if err := decodeBody(w, r, &fields, jsonLimit, false); err != nil {
			return nil, err
		}
		var input execPolicyInput
		if len(fields) != 1 || json.Unmarshal(fields["exec_policy"], &input) != nil {
			return nil, badRequest("Expected only exec_policy")
		}
		p, err = s.orch.UpdateProjectSettings(p.ID, model.ProjectPatch{ExecPolicy: input.policy})
		if err != nil {
			return nil, err
		}
	}
	return response{"project": response{"id": p.ID, "exec_policy": p.ExecPolicy}}, nil
}
