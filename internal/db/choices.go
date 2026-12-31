package db

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const choiceVersion = 43

func readChoice(id, raw string) *model.ChoicePrompt {
	var p model.ChoicePrompt
	if err := json.Unmarshal([]byte(raw), &p); err != nil || len(p.Options) < 2 || len(p.Options) > 6 {
		slog.Warn("Ignoring malformed choice", "request_id", id)
		return nil
	}
	return &p
}

func (d *Database) ListThreadChoices(threadID string) ([]model.ThreadRequest, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanThreadRequest, "SELECT "+requestColumns+" FROM thread_requests WHERE thread_id=? AND choices_json!='' ORDER BY rowid", threadID)
}

func (d *Database) CreateChoiceRequest(req model.ThreadRequest) (*model.Thread, error) {
	if err := req.NormalizeChoice(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(req.Choice)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		t, err := getThread(tx, req.ThreadID)
		if err != nil {
			return nil, err
		}
		if t == nil || t.ProjectID != req.ProjectID || t.Role != "coordinator" || t.Status == "resolved" {
			return nil, model.ErrRequestUnavailable
		}
		_, cause, err := approvalSourceContext(tx, t.ID, req.SourceMessageID)
		if err != nil {
			return nil, err
		}
		if cause.IsExternal() {
			return nil, model.ErrRequestUnavailable
		}
		stamp := now()
		if prev := t.PendingRequest; prev != nil {
			if prev.Approval != nil || !prev.NeedsUserInput() || prev.Choice == nil {
				return nil, model.ErrRequestUnavailable
			}
			if prev.SourceMessageID == req.SourceMessageID && prev.Question == req.Question &&
				prev.Choice.AllowMultiple == req.Choice.AllowMultiple && prev.Choice.AllowOther == req.Choice.AllowOther &&
				slices.Equal(prev.Choice.Options, req.Choice.Options) {
				return t, nil
			}
			if err := dismissReplacedRequest(tx, prev.ID, stamp); err != nil {
				return nil, err
			}
		}
		id := newID("req")
		if _, err := tx.Exec("INSERT INTO thread_requests ("+requestInsertColumns+`,choices_json)
   VALUES (?,?,?,'clarification','user',?,?,'pending','',0,?,?,'',?)`,
			id, t.ProjectID, t.ID, req.Question, req.SourceMessageID, stamp, stamp, string(raw)); err != nil {
			return nil, err
		}
		if err := snapshotRequestContext(tx, id); err != nil {
			return nil, err
		}
		return updateThread(tx, t.ID, model.ThreadPatch{LastSummary: &req.Question})
	})
}

type choiceResult struct {
	request *model.ThreadRequest
	queueID string
}

// AnswerChoiceRequest commits the final card and its ordinary user turn together.
// Only the first submission returns a queue ID. Retries return the completed card.
func (d *Database) AnswerChoiceRequest(threadID, requestID string, a model.ChoiceAnswer) (*model.ThreadRequest, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := transaction(d.conn, func(tx *sql.Tx) (choiceResult, error) {
		r, err := one(tx.QueryRow("SELECT "+requestColumns+` FROM thread_requests
			WHERE thread_id=? AND id=? AND kind='clarification' AND owner='user' AND choices_json!=''
			AND EXISTS (SELECT 1 FROM threads WHERE id=thread_requests.thread_id AND status!='resolved')`,
			threadID, requestID), scanThreadRequest)
		if err != nil {
			return choiceResult{}, err
		}
		if r == nil || r.Choice == nil {
			return choiceResult{}, model.ErrRequestUnavailable
		}
		a.OtherText = strings.TrimSpace(strings.ReplaceAll(a.OtherText, "\r\n", "\n"))
		if r.Status != "pending" {
			if prev := r.Choice.Answer; r.Status == "completed" && prev != nil && prev.AnsweredBy == a.AnsweredBy && prev.OtherText == a.OtherText && slices.Equal(prev.SelectedIDs, a.SelectedIDs) {
				return choiceResult{request: r}, nil
			}
			return choiceResult{}, model.ErrRequestUnavailable
		}
		content, err := r.Choice.NormalizeAnswer(&a)
		if err != nil {
			return choiceResult{}, err
		}
		a.AnsweredAt = now()
		a.SelectedIDs = nonNil(a.SelectedIDs)
		r.Choice.Answer = &a
		r.Status, r.ResolutionSummary, r.UpdatedAt = "completed", content, a.AnsweredAt
		raw, err := json.Marshal(r.Choice)
		if err != nil {
			return choiceResult{}, err
		}
		changed, err := affected(tx.Exec(`UPDATE thread_requests SET status='completed', choices_json=?, resolution_summary=?, updated_at=?
   WHERE id=? AND thread_id=? AND status='pending' AND NOT EXISTS(SELECT 1 FROM approvals WHERE request_id=thread_requests.id)`,
			string(raw), content, a.AnsweredAt, r.ID, r.ThreadID))
		if err != nil {
			return choiceResult{}, err
		}
		if !changed {
			return choiceResult{}, model.ErrRequestUnavailable
		}
		if err := releaseChoiceWait(tx, r); err != nil {
			return choiceResult{}, err
		}
		context, err := json.Marshal(map[string]any{"request_id": r.ID, "question": r.Question, "selected_ids": a.SelectedIDs, "other_text": a.OtherText})
		if err != nil {
			return choiceResult{}, err
		}
		queueID := newID("queue")
		err = insertQueuedTurn(tx, model.QueuedTurn{
			ID: queueID, ProjectID: r.ProjectID, ThreadID: r.ThreadID, SenderRole: "user", AuthorLabel: a.AnsweredBy,
			Mode: "queue", Content: content, HiddenContext: "[Choice answer]\n" + string(context), CreatedAt: a.AnsweredAt,
			Cause: r.Cause.WithPrincipalFrom(nil), ChoiceRequestID: r.ID, ChannelOrigin: r.ChannelOrigin.Inherit(),
		}, "[]")
		return choiceResult{request: r, queueID: queueID}, err
	})
	return result.request, result.queueID, err
}

func releaseChoiceWait(tx *sql.Tx, r *model.ThreadRequest) error {
	_, err := tx.Exec("UPDATE threads SET status='idle',updated_at=? WHERE id=? AND status='waiting_user'", r.UpdatedAt, r.ThreadID)
	return err
}

func supersedeChoice(tx *sql.Tx, r *model.ThreadRequest, stamp string) error {
	r.Status, r.ResolutionSummary, r.UpdatedAt = "dismissed", model.ChoiceSuperseded, stamp
	changed, err := affected(tx.Exec(`UPDATE thread_requests SET status='dismissed',resolution_summary=?,updated_at=?
  WHERE id=? AND thread_id=? AND kind='clarification' AND owner='user' AND status='pending' AND choices_json!=''
  AND NOT EXISTS(SELECT 1 FROM approvals WHERE request_id=thread_requests.id)`, r.ResolutionSummary, stamp, r.ID, r.ThreadID))
	if err != nil {
		return err
	}
	if !changed {
		return model.ErrRequestUnavailable
	}
	return releaseChoiceWait(tx, r)
}
