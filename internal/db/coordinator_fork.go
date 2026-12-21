package db

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

// Match the timeline: omit approval wakeups and interrupted placeholders
// with no remaining text, attachment or worker dispatch.
const forkMessages = ` FROM messages WHERE thread_id=?
 AND status IN ('done','error','interrupted')
 AND NOT (role='user' AND trim(content, char(9,10,13,32)) IN ('Approval approved.','Approval denied.')
          AND (hidden_context GLOB 'Approval *'
               OR hidden_context GLOB 'The authenticated owner approved the federated draft.*'
               OR hidden_context GLOB 'The authenticated owner denied the federated draft.*')
          AND attachments_json IN ('[]','null',''))
 AND NOT (role='assistant' AND status='interrupted'
          AND trim(content, char(9,10,13,32)) IN ('','*[Turn stopped by user]*')
          AND attachments_json IN ('[]','null','')
          AND instr(lower(tool_calls_json),'spawn_worker')=0
          AND instr(lower(tool_calls_json),'message_worker')=0)`

func (d *Database) CoordinatorForkHead(id string) (head string, settled bool, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	err = d.conn.QueryRow(`SELECT coalesce((SELECT id`+forkMessages+` ORDER BY created_at DESC,rowid DESC LIMIT 1),''),
		NOT EXISTS(SELECT 1 FROM messages WHERE thread_id=? AND status='streaming')`, id, id).Scan(&head, &settled)
	return head, settled, err
}

func forkTitle(tx *sql.Tx, source model.Thread) (string, error) {
	base := []rune(strings.TrimSpace(source.Title))
	for i := 1; ; i++ {
		suffix := " (fork)"
		if i > 1 {
			suffix = fmt.Sprintf(" (fork %d)", i)
		}
		title := string(base[:min(len(base), 160-len(suffix))]) + suffix
		var used bool
		err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE project_id=? AND role='coordinator' AND title=?)", source.ProjectID, title).Scan(&used)
		if err != nil || !used {
			return title, err
		}
	}
}

// ForkCoordinator publishes the peer, handle and transcript in one commit.
// Bound legacy tool payloads one message at a time after allocating all IDs.
func (d *Database) ForkCoordinator(source model.Thread, title, upTo string, native *model.ForkSession) (*model.Thread, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	count := 0
	thread, err := transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		if err := requireActiveCoordinator(tx, source.ProjectID, source.ID); err != nil {
			return nil, err
		}
		type link struct{ id, reply string }
		rows, err := collect(tx, func(s scanner) (link, error) {
			var m link
			err := s.Scan(&m.id, &m.reply)
			return m, err
		}, "SELECT id,reply_to_json"+forkMessages+" ORDER BY created_at,rowid", source.ID)
		if err != nil {
			return nil, err
		}
		head := ""
		if len(rows) > 0 {
			head = rows[len(rows)-1].id
		}
		ids := make(map[string]string)
		for _, m := range rows {
			ids[m.id] = newID("msg")
			if m.id == upTo {
				break
			}
		}
		if upTo != "" && ids[upTo] == "" {
			return nil, ErrMessageNotFound
		}
		if title == "" {
			title, err = forkTitle(tx, source)
			if err != nil {
				return nil, err
			}
		}
		at := now()
		peer := model.Thread{ID: newID("thr"), ProjectID: source.ProjectID, Role: "coordinator",
			Title: title, Charter: source.Charter, Status: "idle", WorkspaceMode: "shared", Workdir: source.Workdir,
			Driver: source.Driver, Model: source.Model, Effort: source.Effort, CreatedAt: at, UpdatedAt: at}
		if native != nil && native.ID != "" && native.Head == head && (upTo == "" || upTo == head) && native.ID != source.RemoteSessionID {
			peer.RemoteSessionID = native.ID
			peer.ContextTokens, peer.ContextWindow = source.ContextTokens, source.ContextWindow
		}
		if err := insertWebThread(tx, &peer); err != nil {
			return nil, err
		}
		if peer.RemoteSessionID == "" && len(ids) > 0 {
			peer.HistoryAfter = model.HistoryFromStart
			if _, err := tx.Exec("UPDATE threads SET history_after=? WHERE id=?", peer.HistoryAfter, peer.ID); err != nil {
				return nil, err
			}
		}
		// Only copy display data. Usage would double-count spend, and delivery,
		// peer, approval and hidden routing state belong to the original.
		// Preserve external provenance so history replay cannot treat a remote
		// turn as local. Never copy the original link, exchange or root ID.
		stmt, err := tx.Prepare(`INSERT INTO messages
			(id,thread_id,role,author_label,content,tool_calls_json,attachments_json,status,created_at,reply_to_json,work_trace_json,worked_ms,runtime_notice,cause_json)
			SELECT ?,?,role,author_label,content,?,attachments_json,status,created_at,?,work_trace_json,worked_ms,runtime_notice,
				CASE WHEN json_extract(nullif(cause_json,''),'$.external_origin') IS NOT NULL
				THEN json_object('external_origin',json_extract(cause_json,'$.external_origin')) ELSE '' END
			FROM messages WHERE id=? AND thread_id=?`)
		if err != nil {
			return nil, err
		}
		defer stmt.Close()
		for _, m := range rows[:len(ids)] {
			reply := ""
			if ref := decodeReplyTo(m.reply); ref != nil && ids[ref.MessageID] != "" {
				ref.MessageID = ids[ref.MessageID]
				reply, err = encodeReplyTo(ref)
				if err != nil {
					return nil, err
				}
			}
			var raw string
			if err := tx.QueryRow("SELECT tool_calls_json FROM messages WHERE id=?", m.id).Scan(&raw); err != nil {
				return nil, err
			}
			calls, err := decodeToolCalls(raw)
			if err != nil {
				return nil, err
			}
			tools, err := encodeToolCalls(calls)
			if err != nil {
				return nil, err
			}
			if _, err := stmt.Exec(ids[m.id], peer.ID, string(tools), reply, m.id, source.ID); err != nil {
				return nil, err
			}
		}
		count = len(ids)
		_, err = tx.Exec("UPDATE projects SET updated_at=? WHERE id=?", at, peer.ProjectID)
		return &peer, err
	})
	return thread, count, err
}
