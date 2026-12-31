package db

import (
	"database/sql"
	"encoding/json"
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
	if in.OpenTopic && (in.Mode != "proactive" || in.Send != nil || in.TopicID != "" || in.RootID != "") {
		return nil, fmt.Errorf("%w: open_topic requires a top-level proactive send", bad)
	}
	if in.Send != nil && in.ThreadContext != "" {
		return nil, fmt.Errorf("%w: channel_send does not accept thread_context", bad)
	}
	if !utf8.ValidString(in.ThreadContext) || len(in.ThreadContext) > model.ChannelThreadContextLimit {
		return nil, fmt.Errorf("%w: thread_context must be UTF-8 up to 32 KiB", bad)
	}
	if in.Send != nil && (in.Mode != "proactive" || in.ThreadID == "") {
		return nil, bad
	}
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

// Feishu addresses replies by message ID alone. Never forward an unverified
// parent to an adapter, even when the caller supplied a valid chat binding.
func channelReplyThread(tx *sql.Tx, binding, parent string) (string, error) {
	var thread string
	err := tx.QueryRow(`SELECT thread_id FROM channel_keys WHERE binding_id=?1 AND kind='root' AND value=?2
 UNION ALL SELECT thread_id FROM channel_events WHERE binding_id=?1 AND message_id=?2
 UNION ALL SELECT thread_id FROM channel_outbound_keys WHERE binding_id=?1 AND key_kind='platform_message_id' AND key_value=?2
 LIMIT 1`, binding, parent).Scan(&thread)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: unknown reply target in this conversation", model.ErrChannelInput)
	}
	return thread, err
}

