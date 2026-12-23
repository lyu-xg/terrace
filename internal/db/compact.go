package db

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

// The boundary is the last message the distiller could have seen. Recheck
// under the write transaction so a new delivery cannot be reset away.
func (d *Database) CompactBoundary(t model.Thread) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return compactBoundary(d.conn, t)
}

func compactBoundary(q queryer, t model.Thread) (string, error) {
	var detached, queued bool
	var head, role, status string
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM detached_turns WHERE thread_id=t.id),
 EXISTS(SELECT 1 FROM queued_turns WHERE thread_id=t.id),
 coalesce(m.id,''),coalesce(m.role,''),coalesce(m.status,'')
 FROM threads t LEFT JOIN messages m ON m.id=(SELECT id FROM messages WHERE thread_id=t.id ORDER BY created_at DESC,rowid DESC LIMIT 1)
 WHERE t.id=? AND t.project_id=?`, t.ID, t.ProjectID).Scan(&detached, &queued, &head, &role, &status)
	if err != nil {
		return "", err
	}
	switch {
	case t.WorktreeCleaned:
		return "", fmt.Errorf("%w: worktree has been cleaned", model.ErrCompactConflict)
	case detached:
		return "", fmt.Errorf("%w: detached turn is active", model.ErrCompactConflict)
	case queued:
		return "", fmt.Errorf("%w: queued turns are pending", model.ErrCompactConflict)
	case t.Status == "running" || status == "streaming":
		return "", fmt.Errorf("%w: turn is running", model.ErrCompactConflict)
	case role == model.RoleHandoff || t.RemoteSessionID == "" && (head == "" || head == t.HistoryAfter):
		return "", fmt.Errorf("%w: nothing to compact", model.ErrCompactConflict)
	}
	return head, nil
}

func (d *Database) CommitCompact(before model.Thread, boundary, summary, focus string) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
		t, err := getThread(tx, before.ID)
		if err != nil {
			return nil, err
		}
		if t == nil || t.ProjectID != before.ProjectID || t.RemoteSessionID != before.RemoteSessionID || t.HistoryAfter != before.HistoryAfter || t.Driver != before.Driver || strings.TrimSpace(summary) == "" {
			return nil, model.ErrCompactConflict
		}
		head, err := compactBoundary(tx, *t)
		if err != nil {
			return nil, err
		}
		if head != boundary {
			return nil, model.ErrCompactConflict
		}
		facts, err := compactFacts(tx, *t)
		if err != nil {
			return nil, err
		}
		if id := before.RemoteSessionID; id != "" {
			summary = strings.ReplaceAll(summary, id, "[session]")
			focus = strings.ReplaceAll(focus, id, "[session]")
			facts = strings.ReplaceAll(facts, id, "[session]")
		}
		const budget = 12 * 1024
		facts = compactClip(facts, budget)
		content := compactClip(strings.ToValidUTF8(strings.TrimSpace(summary), "�"), budget-len(facts)) + facts
		m, err := createMessage(tx, model.Message{
			ThreadID: t.ID, Role: model.RoleHandoff, AuthorLabel: "Session handoff", Content: content,
			Usage: map[string]any{"trigger": "compact", "focus": focus, "context_tokens_before": before.ContextTokens, "context_window": before.ContextWindow,
				"remote_session_id_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(before.RemoteSessionID)))},
		}, nil)
		if err != nil {
			return nil, err
		}
		err = requireChanged(tx.Exec(`UPDATE threads SET remote_session_id='', runtime_notice='', context_tokens=0, history_after=? WHERE id=? AND project_id=?`, m.ID, t.ID, t.ProjectID))
		return m, err
	})
}

func compactClip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	if limit < len("…") {
		return ""
	}
	end := limit - len("…")
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

func compactFacts(tx *sql.Tx, t model.Thread) (string, error) {
	var facts strings.Builder
	field := func(s string) string { return compactClip(strings.Join(strings.Fields(s), " "), 240) }
	if t.Plan != nil {
		for _, step := range t.Plan.Steps {
			fmt.Fprintf(&facts, "- Plan [%s] %s\n", step.Status, field(step.Title))
		}
	}
	if t.Role == "coordinator" {
		// A project can have multiple channel topics. Include only this owner's
		// workers and requests, with orphaned workers assigned to the default.
		rows, err := tx.Query(`SELECT w.id,w.title,w.status,w.branch_name,coalesce(r.id,''),coalesce(r.status,''),coalesce(r.question,'')
 FROM threads w LEFT JOIN thread_requests r ON r.thread_id=w.id AND r.project_id=w.project_id AND r.status IN ('pending','answering')
 WHERE w.project_id=? AND (w.id=? OR (w.role='worker' AND (w.status!='resolved' OR r.id IS NOT NULL)
 AND (w.parent_thread_id=? OR (? AND NOT EXISTS (SELECT 1 FROM threads p WHERE p.project_id=w.project_id AND p.id=w.parent_thread_id AND p.role='coordinator')))))
 ORDER BY r.id IS NULL,w.status='done',w.updated_at DESC,w.id`, t.ProjectID, t.ID, t.ID, t.IsDefault)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		for rows.Next() {
			var id, title, status, branch, rid, rstatus, question string
			if err := rows.Scan(&id, &title, &status, &branch, &rid, &rstatus, &question); err != nil {
				return "", err
			}
			if id != t.ID {
				fmt.Fprintf(&facts, "- Worker %s [%s] %s (branch %s)\n", id, status, field(title), field(branch))
			}
			if rid != "" {
				fmt.Fprintf(&facts, "- Request %s for %s [%s] %s\n", rid, id, rstatus, field(question))
			}
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	if facts.Len() == 0 {
		return "", nil
	}
	return "\n\n### Terrace records at compaction\n" + facts.String(), nil
}
