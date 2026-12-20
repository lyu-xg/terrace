package orchestrator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
	"github.com/lyu-xg/terrace/internal/worktree"
)

func TestSpawnWorkerDriverAvailability(t *testing.T) {
	dir, repo := t.TempDir(), t.TempDir()
	wt := &worktree.Manager{}
	if err := wt.InitGitRepo(repo); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(filepath.Join(dir, "projects.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	project, coord, err := store.CreateProject(model.Project{
		Name: "Example", WorkspacePath: repo, WorkerDriver: "claude", WorkerModel: "project-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ClaudeBin: filepath.Join(dir, "cli"), CodexBin: "/bin/sh", PiBin: "/bin/sh", AgyBin: "/bin/sh"}
	driver := &testDriver{runs: make(chan driverRun, 4)}
	root := filepath.Join(dir, "worktrees")
	o := New(Options{
		Store: store, Worktrees: wt, DataDirs: DataDirs{WorktreesDir: root, CtxDir: filepath.Join(dir, "ctx")},
		IsDriverAvailable: cfg.IsDriverAvailable,
		Drivers:           func(string) (model.AgentDriver, error) { return driver, nil },
	})
	defer stopHandoffRunner(t, o)
	id := mcp.Identity{ProjectID: project.ID, ThreadID: coord.ID, Role: coord.Role}
	spawn := func(name string) (any, error) {
		args := map[string]any{"title": "Check", "brief": "Inspect the repository"}
		if name != "" {
			args["driver"] = name
		}
		return o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", args)
	}
	for _, name := range []string{"claude", ""} {
		if _, err := spawn(name); !errors.Is(err, ErrDriverUnavailable) ||
			!strings.Contains(err.Error(), `"claude"`) || !strings.Contains(err.Error(), "available drivers: codex, pi, agy") {
			t.Fatalf("spawn with driver %q: %v", name, err)
		}
	}
	if threads, err := store.ListThreads(project.ID); err != nil || len(threads) != 1 || threads[0].ID != coord.ID {
		t.Fatalf("expected only the Coordinator, got %+v, %v", threads, err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree storage touched before validation: %v", err)
	}

	// Restoring the default CLI should allow the next request without a restart.
	if err := os.Symlink("/bin/sh", cfg.ClaudeBin); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "codex"} {
		result, err := spawn(name)
		if err != nil {
			t.Fatal(err)
		}
		worker := result.(map[string]any)
		if name == "" {
			if worker["driver"] != "claude" || worker["model"] != "project-model" {
				t.Fatalf("lost project defaults: %v", worker)
			}
		} else if worker["driver"] != name {
			t.Fatalf("lost override: %v", worker)
		}
		if run := receive(t, driver.runs); run.request.ThreadID != worker["thread_id"] {
			t.Fatalf("unexpected worker turn: %s", run.request.ThreadID)
		}
	}
}

func TestWorkerRuntimesUsesColdCatalogWithoutProbing(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	probe := filepath.Join(home, "probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\ntouch \"$HOME/ran\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ClaudeBin: probe, CodexBin: probe, AgyBin: probe}
	o.cachedDrivers = cfg.CachedDrivers
	o.SetQuotaReader(usage.NewQuotaReader(usage.QuotaOptions{
		ClaudeBin: probe, AgyBin: probe, ClaudeProjects: home, CodexSessions: home,
	}))
	result := toolCall(t, o, coord.ID, coord.Role, "list_worker_runtimes", nil)
	drivers := result["drivers"].([]config.DriverOption)
	if len(drivers) != 3 || len(result["quota"].([]usage.Quota)) != 3 {
		t.Fatalf("available inventory: %+v", result)
	}
	for _, d := range drivers {
		if !d.Available || d.ID == "codex" && len(d.Models) < 2 {
			t.Fatalf("missing cached models or unavailable driver: %+v", d)
		}
	}
	repos := result["repos"].([]model.ProjectRepo)
	if len(repos) != 1 || !repos[0].IsDefault || repos[0].Name != "Default" || repos[0].Path == "" || repos[0].ID == "" {
		t.Fatalf("repos: %+v", repos)
	}
	filtered := toolCall(t, o, coord.ID, coord.Role, "list_worker_runtimes", map[string]any{"driver": "pi", "include_unavailable": true})
	if options := filtered["drivers"].([]config.DriverOption); len(options) != 1 || options[0].ID != "pi" || options[0].Available {
		t.Fatalf("filtered inventory: %+v", filtered)
	}
	if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: testWorker, Role: "worker"}, "list_worker_runtimes", nil); err == nil {
		t.Fatal("worker accessed coordinator inventory")
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); !os.IsNotExist(err) {
		t.Fatal("inventory ran a driver")
	}
	assertNoRun(t, driver)
}

func TestWorkerModelValidationBeforeWorktree(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	id := mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: coord.Role}
	o.cachedDrivers = func() []config.DriverOption {
		return []config.DriverOption{
			{ID: "claude", Available: true, Models: []config.ModelOption{{ID: ""}, {ID: "sample"}, {ID: "small"}}},
			{ID: "agy", Available: true, Models: []config.ModelOption{{ID: "group", Efforts: []string{"high"}, EffortModels: map[string]string{"high": "group-high"}}}},
			{ID: "pi", Available: true, Models: []config.ModelOption{{ID: ""}}},
		}
	}
	listed := toolCall(t, o, coord.ID, coord.Role, "list_worker_runtimes", map[string]any{"driver": "agy"})
	options := listed["drivers"].([]config.DriverOption)
	if len(options) != 1 || options[0].Models[0].EffortModels["high"] != "group-high" || listed["quota"] != nil {
		t.Fatalf("grouped options: %+v", listed)
	}
	for _, tc := range []struct {
		value any
		want  string
	}{
		{42, "model must be a string"}, {nil, "model must be a string"}, {"typo", "valid models: sample, small"},
	} {
		_, err := o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", map[string]any{"title": "Inspect", "model": tc.value})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("model %v: %v", tc.value, err)
		}
	}
	if threads, err := store.ListThreads(testProject); err != nil || len(threads) != 2 {
		t.Fatalf("failed validation created a worker: %v %v", threads, err)
	}
	for _, pair := range [][2]string{{"claude", ""}, {"claude", "sample"}, {"agy", "group-high"}, {"pi", "custom/example"}} {
		result := toolCall(t, o, coord.ID, coord.Role, "spawn_worker_thread", map[string]any{
			"title": "Inspect", "workspace_mode": "shared", "brief": "", "driver": pair[0], "model": pair[1],
		})
		if result["model"] != pair[1] || result["status"] != "idle" {
			t.Fatalf("spawn response: %v", result)
		}
	}
	assertNoRun(t, driver)
}
