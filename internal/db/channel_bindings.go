package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

func encodeOrigin(o *model.ChannelOrigin) string {
	if o == nil {
		return ""
	}
	data, _ := json.Marshal(o) // concrete struct contains only JSON scalar and slice fields
	return string(data)
}
func readChannelOrigin(raw string, o **model.ChannelOrigin) error { return decodeJSON(raw, o, nil) }

const bindingColumns = `id,project_id,adapter_id,conversation_id,conversation_kind,conversation_title,last_seen,coalesce(thread_id,''),topic_mode,running_mode,owner_ids_json,disabled_at,exec_policy_json,outbound_mode,
 (SELECT count(*) FROM channel_outbox WHERE binding_id=channel_bindings.id AND status='dead')`

func scanBinding(s scanner) (model.ChannelBinding, error) {
	var b model.ChannelBinding
	var owners, policy string
	err := s.Scan(&b.ID, &b.ProjectID, &b.AdapterID, &b.ConversationID, &b.ConversationKind, &b.ConversationTitle, &b.LastSeen, &b.ThreadID, &b.TopicMode, &b.RunningMode, &owners, &b.DisabledAt, &policy, &b.OutboundMode, &b.DeadItems)
	if err == nil {
		err = decodeJSON(owners, &b.OwnerIDs, []string{})
	}
	if err == nil {
		b.ExecPolicy, err = decodeExecPolicy(policy)
	}
	return b, err
}
func (d *Database) GetChannelBinding(project, id string) (*model.ChannelBinding, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return one(d.conn.QueryRow("SELECT "+bindingColumns+" FROM channel_bindings WHERE project_id=? AND id=?", project, id), scanBinding)
}
func (d *Database) ListChannelBindings(project, adapter string) ([]model.ChannelBinding, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if adapter != "" {
		return adapterBindings(d.conn, adapter)
	}
	return collect(d.conn, scanBinding, "SELECT "+bindingColumns+" FROM channel_bindings WHERE project_id=? ORDER BY rowid", project)
}
func adapterBindings(q queryer, adapter string) ([]model.ChannelBinding, error) {
	return collect(q, scanBinding, "SELECT "+bindingColumns+" FROM channel_bindings WHERE adapter_id=? AND disabled_at='' ORDER BY rowid", adapter)
}

// A single read snapshot prevents an adapter from observing both the bindings
// before a cutover and the disabled policy after it.
func (d *Database) AdapterChannelState(adapter, conversation string) (model.AdapterChannelState, error) {
	return transaction(d.roConn, func(tx *sql.Tx) (model.AdapterChannelState, error) {
		var state model.AdapterChannelState
		var err error
		if conversation == "" {
			state.Bindings, err = adapterBindings(tx, adapter)
		} else {
			var b *model.ChannelBinding
			b, err = activeBinding(tx, adapter, conversation)
			state.Bindings = []model.ChannelBinding{}
			if b != nil {
				state.Bindings = append(state.Bindings, *b)
			}
		}
		if err != nil {
			return state, err
		}
		err = tx.QueryRow("SELECT coalesce((SELECT revision FROM channel_autobind_policies WHERE adapter_id=?),'')", adapter).Scan(&state.AutoBindRevision)
		return state, err
	})
}
func activeBinding(q queryer, adapter, conversation string) (*model.ChannelBinding, error) {
	return one(q.QueryRow("SELECT "+bindingColumns+" FROM channel_bindings WHERE adapter_id=? AND conversation_id=? AND disabled_at=''", adapter, conversation), scanBinding)
}
func routesTopics(mode string) bool {
	return mode == "per_topic" || mode == "on_reply"
}

func validModes(topic, running string) bool {
	return (routesTopics(topic) || topic == "shared") && (running == "queue" || running == "steer")
}
func (d *Database) CreateChannelBinding(b model.ChannelBinding, reset bool) (*model.ChannelBinding, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ChannelBinding, error) {
		created, _, err := createChannelBinding(tx, b, reset)
		return created, err
	})
}

