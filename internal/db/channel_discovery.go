package db

import (
	"database/sql"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	channelDiscoveryLimit = 100
	channelDiscoveryAge   = 7 * 24 * time.Hour
)

func migrateChannelDiscoveries(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE channel_discoveries (
 adapter_id TEXT NOT NULL, conversation_id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK (kind IN ('direct','group')), title TEXT NOT NULL,
 first_seen TEXT NOT NULL, last_seen TEXT NOT NULL, count INTEGER NOT NULL,
 PRIMARY KEY(adapter_id,conversation_id));
 CREATE INDEX idx_channel_discoveries_recent ON channel_discoveries(adapter_id,last_seen DESC,conversation_id);
 CREATE INDEX idx_channel_discoveries_age ON channel_discoveries(last_seen);`)
	return err
}

func discoveryCutoff() string { return channelTime(time.Now().Add(-channelDiscoveryAge)) }

func (d *Database) PruneChannelDiscoveries() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec("DELETE FROM channel_discoveries WHERE last_seen <= ?", discoveryCutoff())
	return err
}

func (d *Database) RecordChannelDiscovery(adapter string, chat model.ChannelConversation) error {
	if strings.TrimSpace(chat.ID) == "" || len(chat.ID) > 1024 || (chat.Kind != "direct" && chat.Kind != "group") {
		return model.ErrChannelInput
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, recordChannelDiscovery(tx, adapter, chat)
	})
	return err
}

func recordChannelDiscovery(tx *sql.Tx, adapter string, chat model.ChannelConversation) error {
	// Legacy full events accept longer IDs. Preserve their ignored/unbound response.
	if len(chat.ID) > 1024 || strings.TrimSpace(chat.ID) == "" {
		return nil
	}
	if _, err := tx.Exec("DELETE FROM channel_discoveries WHERE last_seen <= ?", discoveryCutoff()); err != nil {
		return err
	}
	ts := now()
	_, err := tx.Exec(`INSERT INTO channel_discoveries(adapter_id,conversation_id,kind,title,first_seen,last_seen,count)
 SELECT ?,?,?,?,?,?,1 WHERE NOT EXISTS (
   SELECT 1 FROM channel_bindings WHERE adapter_id=? AND conversation_id=? AND disabled_at='')
 ON CONFLICT(adapter_id,conversation_id) DO UPDATE SET
 kind=excluded.kind, title=coalesce(nullif(excluded.title,''),channel_discoveries.title),
 last_seen=excluded.last_seen, count=count+1`, adapter, chat.ID, chat.Kind, model.ChannelLabel(chat.Title), ts, ts, adapter, chat.ID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM channel_discoveries WHERE adapter_id=? AND conversation_id IN (
 SELECT conversation_id FROM channel_discoveries WHERE adapter_id=?
 ORDER BY last_seen DESC,conversation_id LIMIT -1 OFFSET ?)`, adapter, adapter, channelDiscoveryLimit)
	return err
}

func (d *Database) ListChannelDiscoveries() ([]model.ChannelDiscovery, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return listChannelDiscoveries(d.conn)
}

func listChannelDiscoveries(q queryer) ([]model.ChannelDiscovery, error) {
	return collect(q, func(s scanner) (model.ChannelDiscovery, error) {
		var c model.ChannelDiscovery
		err := s.Scan(&c.AdapterID, &c.ID, &c.Kind, &c.Title, &c.FirstSeen, &c.LastSeen, &c.Count)
		return c, err
	}, `SELECT adapter_id,conversation_id,kind,title,first_seen,last_seen,count FROM channel_discoveries
 WHERE last_seen > ? ORDER BY last_seen DESC, adapter_id, conversation_id`, discoveryCutoff())
}
