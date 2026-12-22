package db

import (
	"database/sql"
	"encoding/json"

	"github.com/lyu-xg/terrace/internal/model"
)

func migrateThreadRequests(tx *sql.Tx) error {
	if _, err := tx.Exec(`
		CREATE TABLE thread_requests (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
			kind TEXT NOT NULL CHECK (kind IN ('clarification', 'authorization', 'dependency', 'review')),
			owner TEXT NOT NULL CHECK (owner IN ('user', 'coordinator', 'sibling')),
			question TEXT NOT NULL,
			source_message_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'answering', 'completed', 'dismissed')),
			resolution_summary TEXT NOT NULL DEFAULT '',
			notify_coordinator INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE INDEX idx_thread_requests_project_status ON thread_requests(project_id, status, updated_at DESC);
		CREATE INDEX idx_thread_requests_thread_status ON thread_requests(thread_id, status);
		CREATE UNIQUE INDEX idx_thread_requests_open ON thread_requests(thread_id) WHERE status IN ('pending', 'answering');
	`); err != nil {
		return err
	}
	if err := addColumn(tx, "messages", "hidden_context", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumn(tx, "queued_turns", "hidden_context", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return addColumn(tx, "queued_turns", "request_id", "TEXT NOT NULL DEFAULT ''")
}

func migrateCoordinatorUpdates(tx *sql.Tx) error {
	_, err := tx.Exec(`
		CREATE TABLE pending_coordinator_updates (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			worker_thread_id TEXT NOT NULL,
			request_id TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		CREATE INDEX idx_coordinator_updates_project ON pending_coordinator_updates(project_id);
	`)
	return err
}

// The old Coordinator tool put local integrations in the user's inbox.
// Dismiss those pending reviews at startup while preserving genuine requests.
func retireLegacyLandRequests(tx *sql.Tx) error {
	const pendingLand = `kind='review' AND action='land' AND owner='user' AND status='pending'`
	timestamp := now()
	if _, err := tx.Exec(`UPDATE threads AS thread SET status='done',
		last_summary=CASE WHEN last_summary=request.question THEN '' ELSE last_summary END, updated_at=?
		FROM (SELECT thread_id, question FROM thread_requests WHERE `+pendingLand+`) AS request
		WHERE thread.id=request.thread_id AND thread.status='waiting_user'`, timestamp); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE thread_requests SET status='dismissed', updated_at=?,
		resolution_summary='Local branch review moved to the Coordinator' WHERE `+pendingLand, timestamp)
	return err
}

const requestInsertColumns = `id, project_id, thread_id, kind, owner, question, source_message_id,
	status, resolution_summary, notify_coordinator, created_at, updated_at, action`

const requestColumns = requestInsertColumns + `,cause_json,channel_origin_json,choices_json`

func scanThreadRequest(s scanner) (model.ThreadRequest, error) {
	var req model.ThreadRequest
	var cause, origin, choices string
	err := s.Scan(&req.ID, &req.ProjectID, &req.ThreadID, &req.Kind, &req.Owner, &req.Question, &req.SourceMessageID,
		&req.Status, &req.ResolutionSummary, &req.NotifyCoordinator, &req.CreatedAt, &req.UpdatedAt, &req.Action, &cause, &origin, &choices)
	if err == nil {
		err = readCause(cause, &req.Cause)
	}
	if err == nil {
		err = readChannelOrigin(origin, &req.ChannelOrigin)
		if choices != "" {
			req.Choice = readChoice(req.ID, choices)
		}
	}
	return req, err
}

func getOpenRequest(q queryer, threadID string) (*model.ThreadRequest, error) {
	req, err := one(q.QueryRow("SELECT "+requestColumns+" FROM thread_requests WHERE thread_id=? AND status IN ('pending', 'answering')", threadID), scanThreadRequest)
	if err == nil && req != nil && req.Kind == "authorization" {
		req.Approval, err = getApproval(q, threadID, req.ID)
	}
	return req, err
}

func (d *Database) UpsertThreadRequest(req model.ThreadRequest, update model.PendingCoordinatorUpdate) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		t, err := getThread(tx, req.ThreadID)
		if err != nil {
			return nil, err
		}
		if t == nil || t.ProjectID != req.ProjectID || t.Role != "worker" || t.Status == "resolved" {
			return nil, model.ErrRequestUnavailable
		}
		if req.SourceMessageID != "" {
			var sourceExists bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM messages WHERE id=? AND thread_id=?)",
				req.SourceMessageID, req.ThreadID).Scan(&sourceExists); err != nil {
				return nil, err
			}
			if !sourceExists {
				return nil, ErrMessageNotFound
			}
		}
		if req.Kind == "authorization" {
			req.Owner = "coordinator"
		}
		now := now()
		prev := t.PendingRequest
		if prev != nil && (prev.Approval != nil || (req.Kind == "authorization" && prev.NeedsUserInput())) {
			return nil, model.ErrRequestUnavailable
		}
		if prev != nil && prev.Status == "pending" && prev.Question == req.Question &&
			prev.Kind == req.Kind && prev.Action == req.Action && prev.Owner == req.Owner && prev.SourceMessageID == req.SourceMessageID {
			return t, nil
		}
		if prev != nil && prev.Kind == "authorization" && prev.Owner == "coordinator" && prev.SourceMessageID == req.SourceMessageID {
			return nil, model.ErrRequestUnavailable
		}
		if prev != nil {
			if err := dismissReplacedRequest(tx, prev.ID, now); err != nil {
				return nil, err
			}
		}
		return insertWorkerRequest(tx, t, req, update, now)
	})
}

// Persist the blocker and its delivery together. An authorization handoff
// never enters the user inbox, even for callers outside MCP.
func insertWorkerRequest(tx *sql.Tx, worker *model.Thread, req model.ThreadRequest, update model.PendingCoordinatorUpdate, now string) (*model.Thread, error) {
	if req.Kind == "authorization" {
		req.Owner = "coordinator"
		req.NotifyCoordinator = true
		// Unassigned workers belong to the project default. Never forward a
		// sensitive ask to a different Coordinator on a broken assignment.
		if worker.ParentThreadID != nil {
			if err := requireActiveCoordinator(tx, worker.ProjectID, *worker.ParentThreadID); err != nil {
				return nil, err
			}
		} else {
			owner, err := defaultCoordinator(tx, worker.ProjectID)
			if err != nil {
				return nil, err
			}
			if owner == nil || owner.Status == "resolved" {
				return nil, model.ErrRequestUnavailable
			}
		}
		if update.PayloadJSON == "" {
			payload, err := json.Marshal(model.WorkerUpdatePayload{Body: "Worker " + req.ThreadID + " is blocked on authorization. " + req.Question})
			if err != nil {
				return nil, err
			}
			update.PayloadJSON = string(payload)
		}
	}
	req.ID = newID("req")
	if _, err := tx.Exec(`INSERT INTO thread_requests (`+requestInsertColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', '', ?, ?, ?, ?)`,
		req.ID, req.ProjectID, req.ThreadID, req.Kind, req.Owner, req.Question, req.SourceMessageID,
		req.NotifyCoordinator, now, now, req.Action); err != nil {
		return nil, err
	}
	if err := snapshotRequestContext(tx, req.ID); err != nil {
		return nil, err
	}
	if update.PayloadJSON != "" {
		update.ProjectID, update.WorkerThreadID, update.RequestID = req.ProjectID, req.ThreadID, req.ID
		if err := insertCoordinatorUpdate(tx, update); err != nil {
			return nil, err
		}
	}
	status := "running"
	if req.Owner == "user" {
		status = "waiting_user"
	}
	return updateThread(tx, req.ThreadID, model.ThreadPatch{Status: &status, LastSummary: &req.Question})
}

func (d *Database) FinishPendingRequest(threadID, requestID, status, nextThreadStatus, summary string) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		changed, err := affected(tx.Exec(`UPDATE thread_requests SET status=?, resolution_summary=?, updated_at=?
			WHERE thread_id=? AND id=? AND (status='pending' OR
				(status='answering' AND ?='dismissed' AND EXISTS (SELECT 1 FROM threads
					WHERE id=thread_requests.thread_id AND role='worker' AND status IN ('idle','done','waiting_user','error'))
				AND NOT EXISTS (SELECT 1 FROM queued_turns WHERE thread_id=thread_requests.thread_id AND request_id=thread_requests.id)))
			AND (?!='dismissed' OR NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=thread_requests.thread_id)
				OR EXISTS (SELECT 1 FROM threads WHERE id=thread_requests.thread_id AND role='coordinator'))
			AND NOT EXISTS (SELECT 1 FROM approvals WHERE request_id=thread_requests.id)`, status, summary, now(), threadID, requestID, status, status))
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, model.ErrRequestUnavailable
		}
		if status == "dismissed" {
			if err := discardRequestUpdates(tx, requestID); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec("UPDATE threads SET status=?, updated_at=? WHERE id=? AND status='waiting_user'",
			nextThreadStatus, now(), threadID); err != nil {
			return nil, err
		}
		return getThread(tx, threadID)
	})
}

