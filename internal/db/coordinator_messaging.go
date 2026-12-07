package db

import (
	"database/sql"
	"encoding/json"

	"github.com/lyu-xg/terrace/internal/model"
)

func migrateCoordinatorMessaging(tx *sql.Tx) error {
	// v33 deleted completed exchanges. Their cumulative root usage cannot be
	// proved. Empty legacy causes therefore settle normally but cannot send.
	_, err := tx.Exec(`
		ALTER TABLE messages ADD COLUMN cause_json TEXT NOT NULL DEFAULT '';
		ALTER TABLE queued_turns ADD COLUMN cause_json TEXT NOT NULL DEFAULT '';
		ALTER TABLE queued_turns ADD COLUMN dependency_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE thread_requests ADD COLUMN cause_json TEXT NOT NULL DEFAULT '';
		ALTER TABLE thread_requests ADD COLUMN channel_origin_json TEXT NOT NULL DEFAULT '';
		UPDATE thread_requests SET channel_origin_json=coalesce((SELECT channel_origin_json FROM messages
			WHERE id=thread_requests.source_message_id AND thread_id=thread_requests.thread_id),'') WHERE status IN ('pending','answering');
		ALTER TABLE peer_exchanges ADD COLUMN cause_json TEXT NOT NULL DEFAULT '';
		ALTER TABLE peer_exchanges ADD COLUMN notify INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE peer_exchanges ADD COLUMN generation INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE peer_exchanges ADD COLUMN hop INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE peer_exchanges ADD COLUMN leg_state TEXT NOT NULL DEFAULT 'local_queued';
		UPDATE peer_exchanges SET leg_state=CASE WHEN waiting=1 THEN 'waiting_children' WHEN reply_id!='' AND started=1 THEN 'reply_running' WHEN reply_id!='' THEN 'reply_queued' WHEN started=1 THEN 'local_running' ELSE 'local_queued' END;
		CREATE INDEX idx_peer_user_cause ON messages(thread_id,json_extract(nullif(cause_json,''),'$.root_cause_id')) WHERE role='user' AND hidden_context='';
		CREATE TABLE deferred_worker_reports(message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
			queue_id TEXT NOT NULL UNIQUE, notify INTEGER NOT NULL, project_id TEXT NOT NULL, worker_id TEXT NOT NULL, payload_json TEXT NOT NULL);
		CREATE TABLE peer_root_budgets(root_id TEXT PRIMARY KEY, used INTEGER NOT NULL CHECK(used BETWEEN 1 AND 16));
		CREATE TABLE peer_sender_budgets(root_id TEXT NOT NULL,sender TEXT NOT NULL,used INTEGER NOT NULL CHECK(used BETWEEN 1 AND 4),PRIMARY KEY(root_id,sender));
		UPDATE queued_turns SET cause_json=json_object('root_cause_id',coalesce(json_extract(nullif(channel_origin_json,''),'$.delivery.causal_id'),id),'depth',0)
			WHERE sender_role='user' AND request_id='' AND hidden_context='' AND
			((channel_origin_json='' AND mode='queue') OR json_type(nullif(channel_origin_json,''),'$.source')='object')
			AND NOT EXISTS(SELECT 1 FROM detached_continuations d,json_each(d.steers) j WHERE j.value=queued_turns.id)
			AND NOT EXISTS(SELECT 1 FROM detached_turns d WHERE json_extract(d.state,'$.NativeID')=queued_turns.id
				OR EXISTS(SELECT 1 FROM json_each(d.state,'$.Steers') j WHERE j.value=queued_turns.id));
	`)
	return err
}

func encodeCause(c *model.RoutingCause) string {
	if c == nil {
		return ""
	}
	raw, _ := json.Marshal(c)
	return string(raw)
}

func readCause(raw string, c **model.RoutingCause) error { return decodeJSON(raw, c, nil) }

// The assistant row is the immutable dispatch that created this request.
func snapshotRequestContext(tx *sql.Tx, requestID string) error {
	_, err := tx.Exec(`UPDATE thread_requests AS r SET (cause_json, channel_origin_json) =
		(SELECT m.cause_json,m.channel_origin_json FROM messages m WHERE m.id=r.source_message_id AND m.thread_id=r.thread_id)
		WHERE r.id=? AND EXISTS(SELECT 1 FROM messages m WHERE m.id=r.source_message_id AND m.thread_id=r.thread_id)`, requestID)
	return err
}

// Release after the native acknowledgement or after restart. The queue claim
// journals the final notify decision with the input that was actually recorded.
func releaseWorkerReports(tx *sql.Tx, messageID string) error {
	query := "SELECT message_id,project_id,worker_id,payload_json,notify FROM deferred_worker_reports"
	var args []any
	if messageID != "" {
		query += " WHERE message_id=?"
		args = append(args, messageID)
	}
	type held struct {
		id     string
		update model.PendingCoordinatorUpdate
		notify bool
	}
	rows, err := collect(tx, func(s scanner) (held, error) {
		var h held
		err := s.Scan(&h.id, &h.update.ProjectID, &h.update.WorkerThreadID, &h.update.PayloadJSON, &h.notify)
		return h, err
	}, query+" ORDER BY rowid", args...)
	if err != nil {
		return err
	}
	for _, h := range rows {
		if h.notify {
			h.update.ID = "update_" + h.id
			if err := insertCoordinatorUpdate(tx, h.update); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("DELETE FROM deferred_worker_reports WHERE message_id=?", h.id); err != nil {
			return err
		}
	}
	return nil
}

func (d *Database) SettleDeferredWorkerReport(messageID string, notify bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.Exec("UPDATE deferred_worker_reports SET notify=? WHERE message_id=?", notify, messageID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, releaseWorkerReports(tx, messageID)
	})
	return err
}
