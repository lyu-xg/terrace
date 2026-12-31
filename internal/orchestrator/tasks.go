package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type Task = model.ProjectTask
type TaskRequest struct {
	Title        string            `json:"title"`
	Brief        string            `json:"brief"`
	Repo         string            `json:"repo"`
	Requires     []string          `json:"requires"`
	Writer       ComparisonRuntime `json:"writer"`
	Reviewer     ComparisonRuntime `json:"reviewer"`
	Pipeline     string            `json:"pipeline"`
	MaxFixRounds *int              `json:"max_fix_rounds"`
}
type pipelineSpec struct {
	Writer         ComparisonRuntime `json:"writer"`
	Reviewer       ComparisonRuntime `json:"reviewer"`
	Pipeline       string            `json:"pipeline"`
	Workflow       workflow          `json:"workflow"`
	RuntimeDigest  string            `json:"runtime_digest"`
	WorkflowDigest string            `json:"workflow_digest"`
	CheckDigest    string            `json:"check_digest"`
	Repository     string            `json:"repository"`
	BaseBranch     string            `json:"base_branch"`
	SetupDigest    string            `json:"setup_digest"`
}
type taskRunner struct {
	store model.TaskStore
	wake  chan struct{}
	done  chan struct{}
	// Serialize final validation and cancellation with the local landing action.
	landing  sync.Map
	policy   sync.RWMutex
	checking map[string]context.CancelFunc
}

func (o *Orchestrator) wakeTasks() {
	select {
	case o.tasks.wake <- struct{}{}:
	default:
	}
}
func (o *Orchestrator) taskUpdated(t *Task) {
	o.bus.Publish("task.updated", map[string]any{"project_id": t.ProjectID, "task_id": t.ID, "revision": t.Revision})
	o.wakeTasks()
}
func (o *Orchestrator) startTasksLocked() {
	if o.tasks.store == nil || o.standalone || o.tasks.done != nil {
		return
	}
	o.tasks.done = make(chan struct{})
	go func() {
		defer close(o.tasks.done)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		audit := true
		for o.shutdownCtx.Err() == nil {
			tasks, err := o.tasks.store.RunnableTasks()
			if err == nil {
				for _, t := range tasks {
					if o.shutdownCtx.Err() != nil {
						return
					}
					if t.State != "ready_to_land" || audit {
						o.reconcileTask(o.shutdownCtx, t)
					}
				}
			}
			select {
			case <-o.shutdown:
				return
			case <-tick.C:
				audit = true
			case <-o.tasks.wake:
				audit = false
			}
		}
	}()
}

func (o *Orchestrator) ListProjectTasks(project string) ([]Task, error) {
	if _, err := o.availableProject(project); err != nil {
		return nil, err
	}
	if o.tasks.store == nil {
		return nil, model.ErrTaskInvalid
	}
	return o.tasks.store.ListProjectTasks(project)
}
func (o *Orchestrator) GetProjectTask(project, id string) (*Task, error) {
	if _, err := o.availableProject(project); err != nil {
		return nil, err
	}
	if o.tasks.store == nil {
		return nil, model.ErrTaskInvalid
	}
	return o.tasks.store.GetProjectTask(project, id)
}

