package db

import (
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeFallbackMigration(t *testing.T, d *Database) {
	t.Helper()
	removeApprovalPreviewMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE projects DROP COLUMN coordinator_fallback;
		ALTER TABLE projects DROP COLUMN worker_fallback;
		ALTER TABLE threads DROP COLUMN runtime_notice;
		ALTER TABLE threads DROP COLUMN history_after;
		ALTER TABLE messages DROP COLUMN runtime_notice;
		DELETE FROM schema_migrations WHERE version IN (39,40)`)
	check(t, err)
}

func TestFallbackUpgradeFrom38(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	d, err := Open(path, "")
	check(t, err)
	p, thread, err := d.CreateProject(model.Project{Name: "Driftwood"})
	check(t, err)
	last, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user", Content: "Earlier message", Status: "done"}, nil)
	check(t, err)
	_, err = d.conn.Exec(`INSERT INTO project_runtime_defaults(role, runtime_json)
		VALUES ('worker', '{"driver":"codex","model":"fixture"}')`)
	check(t, err)
	removeFallbackMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, runtimeDefaultsVersion)
	check(t, d.Close())

	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindRunningModeVersion)
	defaults, err := d.ProjectRuntimeDefaults()
	check(t, err)
	if len(defaults) != 1 || defaults[0].Role != "worker" || defaults[0].Model != "fixture" {
		t.Fatalf("lost runtime defaults from migration 38: %+v", defaults)
	}
	saved, err := d.GetProject(p.ID)
	check(t, err)
	if saved.CoordinatorFallback.Enabled || saved.WorkerFallback.Enabled {
		t.Fatal("existing project unexpectedly opted in")
	}
	savedThread, err := d.GetThread(thread.ID)
	check(t, err)
	equal(t, savedThread.HistoryAfter, last.ID)
}
