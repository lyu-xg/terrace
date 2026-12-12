package db

import (
	"database/sql"
	"errors"
	"testing"
	"time"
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
	if _, err := d.PairRunner("expired", "fixture-key"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("expired pairing did not fail closed")
	}
	check(t, d.AddPairing("valid", "fixture", time.Now().Add(time.Minute)))
	id, err := d.PairRunner("valid", "fixture-key")
	check(t, err)
	check(t, d.RevokeRunner(id))
	if _, err = d.AuthenticateRunner("fixture-key"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("revoked runner retained access")
	}
}
