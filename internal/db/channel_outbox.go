package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func insertChannelOutput(tx *sql.Tx, messageID string, f model.ChannelFinish) error {
	var raw string
	err := tx.QueryRow(`SELECT m.channel_origin_json FROM messages m JOIN threads t ON t.id=m.thread_id
 WHERE m.id=? AND t.role='coordinator' AND m.role='assistant' AND m.channel_origin_json!=''`, messageID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var o *model.ChannelOrigin
	if err = readChannelOrigin(raw, &o); err != nil {
		return err
	}
	t := o.Delivery
	key := defaultString(t.RootID, t.TopicID)
	// A root may gain its platform topic ID after the first reply.
	if t.TopicID != "" || t.RootID != "" {
		var existing string
		err = tx.QueryRow(`SELECT target_key FROM channel_outbox WHERE binding_id=? AND
 ((?!='' AND json_extract(origin_json,'$.delivery.topic_id')=?) OR
 (?!='' AND json_extract(origin_json,'$.delivery.root_id')=?)) ORDER BY rowid LIMIT 1`, t.BindingID, t.TopicID, t.TopicID, t.RootID, t.RootID).Scan(&existing)
		if err == nil {
			key = existing
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	ts := now()
	_, err = tx.Exec(`INSERT INTO channel_outbox(id,binding_id,thread_id,message_id,kind,origin_json,content,target_key,available_at,created_at,updated_at)
 SELECT ?,b.id,m.thread_id,m.id,?,?,?,?,?,?,? FROM channel_bindings b JOIN messages m ON m.id=?
 WHERE b.id=? AND b.disabled_at='' ON CONFLICT(message_id,kind) DO NOTHING`, newID("out"), f.Kind, raw, f.Content, key, ts, ts, ts, messageID, t.BindingID)
	return err
}

func channelTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }

func (d *Database) ClaimChannelOutbox(adapter string, limit int) ([]model.ChannelItem, error) {
	if limit < 1 || limit > 100 {
		return nil, model.ErrChannelInput
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) ([]model.ChannelItem, error) {
		at := time.Now()
		items, err := collect(tx, func(s scanner) (model.ChannelItem, error) {
			var item model.ChannelItem
			var raw string
			err := s.Scan(&item.ID, &item.Kind, &item.Content, &raw)
			if err == nil {
				var o model.ChannelOrigin
				err = json.Unmarshal([]byte(raw), &o)
				item.Target = o.Delivery.ChannelTarget
			}
			return item, err
		}, `SELECT o.id,o.kind,o.content,o.origin_json FROM channel_outbox o JOIN channel_bindings b ON b.id=o.binding_id
 WHERE b.adapter_id=? AND b.disabled_at='' AND o.status IN ('pending','leased') AND o.available_at<=?
 AND NOT EXISTS(SELECT 1 FROM channel_outbox prev WHERE prev.binding_id=o.binding_id AND prev.target_key=o.target_key
 AND prev.status IN ('pending','leased') AND prev.rowid<o.rowid) ORDER BY o.rowid LIMIT ?`, adapter, channelTime(at), limit)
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
}
func (d *Database) AckChannelOutbox(adapter, id string, a model.ChannelAck) error {
	if a.LeaseID == "" || (a.Status != "sent" && a.Status != "failed") {
		return model.ErrChannelInput
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		var binding, thread string
		var attempts int
		err := tx.QueryRow(`SELECT b.id,o.thread_id,o.attempts FROM channel_outbox o JOIN channel_bindings b ON b.id=o.binding_id
 WHERE o.id=? AND b.adapter_id=? AND b.disabled_at='' AND o.lease_id=? AND o.status='leased'`, id, adapter, a.LeaseID).Scan(&binding, &thread, &attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return false, model.ErrChannelConflict
		}
		if err != nil {
			return false, err
		}
		status := "sent"
		at := time.Now()
		next := at
		if a.Status == "failed" {
			status = "dead"
			if a.Retryable && attempts < 8 {
				status = "pending"
				next = at.Add(time.Second * time.Duration(1<<min(attempts, 8)))
			}
		} else {
			var valid bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM channel_threads WHERE binding_id=? AND thread_id=?)", binding, thread).Scan(&valid); err != nil {
				return false, err
			}
			if valid {
				if err := addAlias(tx, binding, thread, "topic", a.TopicID); err != nil {
					return false, err
				}
				if err := addAlias(tx, binding, thread, "root", a.RootID); err != nil {
					return false, err
				}
			}
		}
		ids, _ := json.Marshal(nonNil(a.PlatformMessageIDs))
		_, err = tx.Exec("UPDATE channel_outbox SET status=?,lease_id='',available_at=?,platform_message_id=?,last_error=?,updated_at=? WHERE id=?", status, channelTime(next), string(ids), a.Error, channelTime(at), id)
		return true, err
	})
	return err
}

func (d *Database) CreateChannelTurn(assistant model.Message, input *model.Message, queueIDs []string) (*model.Message, *model.Message, error) {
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
			if p.input.Role == "user" && !p.input.ChannelOrigin.FromChat() {
				if err := markNewInputRead(tx, p.input); err != nil {
					return p, err
				}
			}
		}
		p.assistant, err = createMessage(tx, assistant, nil)
		if err != nil {
			return p, err
		}
		_, err = tx.Exec("DELETE FROM detached_continuations WHERE thread_id=?", assistant.ThreadID)
		return p, err
	})
	return p.assistant, p.input, err
}

func recoverChannelOutputs(tx *sql.Tx) error {
	ids, err := collect(tx, func(s scanner) (string, error) { var id string; err := s.Scan(&id); return id, err },
		`SELECT m.id FROM messages m JOIN threads t ON t.id=m.thread_id WHERE m.status='streaming' AND m.role='assistant'
 AND t.role='coordinator' AND m.channel_origin_json!='' AND NOT EXISTS(SELECT 1 FROM detached_turns WHERE message_id=m.id)`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := insertChannelOutput(tx, id, model.ChannelFinish{Kind: "turn_failed"}); err != nil {
			return err
		}
	}
	return nil
}
