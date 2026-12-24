package db

import (
	"database/sql"

	"github.com/lyu-xg/terrace/internal/model"
)

func migrateLandQueue(tx *sql.Tx) error {
	if err := addColumn(tx, "projects", "check_cmd", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumn(tx, "threads", "landed_head", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumn(tx, "threads", "landing_head", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumn(tx, "thread_requests", "action", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	_, err := tx.Exec(`
		CREATE TABLE thread_checks (
			id TEXT PRIMARY KEY,
			thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
			head_sha TEXT NOT NULL,
			command TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('pending', 'running', 'passed', 'failed', 'unknown')),
			summary TEXT NOT NULL DEFAULT '',
			log_tail TEXT NOT NULL DEFAULT '' CHECK (length(CAST(log_tail AS BLOB)) <= 4096),
			started_at TEXT NOT NULL,
			finished_at TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX idx_thread_checks_thread ON thread_checks(thread_id);
	`)
	return err
}

func (d *Database) LatestThreadCheck(threadID string) (*model.ThreadCheck, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return one(d.conn.QueryRow(`SELECT id, thread_id, head_sha, command, status, summary, log_tail, started_at, finished_at
		FROM thread_checks WHERE thread_id=? ORDER BY rowid DESC LIMIT 1`, threadID), func(s scanner) (model.ThreadCheck, error) {
		var c model.ThreadCheck
		err := s.Scan(&c.ID, &c.ThreadID, &c.HeadSHA, &c.Command, &c.Status, &c.Summary, &c.LogTail, &c.StartedAt, &c.FinishedAt)
		return c, err
	})
}

func (d *Database) StartThreadCheck(c model.ThreadCheck) (*model.ThreadCheck, error) {
	c.ID, c.Status, c.StartedAt = newID("check"), "running", now()
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ThreadCheck, error) {
		if c.TaskAttemptID != "" {
			if err := expectTaskRow(tx.Exec(`UPDATE project_task_attempts SET check_id=? WHERE id=? AND thread_id=? AND head_sha=? AND stage='check_cmd' AND state='running' AND check_id IS NULL`, c.ID, c.TaskAttemptID, c.ThreadID, c.HeadSHA)); err != nil {
				return nil, err
			}
		}
		_, err := tx.Exec(`INSERT INTO thread_checks (id, thread_id, head_sha, command, status, started_at)
		VALUES (?, ?, ?, ?, ?, ?)`, c.ID, c.ThreadID, c.HeadSHA, c.Command, c.Status, c.StartedAt)
		return &c, err
	})
}

func (d *Database) FinishThreadCheck(c model.ThreadCheck) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec(`UPDATE thread_checks SET status=?, summary=?, log_tail=?, finished_at=?
		WHERE id=? AND status='running'`, c.Status, c.Summary, c.LogTail, c.FinishedAt, c.ID)
	return err
}
