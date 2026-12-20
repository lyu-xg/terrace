package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const channelOutboundVersion = 44

func migrateChannelOutbound(tx *sql.Tx) error {
	if err := addColumn(tx, "threads", "outbound_seen_seq", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// SQLite appends the implicit rowid to secondary indexes. Naming it in
	// CREATE INDEX is invalid on a table without an explicit rowid column.
	_, err := tx.Exec(`CREATE TABLE channel_outbound_keys (
 binding_id TEXT NOT NULL REFERENCES channel_bindings(id) ON DELETE CASCADE,
 key_kind TEXT NOT NULL CHECK (key_kind IN ('platform_message_id','idempotency_key')),
 key_value TEXT NOT NULL,
 thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
 message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
 source TEXT NOT NULL CHECK (source IN ('outbox','proactive','mirrored')),
 created_at TEXT NOT NULL,
 PRIMARY KEY (binding_id,key_kind,key_value));
 CREATE INDEX idx_channel_outbound_keys_msg ON channel_outbound_keys(message_id);
 CREATE INDEX idx_messages_thread_outbound ON messages(thread_id) WHERE role='channel_outbound';
 INSERT OR IGNORE INTO channel_outbound_keys
 SELECT o.binding_id,'platform_message_id',j.value,m.thread_id,m.id,'outbox',o.updated_at
 FROM channel_outbox o JOIN messages m ON m.id=o.message_id AND m.thread_id=o.thread_id
 JOIN channel_bindings b ON b.id=o.binding_id,
 json_each(CASE WHEN json_valid(o.platform_message_id) THEN o.platform_message_id ELSE '[]' END) j
 WHERE o.status='sent' AND j.type='text' AND trim(j.value)!='' ORDER BY o.rowid`)
	return err
}

type outboundKey struct{ kind, value string }

func validPlatformMessageIDs(ids []string) bool {
	if len(ids) > 20 {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func validateOutbound(in *model.ChannelOutboundInput) ([]outboundKey, error) {
	bad := model.ErrChannelInput
	if in.BindingID == "" && in.ThreadID == "" && (in.AdapterID == "" || in.ConversationID == "") {
		return nil, fmt.Errorf("%w: specify a binding, thread or adapter and conversation", bad)
	}
	limit := 32 << 10
	switch in.Mode {
	case "proactive":
		if in.PlatformMessageID != "" || len(in.PlatformMessageIDs) > 0 || in.SentAt != "" {
			return nil, fmt.Errorf("%w: platform message IDs and sent_at are only valid for record", bad)
		}
		limit = 16 << 10
	case "mirrored":
	default:
		return nil, bad
	}
	if strings.TrimSpace(in.Content) == "" || !utf8.ValidString(in.Content) || len(in.Content) > limit {
		return nil, fmt.Errorf("%w: content must be nonempty UTF-8 up to %d bytes", bad, limit)
	}
	in.ContentKind = defaultString(in.ContentKind, "text")
	switch in.ContentKind {
	case "text", "markdown", "card", "image", "file", "mixed":
	default:
		return nil, fmt.Errorf("%w: invalid content_kind", bad)
	}
	in.SourceLabel = model.ChannelLabel(in.SourceLabel)
	if in.SentAt != "" {
		if _, err := time.Parse(time.RFC3339, in.SentAt); err != nil {
			return nil, fmt.Errorf("%w: sent_at must be RFC3339", bad)
		}
	}
	if in.PlatformMessageID != "" {
		if len(in.PlatformMessageIDs) > 0 {
			return nil, bad
		}
		in.PlatformMessageIDs = []string{in.PlatformMessageID}
	}
	if !validPlatformMessageIDs(in.PlatformMessageIDs) || (in.PlatformMessageIDs != nil && len(in.PlatformMessageIDs) == 0) {
		return nil, bad
	}
	var keys []outboundKey
	for _, id := range in.PlatformMessageIDs {
		keys = append(keys, outboundKey{"platform_message_id", id})
	}
	if in.IdempotencyKey != "" {
		if strings.TrimSpace(in.IdempotencyKey) == "" {
			return nil, bad
		}
		keys = append(keys, outboundKey{"idempotency_key", in.IdempotencyKey})
	}
	if in.Mode == "mirrored" && len(keys) == 0 {
		return nil, fmt.Errorf("%w: record needs a platform message ID or idempotency key", bad)
	}
	return keys, nil
}

func outboundBinding(tx *sql.Tx, in model.ChannelOutboundInput) (*model.ChannelBinding, error) {
	b, err := one(tx.QueryRow(`SELECT `+bindingColumns+` FROM channel_bindings WHERE disabled_at=''
 AND (?='' OR id=?) AND (?='' OR adapter_id=?) AND (?='' OR conversation_id=?)
 AND (?='' OR id IN (SELECT binding_id FROM channel_threads WHERE thread_id=?))`,
		in.BindingID, in.BindingID, in.AdapterID, in.AdapterID, in.ConversationID, in.ConversationID, in.ThreadID, in.ThreadID), scanBinding)
	if err == nil && b == nil {
		return nil, model.ErrChannelUnbound
	}
	return b, err
}

func outboundRoot(tx *sql.Tx, binding, topic string) (string, error) {
	var root string
	err := tx.QueryRow(`SELECT r.value FROM channel_targets t JOIN channel_targets r
 ON r.binding_id=t.binding_id AND r.target_key=t.target_key AND r.kind='root'
 WHERE t.binding_id=? AND t.kind='topic' AND t.value=?
 UNION ALL SELECT r.value FROM channel_keys t JOIN channel_keys r
 ON r.binding_id=t.binding_id AND r.thread_id=t.thread_id AND r.kind='root'
 WHERE t.binding_id=? AND t.kind='topic' AND t.value=? LIMIT 1`, binding, topic, binding, topic).Scan(&root)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: topic requires a root_id", model.ErrChannelInput)
	}
	return root, err
}

func findOutbound(tx *sql.Tx, binding string, keys []outboundKey) (model.ChannelOutboundResult, error) {
	var r model.ChannelOutboundResult
	for _, k := range keys {
		var id string
		err := tx.QueryRow(`SELECT message_id,thread_id,coalesce((SELECT id FROM channel_outbox WHERE message_id=k.message_id LIMIT 1),'')
 FROM channel_outbound_keys k WHERE binding_id=? AND key_kind=? AND key_value=?`, binding, k.kind, k.value).Scan(&id, &r.ThreadID, &r.OutboxID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return r, err
		}
		if r.MessageID != "" && r.MessageID != id {
			return r, model.ErrChannelConflict
		}
		r.Status, r.MessageID, r.BindingID = "duplicate", id, binding
	}
	return r, nil
}

func addOutboundKey(tx *sql.Tx, binding, thread, message, source string, k outboundKey) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO channel_outbound_keys(binding_id,key_kind,key_value,thread_id,message_id,source,created_at)
 VALUES(?,?,?,?,?,?,?)`, binding, k.kind, k.value, thread, message, source, now())
	return err
}

func (d *Database) CreateChannelOutbound(in model.ChannelOutboundInput, ready model.ChannelAdmissionCheck) (model.ChannelOutboundResult, error) {
	var zero model.ChannelOutboundResult
	keys, err := validateOutbound(&in)
	if err != nil {
		return zero, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.ChannelOutboundResult, error) {
		b, err := outboundBinding(tx, in)
		if err != nil {
			return zero, err
		}
		// Check before routing so a replay cannot create a topic or rewrite aliases.
		r, err := findOutbound(tx, b.ID, keys)
		if err != nil {
			return zero, err
		}
		if r.Status == "duplicate" {
			if ready != nil {
				err = ready(b.ProjectID, r.ThreadID, false)
			}
			return r, err
		}
		if in.Mode == "proactive" && in.TopicID != "" && in.RootID == "" {
			in.RootID, err = outboundRoot(tx, b.ID, in.TopicID)
			if err != nil {
				return zero, err
			}
		}
		r.BindingID = b.ID
		r.ThreadID, r.Created, err = routeChannelEvent(tx, b, model.ChannelEvent{Text: in.Content, Topic: model.ChannelTopic{ID: in.TopicID, RootID: in.RootID}})
		if err != nil {
			return zero, err
		}
		if in.ThreadID != "" && in.ThreadID != b.ThreadID && in.ThreadID != r.ThreadID {
			return zero, model.ErrChannelConflict
		}
		if ready != nil {
			if err = ready(b.ProjectID, r.ThreadID, false); err != nil {
				return zero, err
			}
		}
		if in.SourceMessageID != "" {
			var valid bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM messages WHERE thread_id=? AND id=? AND role='assistant')", r.ThreadID, in.SourceMessageID).Scan(&valid); err != nil {
				return zero, err
			}
			if !valid {
				return zero, model.ErrChannelInput
			}
		}
		// Proactive messages register both aliases in insertChannelOutput.
		if in.Mode == "mirrored" {
			if _, err = channelTargetKey(tx, b.ID, in.TopicID, in.RootID, ""); err != nil {
				return zero, err
			}
		}
		r.Status = "recorded"
		meta := &model.ChannelOutbound{
			Mode: in.Mode, SourceLabel: in.SourceLabel, ContentKind: in.ContentKind,
			PlatformMessageIDs: in.PlatformMessageIDs, SentAt: in.SentAt,
			SourceMessageID: in.SourceMessageID, DeliveryStatus: "recorded",
		}
		if in.Mode == "proactive" {
			r.Status = "queued"
			r.OutboxID = newID("out")
			meta.OutboxID, meta.DeliveryStatus = r.OutboxID, "pending"
		}
		origin := &model.ChannelOrigin{Outbound: meta, Delivery: model.ChannelDelivery{BindingID: b.ID, CausalID: newID("cause"),
			ChannelTarget: model.ChannelTarget{ConversationID: b.ConversationID, TopicID: in.TopicID, RootID: in.RootID, ReplyToID: in.RootID}}}
		r.Message, err = createMessage(tx, model.Message{
			ThreadID: r.ThreadID, Role: model.RoleChannelOutbound, ChannelOrigin: origin,
			AuthorLabel: defaultString(in.SourceLabel, model.ChannelLabel(b.AdapterID)), Content: in.Content,
		}, nil)
		if err != nil {
			return zero, err
		}
		r.MessageID = r.Message.ID
		for _, k := range keys {
			if err = addOutboundKey(tx, b.ID, r.ThreadID, r.MessageID, in.Mode, k); err != nil {
				return zero, err
			}
		}
		if in.Mode == "proactive" {
			if _, err = insertChannelOutput(tx, r.MessageID, model.ChannelFinish{Kind: "reply", Content: in.Content}); err != nil {
				return zero, err
			}
		}
		r.Thread, err = getThread(tx, r.ThreadID)
		return r, err
	})
}

// Return the newest limit+1 rows, newest first. Only the successful turn
// that received a record consumes it. A steer can move a live row without
// changing its rowid, so a session reset cuts by displayed transcript order.
func (d *Database) ListUnseenChannelOutbound(threadID, beforeMsgID, historyAfterID string, limit int) ([]model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanMessage, `SELECT `+projectMessageColumns(false)+` FROM messages m
 WHERE m.thread_id=?1 AND m.role='channel_outbound' AND m.status='done'
 AND m.rowid>(SELECT outbound_seen_seq FROM threads WHERE id=?1)
 AND m.rowid<(SELECT rowid FROM messages WHERE thread_id=?1 AND id=?2)
 AND NOT EXISTS(SELECT 1 FROM messages cut WHERE cut.thread_id=?1 AND cut.id=?3
 AND (m.created_at,m.rowid)<=(cut.created_at,cut.rowid))
 AND NOT EXISTS(SELECT 1 FROM messages s WHERE s.id=json_extract(nullif(m.channel_origin_json,''),'$.outbound.source_message_id')
 AND s.thread_id=m.thread_id AND s.role='assistant' AND s.status='done')
 ORDER BY m.rowid DESC LIMIT ?4`, threadID, beforeMsgID, historyAfterID, limit+1)
}
