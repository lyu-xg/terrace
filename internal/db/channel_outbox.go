package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/secretguard"
)

// Resolve delivery and persist its actual state under the same write lock as
// the assistant's final message. A binding may have been disabled mid-turn.
func insertChannelOutput(tx *sql.Tx, messageID string, f model.ChannelFinish) (*model.ChannelOrigin, error) {
	var raw, thread, project, mode, role, status string
	var active, queued bool
	err := tx.QueryRow(`SELECT m.thread_id,m.channel_origin_json,t.project_id,m.role,m.status,coalesce(b.outbound_mode,''),coalesce(b.disabled_at='',0),
 EXISTS(SELECT 1 FROM channel_outbox WHERE message_id=m.id AND kind=?)
 FROM messages m JOIN threads t ON t.id=m.thread_id
 LEFT JOIN channel_bindings b ON b.id=json_extract(m.channel_origin_json,'$.delivery.binding_id') AND b.project_id=t.project_id
 WHERE m.id=? AND t.role='coordinator' AND m.role IN ('assistant','channel_outbound') AND m.channel_origin_json!=''`, f.Kind, messageID).Scan(&thread, &raw, &project, &role, &status, &mode, &active, &queued)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var o *model.ChannelOrigin
	if err = readChannelOrigin(raw, &o); err != nil || queued {
		// Retrying a committed finish must preserve its ID and any later receipt.
		return o, err
	}
	explicit := role == model.RoleChannelOutbound && o.Outbound != nil && o.Outbound.Mode == "proactive" && !o.Outbound.Automatic
	switch {
	case !active:
		o.Outbound = &model.ChannelOutbound{Mode: "silent", DeliveryStatus: "suppressed", SilentReason: "binding_disabled"}
	case o.Outbound != nil && o.Outbound.SilentReason == "explicit" && o.Outbound.DeliveryStatus == "":
		// A replayed finish must not recreate an outbox row retired at cutover.
		return o, nil
	case role == "assistant" && status == "done" && o.Outbound != nil && o.Outbound.SilentReason == "channel_no_reply":
		// The binding can switch modes after the tool call. Reserve the
		// decision in the same transaction as the final silent message.
		if mode == "explicit" && o.Delivery.CausalID != "" {
			_, err = tx.Exec(`INSERT INTO channel_delivery_state(binding_id,delivery_id) VALUES(?,?)
 ON CONFLICT(binding_id,delivery_id) DO NOTHING`, o.Delivery.BindingID, o.Delivery.CausalID)
		}
		return o, err
	case !explicit && (mode == "explicit" || o.Nudged):
		o.Outbound = &model.ChannelOutbound{Mode: "silent", DeliveryStatus: "suppressed", SilentReason: "explicit"}
		// Boot recovery observes streaming rows. A guardrail stop is an
		// interruption with a failure signal, unlike a user cancellation.
		failed := status == "error" || status == "streaming" || status == "interrupted" && f.InternalFailure
		if failed && (f.Kind == "turn_failed" || f.InternalFailure) {
			if err := recordChannelFailure(tx, project, thread, messageID, o.Delivery); err != nil {
				return nil, err
			}
		} else if status == "done" && mode == "explicit" && !o.Nudged && f.Decision != nil {
			if err := queueChannelDecision(tx, project, thread, o, *f.Decision); err != nil {
				return nil, err
			}
		}
	case f.Kind == "":
		// Internal-only finish. Preserve legacy suppression metadata.
		return o, nil
	default:
		f.Content, err = secretguard.Outbound(f.Content)
		if err != nil {
			return nil, err
		}
		if o.Outbound == nil || o.Outbound.OutboxID == "" {
			o.Outbound = &model.ChannelOutbound{Mode: f.Kind, DeliveryStatus: "pending", OutboxID: newID("out")}
		}
		t := o.Delivery
		key, err := channelTargetKey(tx, t.BindingID, t.TopicID, t.RootID, "")
		if err != nil {
			return nil, err
		}
		// The internal note stays on the transcript, including after settlement.
		delivery := *o
		meta := *o.Outbound
		meta.ThreadContext = ""
		delivery.Outbound = &meta
		ts := now()
		if _, err = tx.Exec(`INSERT INTO channel_outbox(id,binding_id,thread_id,message_id,kind,origin_json,content,target_key,available_at,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, o.Outbound.OutboxID, t.BindingID, thread, messageID, f.Kind, encodeOrigin(&delivery), f.Content, key, ts, ts, ts); err != nil {
			return nil, err
		}
	}
	if next := encodeOrigin(o); next != raw {
		_, err = tx.Exec("UPDATE messages SET channel_origin_json=? WHERE id=?", next, messageID)
	}
	return o, err
}

// Remember both platform names for a FIFO. A follow-up may omit the root after
// an acknowledgement supplies the platform topic ID for the first time.
func channelTargetKey(tx *sql.Tx, binding, topic, root, preferred string) (string, error) {
	if topic == "" && root == "" {
		return "main", nil
	}
	type alias struct{ kind, value string }
	aliases := []alias{{"topic", topic}, {"root", root}}
	key := preferred
	for _, a := range aliases {
		if a.value == "" {
			continue
		}
		var previous string
		err := tx.QueryRow("SELECT target_key FROM channel_targets WHERE binding_id=? AND kind=? AND value=?", binding, a.kind, a.value).Scan(&previous)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		if key == "" {
			key = previous
		} else if previous != key {
			if _, err = tx.Exec("UPDATE channel_targets SET target_key=? WHERE binding_id=? AND target_key=?", key, binding, previous); err != nil {
				return "", err
			}
			if _, err = tx.Exec("UPDATE channel_outbox SET target_key=? WHERE binding_id=? AND target_key=?", key, binding, previous); err != nil {
				return "", err
			}
		}
	}
	if key == "" {
		key = newID("target")
	}
	for _, a := range aliases {
		if a.value != "" {
			if _, err := tx.Exec("INSERT INTO channel_targets(binding_id,kind,value,target_key) VALUES(?,?,?,?) ON CONFLICT DO NOTHING", binding, a.kind, a.value, key); err != nil {
				return "", err
			}
		}
	}
	return key, nil
}

// SameChannelTarget reports whether two targets on one binding share an outbox
// FIFO, under the topic and root aliases channelTargetKey recorded. It never
// records an alias. A target with no recorded alias compares by its IDs.
func (d *Database) SameChannelTarget(binding string, a, b model.ChannelTarget) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	x, err := recordedTargetKey(d.conn, binding, a)
	if err != nil {
		return false, err
	}
	y, err := recordedTargetKey(d.conn, binding, b)
	if err != nil {
		return false, err
	}
	if x == "" || y == "" {
		return a.TopicID == b.TopicID && a.RootID == b.RootID, nil
	}
	return x == y, nil
}

func recordedTargetKey(q queryer, binding string, t model.ChannelTarget) (string, error) {
	if t.TopicID == "" && t.RootID == "" {
		return "main", nil
	}
	for _, a := range [][2]string{{"topic", t.TopicID}, {"root", t.RootID}} {
		if a[1] == "" {
			continue
		}
		var key string
		err := q.QueryRow("SELECT target_key FROM channel_targets WHERE binding_id=? AND kind=? AND value=?", binding, a[0], a[1]).Scan(&key)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		return key, err
	}
	return "", nil
}

func channelTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }

// Tool sends and authenticated proactive sends share the same transcript role.
// The orchestrator also used that role for legacy guardrail notifications.
const explicitOutbox = `(json_extract(o.origin_json,'$.outbound.mode') IS 'proactive'
 AND json_extract(o.origin_json,'$.outbound.automatic') IS NOT 1
 AND EXISTS (SELECT 1 FROM messages m WHERE m.id=o.message_id AND m.thread_id=o.thread_id AND m.role='channel_outbound'))`

// Keep live leases valid for successful receipts, but never retry them, even
// if the binding switches back to legacy before the adapter responds.
const retiredLease = `json_extract(o.origin_json,'$.outbound.silent_reason') IS 'explicit'`

func retireImplicitOutbox(tx *sql.Tx, binding string) error {
	if _, err := tx.Exec(`UPDATE channel_outbox AS o SET origin_json=json_set(origin_json,'$.outbound.silent_reason','explicit')
 WHERE binding_id=? AND status='leased' AND NOT `+explicitOutbox, binding); err != nil {
		return err
	}
	_, err := suppressOutbox(tx, `o.binding_id=? AND o.status='pending' AND NOT `+explicitOutbox, binding)
	return err
}

type channelExpiry struct{ binding, thread, message, outbox, kind string }

// Suppression is terminal. A dead row would raise a delivery failure and
// prevent topic cleanup. Keep the outcome on the transcript instead.
func suppressOutbox(tx *sql.Tx, where string, args ...any) ([]channelExpiry, error) {
	rows, err := collect(tx, func(s scanner) (channelExpiry, error) {
		var e channelExpiry
		err := s.Scan(&e.thread, &e.message)
		return e, err
	}, "DELETE FROM channel_outbox AS o WHERE "+where+" RETURNING thread_id,message_id", args...)
	if err != nil {
		return nil, err
	}
	for _, e := range rows {
		if _, err := tx.Exec(`UPDATE messages SET channel_origin_json=json_set(channel_origin_json,'$.outbound',
 json_object('mode','silent','delivery_status','','silent_reason','explicit'))
 WHERE id=? AND channel_origin_json!=''`, e.message); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

const maxChannelAttempts = 8

func expireChannelLeases(tx *sql.Tx, adapter, at string) ([]model.ChannelLeaseExpiry, error) {
	suppressed, err := suppressOutbox(tx, `o.status='leased' AND o.available_at<=?
 AND EXISTS (SELECT 1 FROM channel_bindings b WHERE b.id=o.binding_id AND b.adapter_id=?
 AND (`+retiredLease+` OR (b.outbound_mode='explicit' AND NOT `+explicitOutbox+`)))`, at, adapter)
	if err != nil {
		return nil, err
	}
	expired, err := collect(tx, func(s scanner) (channelExpiry, error) {
		var e channelExpiry
		err := s.Scan(&e.binding, &e.thread, &e.message, &e.outbox, &e.kind)
		return e, err
	}, `UPDATE channel_outbox SET status='dead',lease_id='',last_error='Delivery lease expired',updated_at=?
 WHERE status='leased' AND available_at<=? AND attempts>=?
 AND binding_id IN (SELECT id FROM channel_bindings WHERE adapter_id=? AND disabled_at='')
 RETURNING binding_id,thread_id,message_id,id,kind`, at, at, maxChannelAttempts, adapter)
	if err != nil || len(expired)+len(suppressed) == 0 {
		return nil, err
	}
	var updated []model.ChannelLeaseExpiry
	index := map[string]int{}
	for _, e := range append(expired, suppressed...) {
		i, ok := index[e.thread]
		if !ok {
			thread, err := getThread(tx, e.thread)
			if err != nil {
				return nil, err
			}
			if thread == nil {
				continue
			}
			i = len(updated)
			index[e.thread] = i
			updated = append(updated, model.ChannelLeaseExpiry{Thread: *thread})
		}
		var m *model.Message
		if e.outbox == "" {
			m, err = one(tx.QueryRow("SELECT "+projectMessageColumns(false)+" FROM messages WHERE id=?", e.message), scanMessage)
		} else {
			m, err = settleChannelDelivery(tx, e.binding, e.thread, e.message, e.outbox, e.kind, "dead", nil)
		}
		if err != nil {
			return nil, err
		}
		if m != nil {
			updated[i].Messages = append(updated[i].Messages, *m)
		}
	}
	return updated, nil
}

func (d *Database) ClaimChannelOutbox(adapter string, limit int) ([]model.ChannelItem, []model.ChannelLeaseExpiry, error) {
	if limit < 1 || limit > 100 {
		return nil, nil, model.ErrChannelInput
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var updated []model.ChannelLeaseExpiry
	items, err := transaction(d.conn, func(tx *sql.Tx) ([]model.ChannelItem, error) {
		at := time.Now()
		var err error
		updated, err = expireChannelLeases(tx, adapter, channelTime(at))
		if err != nil {
			return nil, err
		}
		items, err := collect(tx, func(s scanner) (model.ChannelItem, error) {
			var item model.ChannelItem
			var raw string
			err := s.Scan(&item.ID, &item.BindingID, &item.ThreadID, &item.Kind, &item.Content, &raw, &item.ConversationKind, &item.TopicMode)
			if err == nil {
				var o model.ChannelOrigin
				err = json.Unmarshal([]byte(raw), &o)
				item.Target = o.Delivery.ChannelTarget
				if o.Outbound != nil && o.Outbound.ViaTool {
					item.ContentKind = o.Outbound.ContentKind
				}
				item.PlatformRootID = o.Delivery.PlatformRootID
			}
			return item, err
		}, `SELECT o.id,o.binding_id,o.thread_id,o.kind,o.content,o.origin_json,b.conversation_kind,b.topic_mode FROM channel_outbox o JOIN channel_bindings b ON b.id=o.binding_id
 WHERE b.adapter_id=? AND b.disabled_at='' AND o.status IN ('pending','leased') AND o.available_at<=?
 AND (b.outbound_mode!='explicit' OR `+explicitOutbox+`)
 AND NOT EXISTS(SELECT 1 FROM channel_outbox prev WHERE prev.binding_id=o.binding_id AND prev.target_key=o.target_key
 AND prev.status IN ('pending','leased') AND prev.rowid<o.rowid
 AND json_extract(prev.origin_json,'$.outbound.silent_reason') IS NOT 'explicit') ORDER BY o.rowid LIMIT ?`, adapter, channelTime(at), limit)
		if err != nil {
			return nil, err
		}
		for i := range items {
			item := &items[i]
			item.LeaseID = newID("lease")
			item.LeaseUntil = channelTime(at.Add(time.Minute))
			_, err = tx.Exec("UPDATE channel_outbox SET status='leased',lease_id=?,available_at=?,attempts=attempts+1,updated_at=? WHERE id=?", item.LeaseID, item.LeaseUntil, channelTime(at), item.ID)
			if err != nil {
				return nil, err
			}
		}
		return items, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return items, updated, nil
}

// A notice is consumed once, separately from the delivery lease. Dead items
// stay visible to operators even when the notification command fails.
func (d *Database) ClaimChannelDeadNotice(adapter string) (*model.ChannelDeadNotice, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var n model.ChannelDeadNotice
	err := d.conn.QueryRow(`UPDATE channel_outbox SET dead_notice_claimed=1 WHERE id=(
 SELECT o.id FROM channel_outbox o JOIN channel_bindings b ON b.id=o.binding_id
 WHERE b.adapter_id=? AND b.disabled_at='' AND o.status='dead' AND o.dead_notice_claimed=0
 ORDER BY o.updated_at,o.rowid LIMIT 1)
 RETURNING id,json_extract(origin_json,'$.delivery.conversation_id'),kind,attempts,substr(last_error,1,256)`, adapter).
		Scan(&n.OutboxID, &n.ConversationID, &n.Kind, &n.Attempts, &n.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func (d *Database) AckChannelOutbox(adapter, id string, a model.ChannelAck) (*model.Thread, *model.Message, error) {
	if a.PlatformRootID != "" {
		if a.RootID != "" && a.RootID != a.PlatformRootID {
			return nil, nil, model.ErrChannelInput
		}
		a.RootID = a.PlatformRootID
	}
	if a.LeaseID == "" || (a.Status != "sent" && a.Status != "failed") || !validPlatformMessageIDs(a.PlatformMessageIDs) {
		return nil, nil, model.ErrChannelInput
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var updated *model.Message
	dead, err := transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		var binding, thread, key, messageID, kind string
		var attempts int
		var opening, retired bool
		err := tx.QueryRow(`SELECT b.id,o.thread_id,o.attempts,o.target_key,o.message_id,o.kind,`+retiredLease+`,
 b.disabled_at='' AND b.topic_mode IN ('per_topic','on_reply') AND o.thread_id!=b.thread_id
 AND coalesce(json_extract(o.origin_json,'$.outbound.mode'),'')='proactive'
 AND coalesce(json_extract(o.origin_json,'$.delivery.topic_id'),'')=''
 AND coalesce(json_extract(o.origin_json,'$.delivery.root_id'),'')=''
 AND EXISTS(SELECT 1 FROM threads WHERE id=o.thread_id AND project_id=b.project_id AND role!='chat')
 FROM channel_outbox o JOIN channel_bindings b ON b.id=o.binding_id
 WHERE o.id=? AND b.adapter_id=? AND o.lease_id=? AND o.status='leased'`, id, adapter, a.LeaseID).Scan(&binding, &thread, &attempts, &key, &messageID, &kind, &retired, &opening)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, model.ErrChannelConflict
		}
		if err != nil {
			return nil, err
		}
		status := "sent"
		at := time.Now()
		next := at
		if a.Status == "failed" {
			status = "dead"
			if retired && a.Retryable {
				if _, err := suppressOutbox(tx, "o.id=?", id); err != nil {
					return nil, err
				}
				updated, err = one(tx.QueryRow("SELECT "+projectMessageColumns(false)+" FROM messages WHERE id=?", messageID), scanMessage)
				return nil, err
			}
			if a.Retryable && attempts < maxChannelAttempts {
				status = "pending"
				next = at.Add(time.Second * time.Duration(1<<min(attempts, 8)))
			}
		}
		// A failed opening can still have visible segments. Keep them on
		// their original thread once the adapter has finished retrying.
		if status == "sent" || (status == "dead" && opening && len(a.PlatformMessageIDs) > 0) {
			if opening && a.RootID == "" && len(a.PlatformMessageIDs) > 0 {
				a.RootID = a.PlatformMessageIDs[0]
			}
			// A room post uses the main FIFO only until its topic is known.
			if key == "main" && (a.TopicID != "" || a.RootID != "") {
				key = ""
			}
			key, err = channelTargetKey(tx, binding, a.TopicID, a.RootID, key)
			if err != nil {
				return nil, err
			}
			// In on_reply, a flat base message must remain available as
			// a future fork even if the platform echoes a root in its receipt.
			var valid bool
			if err := tx.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM channel_threads t JOIN channel_bindings b ON b.id=t.binding_id
 JOIN channel_outbox o ON o.binding_id=b.id
 WHERE b.id=? AND t.thread_id=? AND o.id=? AND b.topic_mode IN ('per_topic','on_reply')
 AND (t.thread_id!=b.thread_id OR
  (b.topic_mode='per_topic' AND
   (b.conversation_kind!='group' OR coalesce(json_extract(o.origin_json,'$.outbound.mode'),'')!='proactive') AND
   coalesce(json_extract(o.origin_json,'$.delivery.topic_id'),'')='' AND
   coalesce(json_extract(o.origin_json,'$.delivery.root_id'),'')='')))`, binding, thread, id).Scan(&valid); err != nil {
				return nil, err
			}
			if opening || valid {
				if err := addAlias(tx, binding, thread, "topic", a.TopicID); err != nil {
					return nil, err
				}
				if err := addAlias(tx, binding, thread, "root", a.RootID); err != nil {
					return nil, err
				}
				if opening {
					for _, root := range a.PlatformMessageIDs {
						if err := addAlias(tx, binding, thread, "root", root); err != nil {
							return nil, err
						}
						if _, err := channelTargetKey(tx, binding, "", root, key); err != nil {
							return nil, err
						}
					}
				}
			}
		}
		ids, _ := json.Marshal(nonNil(a.PlatformMessageIDs))
		_, err = tx.Exec("UPDATE channel_outbox SET status=?,lease_id='',available_at=?,platform_message_id=?,last_error=?,updated_at=? WHERE id=?", status, channelTime(next), string(ids), a.Error, channelTime(at), id)
		if err != nil || status == "pending" {
			return nil, err
		}
		updated, err = settleChannelDelivery(tx, binding, thread, messageID, id, kind, status, a.PlatformMessageIDs)
		if err != nil {
			return nil, err
		}
		if status == "dead" {
			return getThread(tx, thread)
		}
		return nil, err
	})
	if err != nil {
		return nil, nil, err
	}
	return dead, updated, nil
}

