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

func (d *Database) AddPairing(hash, name string, expires time.Time) error {
	_, err := d.conn.Exec("INSERT INTO runner_pairings VALUES(?,?,?)", hash, name, expires.Unix())
	return err
}

// Both consuming the code and registering the presented TLS identity commit or neither does.
func (d *Database) PairRunner(hash, cert string) (string, error) {
	return transaction(d.conn, func(tx *sql.Tx) (string, error) {
		var name string
		if err := tx.QueryRow("DELETE FROM runner_pairings WHERE hash=? AND expires>? RETURNING name", hash, time.Now().Unix()).Scan(&name); err != nil {
			return "", err
		}
		id := newID("run")
		_, err := tx.Exec("INSERT INTO runners(id,name,cert_hash) VALUES(?,?,?)", id, name, cert)
		return id, err
	})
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

func (d *Database) PlaceRunner(thread, id string) error {
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		var old string
		err := tx.QueryRow("SELECT runner_id FROM runner_workers WHERE thread_id=?", thread).Scan(&old)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, err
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
