package db

import (
	"database/sql"
	"errors"
	"time"
)

const runnerVersion = 41

func migrateRunners(tx *sql.Tx) error {
	_, err := tx.Exec(`
 CREATE TABLE runner_pairings(hash TEXT PRIMARY KEY,name TEXT NOT NULL,expires INTEGER NOT NULL);
 CREATE TABLE runners(id TEXT PRIMARY KEY,name TEXT NOT NULL,cert_hash TEXT NOT NULL UNIQUE,revoked INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE runner_workers(thread_id TEXT PRIMARY KEY REFERENCES threads(id) ON DELETE CASCADE,
 runner_id TEXT NOT NULL REFERENCES runners(id), unsynced INTEGER NOT NULL DEFAULT 0);`)
	return err
}

// Adding a code also drops expired ones, so the table only holds live codes.
func (d *Database) AddPairing(hash, name string, expires time.Time) error {
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.Exec("DELETE FROM runner_pairings WHERE expires<=?", time.Now().Unix()); err != nil {
			return struct{}{}, err
		}
		_, err := tx.Exec("INSERT INTO runner_pairings VALUES(?,?,?)", hash, name, expires.Unix())
		return struct{}{}, err
	})
	return err
}

type PendingPairing struct {
	Name    string `json:"name"`
	Expires int64  `json:"expires"`
}

// PendingPairings lists unexpired codes by name and expiry only. Hashes stay private.
func (d *Database) PendingPairings() ([]PendingPairing, error) {
	rows, err := d.conn.Query("SELECT name,expires FROM runner_pairings WHERE expires>? ORDER BY expires", time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pending := []PendingPairing{}
	for rows.Next() {
		var p PendingPairing
		if err := rows.Scan(&p.Name, &p.Expires); err != nil {
			return nil, err
		}
		pending = append(pending, p)
	}
	return pending, rows.Err()
}

// Both consuming the code and registering the presented TLS identity commit or neither does.
func (d *Database) PairRunner(hash, cert string) (id, name string, err error) {
	type paired struct{ id, name string }
	out, err := transaction(d.conn, func(tx *sql.Tx) (paired, error) {
		var p paired
		if err := tx.QueryRow("DELETE FROM runner_pairings WHERE hash=? AND expires>? RETURNING name", hash, time.Now().Unix()).Scan(&p.name); err != nil {
			return p, err
		}
		p.id = newID("run")
		_, err := tx.Exec("INSERT INTO runners(id,name,cert_hash) VALUES(?,?,?)", p.id, p.name, cert)
		return p, err
	})
	return out.id, out.name, err
}

func (d *Database) AuthenticateRunner(cert string) (string, error) {
	var id string
	err := d.conn.QueryRow("SELECT id FROM runners WHERE cert_hash=? AND revoked=0", cert).Scan(&id)
	return id, err
}

func (d *Database) Runners() (map[string]string, error) {
	rows, err := d.conn.Query("SELECT id,name FROM runners WHERE revoked=0")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

// RunnerWorkerCounts counts the workers assigned to each runner.
func (d *Database) RunnerWorkerCounts() (map[string]int, error) {
	rows, err := d.conn.Query("SELECT runner_id,COUNT(*) FROM runner_workers GROUP BY runner_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		counts[id] = n
	}
	return counts, rows.Err()
}

func (d *Database) RevokeRunner(id string) error {
	_, err := d.conn.Exec("UPDATE runners SET revoked=1 WHERE id=?", id)
	return err
}

func (d *Database) RunnerPlacement(thread string) (string, bool, error) {
	var id string
	var unsynced bool
	err := d.conn.QueryRow("SELECT runner_id,unsynced FROM runner_workers WHERE thread_id=?", thread).Scan(&id, &unsynced)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, unsynced, err
}

// RunnerName also identifies a revoked machine when explaining where to recover work.
func (d *Database) RunnerName(id string) (string, error) {
	var name string
	err := d.conn.QueryRow("SELECT name FROM runners WHERE id=?", id).Scan(&name)
	return name, err
}

var ErrRunnerPlacementChanged = errors.New("Runner or sync status changed. Review the current machine and try again.")

// Compare the displayed source and acknowledgement in the same transaction
// that removes the old assignment and clears its CLI session.
func (d *Database) PlaceRunner(thread, id, source string, ackUnsynced bool) error {
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		var old string
		var unsynced bool
		err := tx.QueryRow("SELECT runner_id,unsynced FROM runner_workers WHERE thread_id=?", thread).Scan(&old, &unsynced)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, err
		}
		if old != source || unsynced != ackUnsynced {
			return struct{}{}, ErrRunnerPlacementChanged
		}
		if old == id {
			return struct{}{}, nil
		}
		if _, err = tx.Exec("DELETE FROM runner_workers WHERE thread_id=?", thread); err != nil {
			return struct{}{}, err
		}
		if id != "" {
			result, err := tx.Exec("INSERT INTO runner_workers(thread_id,runner_id) SELECT ?,id FROM runners WHERE id=? AND revoked=0", thread, id)
			if err != nil {
				return struct{}{}, err
			}
			if n, _ := result.RowsAffected(); n != 1 {
				return struct{}{}, errors.New("unknown runner")
			}
		}
		_, err = tx.Exec("UPDATE threads SET remote_session_id='' WHERE id=?", thread)
		return struct{}{}, err
	})
	return err
}

func (d *Database) SetRunnerUnsynced(thread, id string, value bool) error {
	res, err := d.conn.Exec("UPDATE runner_workers SET unsynced=? WHERE thread_id=? AND runner_id=? AND runner_id IN (SELECT id FROM runners WHERE revoked=0)", value, thread, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("runner placement changed")
	}
	return nil
}
