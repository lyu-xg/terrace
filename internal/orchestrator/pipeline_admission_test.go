package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
	"github.com/lyu-xg/terrace/internal/worktree"
)

func stubDriverBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "driver")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestPipelineClaudeCatalog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	bin := stubDriverBin(t)
	cfg := &config.Config{ClaudeBin: bin, CodexBin: bin}
	o := New(Options{CachedDrivers: cfg.CachedDrivers, ListedModels: cfg.ListedModels, ValidateWorkerModel: cfg.ValidateWorkerModel})
	s := pipelineSpec{Writer: ComparisonRuntime{Driver: "codex", Model: "gpt-5.77"}, Reviewer: ComparisonRuntime{Driver: "claude", Model: "claude-sonnet-4"}}
	if !reviewAllowed(s.Writer, s.Reviewer, false) {
		t.Fatal("strict Claude rejected")
	}
	if err := o.validateWorkerModel("claude", s.Reviewer.Model); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(`{"models":[{"slug":"gpt-5.77","visibility":"list"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := o.runtimeDigest(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "claude-sonnet-5")
	if after, err := o.runtimeDigest(s); err != nil || before != after {
		t.Fatal("alias override changed explicit reviewer", err)
	}
	s.Writer.Model = "gpt-5.99"
	if _, err := o.runtimeDigest(s); err == nil || errors.Is(err, errTaskDeferred) {
		t.Fatal("warm catalog drift was deferred", err)
	}
}

func TestPipelineColdStartup(t *testing.T) {
	o, store, _, path := handoffFixture(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	bin := stubDriverBin(t)
	cfg := &config.Config{ClaudeBin: bin, CodexBin: bin, AgyBin: bin, PiBin: bin}
	o.cachedDrivers = cfg.CachedDrivers
	o.validateWorkerModel = cfg.ValidateWorkerModel
	o.listedModels = cfg.ListedModels
	m := &worktree.Manager{}
	o.worktrees = m
	o.branchWorktrees = m
	repo := filepath.Dir(path)
	f := bridgeFixture{t: t, ctx: t.Context()}
	f.git(repo, "init", "-q", "-b", "main")
	f.git(repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "base")
	yes := true
	cmd := "true"
	if _, err := store.UpdateProject(testProject, model.ProjectPatch{CheckCmd: &cmd, AllowPipelineChecks: &yes}); err != nil {
		t.Fatal(err)
	}
	workerID := testWorker
	for _, writer := range []ComparisonRuntime{{Driver: "codex", Model: "gpt-5.77"}, {Driver: "agy", Model: "gemini-3-pro"}, {Driver: "pi", Model: "openai/gpt-5.77"}} {
		reviewer := ComparisonRuntime{Driver: "claude", Model: "claude-sonnet-4"}
		s := pipelineSpec{Writer: writer, Reviewer: reviewer}
		if _, err := o.runtimeDigest(s); !errors.Is(err, errTaskDeferred) {
			t.Fatalf("cold %s: %v", writer.Driver, err)
		}
		for _, state := range []string{"running", "ready_to_land"} {
			draft, err := o.CreateProjectTask(t.Context(), testProject, "", TaskRequest{Title: "Cold", Brief: "Check", Writer: writer, Reviewer: reviewer})
			if err != nil {
				t.Fatal(err)
			}
			after := *draft
			after.State = state
			after.Stage = "implement"
			after.WorkerThreadID = workerID
			after.BaseSHA = worktree.CurrentCommit(repo)
			after.HeadSHA = after.BaseSHA
			if state == "ready_to_land" {
				after.Stage = state
			}
			current, err := store.ChangeTask(model.TaskChange{Before: *draft, After: after})
			if err != nil {
				t.Fatal(err)
			}
			o.reconcileTask(t.Context(), *current)
			got, err := store.GetProjectTask(testProject, current.ID)
			if err != nil || got.State != state || got.Revision != current.Revision {
				t.Fatalf("%s %s changed: %+v %v", writer.Driver, state, got, err)
			}
			// A separate worker is required for each generation.
			w, err := store.CreateThread(model.Thread{ProjectID: testProject, Role: "worker"})
			if err != nil {
				t.Fatal(err)
			}
			workerID = w.ID
		}
	}
}

type taskBudgetStore struct {
	*db.Database
	started chan struct{}
	release chan struct{}
}

func (s *taskBudgetStore) BudgetUsage(context.Context, string, string, time.Time, time.Time) (usage.BudgetUsage, error) {
	close(s.started)
	<-s.release
	return usage.BudgetUsage{CostDrivers: map[string]bool{"codex": true, "claude": true}}, nil
}
func TestPipelineGuardAdmission(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	b := &taskBudgetStore{store, make(chan struct{}), make(chan struct{})}
	o.store = b
	o.ConfigureGuards(GuardPolicy{Enabled: true, ProjectCostUSD: 1, WindowMinutes: 60}, "")
	owner, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	driver := "agy"
	if _, err = store.UpdateThread(owner.ID, model.ThreadPatch{Driver: &driver}); err != nil {
		t.Fatal(err)
	}
	req := TaskRequest{Title: "Admission", Brief: "Check", Writer: ComparisonRuntime{Driver: "codex", Model: "gpt-5"}, Reviewer: ComparisonRuntime{Driver: "claude", Model: "claude-sonnet-4"}}
	draft, err := o.CreateProjectTask(t.Context(), testProject, owner.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	after := *draft
	after.WorkerThreadID = testWorker
	after.Stage = "implement"
	task, err := store.ChangeTask(model.TaskChange{Before: *draft, After: after})
	if err != nil {
		t.Fatal(err)
	}
	var s pipelineSpec
	if err = json.Unmarshal(task.Spec, &s); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	parent := o.stateLocked(owner.ID)
	parent.active = &activeTurn{}
	o.mu.Unlock()
	result := make(chan error, 1)
	go func() { result <- o.taskGuards(*task, s) }()
	receive(t, b.started)
	o.mu.Lock()
	parent.active.finished = true
	parent.active = nil
	parent.settling = make(chan struct{})
	o.mu.Unlock()
	close(b.release)
	if err = receive(t, result); err != nil {
		t.Fatal("owner finished during budget refresh", err)
	}
	task.Stage = "independent_review"
	if err = o.taskGuards(*task, s); err != nil {
		t.Fatal("settling coordinator", err)
	}
	o.mu.Lock()
	close(parent.settling)
	parent.settling = nil
	totals := &o.budgetLocked(testProject).totals
	delete(totals.CostDrivers, "codex")
	o.mu.Unlock()
	if err = o.taskGuards(*task, s); err != nil {
		t.Fatal("writer coverage applied to reviewer", err)
	}
	task.Stage = "fix"
	if err = o.taskGuards(*task, s); !errors.Is(err, ErrGuardPaused) {
		t.Fatal("writer coverage ignored", err)
	}
	o.mu.Lock()
	totals.CostDrivers["codex"] = true
	worker := o.stateLocked(testWorker)
	worker.settling = make(chan struct{})
	o.mu.Unlock()
	if err = o.taskGuards(*task, s); !errors.Is(err, errTaskDeferred) {
		t.Fatal("settlement was not deferred", err)
	}
	o.mu.Lock()
	close(worker.settling)
	worker.settling = nil
	totals.Project.ReportedCostUSD = 2
	o.mu.Unlock()
	if err = o.taskGuards(*task, s); !errors.Is(err, ErrGuardPaused) {
		t.Fatal("project budget ignored", err)
	}
}

func TestPipelineFixResume(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	for _, running := range []bool{false, true} {
		task, err := o.CreateProjectTask(t.Context(), testProject, "", TaskRequest{Title: "Fix", Brief: "Repair", Writer: ComparisonRuntime{Driver: "codex", Model: "gpt-5"}, Reviewer: ComparisonRuntime{Driver: "claude", Model: "claude-sonnet-4"}})
		if err != nil {
			t.Fatal(err)
		}
		next := *task
		next.Stage = "fix"
		next.State = "running"
		next.BaseSHA = "base"
		next.WorkerThreadID = testWorker
		if running {
			w, e := d.CreateThread(model.Thread{ProjectID: testProject, Role: "worker"})
			if e != nil {
				t.Fatal(e)
			}
			next.WorkerThreadID = w.ID
		}
		task, err = d.ChangeTask(model.TaskChange{Before: *task, After: next, Attempt: &model.TaskAttempt{ID: "stage_" + task.ID, State: "reserved"}})
		if err != nil {
			t.Fatal(err)
		}
		if running {
			a := activeAttempt(*task)
			a.ThreadID = task.WorkerThreadID
			a.State = "running"
			next = *task
			next.FixRound++
			task, err = d.ChangeTask(model.TaskChange{Before: *task, After: next, Attempt: a})
			if err != nil {
				t.Fatal(err)
			}
		}
		o.blockTask(*task, "interrupted")
		task, err = d.GetProjectTask(testProject, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := o.MutateProjectTask(t.Context(), testProject, task.ID, "resume", task.Revision)
		if running && !errors.Is(err, model.ErrTaskConflict) || !running && (err != nil || got.State != "ready") {
			t.Fatalf("running=%v got %v %v", running, got, err)
		}
	}
}
func TestPipelineRadarReceipt(t *testing.T) {
	radar := worktree.Radar{Status: "disjoint", Fingerprint: "abc"}
	a := model.TaskAttempt{Stage: "conflict_radar", Generation: 1, State: "passed", HeadSHA: "head", Result: receipt(radar)}
	task := Task{Generation: 1, HeadSHA: "head", Attempts: []model.TaskAttempt{a}}
	if !matchesRadar(task, radar) {
		t.Fatal("valid evidence rejected")
	}
	for _, field := range []string{"stage", "state", "head", "generation"} {
		bad := a
		switch field {
		case "stage":
			bad.Stage = "implement"
		case "state":
			bad.State = "failed"
		case "head":
			bad.HeadSHA = "other"
		case "generation":
			bad.Generation++
		}
		task.Attempts[0] = bad
		if matchesRadar(task, radar) {
			t.Fatal(field)
		}
	}
}
