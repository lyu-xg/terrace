package db

import (
	"errors"
	"github.com/lyu-xg/terrace/internal/model"
	"sync"
	"testing"
)

func removeComparisonMigration(t *testing.T, d *Database) {
	t.Helper()
	removeAutoBindTopicModeMigration(t, d)
	_, err := d.conn.Exec(`DROP TABLE worker_comparison_candidates; DROP TABLE worker_comparisons; DELETE FROM schema_migrations WHERE version>=49`)
	check(t, err)
}

func comparisonFixture(t *testing.T, d *Database) (model.WorkerComparison, []model.Thread) {
	t.Helper()
	p, parent := createProject(t, d)
	g := model.WorkerComparison{ProjectID: p.ID, ParentThreadID: parent.ID, Title: "Review", Prompt: "Review this", Blind: true, Snapshot: model.ComparisonSnapshot{Context: "shared"}}
	w := model.Thread{Role: "worker", ProjectID: p.ID, ParentThreadID: &parent.ID, Driver: "codex", Model: "a", WorkspaceMode: "shared", AccessMode: model.AccessReadOnly, PinRuntime: true}
	workers := []model.Thread{w, w}
	workers[1].Model = "b"
	return g, workers
}

func TestComparisonMigration49(t *testing.T) {
	d := openTestDB(t)
	g, workers := comparisonFixture(t, d)
	removeComparisonMigration(t, d)
	var n int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n))
	equal(t, n, 48)
	check(t, d.migrate())
	check(t, d.migrate())
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n))
	equal(t, n, autoBindTopicModeVersion)
	check(t, d.conn.QueryRow("PRAGMA foreign_keys").Scan(&n))
	equal(t, n, 1)
	workers[1].ID = "same"
	workers[0].ID = "same"
	if _, err := d.CreateComparison(g, workers); err == nil {
		t.Fatal("accepted duplicate thread")
	}
	threads, err := d.ListThreads(g.ProjectID)
	check(t, err)
	equal(t, len(threads), 1)
	workers[1].ID = ""
	created, err := d.CreateComparison(g, workers)
	check(t, err)
	equal(t, created.Snapshot.Context, "shared")
	equal(t, created.Candidates[1].BlindLabel, "Candidate B")
	deleted, err := d.DeleteThread(workers[1].ID)
	check(t, err)
	equal(t, deleted, true)
	got, err := d.GetComparison(created.ID, false)
	check(t, err)
	equal(t, len(got.Candidates), 1)
	deleted, err = d.DeleteProject(g.ProjectID)
	check(t, err)
	equal(t, deleted, true)
	_, err = d.GetComparison(created.ID, false)
	if !errors.Is(err, model.ErrComparisonNotFound) {
		t.Fatal(err)
	}
	check(t, d.conn.QueryRow("SELECT count(*) FROM worker_comparison_candidates").Scan(&n))
	equal(t, n, 0)
	check(t, d.conn.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&n))
	equal(t, n, 0)
}

func TestComparisonOutboxAndResolution(t *testing.T) {
	d := openTestDB(t)
	g, workers := comparisonFixture(t, d)
	created, err := d.CreateComparison(g, workers)
	check(t, err)
	var wg sync.WaitGroup
	for range 3 {
		for _, w := range workers {
			wg.Go(func() {
				_, err := d.FinishComparisonCandidate(created.ID, w.ID, "done", func(model.WorkerComparison) string { return "ready" })
				if err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	updates, err := d.ListCoordinatorUpdates(g.ParentThreadID)
	check(t, err)
	equal(t, len(updates), 1)
	_, err = d.ResolveComparison(created.ID, "unknown", "", true)
	if !errors.Is(err, model.ErrComparisonWinner) {
		t.Fatal(err)
	}
	resolved, err := d.ResolveComparison(created.ID, "none", "no preference", true)
	check(t, err)
	equal(t, resolved.Status, "resolved")
	equal(t, resolved.WinnerLabel, "none")
	for _, w := range workers {
		thread, err := d.GetThread(w.ID)
		check(t, err)
		equal(t, thread.Status, "resolved")
	}
}
