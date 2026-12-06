package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// Only routing metadata goes to the operator, including for an empty failure-text.
type failureNotice struct {
	BindingID      string `json:"binding_id"`
	ConversationID string `json:"conversation_id"`
	ThreadID       string `json:"thread_id"`
	TopicID        string `json:"topic_id,omitempty"`
	RootID         string `json:"root_id,omitempty"`
	OutboxID       string `json:"outbox_id"`
	ErrorClass     string `json:"error_class"`
}

func enqueueFailure(tx *bolt.Tx, it item) error {
	ids := tx.Bucket([]byte("failureIDs"))
	if ids.Get([]byte(it.ID)) != nil {
		return nil
	}
	pending := tx.Bucket([]byte("failureNotices"))
	seq, err := pending.NextSequence()
	if err != nil {
		return err
	}
	n := failureNotice{BindingID: it.BindingID, ConversationID: it.Target.Chat, ThreadID: it.ThreadID,
		TopicID: it.Target.Topic, OutboxID: it.ID, ErrorClass: "turn_failed"}
	if it.PlatformRootID != nil {
		n.RootID = *it.PlatformRootID
	} else if it.Target.QuoteChain {
		n.RootID = it.Target.Root
	}
	if err := putJSON(pending, binary.BigEndian.AppendUint64(nil, seq), n); err != nil {
		return err
	}
	return ids.Put([]byte(it.ID), []byte{1})
}

func (a *adapter) notifyFailure(ctx context.Context) error {
	// Poll an idle spool without taking the writer lock or syncing a transaction.
	var key []byte
	err := a.s.View(func(tx *bolt.Tx) error {
		first, _ := tx.Bucket([]byte("failureNotices")).Cursor().First()
		key = bytes.Clone(first)
		return nil
	})
	if err != nil || key == nil {
		return err
	}
	var n failureNotice
	err = a.s.Update(func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		pending := tx.Bucket([]byte("failureNotices"))
		raw := pending.Get(key)
		if raw == nil {
			return nil
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return err
		}
		// Commit the claim before exec. A crash or failed command consumes this notice.
		return pending.Delete(key)
	})
	if err != nil || n.OutboxID == "" {
		return err
	}
	if err := runNoticeCommand(ctx, a.failureCommand, n); err != nil {
		return fmt.Errorf("failure-command for %s: %w", n.OutboxID, err)
	}
	return nil
}
