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
