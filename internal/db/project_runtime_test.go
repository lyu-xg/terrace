package db

import (
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestBulkProjectRuntimeRollback(t *testing.T) {
	d := openTestDB(t)
	first, _, err := d.CreateProject(model.Project{Name: "Pebble"})
	check(t, err)
	_, _, err = d.CreateProject(model.Project{Name: "Driftwood"})
	check(t, err)
	projects, err := d.ListProjects()
	check(t, err)
	_, err = d.conn.Exec(`CREATE TRIGGER reject_second BEFORE UPDATE ON projects
 WHEN OLD.name='Driftwood' BEGIN SELECT RAISE(ABORT,'fixture failure'); END`)
	check(t, err)
	runtime := model.ProjectRuntime{Role: "worker", Driver: "codex", Model: "quartz-sample"}
	if _, err = d.UpdateProjectRuntimeDefaults(runtime, runtime.Targets(projects), true); err == nil {
		t.Fatal("expected second update to fail")
	}
	defaults, err := d.ProjectRuntimeDefaults()
	check(t, err)
	equal(t, len(defaults), 0)
	saved, err := d.GetProject(first.ID)
	check(t, err)
	if saved.WorkerModel != first.WorkerModel || saved.UpdatedAt != first.UpdatedAt {
		t.Fatal("first update was not rolled back")
	}
}

func removeRuntimeDefaultsMigration(t *testing.T, d *Database) {
	t.Helper()
	removeFallbackMigration(t, d)
	_, err := d.conn.Exec(`DROP TABLE project_runtime_defaults; DELETE FROM schema_migrations WHERE version=38`)
	check(t, err)
}

func TestRuntimeDefaultsUpgradeFrom37(t *testing.T) {
	path := t.TempDir() + "/settings.db"
	d, err := Open(path, "")
	check(t, err)
	removeRuntimeDefaultsMigration(t, d)
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	p, _, err := d.CreateProject(model.Project{Name: "Bluebell"})
	check(t, err)
	runtime := model.ProjectRuntime{Role: "worker", Driver: "codex", Model: "opal-sample", Effort: "medium"}
	targets := runtime.Targets([]model.Project{*p})
	if _, err = d.UpdateProjectRuntimeDefaults(runtime, nil, true); err != model.ErrRuntimeTargetsChanged {
		t.Fatalf("stale preview returned %v", err)
	}
	defaults, err := d.ProjectRuntimeDefaults()
	check(t, err)
	equal(t, len(defaults), 0)
	_, err = d.UpdateProjectRuntimeDefaults(runtime, targets, true)
	check(t, err)
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	defaults, err = d.ProjectRuntimeDefaults()
	check(t, err)
	equal(t, len(defaults), 1)
	equal(t, defaults[0], runtime)
	saved, err := d.GetProject(p.ID)
	check(t, err)
	equal(t, saved.WorkerEffort, runtime.Effort)
}
