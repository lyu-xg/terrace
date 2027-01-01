package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

func migrateDetachedTurns(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE detached_turns (
		message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
		thread_id TEXT NOT NULL UNIQUE REFERENCES threads(id) ON DELETE CASCADE,
		token TEXT NOT NULL,
		spool_path TEXT NOT NULL,
		control_path TEXT NOT NULL,
		started_at TEXT NOT NULL,
		version TEXT NOT NULL,
		pid INTEGER NOT NULL DEFAULT 0,
		native_steer INTEGER NOT NULL DEFAULT 0,
		sequence INTEGER NOT NULL DEFAULT 0,
		spool_offset INTEGER NOT NULL DEFAULT 0,
		state TEXT NOT NULL
	);
	CREATE TABLE detached_continuations (
		thread_id TEXT PRIMARY KEY REFERENCES threads(id) ON DELETE CASCADE,
		message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
		prefix TEXT NOT NULL,
		steers TEXT NOT NULL
	)`)
	return err
}

func (d *Database) CreateDetachedMessage(message model.Message, record model.DetachedTurn, input *model.Message, queueIDs []string) (*model.Message, *model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	type messages struct {
		assistant, input *model.Message
	}
	created, err := transaction(d.conn, func(tx *sql.Tx) (messages, error) {
		var result messages
		if record.BridgeID != "" {
			if err := requireChanged(tx.Exec(`UPDATE threads SET runtime_notice='' WHERE id=?1
       AND EXISTS(SELECT 1 FROM agent_bridges WHERE id=?2 AND status='online')
       AND ((role='worker' AND EXISTS(SELECT 1 FROM bridge_workers WHERE thread_id=?1 AND bridge_id=?2))
         OR (role IN ('worker','coordinator') AND NOT EXISTS(SELECT 1 FROM bridge_workers WHERE thread_id=?1)
             AND EXISTS(SELECT 1 FROM agent_bridges b WHERE b.id=?2 AND b.mode='runner'
                 AND json_extract(nullif(?3,''),'$.exec_policy.runner_bridge') IN (b.id,b.name))))`, message.ThreadID, record.BridgeID, record.State)); err != nil {
				return result, err
			}
		}
		if record.RetryOf != "" {
			changed, err := affected(tx.Exec("DELETE FROM detached_turns WHERE message_id=? AND thread_id=?", record.RetryOf, message.ThreadID))
			if err != nil {
				return result, err
			}
			if !changed {
				return result, errors.New("quota retry lost ownership")
			}
			if _, err := tx.Exec("UPDATE messages SET status='error' WHERE id=?", record.RetryOf); err != nil {
				return result, err
			}
		}
		var err error
		if input != nil {
			result.input, err = createMessage(tx, *input, queueIDs)
			if err != nil || result.input == nil {
				return messages{}, err
			}
			if result.input.Role == "user" && !result.input.ChannelOrigin.FromChat() {
				if err := markNewInputRead(tx, result.input); err != nil {
					return messages{}, err
				}
			}
		}
		// The accepting runner owns delivery from the same commit as the
		// queue claim. A restart must not replay an already dispatched approval.
		if record.BridgeID != "" && input != nil {
			if _, err := tx.Exec(`UPDATE thread_requests SET resolution_summary='Approval delivery started'
 WHERE thread_id=? AND id=json_extract(nullif(?,''),'$.RequestID') AND status='answering'
 AND resolution_summary LIKE ? AND json_extract(nullif(?,''),'$.ApprovalReply')=1`, message.ThreadID, record.State, approvalReplyRecorded+"%", record.State); err != nil {
				return messages{}, err
			}
		}
		result.assistant, err = createMessage(tx, message, nil)
		if err != nil {
			return messages{}, err
		}
		if model.IsHeartbeatThread(message.ThreadID) {
			if err := heartbeatCheckpoint(tx, record); err != nil {
				return messages{}, err
			}
		}
		if _, err := tx.Exec(`INSERT INTO detached_turns
			(message_id, thread_id, token, spool_path, control_path, started_at, version, state, native_steer, bridge_id, bridge_state)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			result.assistant.ID, message.ThreadID, record.Token, record.SpoolPath, record.ControlPath, now(),
			record.Version, record.State, record.NativeSteer, record.BridgeID, record.BridgeState); err != nil {
			return messages{}, err
		}
		if _, err := tx.Exec("DELETE FROM detached_continuations WHERE thread_id=?", message.ThreadID); err != nil {
			return messages{}, err
		}
		running := "running"
		_, err = updateThread(tx, message.ThreadID, model.ThreadPatch{Status: &running})
		return result, err
	})
	if err == nil && created.assistant == nil {
		return nil, nil, model.ErrFederationTurnDiscarded
	}
	return created.assistant, created.input, err
}