func settleChannelDelivery(tx *sql.Tx, binding, thread, messageID, outboxID, kind, status string, ids []string) (*model.Message, error) {
	m, err := one(tx.QueryRow("SELECT "+projectMessageColumns(false)+" FROM messages WHERE thread_id=? AND id=?", thread, messageID), scanMessage)
	if err != nil || m == nil {
		return nil, err
	}
	if m.ChannelOrigin == nil {
		m.ChannelOrigin = &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: binding}}
	}
	if m.ChannelOrigin.Outbound == nil {
		m.ChannelOrigin.Outbound = &model.ChannelOutbound{Mode: kind, OutboxID: outboxID}
	}
	meta := m.ChannelOrigin.Outbound
	meta.DeliveryStatus = status
	if len(ids) > 0 {
		for _, id := range ids {
			if err = addOutboundKey(tx, binding, thread, messageID, "outbox", outboundKey{"platform_message_id", id}); err != nil {
				return nil, err
			}
		}
		meta.PlatformMessageIDs = ids
	}
	_, err = tx.Exec("UPDATE messages SET channel_origin_json=? WHERE id=?", encodeOrigin(m.ChannelOrigin), messageID)
	return m, err
}

func (d *Database) CreateChannelTurn(assistant model.Message, input *model.Message, queueIDs, reportIDs []string) (*model.Message, *model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	type pair struct{ assistant, input *model.Message }
	p, err := transaction(d.conn, func(tx *sql.Tx) (pair, error) {
		var p pair
		var err error
		if input != nil {
			p.input, err = createMessage(tx, *input, queueIDs)
			if err != nil {
				return p, err
			}

		}
		p.assistant, err = createMessage(tx, assistant, nil)
		if err != nil {
			return p, err
		}
		// A rejected channel start must claim the input, expose the failure
		// and record the alert atomically, even in automatic delivery mode.
		if assistant.Status == "error" && assistant.ChannelOrigin != nil {
			var project string
			if err = tx.QueryRow("SELECT project_id FROM threads WHERE id=?", assistant.ThreadID).Scan(&project); err != nil {
				return p, err
			}
			if err = recordChannelFailure(tx, project, assistant.ThreadID, p.assistant.ID, assistant.ChannelOrigin.Delivery); err != nil {
				return p, err
			}
			p.assistant.ChannelOrigin, err = insertChannelOutput(tx, p.assistant.ID, model.ChannelFinish{Kind: "turn_failed"})
			if err != nil {
				return p, err
			}
			return p, nil
		}
		if len(reportIDs) > 0 {
			ids, _ := json.Marshal(reportIDs)
			if _, err = tx.Exec("UPDATE messages SET channel_report_ids=? WHERE id=?", string(ids), p.assistant.ID); err != nil {
				return p, err
			}
		}
		_, err = tx.Exec("DELETE FROM detached_continuations WHERE thread_id=?", assistant.ThreadID)
		return p, err
	})
	return p.assistant, p.input, err
}

