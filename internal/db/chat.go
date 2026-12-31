package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const chatVersion = 55

func migrateChat(tx *sql.Tx) error {
	for _, c := range [][3]string{
		{"projects", "kind", "TEXT NOT NULL DEFAULT 'workspace' CHECK(kind IN ('workspace','chat'))"},
		{"threads", "chat_web_search", "INTEGER NOT NULL DEFAULT 0 CHECK(chat_web_search IN (0,1))"},
		{"threads", "pinned_at", "TEXT"},
	} {
		if err := addColumn(tx, c[0], c[1], c[2]); err != nil {
			return err
		}
	}
	var collision bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM projects WHERE id=? AND kind!='chat')", model.ChatProjectID).Scan(&collision); err != nil {
		return err
	}
	if collision {
		return errors.New("reserved project ID prj_system_chat belongs to a workspace")
	}
	at := now()
	if _, err := tx.Exec("INSERT INTO projects(id,kind,name,workspace_path,created_at,updated_at) VALUES(?,'chat','Chat','',?,?) ON CONFLICT(id) DO NOTHING", model.ChatProjectID, at, at); err != nil {
		return err
	}
	_, err := tx.Exec(`
 CREATE UNIQUE INDEX IF NOT EXISTS projects_single_chat ON projects(kind) WHERE kind='chat';
 CREATE INDEX IF NOT EXISTS threads_chat_sidebar ON threads(project_id,pinned_at DESC,updated_at DESC,id) WHERE role='chat';
 CREATE TRIGGER IF NOT EXISTS chat_project_fixed BEFORE UPDATE OF kind,id ON projects
 WHEN NEW.kind<>OLD.kind OR (OLD.kind='chat' AND OLD.id<>NEW.id)
 BEGIN SELECT RAISE(ABORT,'immutable project kind or chat ID'); END;
 CREATE TRIGGER IF NOT EXISTS chat_project_delete BEFORE DELETE ON projects WHEN OLD.kind='chat'
 BEGIN SELECT RAISE(ABORT,'cannot delete system chat'); END;
 CREATE TRIGGER IF NOT EXISTS chat_project_replace BEFORE INSERT ON projects
 WHEN NEW.kind='chat' AND NEW.id<>'prj_system_chat' OR NEW.kind<>'chat' AND NEW.id='prj_system_chat'
 BEGIN SELECT RAISE(ABORT,'reserved system chat'); END;
 CREATE TRIGGER IF NOT EXISTS chat_thread_insert BEFORE INSERT ON threads
 WHEN (NEW.role='chat')<>(SELECT kind='chat' FROM projects WHERE id=NEW.project_id)
 BEGIN SELECT RAISE(ABORT,'thread role and project kind disagree'); END;
 CREATE TRIGGER IF NOT EXISTS chat_thread_update BEFORE UPDATE OF role,project_id ON threads
 WHEN (NEW.role='chat')<>(SELECT kind='chat' FROM projects WHERE id=NEW.project_id) OR (OLD.role='chat')<>(NEW.role='chat')
 BEGIN SELECT RAISE(ABORT,'thread role and project kind disagree'); END;
 `)
	return err
}

const chatSelect = `SELECT id,title,driver,model,effort,chat_web_search,pinned_at,status,
 (SELECT count(*) FROM messages m WHERE m.thread_id=t.id),
 total_input_tokens,total_output_tokens,context_tokens,context_window,created_at,updated_at,
 remote_session_id,last_summary,history_after FROM threads t WHERE role='chat' AND project_id=?`

func scanChat(s scanner) (model.ChatThread, error) {
	t := model.ChatThread{Kind: "chat", Role: "chat"}
	err := s.Scan(&t.ID, &t.Title, &t.Driver, &t.Model, &t.Effort, &t.WebSearch, &t.PinnedAt, &t.Status, &t.MessageCount, &t.TotalInputTokens, &t.TotalOutputTokens, &t.ContextUsage.Tokens, &t.ContextUsage.Window, &t.CreatedAt, &t.UpdatedAt, &t.RemoteSessionID, &t.Summary, &t.HistoryAfter)
	t.IsRunning = t.Status == "running"
	t.Pinned = t.PinnedAt != nil
	return t, err
}