func markNewInputRead(tx *sql.Tx, message *model.Message) error {
	// The new user instruction is the newest message in this transaction.
	_, err := tx.Exec(`UPDATE threads SET last_read_message_id=?, read_watermark_set=1, read_watermark_manual=0,
		unread_count=0 WHERE id=?`, message.ID, message.ThreadID)
	return err
}

func (d *Database) ListDetachedTurns() ([]model.DetachedTurn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.DetachedTurn, error) {
		var t model.DetachedTurn
		err := s.Scan(&t.MessageID, &t.ThreadID, &t.Token, &t.SpoolPath, &t.ControlPath, &t.StartedAt,
			&t.Version, &t.PID, &t.NativeSteer, &t.Sequence, &t.Offset, &t.State, &t.BridgeID, &t.BridgeState)
		return t, err
	}, `SELECT message_id, thread_id, token, spool_path, control_path, started_at, version,
		pid, native_steer, sequence, spool_offset, state, bridge_id, bridge_state FROM detached_turns ORDER BY rowid`)
}

func (d *Database) SetDetachedPID(messageID string, pid int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec("UPDATE detached_turns SET pid=? WHERE message_id=?", pid, messageID)
	return err
}

func (d *Database) SetDetachedState(messageID, state string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec("UPDATE detached_turns SET state=? WHERE message_id=?", state, messageID)
	return err
}

func (d *Database) UpdateDetachedThread(threadID string, patch model.ThreadPatch, messageID, state string) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		if _, err := tx.Exec("UPDATE detached_turns SET state=? WHERE message_id=?", state, messageID); err != nil {
			return nil, err
		}
		return updateThread(tx, threadID, patch)
	})
}

func (d *Database) CheckpointDetachedTurn(record model.DetachedTurn, previous int64, patch model.DetachedCheckpoint) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var normalized map[string]any
	delivered, err := transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
		if model.IsHeartbeatThread(record.ThreadID) {
			if err := heartbeatCheckpoint(tx, record); err != nil {
				return nil, err
			}
		}
		changed, err := affected(tx.Exec(`UPDATE detached_turns SET sequence=?, spool_offset=?, state=?
			WHERE message_id=? AND sequence=?`, record.Sequence, record.Offset, record.State, record.MessageID, previous))
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, errors.New("detached turn checkpoint changed")
		}
		if patch.SupervisorPID > 0 {
			if _, err := tx.Exec("UPDATE detached_turns SET pid=?, version=? WHERE message_id=?",
				patch.SupervisorPID, patch.SupervisorVersion, record.MessageID); err != nil {
				return nil, err
			}
		}
		message := patch.Message
		if message.Usage != nil {
			normalized, err = d.recordTurnUsage(tx, record.ThreadID, record.MessageID, patch.Driver, *message.Usage)
			if err != nil {
				return nil, err
			}
			message.Usage = nil
		}
		fields, err := messageFields(message)
		if err != nil {
			return nil, err
		}
		if err := fields.apply(tx, "messages", record.MessageID); err != nil {
			return nil, err
		}
		if patch.SessionID != "" {
			if _, err := tx.Exec(`UPDATE threads SET remote_session_id=?, updated_at=?
				WHERE id=? AND driver=? AND remote_session_id!=?`,
				patch.SessionID, now(), record.ThreadID, patch.Driver, patch.SessionID); err != nil {
				return nil, err
			}
		}
		if patch.ContextTokens > 0 || patch.ContextWindow > 0 {
			if _, err := tx.Exec(`UPDATE threads SET context_tokens=?, context_window=?, updated_at=? WHERE id=?`,
				patch.ContextTokens, patch.ContextWindow, now(), record.ThreadID); err != nil {
				return nil, err
			}
		}
		if patch.Plan != nil {
			if _, err := updateThread(tx, record.ThreadID, model.ThreadPatch{Plan: patch.Plan}); err != nil {
				return nil, err
			}
		}
		if patch.DeliveredSteerID == "" {
			return nil, nil
		}
		item, err := readQueuedTurn(tx, "SELECT "+queueColumns+" FROM queued_turns WHERE thread_id=? AND id=?",
			record.ThreadID, patch.DeliveredSteerID)
		if err != nil {
			return nil, err
		}
		if item == nil {
			if strings.HasPrefix(patch.DeliveredSteerID, "msg_") {
				// The remote input was withdrawn between lookup and checkpoint.
				return nil, nil
			}
			return nil, ErrQueuedTurnUnavailable
		}
		created, err := recordSteerMessage(tx, model.Message{ThreadID: item.ThreadID, Role: item.SenderRole,
			AuthorLabel: item.AuthorLabel, Attachments: item.Attachments, ReplyTo: item.ReplyTo.Clone(),
			ForwardedUserIntent: item.ForwardedUserIntent}, []string{item.ID}, patch.Split)
		if err != nil || created == nil {
			return nil, err
		}
		// A withdrawn or downgraded remote input consumes the receipt
		// without moving the live row. Keep the unsplit checkpoint then.
		if patch.Split.Applied() {
			if patch.SplitState == nil {
				return nil, errors.New("detached steer split missing checkpoint state")
			}
			state, err := patch.SplitState()
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec("UPDATE detached_turns SET state=? WHERE message_id=?", state, record.MessageID); err != nil {
				return nil, err
			}
		}
		if created.Role == "user" && !created.ChannelOrigin.FromChat() {
			err = markNewInputRead(tx, created)
		}
		return created, err
	})
	if err != nil {
		delete(d.meters, record.ThreadID)
	} else if patch.Message.Usage != nil {
		// Keep subsequent live flushes and the final message on the same delta.
		*patch.Message.Usage = normalized
	}
	return delivered, err
}

