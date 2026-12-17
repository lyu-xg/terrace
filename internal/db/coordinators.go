package db

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/lyu-xg/terrace/internal/model"
)

func migratePeerCoordinators(tx *sql.Tx) error {
	_, err := tx.Exec(`
		ALTER TABLE threads ADD COLUMN is_default INTEGER NOT NULL DEFAULT 0
			CHECK (is_default=0 OR (is_default=1 AND role='coordinator'));
		UPDATE threads SET is_default=1 WHERE rowid IN
			(SELECT MIN(rowid) FROM threads WHERE role='coordinator' GROUP BY project_id);
		UPDATE threads SET status=CASE WHEN EXISTS (
			SELECT 1 FROM thread_requests WHERE thread_id=threads.id AND status='pending' AND owner='user'
		) THEN 'waiting_user' ELSE 'idle' END WHERE is_default=1 AND status='resolved';
		INSERT INTO threads (id, project_id, role, title, is_default, workdir, driver, model, effort, created_at, updated_at)
			SELECT 'thr_' || lower(hex(randomblob(6))), id, 'coordinator', 'Coordinator', 1,
				workspace_path, coordinator_driver, coordinator_model, coordinator_effort, created_at, updated_at
			FROM projects p WHERE NOT EXISTS (SELECT 1 FROM threads WHERE project_id=p.id AND is_default=1);
		CREATE UNIQUE INDEX idx_threads_default_coordinator ON threads(project_id) WHERE is_default=1;
		ALTER TABLE pending_coordinator_updates ADD COLUMN target_thread_id TEXT NOT NULL DEFAULT '';
		UPDATE pending_coordinator_updates AS u SET target_thread_id=COALESCE(
			(SELECT m.thread_id FROM messages m JOIN threads t ON t.id=m.thread_id
			 WHERE m.id=json_extract(u.payload_json,'$.DeliveryMessageID') AND t.project_id=u.project_id
			 AND t.role='coordinator'),
			(SELECT id FROM threads WHERE project_id=u.project_id AND is_default=1));
		CREATE INDEX idx_coordinator_updates_target ON pending_coordinator_updates(target_thread_id);`)
	return err
}

func requireActiveCoordinator(q queryer, projectID, id string) error {
	var valid bool
	err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE id=? AND project_id=? AND role='coordinator' AND status!='resolved')",
		id, projectID).Scan(&valid)
	if err == nil && !valid {
		return errors.New("Coordinator is no longer active in this project")
	}
	return err
}

// An answer or dismissal cannot adopt a worker as a side effect.
func requireWorkerOwner(q queryer, threadID, coordinatorID string) error {
	var valid bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM threads w JOIN threads c ON c.project_id=w.project_id
		WHERE w.id=? AND w.role='worker' AND c.id=? AND c.role='coordinator' AND c.status!='resolved'
		AND (w.parent_thread_id=c.id OR (w.parent_thread_id IS NULL AND c.is_default=1)))`,
		threadID, coordinatorID).Scan(&valid)
	if err == nil && !valid {
		return model.ErrRequestUnavailable
	}
	return err
}

// assignWorker runs inside the enqueue transaction. A report already in a
// transcript stays with that transcript until the receiving turn acknowledges it.
func assignWorker(q queryer, turn model.QueuedTurn) error {
	if err := requireActiveCoordinator(q, turn.ProjectID, turn.AssignmentCoordinatorID); err != nil {
		return err
	}
	var current, title string
	err := q.QueryRow(`SELECT COALESCE(c.id,''), COALESCE(c.title,'') FROM threads w
		LEFT JOIN threads c ON c.id=w.parent_thread_id AND c.project_id=w.project_id AND c.role='coordinator'
		WHERE w.id=? AND w.project_id=? AND w.role='worker'`, turn.ThreadID, turn.ProjectID).Scan(&current, &title)
	if err != nil || current == turn.AssignmentCoordinatorID {
		return err
	}
	if current != "" && !turn.Adopt {
		return fmt.Errorf("worker belongs to %s (%s); set adopt to true to take ownership", title, current)
	}
	if _, err := q.Exec("UPDATE threads SET parent_thread_id=?, updated_at=? WHERE id=?", turn.AssignmentCoordinatorID, now(), turn.ThreadID); err != nil {
		return err
	}
	_, err = q.Exec(`UPDATE pending_coordinator_updates SET target_thread_id=? WHERE worker_thread_id=?
		AND COALESCE(json_extract(payload_json,'$.DeliveryMessageID'),'')=''`, turn.AssignmentCoordinatorID, turn.ThreadID)
	return err
}

func (d *Database) CheckCoordinatorLifecycle(threadID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return checkCoordinatorLifecycle(d.conn, threadID)
}

func checkCoordinatorLifecycle(q queryer, threadID string) error {
	var isDefault, busy bool
	err := q.QueryRow(`SELECT c.is_default,
		EXISTS(SELECT 1 FROM threads w WHERE w.parent_thread_id=c.id AND w.project_id=c.project_id AND w.role='worker'
			AND (w.status='running' OR EXISTS(SELECT 1 FROM detached_turns WHERE thread_id=w.id)))
		OR EXISTS(SELECT 1 FROM thread_requests r JOIN threads t ON t.id=r.thread_id WHERE r.status IN ('pending','answering')
			AND (t.id=c.id OR (t.parent_thread_id=c.id AND t.project_id=c.project_id)))
		OR EXISTS(SELECT 1 FROM pending_coordinator_updates WHERE target_thread_id=c.id)
		OR EXISTS(SELECT 1 FROM peer_exchanges WHERE sender=c.id OR receiver=c.id)
        OR EXISTS(SELECT 1 FROM federation_links WHERE thread_id=c.id AND revoked_at='')
		FROM threads c WHERE c.id=? AND c.role='coordinator'`, threadID).Scan(&isDefault, &busy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case isDefault:
		return model.ErrDefaultCoordinator
	case busy:
		return model.ErrCoordinatorInUse
	}
	return nil
}
