package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const agentBridgeVersion = 47

func migrateAgentBridge(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE agent_bridges (
    id                TEXT PRIMARY KEY,
    name              TEXT NOT NULL UNIQUE,
    mode              TEXT NOT NULL CHECK (mode IN ('runner', 'agent')),
    public_key_b64    TEXT NOT NULL UNIQUE,
    wire_version      INTEGER NOT NULL DEFAULT 1,
    client_version    TEXT NOT NULL DEFAULT '',
    labels_json       TEXT NOT NULL DEFAULT '[]',
    capabilities_json TEXT NOT NULL DEFAULT '{}',
    policy_json       TEXT NOT NULL DEFAULT '{}',
    ephemeral         INTEGER NOT NULL DEFAULT 0,
    conn_epoch        INTEGER NOT NULL DEFAULT 0,
    status            TEXT NOT NULL DEFAULT 'offline'
                      CHECK (status IN ('online', 'offline', 'revoked')),
    last_seen_at      TEXT NOT NULL DEFAULT '',
    last_error        TEXT NOT NULL DEFAULT '',
    created_by        TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL,
    revoked_at        TEXT NOT NULL DEFAULT ''
);

CREATE TABLE bridge_pairings (
    code_hash      TEXT PRIMARY KEY,
    name           TEXT NOT NULL,
    allowed_mode   TEXT NOT NULL CHECK (allowed_mode IN ('runner', 'agent')),
    ephemeral      INTEGER NOT NULL DEFAULT 0,
    policy_json    TEXT NOT NULL DEFAULT '{}',
    created_by     TEXT NOT NULL DEFAULT '',
    expires_at     TEXT NOT NULL,
    redeemed_at    TEXT NOT NULL DEFAULT '',
    redeemed_by_id TEXT REFERENCES agent_bridges(id)
);

CREATE TABLE bridge_workers (
    thread_id     TEXT PRIMARY KEY REFERENCES threads(id) ON DELETE CASCADE,
    bridge_id     TEXT NOT NULL REFERENCES agent_bridges(id),
    sync_state    TEXT NOT NULL DEFAULT 'synced'
                  CHECK (sync_state IN ('synced', 'pending', 'unsynced', 'unknown')),
    last_head_sha TEXT NOT NULL DEFAULT '',
    last_snapshot TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL
);
CREATE INDEX idx_bridge_workers_bridge ON bridge_workers(bridge_id);

CREATE TABLE bridge_controls (
    control_id   TEXT PRIMARY KEY,
    turn_id      TEXT NOT NULL,
    bridge_id    TEXT NOT NULL REFERENCES agent_bridges(id),
    kind         TEXT NOT NULL CHECK (kind IN ('stop', 'steer', 'forget_steer')),
    queue_id     TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '{}',
    acked_at     TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL
);
CREATE INDEX idx_bridge_controls_pending
    ON bridge_controls(bridge_id, turn_id) WHERE acked_at = '';
CREATE INDEX idx_bridge_controls_turn ON bridge_controls(turn_id);

ALTER TABLE projects       ADD COLUMN default_bridge_id TEXT REFERENCES agent_bridges(id);
ALTER TABLE detached_turns ADD COLUMN bridge_id         TEXT NOT NULL DEFAULT '';
ALTER TABLE detached_turns ADD COLUMN bridge_state      TEXT NOT NULL DEFAULT '';
`)
	return err
}

func (d *Database) CreateBridgePairing(hash string, p model.BridgePairing) error {
	policy, err := json.Marshal(p.Policy)
	if err != nil {
		return err
	}
	_, err = d.conn.Exec(`INSERT INTO bridge_pairings(code_hash,name,allowed_mode,ephemeral,policy_json,created_by,expires_at)
 VALUES(?,?,?,?,?,?,?)`, hash, p.Name, p.AllowedMode, p.Ephemeral, string(policy), p.CreatedBy, time.Now().UTC().Add(10*time.Minute).Format(timestampLayout))
	return err
}

func requireChanged(res sql.Result, err error) error {
	ok, err := affected(res, err)
	if err != nil {
		return err
	}
	if !ok {
		return sql.ErrNoRows
	}
	return nil
}

func (d *Database) RedeemBridgePairing(hash, mode, key string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (string, error) {
		id, ts := newID("brg"), now()
		if err := requireChanged(tx.Exec(`INSERT INTO agent_bridges(id,name,mode,public_key_b64,policy_json,ephemeral,created_by,created_at,updated_at)
 SELECT ?,name,allowed_mode,?,policy_json,ephemeral,created_by,?,? FROM bridge_pairings
 WHERE code_hash=? AND redeemed_at='' AND expires_at>? AND allowed_mode=?`, id, key, ts, ts, hash, ts, mode)); err != nil {
			return "", err
		}
		return id, requireChanged(tx.Exec("UPDATE bridge_pairings SET redeemed_at=?,redeemed_by_id=? WHERE code_hash=? AND redeemed_at=''", ts, id, hash))
	})
}

const bridgeSelect = `SELECT id,name,mode,public_key_b64,wire_version,client_version,labels_json,capabilities_json,policy_json,ephemeral,conn_epoch,status,last_seen_at,last_error,created_by,created_at,updated_at,revoked_at FROM agent_bridges`

func scanBridge(s scanner) (b model.AgentBridge, err error) {
	var labels, caps, policy []byte
	err = s.Scan(&b.ID, &b.Name, &b.Mode, &b.PublicKeyB64, &b.WireVersion, &b.ClientVersion, &labels, &caps, &policy, &b.Ephemeral, &b.ConnEpoch, &b.Status, &b.LastSeenAt, &b.LastError, &b.CreatedBy, &b.CreatedAt, &b.UpdatedAt, &b.RevokedAt)
	if err == nil {
		err = json.Unmarshal(labels, &b.Labels)
	}
	if err == nil {
		err = json.Unmarshal(caps, &b.Capabilities)
	}
	if err == nil {
		err = json.Unmarshal(policy, &b.Policy)
	}
	return
}
func (d *Database) ListBridges() ([]model.AgentBridge, error) {
	return collect(d.conn, scanBridge, bridgeSelect+" ORDER BY name")
}
func (d *Database) GetBridge(id string) (*model.AgentBridge, error) {
	return one(d.conn.QueryRow(bridgeSelect+" WHERE id=?", id), scanBridge)
}
func (d *Database) UpdateBridge(id, name string, labels []string, policy model.BridgePolicy) error {
	l, _ := json.Marshal(nonNil(labels))
	p, _ := json.Marshal(policy)
	return requireChanged(d.conn.Exec("UPDATE agent_bridges SET name=?,labels_json=?,policy_json=?,updated_at=? WHERE id=? AND status!='revoked'", name, string(l), string(p), now(), id))
}
func (d *Database) ConnectBridge(id, version string, caps model.BridgeCapabilities) (int64, error) {
	data, err := json.Marshal(caps)
	if err != nil {
		return 0, err
	}
	var epoch int64
	err = d.conn.QueryRow(`UPDATE agent_bridges SET conn_epoch=conn_epoch+1,client_version=?,capabilities_json=?,status='online',last_error='',last_seen_at=?,updated_at=? WHERE id=? AND status!='revoked' RETURNING conn_epoch`, version, string(data), now(), now(), id).Scan(&epoch)
	return epoch, err
}
func (d *Database) BridgeHeartbeat(id string, epoch int64) error {
	return requireChanged(d.conn.Exec("UPDATE agent_bridges SET last_seen_at=? WHERE id=? AND conn_epoch=? AND status='online'", now(), id, epoch))
}
func (d *Database) BridgeError(id, msg string) error {
	return requireChanged(d.conn.Exec("UPDATE agent_bridges SET last_error=?,updated_at=? WHERE id=? AND status!='revoked'", msg, now(), id))
}
func (d *Database) DisconnectBridge(id string, epoch int64) error {
	return requireChanged(d.conn.Exec("UPDATE agent_bridges SET status='offline',updated_at=? WHERE id=? AND conn_epoch=? AND status='online'", now(), id, epoch))
}
func (d *Database) ResetBridgeSessions() error {
	_, err := d.conn.Exec(`UPDATE agent_bridges SET status='offline' WHERE status='online';
 UPDATE bridge_workers SET sync_state='synced' WHERE sync_state='pending' AND NOT EXISTS (SELECT 1 FROM detached_turns t WHERE t.thread_id=bridge_workers.thread_id AND t.bridge_id=bridge_workers.bridge_id)`)
	return err
}

// Fence a receive before running Git. On restart an unfinished receive is
// ambiguous, even when the remote client did not observe an HTTP response.
func (d *Database) BeginBridgePush(turn, id string, epoch int64) error {
	return requireChanged(d.conn.Exec(`UPDATE detached_turns SET bridge_state='pushing'
		WHERE message_id=? AND bridge_id=? AND bridge_state='runner'
		AND EXISTS(SELECT 1 FROM agent_bridges WHERE id=? AND status='online' AND conn_epoch=?)`, turn, id, id, epoch))
}
func (d *Database) RevokeBridge(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		ts := now()
		if err := requireChanged(tx.Exec("UPDATE agent_bridges SET status='revoked',revoked_at=?,updated_at=? WHERE id=? AND status!='revoked'", ts, ts, id)); err != nil {
			return false, err
		}
		if _, err := tx.Exec("UPDATE projects SET default_bridge_id=NULL WHERE default_bridge_id=?", id); err != nil {
			return false, err
		}
		_, err := tx.Exec(`UPDATE bridge_workers SET sync_state='unknown',updated_at=? WHERE bridge_id=? AND sync_state='pending'`, ts, id)
		return true, err
	})
	return err
}

func (d *Database) GetBridgeWorker(thread string) (*model.BridgeWorker, error) {
	return one(d.conn.QueryRow(`SELECT thread_id,bridge_id,sync_state,last_head_sha,last_snapshot,updated_at FROM bridge_workers WHERE thread_id=?`, thread), func(s scanner) (w model.BridgeWorker, err error) {
		err = s.Scan(&w.ThreadID, &w.BridgeID, &w.SyncState, &w.LastHeadSHA, &w.LastSnapshot, &w.UpdatedAt)
		return
	})
}

func (d *Database) AssignBridge(thread, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		var ok bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM threads WHERE id=? AND role='worker') AND
 NOT EXISTS(SELECT 1 FROM detached_turns WHERE thread_id=?) AND NOT EXISTS(SELECT 1 FROM bridge_workers WHERE thread_id=? AND sync_state!='synced')`, thread, thread, thread).Scan(&ok); err != nil {
			return false, err
		}
		if !ok {
			return false, model.ErrBridgeSync
		}
		if _, err := tx.Exec("DELETE FROM bridge_workers WHERE thread_id=?", thread); err != nil {
			return false, err
		}
		if _, err := tx.Exec("UPDATE threads SET remote_session_id='' WHERE id=?", thread); err != nil {
			return false, err
		}
		if id == "" {
			return true, nil
		}
		return true, requireChanged(tx.Exec(`INSERT INTO bridge_workers(thread_id,bridge_id,updated_at) SELECT ?,id,? FROM agent_bridges WHERE id=? AND status!='revoked'`, thread, now(), id))
	})
	return err
}