func finishDetached(tx *sql.Tx, messageID string, finish model.DetachedFinish) error {
	t, err := getThread(tx, finish.ThreadID)
	if err != nil {
		return err
	}
	if t == nil {
		return errors.New("thread disappeared while finalizing its detached turn")
	}
	if t.Status != "resolved" {
		status := finish.Status
		if t.PendingRequest.NeedsUserInput() {
			status = "waiting_user"
		}
		patch := model.ThreadPatch{Status: &status, RuntimeNotice: finish.RuntimeNotice}
		if t.PendingRequest == nil {
			patch.LastSummary = finish.Summary
		}
		if finish.IncrementUnread && t.LastReadMessageID != messageID {
			unread := t.UnreadCount + 1
			patch.UnreadCount = &unread
		}
		if _, err := updateThread(tx, t.ID, patch); err != nil {
			return err
		}
	}
	if next := finish.Continuation; next != nil && t.Status != "resolved" {
		if err := saveContinuation(tx, t.ID, messageID, *next); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM bridge_controls WHERE turn_id=?", messageID); err != nil {
		return err
	}
	_, err = tx.Exec("DELETE FROM detached_turns WHERE message_id=?", messageID)
	return err
}

func saveContinuation(tx *sql.Tx, threadID, messageID string, next model.DetachedContinuation) error {
	steers, err := json.Marshal(next.Steers)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO detached_continuations(thread_id,message_id,prefix,steers) VALUES(?,?,?,?)
 ON CONFLICT(thread_id) DO UPDATE SET message_id=excluded.message_id,prefix=excluded.prefix,steers=excluded.steers`,
		threadID, messageID, next.Prefix, string(steers))
	return err
}

func (d *Database) ListDetachedContinuations() ([]model.DetachedContinuation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.DetachedContinuation, error) {
		var next model.DetachedContinuation
		var steers string
		err := s.Scan(&next.ThreadID, &next.MessageID, &next.Prefix, &steers)
		if err == nil {
			err = json.Unmarshal([]byte(steers), &next.Steers)
		}
		return next, err
	}, "SELECT thread_id, message_id, prefix, steers FROM detached_continuations ORDER BY rowid")
}

func (d *Database) ClearDetachedContinuation(threadID, messageID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec("DELETE FROM detached_continuations WHERE thread_id=? AND message_id=?", threadID, messageID)
	return err
}