func getChat(q queryer, id string) (*model.ChatThread, error) {
	return one(q.QueryRow(chatSelect+" AND id=?", model.ChatProjectID, id), scanChat)
}

func (d *Database) GetChatThread(id string) (*model.ChatThread, error) {
	return getChat(d.roConn, id)
}

func (d *Database) ListChatThreads() ([]model.ChatThread, error) {
	return collect(d.roConn, scanChat, chatSelect+" ORDER BY pinned_at DESC,updated_at DESC,id", model.ChatProjectID)
}

func (d *Database) CreateChatThread(c model.ChatThread) (*model.ChatThread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	id, at := newID("chat"), now()
	_, err := d.conn.Exec(`INSERT INTO threads(id,project_id,role,title,driver,model,effort,chat_web_search,pinned_at,workdir,created_at,updated_at)
 VALUES(?,?,'chat',?,?,?,?,?,CASE WHEN ? THEN ? END,'',?,?)`, id, model.ChatProjectID, defaultString(strings.TrimSpace(c.Title), "New chat"), c.Driver, c.Model, c.Effort, c.WebSearch, c.Pinned, at, at, at)
	if err != nil {
		return nil, err
	}
	return getChat(d.conn, id)
}

// The chat orchestrator serializes edits with turn start and completion.
func (d *Database) UpdateChatThread(c model.ChatThread) (*model.ChatThread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return updateChat(d.conn, c)
}

func updateChat(q queryer, c model.ChatThread) (*model.ChatThread, error) {
	at := now()
	_, err := q.Exec(`UPDATE threads SET title=?,driver=?,model=?,effort=?,chat_web_search=?,
 pinned_at=CASE WHEN ? THEN coalesce(pinned_at,?) ELSE NULL END,
 status=?,remote_session_id=?,last_summary=?,history_after=?,context_tokens=?,context_window=?,
 total_input_tokens=?,total_output_tokens=?,updated_at=? WHERE id=? AND role='chat' AND project_id=?`,
		c.Title, c.Driver, c.Model, c.Effort, c.WebSearch, c.Pinned, at, c.Status, c.RemoteSessionID, c.Summary, c.HistoryAfter, c.ContextUsage.Tokens, c.ContextUsage.Window, c.TotalInputTokens, c.TotalOutputTokens, at, c.ID, model.ChatProjectID)
	if err != nil {
		return nil, err
	}
	return getChat(q, c.ID)
}

func (d *Database) DeleteChatThread(id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (bool, error) { return deleteChatThread(tx, id) })
}
func deleteChatThread(tx *sql.Tx, id string) (bool, error) {
	ok, err := affected(tx.Exec("DELETE FROM threads WHERE project_id=? AND role='chat' AND id=?", model.ChatProjectID, id))
	if err != nil || !ok {
		return false, err
	}
	_, err = tx.Exec("DELETE FROM attachments WHERE project_id=? AND thread_id=?", model.ChatProjectID, id)
	return true, err
}

func (d *Database) GetChatAttachments(threadID string, ids []string) ([]model.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result := make([]model.Attachment, 0, len(ids))
	for _, id := range ids {
		a, err := one(d.conn.QueryRow("SELECT "+attachmentColumns+", extracted_text FROM attachments WHERE project_id=? AND thread_id=? AND id=?", model.ChatProjectID, threadID, id), scanAttachment)
		if err != nil {
			return nil, err
		}
		if a == nil {
			return nil, ErrAttachmentUnavailable
		}
		result = append(result, *a)
	}
	return result, nil
}

func (d *Database) SearchChatThreads(query string, limit int) (model.GlobalSearchResults, error) {
	return d.SearchGlobalScope(query, "", true, limit, "chat")
}