func (o *Orchestrator) CreateProjectTask(ctx context.Context, p, owner string, req TaskRequest) (*Task, error) {
	project, err := o.availableProject(p)
	if err != nil {
		return nil, err
	}
	req.Title = strings.TrimSpace(req.Title)
	req.Brief = strings.TrimSpace(req.Brief)
	if o.tasks.store == nil || req.Title == "" || req.Brief == "" || len(req.Title) > 200 || len(req.Brief) > 32768 || len(req.Requires) > 128 || req.Pipeline != "" && !presetName.MatchString(req.Pipeline) {
		return nil, model.ErrTaskInvalid
	}
	direct := owner == ""
	if direct {
		u, err := o.store.GetCoordinatorThread(p)
		if err != nil {
			return nil, err
		}
		if u == nil {
			return nil, ErrThreadNotFound
		}
		owner = u.ID
	}
	repo, err := o.selectWorkerRepo(p, req.Repo)
	if err != nil {
		return nil, err
	}
	rounds := 2
	if req.MaxFixRounds != nil {
		rounds = *req.MaxFixRounds
	}
	if rounds < 0 || rounds > 5 {
		return nil, model.ErrTaskInvalid
	}
	for _, r := range []*ComparisonRuntime{&req.Writer, &req.Reviewer} {
		if r.Bridge != "" && r.Bridge != "local" {
			return nil, fmt.Errorf("%w: Git landing requires the writer and reviewer to run on the server", model.ErrTaskInvalid)
		}
		r.Bridge = ""
		var selected *string
		if r.Model != "" {
			selected = &r.Model
		}
		r.Driver, r.Model = o.workerDriverAndModel(project, r.Driver, selected)
		if o.driverDisabled(r.Driver) {
			return nil, ErrDriverUnavailable
		}
	}
	if !reviewAllowed(req.Writer, req.Reviewer, project.AllowCooperativeReadonlyReview) {
		return nil, fmt.Errorf("%w: select two known model families and an eligible read-only reviewer", model.ErrTaskInvalid)
	}
	spec, _ := json.Marshal(pipelineSpec{Writer: req.Writer, Reviewer: req.Reviewer, Pipeline: req.Pipeline})
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, err = o.availableProjectLocked(p); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cause := o.assignmentCauseLocked(owner)
	if direct || cause == nil {
		cause = model.NewRoutingCause()
	}
	if cause.IsExternal() || cause.ExternalReadOnly || cause.ApprovalFloor != "" {
		return nil, errExternalRestricted
	}
	t, err := o.tasks.store.CreateProjectTask(Task{ProjectID: p, OwnerThreadID: owner, RepoID: repo.ID, Title: req.Title, Brief: req.Brief, Requires: req.Requires, MaxFixRounds: rounds, Spec: spec, Cause: cause})
	if err == nil {
		o.taskUpdated(t)
	}
	return t, err
}

func activeAttempt(t Task) *model.TaskAttempt {
	if len(t.Attempts) > 0 {
		a := t.Attempts[len(t.Attempts)-1]
		if a.Generation == t.Generation && (a.State == "reserved" || a.State == "running") {
			return &a
		}
	}
	return nil
}

// A reservation for a fix uses the next round. The task counter advances
// atomically with the running claim, even if the worker is later deleted.
func interruptedWrite(t Task) bool {
	if t.Stage != "fix" && t.Stage != "implement" {
		return false
	}
	for i := len(t.Attempts) - 1; i >= 0; i-- {
		a := t.Attempts[i]
		if a.Generation != t.Generation || a.Stage != t.Stage {
			continue
		}
		if a.ThreadID != "" || a.MessageID != "" || a.State == "running" {
			return true
		}
		if t.Stage == "fix" {
			return a.Round <= t.FixRound
		}
		return t.WorkerThreadID != ""
	}
	return t.Stage == "implement" && t.WorkerThreadID != ""
}

