package db

import (
	"database/sql"
	"encoding/json"

	"github.com/lyu-xg/terrace/internal/model"
)

const queueColumns = `id, project_id, thread_id, sender_role, author_label, content, attachment_ids_json,
    driver, model, mode, notify_coordinator_on_done, created_at, hidden_context, request_id, forwarded_user_intent, reply_to_json, effort, effort_set, channel_origin_json,cause_json,dependency_id`

// Store the answer ID beside the routing fields in cause_json. It belongs
// only to this input, so continuations inheriting RoutingCause cannot copy it.
type inputCause struct {
	*model.RoutingCause
	ChoiceRequestID string `json:"choice_request_id,omitempty"`
}

func encodeInputCause(c *model.RoutingCause, choiceID string) string {
	if choiceID == "" {
		return encodeCause(c)
	}
	raw, _ := json.Marshal(inputCause{c, choiceID})
	return string(raw)
}

func readInputCause(raw string, c **model.RoutingCause, choiceID *string) error {
	var input inputCause
	if err := decodeJSON(raw, &input, inputCause{}); err != nil {
		return err
	}
	*c, *choiceID = input.RoutingCause, input.ChoiceRequestID
	return nil
}

func scanQueuedTurn(s scanner) (model.QueuedTurn, error) {
	var turn model.QueuedTurn
	var ids, replyTo, origin, cause string
	if err := s.Scan(&turn.ID, &turn.ProjectID, &turn.ThreadID, &turn.SenderRole, &turn.AuthorLabel,
		&turn.Content, &ids, &turn.Driver, &turn.Model, &turn.Mode, &turn.NotifyCoordinatorOnDone,
		&turn.CreatedAt, &turn.HiddenContext, &turn.RequestID, &turn.ForwardedUserIntent, &replyTo, &turn.Effort, &turn.EffortSet, &origin, &cause, &turn.DependencyID); err != nil {
		return turn, err
	}
	if err := readInputCause(cause, &turn.Cause, &turn.ChoiceRequestID); err != nil {
		return turn, err
	}
	if err := readChannelOrigin(origin, &turn.ChannelOrigin); err != nil {
		return turn, err
	}
	turn.ReplyTo = decodeReplyTo(replyTo)
	err := decodeJSON(ids, &turn.AttachmentIDs, []string{})
	return turn, err
}

func hydrateQueuedTurn(q queryer, turn *model.QueuedTurn) error {
	attachments, err := getAttachmentsByIDs(q, turn.ProjectID, turn.AttachmentIDs)
	if err != nil {
		return err
	}
	turn.Attachments = make([]model.PublicAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		a := attachment.Public()
		if turn.ProjectID == model.ChatProjectID {
			if attachment.ThreadID != turn.ThreadID {
				return ErrAttachmentUnavailable
			}
			a.URL = attachment.ChatURL()
		}
		turn.Attachments = append(turn.Attachments, a)
	}
	return nil
}

func readQueuedTurn(q queryer, query string, args ...any) (*model.QueuedTurn, error) {
	turn, err := one(q.QueryRow(query, args...), scanQueuedTurn)
	if err != nil || turn == nil {
		return nil, err
	}
	if err := hydrateQueuedTurn(q, turn); err != nil {
		return nil, err
	}
	return turn, nil
}

func (d *Database) EnqueueQueuedTurn(turn model.QueuedTurn) (*model.QueuedTurn, error) {
	turn.ID = defaultString(turn.ID, newID("queue"))
	turn.SenderRole = defaultString(turn.SenderRole, "user")
	turn.AuthorLabel = defaultString(turn.AuthorLabel, "You")
	turn.Mode = defaultString(turn.Mode, "queue")
	turn.CreatedAt = now()
	turn.AttachmentIDs = nonNil(turn.AttachmentIDs)
	turn.ReplyTo = turn.ReplyTo.Clone()
	ids, err := json.Marshal(turn.AttachmentIDs)
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.QueuedTurn, error) {
		if turn.RequestID != "" && turn.SenderRole == "coordinator" {
			if err := requireWorkerOwner(tx, turn.ThreadID, turn.AssignmentCoordinatorID); err != nil {
				return nil, err
			}
		}
		if turn.AssignmentCoordinatorID != "" {
			if err := assignWorker(tx, turn); err != nil {
				return nil, err
			}
		}
		if err := hydrateQueuedTurn(tx, &turn); err != nil {
			return nil, err
		}
		if len(turn.Attachments) != len(turn.AttachmentIDs) {
			return nil, ErrAttachmentUnavailable
		}
		if turn.RequestID != "" {
			changed, err := affected(tx.Exec(`UPDATE thread_requests SET status='answering', updated_at=?
				WHERE id=? AND project_id=? AND thread_id=? AND status='pending' AND choices_json=''
				AND (?='coordinator' OR (?='user' AND (owner='user' OR
					(owner='coordinator' AND EXISTS (
						SELECT 1 FROM threads WHERE id=thread_requests.thread_id AND role='worker'
					)))))
				AND NOT EXISTS (SELECT 1 FROM approvals WHERE request_id=thread_requests.id)`,
				turn.CreatedAt, turn.RequestID, turn.ProjectID, turn.ThreadID, turn.SenderRole, turn.SenderRole))
			if err != nil {
				return nil, err
			}
			if !changed {
				return nil, model.ErrRequestUnavailable
			}
			r, err := getOpenRequest(tx, turn.ThreadID)
			if err != nil {
				return nil, err
			}
			turn.Cause, turn.ChannelOrigin = r.Cause.WithPrincipalFrom(turn.Cause), r.ChannelOrigin.Inherit()
			if _, err := tx.Exec("UPDATE threads SET status='idle', updated_at=? WHERE id=? AND status='waiting_user'",
				turn.CreatedAt, turn.ThreadID); err != nil {
				return nil, err
			}
		}
		if turn.SupersedeChoiceID != "" {
			if turn.SenderRole != "user" || turn.RequestID != "" {
				return nil, model.ErrRequestUnavailable
			}
			if err := supersedeChoice(tx, &model.ThreadRequest{ID: turn.SupersedeChoiceID, ThreadID: turn.ThreadID}, turn.CreatedAt); err != nil {
				return nil, err
			}
		}
		if err := insertQueuedTurn(tx, turn, string(ids)); err != nil {
			return nil, err
		}
		return &turn, nil
	})
}

