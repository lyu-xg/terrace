package db

import (
	"database/sql"
	"log/slog"

	"github.com/lyu-xg/terrace/internal/model"
)

const outboundModeVersion = 57

// schema.sql creates the two independent tables in this same migration transaction.
func migrateOutboundMode(tx *sql.Tx) error {
	if err := addColumn(tx, "channel_bindings", "outbound_mode", "TEXT NOT NULL DEFAULT '' CHECK(outbound_mode IN ('','legacy','explicit'))"); err != nil {
		return err
	}
	// Before Schema 57 guardrail alerts were proactive rows without an
	// automatic flag. Match the incident on the originating assistant row.
	_, err := tx.Exec(`UPDATE channel_outbox AS o SET origin_json=json_set(origin_json,'$.outbound.automatic',json('true'))
 WHERE status IN ('pending','leased') AND EXISTS (
 SELECT 1 FROM channel_outbound_keys k JOIN messages m ON m.id=json_extract(o.origin_json,'$.outbound.source_message_id')
 WHERE k.message_id=o.message_id AND k.key_kind='idempotency_key' AND m.role='assistant'
 AND k.key_value='guardrail:' || CASE WHEN json_valid(m.runtime_notice) THEN json_extract(m.runtime_notice,'$.guardrail.incident') END)`)
	return err
}

func (d *Database) ListChannelOpsAlerts(project string, unacked bool) ([]model.ChannelOpsAlert, error) {
	query := "SELECT id,project_id,binding_id,thread_id,delivery_id,kind,summary,detail,created_at,acked_at FROM channel_ops_alerts WHERE project_id=?"
	if unacked {
		query += " AND acked_at=''"
	}
	return collect(d.roConn, func(s scanner) (model.ChannelOpsAlert, error) {
		var a model.ChannelOpsAlert
		err := s.Scan(&a.ID, &a.ProjectID, &a.BindingID, &a.ThreadID, &a.DeliveryID, &a.Kind, &a.Summary, &a.Detail, &a.CreatedAt, &a.AckedAt)
		return a, err
	}, query+" ORDER BY created_at,id", project)
}

func (d *Database) AckChannelOpsAlert(project, id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, err := d.conn.Exec("UPDATE channel_ops_alerts SET acked_at=CASE WHEN acked_at='' THEN ? ELSE acked_at END WHERE project_id=? AND id=?", now(), project, id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

// Only server-generated identifiers and fixed labels may reach the watchdog.
func recordChannelFailure(tx *sql.Tx, project, thread, message string, d model.ChannelDelivery) error {
	id := newID("alert")
	r, err := tx.Exec(`INSERT INTO channel_ops_alerts(id,project_id,binding_id,thread_id,delivery_id,message_id,kind,summary,created_at)
 VALUES(?,?,?,?,?,?,'turn_failed','Channel turn failed',?) ON CONFLICT(binding_id,message_id,kind) DO NOTHING`, id, project, d.BindingID, thread, d.CausalID, message, now())
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if n == 1 {
		slog.Warn("channel turn failed", "kind", "turn_failed", "alert_id", id, "project_id", project, "thread_id", thread, "binding_id", d.BindingID, "delivery_id", d.CausalID)
	}
	return err
}

// Remember attempts before routing. A rejected send is still a decision, and
// the detached checkpoint can lag a committed MCP call across a restart.
// A no-reply decision reserves the same key without claiming a send attempt.
func (d *Database) MarkChannelDecision(delivery model.ChannelDelivery, noReply bool) error {
	if delivery.CausalID == "" {
		return nil
	}
	called := ""
	if !noReply {
		called = now()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec(`INSERT INTO channel_delivery_state(binding_id,delivery_id,send_called_at)
 SELECT id,?,? FROM channel_bindings WHERE id=? AND disabled_at='' AND outbound_mode='explicit'
 ON CONFLICT(binding_id,delivery_id) DO NOTHING`, delivery.CausalID, called, delivery.BindingID)
	return err
}

// The final assistant patch, the one-shot claim and its queue entry commit
// together. Never reconstruct a sender or its authority from assistant text.
func queueChannelDecision(tx *sql.Tx, project, thread string, origin *model.ChannelOrigin, turn model.QueuedTurn) error {
	d := origin.Delivery
	if d.CausalID == "" || !turn.ChannelOrigin.FromChat() || !turn.ChannelOrigin.SameRequest(origin) || turn.ChannelOrigin.Nudged || turn.Cause.IsExternal() {
		return nil
	}
	ts := now()
	r, err := tx.Exec(`INSERT INTO channel_delivery_state(binding_id,delivery_id,nudge_sent_at)
 SELECT ?,?,? WHERE NOT EXISTS (SELECT 1 FROM thread_requests WHERE thread_id=? AND status IN ('pending','answering'))
 AND EXISTS (SELECT 1 FROM threads WHERE id=? AND status!='resolved')
 ON CONFLICT(binding_id,delivery_id) DO NOTHING`, d.BindingID, d.CausalID, ts, thread, thread)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	next := *turn.ChannelOrigin
	next.Nudged = true
	turn.ChannelOrigin = &next
	turn.ID, turn.ProjectID, turn.ThreadID, turn.CreatedAt = newID("queue"), project, thread, ts
	return insertQueuedTurn(tx, turn, "[]")
}