func (o *Orchestrator) MutateProjectTask(ctx context.Context, project, id, action string, revision int) (*Task, error) {
	t, err := o.GetProjectTask(project, id)
	if err != nil || t == nil {
		return nil, err
	}
	if revision != t.Revision {
		return nil, model.ErrTaskConflict
	}
	var spec pipelineSpec
	if json.Unmarshal(t.Spec, &spec) != nil {
		return nil, model.ErrTaskInvalid
	}
	if action == "cancel" && t.State == "ready_to_land" {
		unlock := o.lockLanding(spec.Repository)
		defer unlock()
	}
	c := model.TaskChange{Before: *t, After: *t}
	switch action {
	case "start":
		if t.State != "draft" {
			return nil, model.ErrTaskConflict
		}
		d := Next(*t, Evidence{})
		c.After.State = d.State
		c.After.Stage = "implement"
		if d.State == "ready" {
			if err = o.admitTask(ctx, &c.After); errors.Is(err, errTaskDeferred) {
				c.After = *t
				c.After.State = "waiting"
				c.After.Stage = "implement"
			} else if err != nil {
				if !errors.Is(err, ErrCheckConfiguration) {
					return nil, err
				}
				c.After.State = "blocked"
				c.After.BlockedReason = err.Error()
			}
		}
	case "cancel":
		if t.State == "done" || t.State == "cancelled" {
			return nil, model.ErrTaskConflict
		}
		c.After.State = Next(*t, Evidence{Outcome: "cancel"}).State
		c.After.BlockedReason = ""
		c.Attempt = activeAttempt(*t)
		if c.Attempt != nil {
			c.Attempt.State = "cancelled"
		}
	case "resume":
		if t.State != "blocked" || t.BlockedReason == fixExhausted {
			return nil, model.ErrTaskConflict
		}
		c.After.BlockedReason = ""
		if t.Stage == "ready_to_land" {
			c.After.Stage = "conflict_radar"
		}
		c.After.State = "ready"
		if t.BaseSHA == "" {
			c.After.State = "waiting"
		}
		// Never repeat an ambiguous write turn. Explicit recovery may reuse a
		// settled writer only after fresh verification of its recorded evidence.
		if interruptedWrite(*t) || t.Stage == "fix" && t.FixRound >= t.MaxFixRounds {
			return nil, model.ErrTaskConflict
		}
	default:
		return nil, model.ErrTaskInvalid
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	updated, err := o.commitTaskLocked(c)
	if err == nil && action == "cancel" {
		if cancel := o.tasks.checking[t.ID]; cancel != nil {
			cancel()
		}
		if a := c.Attempt; a != nil {
			if s := o.threads[a.ThreadID]; s != nil && s.active != nil && s.active.input.taskAttempt == a.ID {
				o.cancelLocked(s, "stop")
			}
		}
	}
	return updated, err
}

func (o *Orchestrator) commitTaskLocked(c model.TaskChange) (*Task, error) {
	if o.closed || o.deletingProjects[c.Before.ProjectID] {
		return nil, ErrClosed
	}
	for _, id := range []string{c.After.OwnerThreadID, c.After.WorkerThreadID} {
		if state := o.threads[id]; state != nil && state.deleting {
			return nil, ErrThreadNotFound
		}
	}
	t, err := o.tasks.store.ChangeTask(c)
	if err != nil && !errors.Is(err, model.ErrTaskConflict) {
		slog.Warn("Task transition failed", "task_id", c.Before.ID, "stage", c.Before.Stage, "error", err)
	}
	if err == nil {
		o.taskUpdated(t)
	}
	return t, err
}
func (o *Orchestrator) commitTask(c model.TaskChange) (*Task, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.commitTaskLocked(c)
}
func (o *Orchestrator) blockTask(t Task, reason string) {
	c := model.TaskChange{Before: t, After: t, Attempt: activeAttempt(t)}
	decision := Next(t, Evidence{Reason: reason})
	c.After.State = decision.State
	c.After.BlockedReason = decision.Reason
	if c.Attempt != nil {
		c.Attempt.State = "interrupted"
	}
	_, _ = o.commitTask(c)
}

func setupDigest(p *model.Project) string {
	raw, _ := json.Marshal([]any{p.WorktreeSetupCmd, p.WorktreeCopyPaths})
	return digest(string(raw))
}
func (o *Orchestrator) taskProject(t Task) (*model.Project, *model.ProjectRepo, error) {
	if t.Cause == nil || t.Cause.RootID == "" || t.Cause.IsExternal() || t.Cause.ApprovalFloor != "" || t.OwnerThreadID == "" || t.RepoID == "" || o.worktrees == nil || o.branchWorktrees == nil {
		return nil, nil, model.ErrTaskInvalid
	}
	repo, err := o.selectWorkerRepo(t.ProjectID, t.RepoID)
	if err != nil {
		return nil, nil, err
	}
	if repo.ID != t.RepoID {
		return nil, nil, model.ErrTaskInvalid
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	p, err := o.reviewProjectLocked(&model.Thread{ProjectID: t.ProjectID, RepoID: &repo.ID, RepoPath: repo.Path})
	if err != nil {
		return nil, nil, err
	}
	if !p.AllowPipelineChecks || strings.TrimSpace(p.CheckCmd) == "" {
		return nil, nil, fmt.Errorf("%w: enable trusted pipeline checks and configure a check command", ErrCheckConfiguration)
	}
	return p, repo, nil
}
func (o *Orchestrator) admitTask(ctx context.Context, t *Task) error {
	p, repo, err := o.taskProject(*t)
	if err != nil {
		return err
	}
	var s pipelineSpec
	if json.Unmarshal(t.Spec, &s) != nil || !reviewAllowed(s.Writer, s.Reviewer, p.AllowCooperativeReadonlyReview) {
		return model.ErrTaskInvalid
	}
	if err := verifyWorkerRepo(repo.Path); err != nil {
		return err
	}
	common, err := worktree.CommonDirectory(repo.Path)
	if err != nil {
		return err
	}
	s.Repository = digest(common)
	s.BaseBranch = o.worktrees.GetCurrentBranch(repo.Path)
	s.CheckDigest = digest(p.CheckCmd)
	s.SetupDigest = setupDigest(p)
	t.BaseSHA, err = worktree.CheckoutHead(ctx, repo.Path)
	if err != nil {
		return err
	}
	s.Workflow = golden(t.MaxFixRounds)
	if s.Pipeline != "" {
		if !p.AllowRepositoryPipelines {
			return model.ErrTaskInvalid
		}
		raw, err := worktree.PipelineBlob(ctx, repo.Path, t.BaseSHA, s.Pipeline)
		if err != nil {
			return model.ErrTaskInvalid
		}
		s.Workflow, err = compileWorkflow(raw)
		if err != nil {
			return model.ErrTaskInvalid
		}
		t.MaxFixRounds = s.Workflow.MaxFixRounds
	}
	for _, runtime := range []*ComparisonRuntime{&s.Writer, &s.Reviewer} {
		w, err := o.prepareWorker(p, repo, "thr_", t.Title, t.Brief, "worktree", runtime.Driver, &runtime.Model, t.OwnerThreadID, WorkerPlacement{PinRuntime: true, Effort: runtime.Effort}, false)
		if err != nil {
			return fmt.Errorf("%w: %w", model.ErrTaskInvalid, err)
		}
		runtime.Effort = w.Effort
	}
	s.RuntimeDigest, err = o.runtimeDigest(s)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(s.Workflow)
	s.WorkflowDigest = digest(string(raw))
	t.Spec, _ = json.Marshal(s)
	t.State = "ready"
	return nil
}

// Deferred attempts retain their reservation and reconcile on a later wake or tick.
var errTaskDeferred = errors.New("pipeline admission pending")
var errTaskEvidence = errors.New("pipeline evidence or configuration changed")

func (o *Orchestrator) validateTask(ctx context.Context, t Task, s pipelineSpec) (*model.Project, *model.ProjectRepo, error) {
	p, repo, err := o.taskProject(t)
	if err != nil {
		return nil, nil, err
	}
	runtime, err := o.runtimeDigest(s)
	if err != nil {
		return nil, nil, err
	}
	if runtime != s.RuntimeDigest {
		return nil, nil, errTaskEvidence
	}
	raw, _ := json.Marshal(s.Workflow)
	if digest(string(raw)) != s.WorkflowDigest || s.Workflow.MaxFixRounds != t.MaxFixRounds {
		return nil, nil, errTaskEvidence
	}
	common, err := worktree.CommonDirectory(repo.Path)
	if err != nil || digest(common) != s.Repository || s.CheckDigest != digest(p.CheckCmd) || s.SetupDigest != setupDigest(p) || !reviewAllowed(s.Writer, s.Reviewer, p.AllowCooperativeReadonlyReview) || s.Pipeline != "" && !p.AllowRepositoryPipelines || o.worktrees.GetCurrentBranch(repo.Path) != s.BaseBranch {
		return nil, nil, errTaskEvidence
	}
	head, err := worktree.CheckoutHead(ctx, repo.Path)
	if err != nil || head != t.BaseSHA {
		return nil, nil, errTaskEvidence
	}
	for _, a := range t.Attempts {
		if a.Generation == t.Generation && a.State == "passed" && a.Missing {
			return nil, nil, errTaskEvidence
		}
	}
	return p, repo, nil
}

// Require the selected repository and its current settings again at dispatch,
// including after a budget query temporarily released the scheduler lock.
func (o *Orchestrator) currentSettingsLocked(t Task, s pipelineSpec, w *model.Thread) error {
	if err := o.requireThreadRepo(*w); err != nil {
		return err
	}
	p, err := o.reviewProjectLocked(w)
	if err != nil {
		return err
	}
	if w.ProjectID != t.ProjectID || w.RepoID == nil || *w.RepoID != t.RepoID || !p.AllowPipelineChecks || digest(p.CheckCmd) != s.CheckDigest || setupDigest(p) != s.SetupDigest || !reviewAllowed(s.Writer, s.Reviewer, p.AllowCooperativeReadonlyReview) || s.Pipeline != "" && !p.AllowRepositoryPipelines {
		return errTaskEvidence
	}
	return nil
}
