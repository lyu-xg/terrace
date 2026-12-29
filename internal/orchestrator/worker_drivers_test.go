package orchestrator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		IsDriverAvailable:   cfg.IsDriverAvailable,
		CachedDrivers:       cfg.CachedDrivers,
		ValidateWorkerModel: cfg.ValidateWorkerModel,
		Drivers:             func(string) (model.AgentDriver, error) { return driver, nil },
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
	// The unavailable project default takes precedence even for a misspelled model.
	if _, err := o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", map[string]any{
		"title": "Inspect", "model": "unknown",
	}); !errors.Is(err, ErrDriverUnavailable) {
		t.Fatalf("expected unavailable driver before model validation, got %v", err)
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
		if d.ID == "agy" && d.ReadOnlySandbox != "plan_only" || d.ID != "agy" && d.ReadOnlySandbox != "strict" {
			t.Fatalf("unexpected read-only capabilities for %s: %s", d.ID, d.ReadOnlySandbox)
		}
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
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	agy := filepath.Join(home, "agy")
	if err := os.WriteFile(agy, []byte("#!/bin/sh\necho 'group-high  Group (High)'\necho 'group-low  Group (Low)'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ClaudeBin: "/bin/sh", AgyBin: agy}
	cfg.GetModelCatalog(true) // Seed a grouped listing before MCP requests.
	o.cachedDrivers = cfg.CachedDrivers
	o.isDriverAvailable = cfg.IsDriverAvailable
	o.validateWorkerModel = cfg.ValidateWorkerModel
	o.validateModelEffort = cfg.IsValidModelEffort
	listed := toolCall(t, o, coord.ID, coord.Role, "list_worker_runtimes", map[string]any{"driver": "agy"})
	options := listed["drivers"].([]config.DriverOption)
	if len(options) != 1 || len(options[0].Models) != 2 || options[0].Models[1].EffortModels["low"] != "group-low" || listed["quota"] != nil {
		t.Fatalf("grouped options: %+v", listed)
	}
	for _, tc := range []struct {
		value any
		want  string
	}{
		{42, "model must be a string"}, {nil, "model must be a string"}, {"typo[1m]", "valid models: opus, sonnet, haiku"},
	} {
		_, err := o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", map[string]any{"title": "Inspect", "model": tc.value})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("model %v: %v", tc.value, err)
		}
	}
	if _, err := o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", map[string]any{
		"title": "Inspect", "driver": "agy", "model": "group-unknown",
	}); err == nil || !strings.Contains(err.Error(), "valid models: group-high") {
		t.Fatalf("unknown grouped model: %v", err)
	}
	if threads, err := store.ListThreads(testProject); err != nil || len(threads) != 2 {
		t.Fatalf("failed validation created a worker: %v %v", threads, err)
	}
	for _, pair := range [][2]string{{"claude", ""}, {"claude", "opus"}, {"agy", "group-low"}} {
		result := toolCall(t, o, coord.ID, coord.Role, "spawn_worker_thread", map[string]any{
			"title": "Inspect", "workspace_mode": "shared", "brief": "", "driver": pair[0], "model": pair[1],
		})
		if result["model"] != pair[1] || result["status"] != "idle" {
			t.Fatalf("spawn response: %v", result)
		}
	}
	assertNoRun(t, driver)
}

func TestWorkerModelColdCache(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	probe := filepath.Join(home, "probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\n: > \"$0.called\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ClaudeBin: probe, CodexBin: probe, PiBin: probe, AgyBin: probe}
	o.cachedDrivers = cfg.CachedDrivers
	o.isDriverAvailable = cfg.IsDriverAvailable
	o.validateWorkerModel = cfg.ValidateWorkerModel
	o.validateModelEffort = cfg.IsValidModelEffort
	spawn := func(runtime, name string) {
		t.Helper()
		got := toolCall(t, o, coord.ID, coord.Role, "spawn_worker_thread", map[string]any{
			"title": "Inspect", "workspace_mode": "shared", "brief": "", "driver": runtime, "model": name,
		})
		if got["driver"] != runtime || got["model"] != name || got["status"] != "idle" {
			t.Fatalf("lost worker choice: %+v", got)
		}
	}
	spawn("pi", "openrouter/vendor/custom")
	spawn("pi", "kimi-coding/sample")
	spawn("pi", "custom/example")
	spawn("agy", "custom-model")
	spawn("claude", "opus[1m]")
	spawn("codex", "custom-before-cache")

	// No picker refresh. Both listed and hidden slugs come from the local file.
	cache := `{"models":[{"slug":"sample-listed","visibility":"list"},{"slug":"sample-hidden","visibility":"hide"}]}`
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0600); err != nil {
		t.Fatal(err)
	}
	spawn("codex", "sample-hidden")
	spawn("codex", "sample-listed")
	id := mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: coord.Role}
	_, err = o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", map[string]any{
		"title": "Inspect", "driver": "codex", "model": "sample-typo",
	})
	if err == nil || !strings.Contains(err.Error(), "valid models: sample-listed, sample-hidden") {
		t.Fatalf("expected cached Codex IDs, got %v", err)
	}
	if _, err := os.Stat(probe + ".called"); !os.IsNotExist(err) {
		t.Fatalf("worker validation probed a CLI: %v", err)
	}
	assertNoRun(t, driver)
}