func (d *Database) SetBridgeSync(thread, id, state, head, snapshot string) error {
	if state == "pending" && id == "" {
		return errors.New("missing bridge")
	}
	return requireChanged(d.conn.Exec(`UPDATE bridge_workers SET sync_state=?,last_head_sha=COALESCE(NULLIF(?,''),last_head_sha),last_snapshot=COALESCE(NULLIF(?,''),last_snapshot),updated_at=? WHERE thread_id=? AND bridge_id=? AND (?!='pending' OR sync_state='synced')`, state, head, snapshot, now(), thread, id, state))
}

func (d *Database) AddBridgeControl(c model.BridgeControl) (model.BridgeControl, error) {
	c.ID = newID("ctl")
	payload, _ := json.Marshal(c)
	_, err := d.conn.Exec(`INSERT INTO bridge_controls(control_id,turn_id,bridge_id,kind,queue_id,payload_json,created_at) VALUES(?,?,?,?,?,?,?)`, c.ID, c.TurnID, c.BridgeID, c.Kind, c.QueueID, string(payload), now())
	return c, err
}
func (d *Database) PendingBridgeControls(id, turn string) ([]model.BridgeControl, error) {
	return collect(d.conn, func(s scanner) (c model.BridgeControl, err error) {
		var data []byte
		if err = s.Scan(&data); err == nil {
			err = json.Unmarshal(data, &c)
		}
		c.BridgeID = id
		return
	}, `SELECT payload_json FROM bridge_controls WHERE bridge_id=? AND turn_id=? AND acked_at='' ORDER BY rowid`, id, turn)
}
func (d *Database) AckBridgeControl(id, turn, control string) error {
	return requireChanged(d.conn.Exec(`UPDATE bridge_controls SET acked_at=?,payload_json='{}' WHERE bridge_id=? AND turn_id=? AND control_id=? AND acked_at=''`, now(), id, turn, control))
}