func routeChannelSend(tx *sql.Tx, b *model.ChannelBinding, in model.ChannelOutboundInput, target *model.ChannelTarget) (string, bool, error) {
	send := in.Send
	thread := in.ThreadID
	target.ReplyToID = send.ReplyToID
	if send.ReplyToID != "" {
		parent, err := channelReplyThread(tx, b.ID, send.ReplyToID)
		if err != nil {
			return "", false, err
		}
		if routesTopics(b.TopicMode) {
			if thread != b.ThreadID && thread != parent {
				return "", false, model.ErrChannelConflict
			}
			thread = parent
		}
	} else if send.InheritReply != nil && *send.InheritReply && send.Current.ReplyToID != "" {
		// An inherited anchor can outlive the binding's message history.
		// Ignore stale anchors, but never mask a storage failure.
		parent, err := channelReplyThread(tx, b.ID, send.Current.ReplyToID)
		if err != nil && !errors.Is(err, model.ErrChannelInput) {
			return "", false, err
		}
		if err == nil && (!routesTopics(b.TopicMode) || parent == thread) {
			target.ReplyToID = send.Current.ReplyToID
			if thread == b.ThreadID {
				// A flat on_reply conversation must stay on the base thread.
				return thread, false, nil
			}
		}
	}
	if !routesTopics(b.TopicMode) {
		if send.InThread != nil && *send.InThread {
			target.RootID = send.ReplyToID
		}
		return in.ThreadID, false, nil
	}
	if thread == b.ThreadID {
		if send.ReplyToID != "" {
			target.RootID = send.ReplyToID
			target.QuoteChain = send.InThread == nil || !*send.InThread
			return routeChannelEvent(tx, b, model.ChannelEvent{Text: in.Content, Topic: model.ChannelTopic{RootID: target.RootID}})
		}
		// No platform aliases exist until the opening post is acknowledged.
		id, err := createChannelTopic(tx, b, in.Content)
		return id, true, err
	}
	// Prefer the current topic and root over the first acknowledged aliases.
	// A split opening can receive follow-ups on any of its segments.
	err := tx.QueryRow(`SELECT
 coalesce((SELECT value FROM channel_keys WHERE binding_id=?1 AND thread_id=?2 AND kind='topic' ORDER BY value=?3 DESC,rowid LIMIT 1),''),
 coalesce((SELECT value FROM channel_keys WHERE binding_id=?1 AND thread_id=?2 AND kind='root' ORDER BY value=?4 DESC,value=?5 DESC,rowid LIMIT 1),'')`,
		b.ID, thread, send.Current.TopicID, send.ReplyToID, send.Current.RootID).Scan(&target.TopicID, &target.RootID)
	if err != nil {
		return "", false, err
	}
	if target.TopicID == "" && target.RootID == "" {
		return "", false, model.ErrChannelUnbound
	}
	target.ReplyToID = defaultString(target.ReplyToID, target.RootID)
	if target.ReplyToID == "" {
		// A mirrored topic may have no inbound events. Only use a platform
		// message recorded in this topic, never an idempotency key.
		err := tx.QueryRow(`SELECT coalesce(
 (SELECT message_id FROM channel_events WHERE binding_id=?1 AND thread_id=?2 ORDER BY rowid DESC LIMIT 1),
 (SELECT key_value FROM channel_outbound_keys WHERE binding_id=?1 AND thread_id=?2
  AND key_kind='platform_message_id' ORDER BY rowid DESC LIMIT 1), '')`, b.ID, thread).Scan(&target.ReplyToID)
		if err != nil {
			return "", false, err
		}
		if target.ReplyToID == "" {
			return "", false, fmt.Errorf("%w: topic has no known platform message to reply to", model.ErrChannelInput)
		}
	}
	target.QuoteChain = send.Current.QuoteChain
	if send.InThread != nil {
		target.QuoteChain = !*send.InThread
	}
	return thread, false, nil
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
		selector := in
		// Resolve the binding first so an incompatible thread is an input error.
		if in.OpenTopic && (in.BindingID != "" || (in.AdapterID != "" && in.ConversationID != "")) {
			selector.ThreadID = ""
		}
		b, err := outboundBinding(tx, selector)
		if err != nil {
			return zero, err
		}
		if b.OutboundMode == "explicit" && in.Automatic {
			return zero, fmt.Errorf("%w: automatic alerts disabled in explicit mode", model.ErrChannelInput)
		}
		if in.OpenTopic && (!routesTopics(b.TopicMode) || (in.ThreadID != "" && in.ThreadID != b.ThreadID)) {
			return zero, fmt.Errorf("%w: open_topic requires the base thread of a per_topic or on_reply binding", model.ErrChannelInput)
		}
		// Check before routing so a replay cannot create a topic or rewrite aliases.
		r, err := findOutbound(tx, b.ID, keys)
		if err != nil {
			return zero, err
		}
		if r.Status == "duplicate" {
			if in.Send != nil && in.ThreadID != b.ThreadID && r.ThreadID != in.ThreadID {
				return zero, model.ErrChannelConflict
			}
			if ready != nil {
				err = ready(b.ProjectID, r.ThreadID, false)
			}
			return r, err
		}
		r.BindingID = b.ID
		target := model.ChannelTarget{ConversationID: b.ConversationID}
		if in.Send != nil {
			if in.Send.DuplicateOnly {
				return zero, errors.New("channel_send delivery limit reached for this turn")
			}
			r.ThreadID, r.Created, err = routeChannelSend(tx, b, in, &target)
		} else if in.OpenTopic {
			r.ThreadID, err = createChannelTopic(tx, b, in.Content)
			r.Created = true
		} else {
			if in.Mode == "proactive" && in.TopicID != "" && in.RootID == "" {
				in.RootID, err = outboundRoot(tx, b.ID, in.TopicID)
				if err != nil {
					return zero, err
				}
			}
			target.TopicID, target.RootID, target.ReplyToID = in.TopicID, in.RootID, in.RootID
			r.ThreadID, r.Created, err = routeChannelEvent(tx, b, model.ChannelEvent{Text: in.Content, Topic: model.ChannelTopic{ID: in.TopicID, RootID: in.RootID}})
		}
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
			sourceThread := r.ThreadID
			if in.Send != nil {
				sourceThread = in.ThreadID
			}
			var valid bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM messages WHERE thread_id=? AND id=? AND role='assistant')", sourceThread, in.SourceMessageID).Scan(&valid); err != nil {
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
			Automatic: in.Automatic, ViaTool: in.Send != nil, ThreadContext: in.ThreadContext,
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
			ChannelTarget: target}}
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