func bindingDefaults(b model.ChannelBinding) model.ChannelBinding {
	b.TopicMode = defaultString(b.TopicMode, "shared")
	b.RunningMode = defaultString(b.RunningMode, "queue")
	b.OwnerIDs = nonNil(b.OwnerIDs)
	return b
}

func validateBinding(b model.ChannelBinding) error {
	if b.ProjectID == model.ChatProjectID || strings.TrimSpace(b.AdapterID) == "" || strings.TrimSpace(b.ConversationID) == "" || (b.ConversationKind != "group" && b.ConversationKind != "direct") || !validModes(b.TopicMode, b.RunningMode) || !validOutboundMode(b.OutboundMode) {
		return model.ErrChannelInput
	}
	return nil
}

func createChannelBinding(tx *sql.Tx, b model.ChannelBinding, reset bool) (*model.ChannelBinding, bool, error) {
	b = bindingDefaults(b)
	if err := validateBinding(b); err != nil {
		return nil, false, err
	}
	t, err := getThread(tx, b.ThreadID)
	if err != nil {
		return nil, false, err
	}
	if t == nil || t.ProjectID != b.ProjectID || t.Role != "coordinator" {
		return nil, false, fmt.Errorf("%w: select a Coordinator in this project", model.ErrChannelInput)
	}
	var used, history, busy bool
	// A newly opened topic has no platform alias until its first receipt.
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM channel_threads WHERE thread_id=?)
 OR EXISTS(SELECT 1 FROM channel_outbox o JOIN channel_bindings b ON b.id=o.binding_id
 WHERE o.thread_id=?1 AND b.disabled_at='' AND o.status IN ('pending','leased'))
 OR EXISTS(SELECT 1 FROM channel_bindings WHERE adapter_id=? AND conversation_id=? AND disabled_at=''),
 EXISTS(SELECT 1 FROM messages WHERE thread_id=?),EXISTS(SELECT 1 FROM queued_turns WHERE thread_id=?)`, t.ID, b.AdapterID, b.ConversationID, t.ID, t.ID).Scan(&used, &history, &busy)
	if err != nil {
		return nil, false, err
	}
	if used || busy || t.Status == "running" || t.PendingRequest != nil {
		return nil, false, model.ErrChannelConflict
	}
	resetNeeded := history || t.RemoteSessionID != ""
	if resetNeeded {
		if !reset {
			return nil, false, fmt.Errorf("%w: confirm reset_session for this thread's history", model.ErrChannelConflict)
		}
		if _, err = tx.Exec(`UPDATE threads SET remote_session_id='',context_tokens=0,
 history_after=coalesce((SELECT id FROM messages WHERE thread_id=threads.id ORDER BY created_at DESC,rowid DESC LIMIT 1),'')
 WHERE id=?`, t.ID); err != nil {
			return nil, false, err
		}
	}
	b.ID = newID("bind")
	b.DisabledAt = ""
	b.DeadItems = 0
	policy, normalized, err := encodeExecPolicy(b.ExecPolicy)
	if err != nil {
		return nil, false, err
	}
	b.ExecPolicy = normalized
	owners, _ := json.Marshal(b.OwnerIDs)
	ts := now()
	err = tx.QueryRow(`INSERT INTO channel_bindings(id,project_id,adapter_id,conversation_id,conversation_kind,thread_id,topic_mode,running_mode,owner_ids_json,exec_policy_json,outbound_mode,created_at,updated_at,conversation_title,last_seen)
 SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,coalesce(d.title,''),coalesce(d.last_seen,'') FROM (SELECT 1)
 LEFT JOIN channel_discoveries d ON d.adapter_id=? AND d.conversation_id=? AND d.last_seen>?
 RETURNING conversation_title,last_seen`, b.ID, b.ProjectID, b.AdapterID, b.ConversationID, b.ConversationKind, t.ID, b.TopicMode, b.RunningMode, string(owners), policy, b.OutboundMode, ts, ts, b.AdapterID, b.ConversationID, discoveryCutoff()).Scan(&b.ConversationTitle, &b.LastSeen)
	if err == nil {
		err = allocateBindingHandles(tx, &b.ID)
	}
	if err == nil {
		_, err = tx.Exec("DELETE FROM channel_discoveries WHERE adapter_id=? AND conversation_id=?", b.AdapterID, b.ConversationID)
	}
	return &b, resetNeeded, err
}
func (d *Database) ConfigureChannelBinding(project, id string, topic, running *string, owners *[]string, disable bool, policy ...*model.ExecutionPolicy) error {
	patch := model.ChannelBindingPatch{Topic: topic, Running: running, Owners: owners, Disable: disable}
	if len(policy) > 1 {
		return model.ErrChannelInput
	}
	if len(policy) == 1 {
		patch.ExecPolicy = policy[0]
	}
	return d.PatchChannelBinding(project, id, patch)
}

func validOutboundMode(mode string) bool {
	return mode == "" || mode == "legacy" || mode == "explicit"
}

func (d *Database) PatchChannelBinding(project, id string, patch model.ChannelBindingPatch) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		b, err := one(tx.QueryRow("SELECT "+bindingColumns+" FROM channel_bindings WHERE project_id=? AND id=? AND disabled_at=''", project, id), scanBinding)
		if err != nil {
			return false, err
		}
		if b == nil {
			return false, model.ErrChannelUnbound
		}
		if patch.Outbound != nil && !validOutboundMode(*patch.Outbound) {
			return false, model.ErrChannelInput
		}
		if patch.Disable || patch.Outbound != nil && *patch.Outbound != "explicit" {
			// An outstanding decision is meaningful only while this binding is explicit.
			if _, err := tx.Exec(`DELETE FROM queued_turns WHERE sender_role='channel_decision' AND json_extract(channel_origin_json,'$.delivery.binding_id')=?`, id); err != nil {
				return false, err
			}
		}
		if patch.Disable {
			// A Coordinator may have no inbound or outbound receipts yet.
			// Keep its isolation link until the thread itself is deleted.
			_, err = tx.Exec("UPDATE channel_bindings SET thread_id=CASE WHEN ? THEN thread_id END,disabled_at=?,updated_at=? WHERE id=?", b.ExecPolicy.RequiresBridge(), now(), now(), id)
			return true, err
		}
		if patch.Topic != nil {
			b.TopicMode = *patch.Topic
		}
		if patch.Outbound != nil {
			b.OutboundMode = *patch.Outbound
			if b.OutboundMode == "explicit" {
				if err := retireImplicitOutbox(tx, id); err != nil {
					return false, err
				}
			}
		}
		if patch.Running != nil {
			b.RunningMode = *patch.Running
		}
		if !validModes(b.TopicMode, b.RunningMode) {
			return false, model.ErrChannelInput
		}
		if patch.Owners != nil {
			b.OwnerIDs = nonNil(*patch.Owners)
		}
		if patch.ExecPolicy != nil {
			b.ExecPolicy = patch.ExecPolicy
		}
		encoded, _, err := encodeExecPolicy(b.ExecPolicy)
		if err != nil {
			return false, err
		}
		raw, _ := json.Marshal(b.OwnerIDs)
		_, err = tx.Exec("UPDATE channel_bindings SET topic_mode=?,running_mode=?,owner_ids_json=?,exec_policy_json=?,outbound_mode=?,updated_at=? WHERE id=?", b.TopicMode, b.RunningMode, string(raw), encoded, b.OutboundMode, now(), id)
		return true, err
	})
	return err
}
func (d *Database) AddChannelAttachment(adapter, conversation, binding string, a model.Attachment) (*model.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Attachment, error) {
		b, err := activeBinding(tx, adapter, conversation)
		if err != nil {
			return nil, err
		}
		if b == nil || b.ID != binding || b.ProjectID != a.ProjectID {
			return nil, model.ErrChannelUnbound
		}
		saved, err := addAttachment(tx, a)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec("INSERT INTO channel_attachments(attachment_id,binding_id) VALUES(?,?)", saved.ID, b.ID)
		return saved, err
	})
}