func recoverChannelOutputs(tx *sql.Tx) error {
	// Assistant rows only retain a destination. Recover the triggering input
	// in transcript order (a native steer can move the live row) before
	// deciding whether a crash warrants a failure notice in the chat.
	type interrupted struct{ id, role, project, thread, title, raw, cause, input string }
	rows, err := collect(tx, func(s scanner) (interrupted, error) {
		var v interrupted
		err := s.Scan(&v.id, &v.role, &v.project, &v.thread, &v.title, &v.raw, &v.cause, &v.input)
		return v, err
	}, `SELECT m.id,t.role,t.project_id,t.id,t.title,m.channel_origin_json,m.cause_json,
 coalesce((SELECT i.channel_origin_json FROM messages i WHERE i.thread_id=m.thread_id
   AND (i.created_at,i.rowid)<(m.created_at,m.rowid) ORDER BY i.created_at DESC,i.rowid DESC LIMIT 1),'')
 FROM messages m JOIN threads t ON t.id=m.thread_id
 WHERE t.role!='chat' AND m.status='streaming' AND m.role='assistant' AND m.channel_origin_json!='' AND m.channel_interrupted=0
 AND NOT EXISTS(SELECT 1 FROM detached_turns WHERE message_id=m.id)
 AND NOT EXISTS(SELECT 1 FROM thread_requests r JOIN approvals a ON a.request_id=r.id
   WHERE r.thread_id=t.id AND r.status='answering' AND r.resolution_summary LIKE ?)
 AND NOT EXISTS(SELECT 1 FROM thread_requests r WHERE t.role='worker' AND r.source_message_id=m.id AND r.status IN ('pending','answering')) ORDER BY m.rowid`, approvalReplyRecorded+"%")
	if err != nil {
		return err
	}
	for _, v := range rows {
		var origin *model.ChannelOrigin
		if err := readChannelOrigin(v.raw, &origin); err != nil {
			return err
		}
		if v.role == "coordinator" {
			var input *model.ChannelOrigin
			if err := readChannelOrigin(v.input, &input); err != nil {
				return err
			}
			if input.FromChat() && input.SameRequest(origin) {
				_, err = insertChannelOutput(tx, v.id, model.ChannelFinish{Kind: "turn_failed"})
			} else if origin != nil {
				origin.Outbound = &model.ChannelOutbound{Mode: "silent", DeliveryStatus: "suppressed", SilentReason: "interrupted"}
				if _, err = tx.Exec("UPDATE messages SET channel_origin_json=? WHERE id=?", encodeOrigin(origin), v.id); err == nil {
					_, err = insertChannelOutput(tx, v.id, model.ChannelFinish{InternalFailure: true})
				}
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM pending_coordinator_updates WHERE target_thread_id=? AND id IN (
 SELECT j.value FROM messages m,json_each(m.channel_report_ids) j WHERE m.id=?)`, v.thread, v.id); err != nil {
				return err
			}
			continue
		}
		var cause *model.RoutingCause
		if err := readCause(v.cause, &cause); err != nil {
			return err
		}
		payload, err := json.Marshal(model.WorkerUpdatePayload{Origin: origin.Inherit(), Cause: cause, WorkerTitle: v.title, Body: "The worker was interrupted by a server restart before reporting its result."})
		if err != nil {
			return err
		}
		if err := insertCoordinatorUpdate(tx, model.PendingCoordinatorUpdate{ID: "update_" + v.id, ProjectID: v.project, WorkerThreadID: v.thread, PayloadJSON: string(payload)}); err != nil {
			return err
		}
	}
	return nil
}