func TestDisabledDriverBridgeAndWorkers(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	cfg := &config.Config{DisabledDrivers: []string{"claude"}, CodexBin: "/bin/sh"}
	o := f.o
	o.isDriverDisabled = cfg.IsDriverDisabled
	o.isDriverAvailable = func(name string) bool { return name == "claude" || name == "codex" }
	o.cachedDrivers = cfg.CachedDrivers
	o.SetQuotaReader(usage.NewQuotaReader(usage.QuotaOptions{DisabledDrivers: cfg.DisabledDrivers}))
	f.connect("one", 0)
	p := f.w.ProjectID
	parent := *f.w.ParentThreadID
	id := mcp.Identity{ProjectID: p, ThreadID: parent, Role: "coordinator"}
	for _, drivers := range [][]string{o.availableDrivers(), o.workerDriverChoices(p)} {
		if len(drivers) != 1 || drivers[0] != "codex" {
			t.Fatalf("choices: %v", drivers)
		}
	}
	out, err := o.DispatchMCPTool(t.Context(), id, "list_worker_runtimes", wire{"include_unavailable": true})
	f.check(err)
	inventory := out.(wire)
	bridges := inventory["bridges"].([]map[string]any)
	if len(bridges) != 1 || len(bridges[0]["drivers"].([]model.BridgeDriverCapability)) != 0 {
		t.Fatalf("bridge inventory: %v", bridges)
	}
	if len(inventory["drivers"].([]config.DriverOption)) != 3 {
		t.Fatal("lost unavailable drivers")
	}
	for _, q := range inventory["quota"].([]usage.Quota) {
		if q.Driver == "claude" {
			t.Fatal("disabled quota")
		}
	}
	banned := ComparisonRuntime{Driver: "claude", Model: "example"}
	other := ComparisonRuntime{Driver: "codex", Model: "sample"}
	for _, bridge := range []string{"local", f.id} {
		_, err = o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", wire{"title": "Test", "driver": "claude", "model": "example", "bridge": bridge, "workspace_mode": "shared"})
		if !errors.Is(err, ErrDriverUnavailable) {
			t.Fatalf("spawn on %s: %v", bridge, err)
		}
		banned.Bridge = bridge
		_, err = o.CompareWorkers(t.Context(), p, parent, ComparisonRequest{Prompt: "test", Candidates: []ComparisonRuntime{banned, other}})
		if !errors.Is(err, ErrDriverUnavailable) {
			t.Fatalf("compare on %s: %v", bridge, err)
		}
	}
	banned.Bridge = ""
	for _, pair := range [][2]ComparisonRuntime{{banned, other}, {other, banned}} {
		_, err = o.CreateProjectTask(t.Context(), p, parent, TaskRequest{Title: "test", Brief: "test", Writer: pair[0], Reviewer: pair[1]})
		if !errors.Is(err, ErrDriverUnavailable) {
			t.Fatalf("task: %v", err)
		}
	}
	seconds := 3600
	_, err = o.SaveSchedule(p, "", 0, model.ScheduleConfig{Name: "test", Trigger: "interval", Interval: &seconds, Driver: "claude", Model: "example"})
	if !errors.Is(err, model.ErrScheduleInvalid) {
		t.Fatalf("schedule: %v", err)
	}
	if alt := o.alternative(model.Runtime{Driver: "codex"}, model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "claude"}}}, nil, time.Now()); alt != nil || f.local.Load() != 0 {
		t.Fatal("looked up disabled fallback")
	}
	if _, err = o.SubmitUserMessage(t.Context(), f.w.ID, "hello", "user", nil, "", "", "queue"); !errors.Is(err, ErrDriverUnavailable) {
		t.Fatalf("historical turn: %v", err)
	}
}