// BeginChatTurn claims any queued input, rechecks its attachment owners and
// commits both transcript rows with the new runtime before events are emitted.
func (d *Database) BeginChatTurn(t model.ChatThread, input model.Message, queued bool) (model.ChatStart, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.ChatStart, error) {
		var start model.ChatStart
		current, err := getChat(tx, t.ID)
		if err != nil {
			return start, err
		}
		if current == nil || current.IsRunning || input.ThreadID != t.ID || input.Role != "user" {
			return start, errors.New("chat is not ready for input")
		}
		for _, file := range input.Attachments {
			a, err := getAttachmentMetadata(tx, model.ChatProjectID, file.ID)
			if err != nil {
				return start, err
			}
			if a == nil || a.ThreadID != t.ID {
				return start, ErrAttachmentUnavailable
			}
		}
		var ids []string
		if queued {
			ids = []string{input.ID}
		}
		user, err := createMessage(tx, input, ids)
		if err != nil {
			return start, err
		}
		assistant, err := createMessage(tx, model.Message{ThreadID: t.ID, Role: "assistant", AuthorLabel: model.AssistantAuthorLabel(t.Driver, t.Model), Status: "streaming"}, nil)
		if err != nil {
			return start, err
		}
		t.Status = "running"
		saved, err := updateChat(tx, t)
		if err != nil {
			return start, err
		}
		return model.ChatStart{Thread: *saved, User: *user, Assistant: *assistant}, nil
	})
}

// Do not hydrate the head before claiming it. A missing or invalid attachment
// must not prevent us from identifying and discarding the failed input.
func (d *Database) PeekChatTurn(id string) (*model.QueuedTurn, error) {
	return one(d.roConn.QueryRow("SELECT "+queueColumns+" FROM queued_turns WHERE project_id=? AND thread_id=? ORDER BY rowid LIMIT 1", model.ChatProjectID, id), scanQueuedTurn)
}

func (d *Database) DeleteChatTurn(id, qid string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return affected(d.conn.Exec("DELETE FROM queued_turns WHERE project_id=? AND thread_id=? AND id=?", model.ChatProjectID, id, qid))
}

func (d *Database) EnqueueChatTurn(turn model.QueuedTurn, chat *model.ChatThread) (*model.ChatThread, error) {
	if turn.ProjectID != model.ChatProjectID || turn.ThreadID != chat.ID {
		return nil, errors.New("invalid chat queue")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ChatThread, error) {
		turn.Driver, turn.Model, turn.Effort, turn.EffortSet = chat.Driver, chat.Model, chat.Effort, true
		turn.ID = defaultString(turn.ID, newID("queue"))
		turn.SenderRole, turn.AuthorLabel, turn.Mode, turn.CreatedAt = "user", "You", "queue", now()
		if err := hydrateQueuedTurn(tx, &turn); err != nil {
			return nil, err
		}
		if len(turn.Attachments) != len(turn.AttachmentIDs) {
			return nil, ErrAttachmentUnavailable
		}
		ids, err := json.Marshal(nonNil(turn.AttachmentIDs))
		if err != nil {
			return nil, err
		}
		if err = insertQueuedTurn(tx, turn, string(ids)); err != nil {
			return nil, err
		}
		return updateChat(tx, *chat)
	})
}

// InterruptChat is the fallback when a normal terminal write fails. Never
// resume a CLI session whose last response may be missing from the transcript.
func (d *Database) InterruptChat(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.Exec("UPDATE threads SET status='idle', remote_session_id='', updated_at=? WHERE id=? AND role='chat' AND status='running'", now(), id); err != nil {
			return struct{}{}, err
		}
		_, err := tx.Exec("UPDATE messages SET status='interrupted' WHERE status='streaming' AND thread_id IN (SELECT id FROM threads WHERE id=? AND role='chat')", id)
		return struct{}{}, err
	})
	return err
}
