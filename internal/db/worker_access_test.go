package db

import (
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeWorkerAccessMigration(t *testing.T, d *Database) {
	t.Helper()
	removeComparisonMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE threads DROP COLUMN access_mode;
 ALTER TABLE threads DROP COLUMN base_sha;
 ALTER TABLE threads DROP COLUMN pin_runtime;
 ALTER TABLE project_repos DROP COLUMN check_cmd;
 DELETE FROM schema_migrations WHERE version=48`)
	check(t, err)
}

func TestWorkerAccessMigration48(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	for _, id := range []string{"thr_regular", "thr_explain_legacy"} {
		_, err := d.CreateThread(model.Thread{ID: id, ProjectID: p.ID})
		check(t, err)
	}
	removeWorkerAccessMigration(t, d)
	check(t, d.migrate())
	check(t, d.migrate())
	for id, access := range map[string]string{"thr_regular": "write", "thr_explain_legacy": "read_only"} {
		w, err := d.GetThread(id)
		check(t, err)
		equal(t, w.AccessMode, access)
		equal(t, w.PinRuntime, false)
		equal(t, w.BaseSHA, "")
	}
	repos, err := d.ListProjectRepos(p.ID)
	check(t, err)
	equal(t, repos[0].CheckCmd, "")
	if _, err := d.CreateThread(model.Thread{ProjectID: p.ID, AccessMode: "invalid"}); err == nil {
		t.Fatal("invalid access accepted")
	}
}
