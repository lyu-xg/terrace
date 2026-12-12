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
	if _, err = d.UpdateProjectRuntimeDefaults(runtime, runtime.Targets(projects)); err == nil {
		t.Fatal("expected second update to fail")
	}
	saved, err := d.GetProject(first.ID)
	check(t, err)
	if saved.WorkerModel != first.WorkerModel || saved.UpdatedAt != first.UpdatedAt {
		t.Fatal("first update was not rolled back")
	}
}