func insertQueuedTurn(q queryer, turn model.QueuedTurn, attachmentIDs string) error {
	if model.IsHeartbeatThread(turn.ThreadID) {
		return model.ErrScheduleInvalid
	}
	replyTo, err := encodeReplyTo(turn.ReplyTo)
	if err != nil {
		return err
	}
	_, err = q.Exec("INSERT INTO queued_turns ("+queueColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		turn.ID, turn.ProjectID, turn.ThreadID, turn.SenderRole, turn.AuthorLabel, turn.Content,
		attachmentIDs, turn.Driver, turn.Model, turn.Mode, turn.NotifyCoordinatorOnDone, turn.CreatedAt,
		turn.HiddenContext, turn.RequestID, turn.ForwardedUserIntent, replyTo, turn.Effort, turn.EffortSet, encodeOrigin(turn.ChannelOrigin), encodeInputCause(turn.Cause, turn.ChoiceRequestID), turn.DependencyID)
	return err
}

func (d *Database) ListQueuedTurns(threadID string) ([]model.QueuedTurn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	turns, err := collect(d.conn, scanQueuedTurn, "SELECT "+queueColumns+" FROM queued_turns WHERE thread_id=? ORDER BY rowid ASC", threadID)
	if err != nil {
		return nil, err
	}
	for i := range turns {
		if err := hydrateQueuedTurn(d.conn, &turns[i]); err != nil {
			return nil, err
		}
	}
	return turns, nil
}

func (d *Database) GetQueuedTurn(threadID, queueID string) (*model.QueuedTurn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return readQueuedTurn(d.conn, "SELECT "+queueColumns+" FROM queued_turns WHERE thread_id=? AND id=?", threadID, queueID)
}

func (d *Database) UpdateQueuedTurn(threadID, queueID, content string) (*model.QueuedTurn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.QueuedTurn, error) {
		// The original sender did not submit the edited text.
		return readQueuedTurn(tx, `UPDATE queued_turns SET content=?,
 cause_json=CASE WHEN cause_json='' THEN '' ELSE json_remove(cause_json,'$.principal') END
 WHERE thread_id=? AND id=? RETURNING `+queueColumns,
			content, threadID, queueID)
	})
}

func (d *Database) DeleteQueuedTurn(threadID, queueID string) (*model.QueuedTurn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.QueuedTurn, error) {
		item, err := readQueuedTurn(tx, "DELETE FROM queued_turns WHERE thread_id=? AND id=? RETURNING "+queueColumns, threadID, queueID)
		if err != nil || item == nil {
			return item, err
		}
		// Cancellation can remove the final reserved input before the next runner claims it.
		_, err = tx.Exec(`DELETE FROM detached_continuations WHERE thread_id=?
 AND EXISTS(SELECT 1 FROM messages WHERE id=detached_continuations.message_id AND status!='streaming')
 AND NOT EXISTS(SELECT 1 FROM queued_turns WHERE thread_id=?)`, threadID, threadID)
		return item, err
	})
}

func (d *Database) PeekNextQueuedTurn(threadID string) (*model.QueuedTurn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return readQueuedTurn(d.conn, "SELECT "+queueColumns+" FROM queued_turns WHERE thread_id=? ORDER BY rowid ASC LIMIT 1", threadID)
}

func (d *Database) GetQueuedRequestReply(threadID, requestID string) (*model.QueuedTurn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return readQueuedTurn(d.conn, "SELECT "+queueColumns+" FROM queued_turns WHERE thread_id=? AND request_id=? LIMIT 1",
		threadID, requestID)
}
