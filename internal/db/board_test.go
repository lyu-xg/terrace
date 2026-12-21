package db

import (
	"errors"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeBoardMigration(t *testing.T, d *Database) {
	removeBridgeMigration(t, d)
	t.Helper()
	_, err := d.conn.Exec(`DROP TABLE project_boards; DELETE FROM schema_migrations WHERE version=46`)
	check(t, err)
}

func TestProjectBoardUpgradeFrom45(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	removeBoardMigration(t, d)
	var n int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n))
	equal(t, n, autoBindRunningModeVersion)
	check(t, d.migrate())
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n))
	equal(t, n, workerComparisonsVersion)
	b, err := d.GetProjectBoard(p.ID)
	check(t, err)
	equal(t, b, model.Board{ProjectID: p.ID, ScopeKind: "project", Title: "Status Board", MaxBytes: 65536})
	check(t, d.conn.QueryRow("SELECT count(*) FROM project_boards").Scan(&n))
	equal(t, n, 0)
	for _, scope := range [][2]string{{"project", "x"}, {"thread", ""}, {"other", ""}} {
		if _, err := d.conn.Exec("INSERT INTO project_boards(project_id,scope_kind,scope_id) VALUES(?,?,?)", p.ID, scope[0], scope[1]); err == nil {
			t.Fatalf("accepted %v", scope)
		}
	}
	_, err = d.GetProjectBoard("missing")
	equal(t, err, model.ErrProjectNotFound)
	_, _, err = d.UpdateProjectBoard("missing", model.BoardUpdate{})
	equal(t, err, model.ErrProjectNotFound)
	_, _, err = d.UpdateProjectBoard(p.ID, model.BoardUpdate{Content: "first"})
	check(t, err)
	_, err = d.DeleteProject(p.ID)
	check(t, err)
	check(t, d.conn.QueryRow("SELECT count(*) FROM project_boards").Scan(&n))
	equal(t, n, 0)
}

func TestProjectBoardCAS(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	results := make(chan error, 2)
	for _, content := range []string{"first", "second"} {
		go func() {
			_, _, err := d.UpdateProjectBoard(p.ID, model.BoardUpdate{Content: content, Title: pointer(" Release\n [v1.2.23] "), UpdatedByKind: "user"})
			results <- err
		}()
	}
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	check(t, b)
	current, err := d.GetProjectBoard(p.ID)
	check(t, err)
	var conflict *model.BoardConflictError
	if !errors.As(a, &conflict) || conflict.Current != current || current.Title != "Release [v1.2.23]" || current.Version != 1 {
		t.Fatalf("concurrent writes: %v %+v", a, current)
	}
	same, changed, err := d.UpdateProjectBoard(p.ID, model.BoardUpdate{Content: current.Content, ExpectedVersion: 1})
	check(t, err)
	equal(t, changed, false)
	equal(t, same, current)
	clear, changed, err := d.UpdateProjectBoard(p.ID, model.BoardUpdate{ExpectedVersion: 1})
	check(t, err)
	equal(t, changed, true)
	equal(t, clear.Version, 2)
	forced, changed, err := d.UpdateProjectBoard(p.ID, model.BoardUpdate{Force: true})
	check(t, err)
	equal(t, changed, true)
	equal(t, forced.Version, 3)
}

func TestProjectBoardLimits(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	for _, in := range []model.BoardUpdate{
		{Content: "\xff"}, {Content: "\x00"}, {Title: pointer("a\x00b")}, {Title: pointer("\xff")},
		{Title: pointer(strings.Repeat("例", 121))}, {Content: strings.Repeat("é", 32769)},
	} {
		if _, _, err := d.UpdateProjectBoard(p.ID, in); err == nil {
			t.Fatal("accepted invalid board")
		}
	}
	b, _, err := d.UpdateProjectBoard(p.ID, model.BoardUpdate{Content: strings.Repeat("é", 32768), Title: pointer(strings.Repeat("例", 120))})
	check(t, err)
	equal(t, b.SizeBytes, 65536)
	equal(t, b.Version, 1)
}
