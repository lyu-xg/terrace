package db

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeRunnerMigration(t *testing.T, d *Database) {
	t.Helper()
	_, err := d.conn.Exec(`DROP TABLE runner_workers;
 DROP TABLE runners;
 DROP TABLE runner_pairings;
 DELETE FROM schema_migrations WHERE version=?`, runnerVersion)
	check(t, err)
}

func TestRunnerUpgradeAndPairing(t *testing.T) {
	d := openTestDB(t)
	removeRunnerMigration(t, d)
	check(t, d.migrate())
	check(t, d.migrate())
	check(t, d.AddPairing("expired", "fixture", time.Now().Add(-time.Minute)))
	if _, _, err := d.PairRunner("expired", "fixture-key"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("expired pairing did not fail closed")
	}
	check(t, d.AddPairing("valid", "fixture", time.Now().Add(time.Minute)))
	pending, err := d.PendingPairings()
	check(t, err)
	if len(pending) != 1 || pending[0].Name != "fixture" {
		t.Fatalf("pending pairings = %+v, want only the live code", pending)
	}
	var stored int
	check(t, d.conn.QueryRow("SELECT COUNT(*) FROM runner_pairings").Scan(&stored))
	if stored != 1 {
		t.Fatalf("expired code kept after a new code: %d rows", stored)
	}
	id, name, err := d.PairRunner("valid", "fixture-key")
	check(t, err)
	if name != "fixture" {
		t.Fatalf("paired name = %q", name)
	}
	if pending, err = d.PendingPairings(); err != nil || len(pending) != 0 {
		t.Fatalf("consumed code still pending: %+v %v", pending, err)
	}
	check(t, d.RevokeRunner(id))
	if _, err = d.AuthenticateRunner("fixture-key"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("revoked runner retained access")
	}
}

func TestRunnerUpgradeFrom40(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	d, err := Open(path, "")
	check(t, err)
	removeRunnerMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, 40)
	p, coord, err := d.CreateProject(model.Project{Name: "Meadow", WorkerFallback: model.FallbackPolicy{Enabled: true}})
	check(t, err)
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "worker", WorkspaceMode: "worktree", Driver: "codex"})
	check(t, err)
	_, err = d.conn.Exec("INSERT INTO peer_root_budgets VALUES ('fixture',64)")
	check(t, err)
	check(t, d.Close())

	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	var count, used int
	check(t, d.conn.QueryRow("SELECT max(version),count(*) FROM schema_migrations").Scan(&version, &count))
	equal(t, version, 41)
	equal(t, count, 41)
	check(t, d.conn.QueryRow("SELECT used FROM peer_root_budgets WHERE root_id='fixture'").Scan(&used))
	equal(t, used, 64)
	saved, err := d.GetProject(p.ID)
	check(t, err)
	if !saved.WorkerFallback.Enabled || saved.CoordinatorFallback.Enabled {
		t.Fatal("changed quota fallback policy")
	}
	for _, thread := range []string{coord.ID, w.ID} {
		id, dirty, err := d.RunnerPlacement(thread)
		check(t, err)
		if id != "" || dirty {
			t.Fatal("upgrade changed local placement")
		}
	}
}

func TestRunnerPlacementRequiresCurrentSourceAndSyncState(t *testing.T) {
	d := openTestDB(t)
	p, _, err := d.CreateProject(model.Project{Name: "Sample"})
	check(t, err)
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID})
	check(t, err)
	for _, id := range []string{"first", "second"} {
		_, err = d.conn.Exec("INSERT INTO runners(id, name, cert_hash) VALUES (?, ?, ?)", id, id, id)
		check(t, err)
	}
	check(t, d.PlaceRunner(w.ID, "first", "", false))
	_, err = d.conn.Exec("UPDATE threads SET remote_session_id='original' WHERE id=?", w.ID)
	check(t, err)
	check(t, d.SetRunnerUnsynced(w.ID, "first", true))
	stale := func(source string, ack bool) {
		t.Helper()
		if err := d.PlaceRunner(w.ID, "second", source, ack); !errors.Is(err, ErrRunnerPlacementChanged) {
			t.Fatalf("stale placement returned %v", err)
		}
	}
	stale("first", false)
	stale("other", true)
	check(t, d.PlaceRunner(w.ID, "first", "first", true))
	id, dirty, err := d.RunnerPlacement(w.ID)
	check(t, err)
	equal(t, id, "first")
	equal(t, dirty, true)
	saved, err := d.GetThread(w.ID)
	check(t, err)
	equal(t, saved.RemoteSessionID, "original")

	check(t, d.SetRunnerUnsynced(w.ID, "first", false))
	stale("first", true)
	check(t, d.SetRunnerUnsynced(w.ID, "first", true))
	check(t, d.PlaceRunner(w.ID, "second", "first", true))
	id, dirty, err = d.RunnerPlacement(w.ID)
	check(t, err)
	equal(t, id, "second")
	equal(t, dirty, false)
	saved, err = d.GetThread(w.ID)
	check(t, err)
	equal(t, saved.RemoteSessionID, "")
	stale("first", false)
}