// Use the same eligibility rules for the inventory and the turn snapshot.
// A steer can move a live row without changing its rowid, so session resets
// cut by transcript order. Keep tool sends and internal notes even when
// their source assistant turn completed successfully.
const unseenOutbound = ` WHERE m.thread_id=t.id AND m.role='channel_outbound' AND m.status='done'
 AND m.rowid>t.outbound_seen_seq
 AND NOT EXISTS(SELECT 1 FROM messages cut WHERE cut.thread_id=t.id AND cut.id=t.history_after
 AND (m.created_at,m.rowid)<=(cut.created_at,cut.rowid))
 AND NOT EXISTS(SELECT 1 FROM messages s WHERE s.id=json_extract(nullif(m.channel_origin_json,''),'$.outbound.source_message_id')
 AND s.thread_id=m.thread_id AND s.role='assistant' AND s.status='done'
 AND coalesce(json_extract(m.channel_origin_json,'$.outbound.via_tool'),0)=0
 AND coalesce(json_extract(m.channel_origin_json,'$.outbound.thread_context'),'')='')`

func (d *Database) ListUnseenChannelOutbound(threadID, beforeMsgID, historyAfterID string, limit int) (model.ChannelOutboundWindow, error) {
	const scope = `WITH t AS (SELECT id,outbound_seen_seq,?3 AS history_after FROM threads WHERE id=?1) `
	// A bridge offer is prepared before its assistant row is committed.
	const before = unseenOutbound + ` AND (?2='' OR m.rowid<(SELECT rowid FROM messages WHERE thread_id=?1 AND id=?2))`
	return transaction(d.roConn, func(tx *sql.Tx) (model.ChannelOutboundWindow, error) {
		var w model.ChannelOutboundWindow
		err := tx.QueryRow(scope+`SELECT outbound_seen_seq,(SELECT count(*) FROM messages m`+before+`) FROM t`,
			threadID, beforeMsgID, historyAfterID).Scan(&w.SeenSeq, &w.Total)
		if err != nil || w.Total == 0 {
			return w, err
		}
		w.Rows, err = collect(tx, scanMessage, scope+`SELECT `+projectMessageColumns(false)+` FROM messages
 WHERE rowid IN (SELECT m.rowid FROM t, messages m`+before+` ORDER BY m.rowid DESC LIMIT ?4) ORDER BY rowid DESC`,
			threadID, beforeMsgID, historyAfterID, limit)
		return w, err
	})
}

// Resolve aliases only in the receiving thread's active binding. A quote
// can refer to another topic in that conversation. For outbox replies use
// the actual delivery text, which can differ from the assistant transcript.
func (d *Database) QuotedChannelOutbound(threadID, bindingID string, ids []string, limit int) ([]model.Message, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return collect(d.roConn, func(s scanner) (model.Message, error) {
		var m model.Message
		var origin string
		err := s.Scan(&m.ID, &m.AuthorLabel, &m.Content, &origin)
		if err == nil {
			err = readChannelOrigin(origin, &m.ChannelOrigin)
		}
		return m, err
	}, `SELECT m.id,m.author_label,coalesce(o.content,m.content),m.channel_origin_json
 FROM json_each(?1) j
 JOIN channel_outbound_keys k ON k.binding_id=?2 AND k.key_kind='platform_message_id' AND k.key_value=j.value
 JOIN messages m ON m.id=k.message_id AND m.thread_id=k.thread_id
 LEFT JOIN channel_outbox o ON o.binding_id=k.binding_id AND o.message_id=k.message_id
 AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(o.platform_message_id) THEN o.platform_message_id ELSE '[]' END)
 WHERE value=k.key_value)
 WHERE EXISTS(SELECT 1 FROM channel_threads WHERE binding_id=?2 AND thread_id=?3)
 AND m.role IN ('channel_outbound','assistant')
 GROUP BY m.id ORDER BY min(j.key) LIMIT ?4`, string(raw), bindingID, threadID, limit)
}
