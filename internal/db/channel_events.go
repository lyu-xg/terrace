package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

func channelEventHash(e model.ChannelEvent) string {
	raw, _ := json.Marshal(e)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func eventBatch(tx *sql.Tx, b string, e model.ChannelEvent, hash, ids string) (model.ChannelResult, error) {
	r := model.ChannelResult{Status: "overlap"}
	var acceptedHash string
	err := tx.QueryRow("SELECT batch_hash,thread_id FROM channel_events WHERE binding_id=? AND event_id=? LIMIT 1", b, e.EventID).Scan(&acceptedHash, &r.ThreadID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	if len(acceptedHash) == sha256.Size*2 {
		// A previous core could have accepted this same frozen payload but
		// ignored the new optional fields when hashing it. Preserve that original turn.
		e.PlatformRootID, e.MentionedBot = nil, nil
		hash = channelEventHash(e)
	}
	if acceptedHash == hash {
		r.Status = "duplicate"
		return r, nil
	}
	r.Seen, err = collect(tx, func(s scanner) (string, error) { var id string; err := s.Scan(&id); return id, err }, `SELECT e.message_id FROM json_each(?) j JOIN channel_events e ON e.binding_id=? AND e.message_id=j.value ORDER BY j.key`, ids, b)
	if err != nil {
		return r, err
	}
	r.ThreadID = ""
	if len(r.Seen) == 0 && acceptedHash == "" {
		r.Status = "new"
	}
	return r, nil
}
func channelAlias(tx *sql.Tx, b, kind, value string) (string, error) {
	var id string
	err := tx.QueryRow("SELECT thread_id FROM channel_keys WHERE binding_id=? AND kind=? AND value=?", b, kind, value).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
func addAlias(tx *sql.Tx, b, thread, kind, value string) error {
	if value == "" {
		return nil
	}
	_, err := tx.Exec("INSERT INTO channel_keys(binding_id,thread_id,kind,value,created_at) VALUES(?,?,?,?,?) ON CONFLICT DO NOTHING", b, thread, kind, value, now())
	return err
}
func routeChannelEvent(tx *sql.Tx, b *model.ChannelBinding, e model.ChannelEvent) (string, bool, error) {
	if b.TopicMode == "shared" || (e.Topic.ID == "" && e.Topic.RootID == "") {
		return b.ThreadID, false, nil
	}
	topic, err := channelAlias(tx, b.ID, "topic", e.Topic.ID)
	if err != nil {
		return "", false, err
	}
	root, err := channelAlias(tx, b.ID, "root", e.Topic.RootID)
	if err != nil {
		return "", false, err
	}
	id := defaultString(topic, root)
	created := id == ""
	if topic != "" && root != "" && topic != root {
		slog.Warn("channel topic and root refer to different threads", "binding_id", b.ID, "thread_id", topic)
	}
	if created {
		title := e.Text
		if e.Seed != nil && e.Seed.Text != "" {
			title = e.Seed.Text
		}
		id, err = createChannelTopic(tx, b, title)
		if err != nil {
			return "", false, err
		}
	}
	if err = addAlias(tx, b.ID, id, "topic", e.Topic.ID); err != nil {
		return "", false, err
	}
	return id, created, addAlias(tx, b.ID, id, "root", e.Topic.RootID)
}

func createChannelTopic(tx *sql.Tx, b *model.ChannelBinding, title string) (string, error) {
	p, err := getProject(tx, b.ProjectID)
	if err != nil {
		return "", err
	}
	title, _, _ = strings.Cut(strings.TrimSpace(title), "\n")
	runes := []rune(title)
	title = string(runes[:min(len(runes), 120)])
	id, ts := newID("thr"), now()
	err = insertThread(tx, model.Thread{ID: id, ProjectID: b.ProjectID, Role: "coordinator", Title: defaultString(title, "Channel topic"), Status: "idle", WorkspaceMode: "shared", Workdir: p.WorkspacePath, Driver: p.CoordinatorDriver, Model: p.CoordinatorModel, Effort: p.CoordinatorEffort, CreatedAt: ts, UpdatedAt: ts})
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec("UPDATE threads SET channel_generated_title=1 WHERE id=?", id); err != nil {
		return "", err
	}
	seed, source := bindingHandleSeed(id, b.ConversationTitle)
	_, err = assignHandle(tx, b.ProjectID, id, seed, source)
	return id, err
}

// An ordinary quote of pending input belongs to the same main-chat turn.
// Existing topic aliases always win. Pending steers remain queued until their
// delivery is committed, including while the driver is accepting a steer.
func inFlightQuote(tx *sql.Tx, b *model.ChannelBinding, topic model.ChannelTopic, admission *model.ChannelEventAdmission) (bool, error) {
	if b.TopicMode != "on_reply" || topic.ID != "" || topic.RootID == "" {
		return false, nil
	}
	alias, err := channelAlias(tx, b.ID, "root", topic.RootID)
	if err != nil || alias != "" {
		return false, err
	}
	if admission != nil && admission.Active != nil && admission.Active(b.ThreadID, b.ID, topic.RootID) {
		return true, nil
	}
	// Detached state can outlive the scheduler. A native steer replaces
	// Origin with a delivery-only origin and retains pending IDs separately.
	var found bool
	err = tx.QueryRow(`SELECT EXISTS (
 SELECT 1 FROM queued_turns q, json_each(nullif(q.channel_origin_json,''),'$.source.message_ids') m
 WHERE q.thread_id=?1 AND json_extract(nullif(q.channel_origin_json,''),'$.delivery.binding_id')=?2 AND m.value=?3
 UNION ALL
 SELECT 1 FROM detached_turns d, json_each(coalesce(json_extract(d.state,'$.SteeredMessageIDs'),json_extract(d.state,'$.Origin.source.message_ids'))) m
 WHERE d.thread_id=?1 AND json_extract(d.state,'$.Origin.delivery.binding_id')=?2 AND m.value=?3
)`, b.ThreadID, b.ID, topic.RootID).Scan(&found)
	return found, err
}

func (d *Database) AcceptChannelEvent(adapter string, e model.ChannelEvent, admission *model.ChannelEventAdmission) (model.ChannelResult, error) {
	var zero model.ChannelResult
	var ready model.ChannelAdmissionCheck
	if admission != nil {
		ready = admission.Ready
	}
	hasSender := e.Sender.ID != "" || (e.Sender.StableID != "" && e.Sender.StableIDType != "")
	if e.EventID == "" || e.Conversation.ID == "" || (e.Conversation.Kind != "direct" && e.Conversation.Kind != "group") || len(e.MessageIDs) == 0 || e.ReplyToID == "" || !hasSender || (e.Text == "" && len(e.AttachmentIDs) == 0) {
		return zero, model.ErrChannelInput
	}
	seen := map[string]bool{}
	for _, id := range e.MessageIDs {
		if id == "" || seen[id] {
			return zero, model.ErrChannelInput
		}
		seen[id] = true
	}
	hash := "v2:" + channelEventHash(e)
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.ChannelResult, error) {
		resolution, err := resolveChannelConversation(tx, adapter, e.Conversation, e.Sender, ready)
		b := resolution.Binding
		if err != nil {
			return zero, err
		}
		if resolution.AwaitingBinding {
			return model.ChannelResult{Status: "awaiting_binding", Reason: "expanded project name exceeds 120 characters"}, nil
		}
		if b == nil {
			// Older adapters can submit a full event. Pass only conversation metadata to storage.
			return model.ChannelResult{Status: "ignored", Reason: "unbound"}, recordChannelDiscovery(tx, adapter, e.Conversation)
		}
		if e.Conversation.Kind != b.ConversationKind {
			return zero, model.ErrChannelInput
		}
		ids, _ := json.Marshal(e.MessageIDs)
		batch, err := eventBatch(tx, b.ID, e, hash, string(ids))
		if err != nil || batch.Status != "new" {
			return batch, err
		}
		for _, id := range e.AttachmentIDs {
			var ok bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM channel_attachments WHERE binding_id=? AND attachment_id=?)", b.ID, id).Scan(&ok); err != nil {
				return zero, err
			}
			if !ok {
				return zero, model.ErrChannelInput
			}
		}
		pending, err := inFlightQuote(tx, b, e.Topic, admission)
		if err != nil {
			return zero, err
		}
		if pending {
			// Normalize only the destination, after hashing the original event.
			// Keep the seed, quoted text, platform root and reply ID for context.
			e.Topic = model.ChannelTopic{}
		}
		if _, err := channelTargetKey(tx, b.ID, e.Topic.ID, e.Topic.RootID, ""); err != nil {
			return zero, err
		}
		title := model.ChannelLabel(e.Conversation.Title)
		firstTitle := b.ConversationTitle == "" && title != ""
		ts := now()
		if _, err := tx.Exec(`UPDATE channel_bindings SET conversation_title=coalesce(nullif(?,''),conversation_title),last_seen=?,updated_at=? WHERE id=?`, title, ts, ts, b.ID); err != nil {
			return zero, err
		}
		b.ConversationTitle = defaultString(title, b.ConversationTitle)
		if firstTitle {
			if err := allocateBindingHandles(tx, &b.ID); err != nil {
				return zero, err
			}
		}
		thread, created, err := routeChannelEvent(tx, b, e)
		if err != nil {
			return zero, err
		}
		if ready != nil {
			if err := ready(b.ProjectID, thread, false); err != nil {
				return zero, err
			}
		}
		e.Sender.Name = defaultString(model.ChannelLabel(e.Sender.Name), model.ChannelLabel(defaultString(e.Sender.ID, e.Sender.StableID)))
		e.Conversation.Title = defaultString(title, model.ChannelLabel(e.Conversation.ID))
		e.Sender.Role = "external"
		if e.Sender.ID != "" && slices.Contains(b.OwnerIDs, e.Sender.ID) {
			e.Sender.Role = "owner"
		} else if e.Sender.Tenant == "internal" {
			e.Sender.Role = "member"
		}
		target := model.ChannelTarget{
			ConversationID: b.ConversationID, TopicID: e.Topic.ID, RootID: e.Topic.RootID,
			QuoteChain: e.Topic.QuoteChain, ReplyToID: e.ReplyToID,
		}
		origin := &model.ChannelOrigin{
			Delivery: model.ChannelDelivery{PlatformRootID: e.PlatformRootID, BindingID: b.ID, CausalID: newID("cause"), ChannelTarget: target},
			Source:   &model.ChannelSource{Conversation: e.Conversation, Sender: e.Sender, MessageIDs: e.MessageIDs, MentionedBot: e.MentionedBot, Quoted: e.Quoted, Seed: e.Seed},
		}
		queueID := newID("queue")
		cause := &model.RoutingCause{RootID: origin.Delivery.CausalID, Ancestry: []string{thread}}
		if e.Sender.Role != "owner" {
			cause.ApprovalFloor = model.ApprovalFloorChannelNonOwner
			cause.InternalChannelMember = e.Sender.Role == "member"
		}
		var dismissed *model.ThreadRequest
		if !created {
			req, err := getOpenRequest(tx, thread)
			if err != nil {
				return zero, err
			}
			if req.NeedsUserInput() && req.Choice != nil && (e.Sender.Role == "owner" || req.ChannelOrigin != nil && req.ChannelOrigin.Delivery.BindingID == b.ID) {
				if err := supersedeChoice(tx, req, ts); err != nil {
					return zero, err
				}
				dismissed = req
			}
		}
		attachments, _ := json.Marshal(nonNil(e.AttachmentIDs))
		if err := insertQueuedTurn(tx, model.QueuedTurn{ID: queueID, ThreadID: thread, ProjectID: b.ProjectID, SenderRole: "user", AuthorLabel: e.Sender.Name, Content: e.Text, Mode: b.RunningMode, CreatedAt: ts, ChannelOrigin: origin, Cause: cause}, string(attachments)); err != nil {
			return zero, err
		}
		if _, err = tx.Exec(`INSERT INTO channel_events(binding_id,message_id,event_id,thread_id,queue_id,created_at,batch_hash)
 SELECT ?,value,?,?,?,?,? FROM json_each(?)`, b.ID, e.EventID, thread, queueID, ts, hash, string(ids)); err != nil {
			return zero, err
		}
		_, err = tx.Exec("UPDATE threads SET status='idle',updated_at=? WHERE id=? AND status='resolved'", ts, thread)
		return model.ChannelResult{Status: "accepted", DismissedChoice: dismissed, Resolution: resolution, ThreadID: thread, QueueID: queueID, Created: created, BindingHandlesUpdated: firstTitle}, err
	})
}
func (d *Database) SetQueuedOrigin(thread, id string, o *model.ChannelOrigin) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec("UPDATE queued_turns SET channel_origin_json=? WHERE thread_id=? AND id=? AND channel_origin_json=''", encodeOrigin(o), thread, id)
	return err
}