func dismissReplacedRequest(q queryer, requestID, timestamp string) error {
	// A changed ask must never accept replies or dismissals for its predecessor.
	if _, err := q.Exec(`UPDATE thread_requests SET status='dismissed', resolution_summary='Replaced by a newer request',
		updated_at=? WHERE id=?`, timestamp, requestID); err != nil {
		return err
	}
	return discardRequestUpdates(q, requestID)
}

func discardRequestUpdates(q queryer, requestID string) error {
	_, err := q.Exec("DELETE FROM pending_coordinator_updates WHERE request_id=?", requestID)
	return err
}

func resolveAnswer(q queryer, messageID string, resolution model.RequestResolution) error {
	changed, err := affected(q.Exec(`UPDATE thread_requests SET status=?, resolution_summary=?, updated_at=?
		WHERE id=? AND status=? AND thread_id=(SELECT thread_id FROM messages WHERE id=?)`,
		resolution.Status, resolution.Summary, now(), resolution.RequestID, resolution.ExpectedStatus, messageID))
	if err != nil {
		return err
	}
	if !changed {
		// A repeated finalization after a successful commit is harmless.
		var alreadyApplied bool
		err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM thread_requests
			WHERE id=? AND status=? AND thread_id=(SELECT thread_id FROM messages WHERE id=?))`,
			resolution.RequestID, resolution.Status, messageID).Scan(&alreadyApplied)
		if err != nil {
			return err
		}
		if !alreadyApplied {
			return model.ErrRequestUnavailable
		}
		return nil
	}
	if resolution.Status == "pending" {
		if _, err := q.Exec("UPDATE threads SET status='waiting_user' WHERE id=(SELECT thread_id FROM thread_requests WHERE id=? AND owner='user')",
			resolution.RequestID); err != nil {
			return err
		}
	}
	if resolution.Update != nil {
		return insertCoordinatorUpdate(q, *resolution.Update)
	}
	return nil
}

func insertCoordinatorUpdate(q queryer, update model.PendingCoordinatorUpdate) error {
	_, err := q.Exec(`INSERT INTO pending_coordinator_updates (id, project_id, worker_thread_id, request_id, payload_json, created_at, target_thread_id)
		VALUES (?, ?, ?, ?, ?, ?, COALESCE(
			(SELECT c.id FROM threads w JOIN threads c ON c.id=w.parent_thread_id AND c.project_id=w.project_id
			 WHERE w.id=? AND w.project_id=? AND c.role='coordinator'),
			(SELECT id FROM threads WHERE project_id=? AND is_default=1)))`, defaultString(update.ID, newID("update")), update.ProjectID,
		update.WorkerThreadID, update.RequestID, update.PayloadJSON, now(), update.WorkerThreadID, update.ProjectID, update.ProjectID)
	return err
}

func (d *Database) ListCoordinatorUpdateTargets(projectID string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (string, error) {
		var id string
		err := s.Scan(&id)
		return id, err
	}, "SELECT DISTINCT target_thread_id FROM pending_coordinator_updates WHERE project_id=? ORDER BY target_thread_id", projectID)
}

func (d *Database) ListCoordinatorUpdates(targetID string) ([]model.PendingCoordinatorUpdate, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.PendingCoordinatorUpdate, error) {
		var item model.PendingCoordinatorUpdate
		err := s.Scan(&item.ID, &item.ProjectID, &item.TargetThreadID, &item.WorkerThreadID, &item.RequestID, &item.PayloadJSON, &item.CreatedAt, &item.DeliveryMessageID)
		return item, err
	}, `SELECT id, project_id, target_thread_id, worker_thread_id, request_id, payload_json, created_at,
		COALESCE(json_extract(payload_json, '$.DeliveryMessageID'), '')
		FROM pending_coordinator_updates WHERE target_thread_id=? ORDER BY rowid`, targetID)
}

// ReopenRequestAnswer restores the question if the runner claimed its reply
// but could not create an assistant message to finalize.
func (d *Database) ReopenRequestAnswer(threadID, requestID string) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		a, err := getApproval(tx, threadID, requestID)
		if err != nil {
			return nil, err
		}
		if a != nil && a.Decision != "" {
			_, err := tx.Exec(`UPDATE thread_requests SET status='completed', resolution_summary=?, updated_at=?
				WHERE id=? AND status='answering'`, approvalDeliveryInterrupted, now(), requestID)
			if err != nil {
				return nil, err
			}
			status := "error"
			return updateThread(tx, threadID, model.ThreadPatch{Status: &status})
		}
		changed, err := affected(tx.Exec(`UPDATE thread_requests SET status='pending', updated_at=?
			WHERE id=? AND thread_id=? AND status='answering'`, now(), requestID, threadID))
		if err != nil || !changed {
			return nil, err
		}
		status := "idle"
		if req, err := getOpenRequest(tx, threadID); err != nil {
			return nil, err
		} else if req.NeedsUserInput() {
			status = "waiting_user"
		}
		return updateThread(tx, threadID, model.ThreadPatch{Status: &status})
	})
}
