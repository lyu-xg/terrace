package db

import "database/sql"

func migrateChannels(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE channel_bindings (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  adapter_id TEXT NOT NULL,
  conversation_id TEXT NOT NULL,
  conversation_kind TEXT NOT NULL CHECK (conversation_kind IN ('direct','group')),
  thread_id TEXT REFERENCES threads(id),
  topic_mode TEXT NOT NULL DEFAULT 'shared' CHECK (topic_mode IN ('shared','per_topic','on_reply')),
  running_mode TEXT NOT NULL DEFAULT 'queue' CHECK (running_mode IN ('queue','steer')),
  owner_ids_json TEXT NOT NULL DEFAULT '[]',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  disabled_at TEXT NOT NULL DEFAULT '',
  CHECK (disabled_at != '' OR thread_id IS NOT NULL)
);
CREATE UNIQUE INDEX idx_channel_bindings_conversation ON channel_bindings(adapter_id, conversation_id) WHERE disabled_at = '';
CREATE UNIQUE INDEX idx_channel_bindings_thread ON channel_bindings(thread_id) WHERE disabled_at = '';
CREATE TABLE channel_keys (
  binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('topic','root')),
  value TEXT NOT NULL,
  thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  PRIMARY KEY (binding_id, kind, value)
);
CREATE TABLE channel_events (
  binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE,
  message_id TEXT NOT NULL,
  event_id TEXT NOT NULL,
  batch_hash TEXT NOT NULL,
  thread_id TEXT NOT NULL,
  queue_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (binding_id, message_id)
);
CREATE TABLE channel_outbox (
  id TEXT PRIMARY KEY,
  binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE,
  thread_id TEXT NOT NULL,
  message_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('reply','turn_failed')),
  origin_json TEXT NOT NULL,
  content TEXT NOT NULL DEFAULT '',
  target_key TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','leased','sent','dead')),
  lease_id TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  available_at TEXT NOT NULL,
  platform_message_id TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE (message_id, kind)
);
CREATE INDEX idx_channel_outbox_ready ON channel_outbox(status, available_at);
ALTER TABLE messages ADD COLUMN channel_origin_json TEXT NOT NULL DEFAULT '';
ALTER TABLE queued_turns ADD COLUMN channel_origin_json TEXT NOT NULL DEFAULT '';
CREATE TABLE channel_targets (
 binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE,
 kind TEXT NOT NULL, value TEXT NOT NULL, target_key TEXT NOT NULL,
 PRIMARY KEY(binding_id,kind,value));
CREATE INDEX idx_channel_keys_thread ON channel_keys(thread_id);
CREATE INDEX idx_channel_events_batch ON channel_events(binding_id,event_id);
CREATE INDEX idx_channel_outbox_dead_thread ON channel_outbox(thread_id) WHERE status='dead';
CREATE INDEX idx_channel_outbox_target ON channel_outbox(binding_id,target_key,status);
CREATE VIEW channel_threads AS
 SELECT id AS binding_id,thread_id,running_mode FROM channel_bindings WHERE disabled_at=''
 UNION
 SELECT b.id,k.thread_id,b.running_mode FROM channel_keys k
 JOIN channel_bindings b ON k.binding_id=b.id WHERE b.disabled_at='';
CREATE TABLE channel_attachments (
 attachment_id TEXT PRIMARY KEY REFERENCES attachments(id) ON DELETE CASCADE,
 binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE);
ALTER TABLE messages ADD COLUMN channel_report_ids TEXT NOT NULL DEFAULT '[]';
ALTER TABLE messages ADD COLUMN channel_interrupted INTEGER NOT NULL DEFAULT 0;
ALTER TABLE peer_exchanges ADD COLUMN channel_return_json TEXT NOT NULL DEFAULT '';
`)
	return err
}

func migrateChannelDeadNotices(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE channel_outbox ADD COLUMN dead_notice_claimed INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_channel_dead_notices ON channel_outbox(binding_id,updated_at)
 WHERE status='dead' AND dead_notice_claimed=0;`)
	return err
}

const channelOnReplyVersion = 52

func migrateChannelOnReply(tx *sql.Tx) error {
	// Replace only the constrained column. Dropping the parent table would
	// cascade to channel keys, events, attachments and pending deliveries.
	// No index, view or disable trigger depends on topic_mode.
	for _, table := range []string{"channel_bindings", "channel_autobind_policies"} {
		// New tables already have the expanded constraint.
		var current bool
		if err := tx.QueryRow("SELECT instr(sql,?)>0 FROM sqlite_schema WHERE type='table' AND name=?", "'on_reply'", table).Scan(&current); err != nil {
			return err
		}
		if current {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN topic_mode_next TEXT NOT NULL DEFAULT 'shared'
 CHECK (topic_mode_next IN ('shared','per_topic','on_reply'));
 UPDATE ` + table + ` SET topic_mode_next=topic_mode WHERE topic_mode!='shared';
 ALTER TABLE ` + table + ` DROP COLUMN topic_mode;
 ALTER TABLE ` + table + ` RENAME COLUMN topic_mode_next TO topic_mode;`); err != nil {
			return err
		}
	}
	return nil
}
