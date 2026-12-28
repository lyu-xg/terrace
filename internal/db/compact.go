package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	handoffBudget      = 12 * 1024
	compactFactsBudget = 2 * 1024
	compactWorkerLimit = 8
	compactDoneLimit   = 2
)

// A topic owns its workers. Only the default Coordinator adopts workers
// whose parent is no longer a Coordinator in the same project.
const compactOwnedWorker = `w.project_id=t.project_id AND w.role='worker'
 AND (w.parent_thread_id=t.id OR (t.is_default=1 AND NOT EXISTS (
 SELECT 1 FROM threads p WHERE p.project_id=w.project_id AND p.id=w.parent_thread_id AND p.role='coordinator')))`

const compactWorkerBusy = `(w.status='running'
 OR EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=w.id)
 OR EXISTS (SELECT 1 FROM bridge_workers WHERE thread_id=w.id)
 OR EXISTS (SELECT 1 FROM queued_turns WHERE thread_id=w.id))`

// Read the indexed tail rather than updated_at, which also changes on
// metadata edits. A missing non-handoff message cannot prove idleness.
const idleCompactEligible = `t.role='coordinator' AND t.status='idle' AND t.worktree_cleaned=0
 AND t.remote_session_id!=''
 AND (t.context_tokens>=? OR (t.context_window>0 AND 1.0*t.context_tokens/t.context_window>=?))
 AND (SELECT created_at FROM messages WHERE thread_id=t.id AND role!='handoff'
      ORDER BY created_at DESC,rowid DESC LIMIT 1)<=?
 AND NOT EXISTS (SELECT 1 FROM bridge_workers WHERE thread_id=t.id)
 AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=t.id)
 AND NOT EXISTS (SELECT 1 FROM queued_turns WHERE thread_id=t.id)
 AND NOT EXISTS (SELECT 1 FROM thread_requests WHERE thread_id=t.id AND status IN ('pending','answering'))
 AND NOT EXISTS (SELECT 1 FROM threads w WHERE ` + compactOwnedWorker + `
 AND w.status!='resolved' AND (` + compactWorkerBusy + ` OR EXISTS (
 SELECT 1 FROM thread_requests WHERE thread_id=w.id AND status IN ('pending','answering'))))`

func (d *Database) IdleCompactCandidates(ctx context.Context, g model.IdleCompactGuard) ([]string, error) {
	rows, err := d.roConn.QueryContext(ctx, `SELECT t.id FROM threads t WHERE `+idleCompactEligible+
		` ORDER BY t.context_tokens DESC,t.id`, g.MinTokens, g.MinRatio, g.IdleBefore.UTC().Format(timestampLayout))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// The boundary is the last message the distiller could have seen. Recheck
// under the write transaction so a new delivery cannot be reset away.
func (d *Database) CompactBoundary(t model.Thread, idle *model.IdleCompactGuard) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return compactBoundary(d.conn, t, idle)
}

func compactBoundary(q queryer, t model.Thread, idle *model.IdleCompactGuard) (string, error) {
	if idle != nil {
		var eligible bool
		err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM threads t WHERE t.id=? AND `+idleCompactEligible+`)`,
			t.ID, idle.MinTokens, idle.MinRatio, idle.IdleBefore.UTC().Format(timestampLayout)).Scan(&eligible)
		if err != nil {
			return "", err
		}
		if !eligible {
			return "", model.ErrCompactConflict
		}
	}
	var detached, queued bool
	var head, role, status string
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM detached_turns WHERE thread_id=t.id),
 EXISTS(SELECT 1 FROM queued_turns WHERE thread_id=t.id),
 coalesce(m.id,''),coalesce(m.role,''),coalesce(m.status,'')
 FROM threads t LEFT JOIN messages m ON m.id=(SELECT id FROM messages WHERE thread_id=t.id ORDER BY created_at DESC,rowid DESC LIMIT 1)
 WHERE t.role!='chat' AND t.id=? AND t.project_id=?`, t.ID, t.ProjectID).Scan(&detached, &queued, &head, &role, &status)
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

func (d *Database) CommitCompact(before model.Thread, boundary, summary, focus string, idle *model.IdleCompactGuard) (*model.Message, error) {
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
		head, err := compactBoundary(tx, *t, idle)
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
		facts = compactClip(facts, compactFactsBudget)
		content := compactClip(strings.ToValidUTF8(strings.TrimSpace(summary), "�"), handoffBudget-len(facts)) + facts
		trigger := "compact"
		if idle != nil {
			trigger = "auto_idle"
		}
		m, err := createMessage(tx, model.Message{
			ThreadID: t.ID, Role: model.RoleHandoff, AuthorLabel: "Session handoff", Content: content,
			Usage: map[string]any{"trigger": trigger, "focus": focus, "context_tokens_before": before.ContextTokens, "context_window": before.ContextWindow,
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
	field := func(s string) string { return compactClip(strings.Join(strings.Fields(s), " "), 240) }
	var plan strings.Builder
	if t.Plan != nil {
		for _, step := range t.Plan.Steps {
			fmt.Fprintf(&plan, "- Plan [%s] %s\n", step.Status, field(step.Title))
		}
	}
	var active, recent []string
	var total, shown int
	if t.Role == "coordinator" {
		// Each thread has at most one open request. Count before LIMIT so
		// filtered idle workers and workers beyond the cap both appear in the footer.
		rows, err := tx.Query(`SELECT w.id,w.title,w.status,w.branch_name,coalesce(r.id,''),coalesce(r.status,''),coalesce(r.question,''),
 `+compactWorkerBusy+` AS busy,
 count(*) FILTER (WHERE w.id!=t.id AND w.status!='resolved') OVER ()
 FROM threads t JOIN threads w ON w.id=t.id OR (`+compactOwnedWorker+`)
 LEFT JOIN thread_requests r ON r.thread_id=w.id AND r.project_id=w.project_id AND r.status IN ('pending','answering')
 WHERE t.id=? AND (r.id IS NOT NULL OR (w.id!=t.id AND w.status!='resolved'))
 ORDER BY r.id IS NULL,w.id=t.id DESC,busy DESC,w.status='done' DESC,w.updated_at DESC,w.id
 LIMIT ?`, t.ID, compactWorkerLimit+1)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		var workers int
		for rows.Next() {
			var id, title, status, branch, rid, rstatus, question string
			var busy bool
			if err := rows.Scan(&id, &title, &status, &branch, &rid, &rstatus, &question, &busy, &total); err != nil {
				return "", err
			}
			if id != t.ID {
				if workers == compactWorkerLimit {
					break
				}
				workers++
				line := fmt.Sprintf("- Worker %s [%s] %s (branch %s)", id, status, field(title), field(branch))
				if rid == "" && !busy {
					if status != "done" || len(recent) == compactDoneLimit {
						break
					}
					recent = append(recent, line)
					continue
				}
				active = append(active, line)
				if status != "resolved" {
					shown++
				}
			}
			if rid != "" {
				active = append(active, fmt.Sprintf("- Request %s for %s [%s] %s", rid, id, rstatus, field(question)))
			}
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	return formatCompactFacts(plan.String(), active, recent, total-shown), nil
}

func formatCompactFacts(plan string, active, recent []string, omitted int) string {
	if plan == "" && len(active) == 0 && omitted == 0 {
		return ""
	}
	footer := func(n int) string {
		if n == 0 {
			return ""
		}
		return fmt.Sprintf("- (+%d more open workers; call list_worker_threads)\n", n)
	}
	var facts strings.Builder
	facts.WriteString("\n\n### Terrace records at compaction\n")
	limit := compactFactsBudget - len(footer(omitted))
	// Let the plan use spare space, retaining at least a quarter of the
	// available budget for it when long actionable records compete for space.
	activeBytes := 0
	for _, line := range active {
		activeBytes += len(line) + 1
	}
	if plan != "" {
		room := limit - facts.Len()
		facts.WriteString(compactClip(strings.TrimSuffix(plan, "\n"), max(room/4, room-activeBytes)-1))
		facts.WriteByte('\n')
	}
	for i, line := range active {
		room := limit - facts.Len()
		if activeBytes > room {
			room /= len(active) - i
		}
		activeBytes -= len(line) + 1
		facts.WriteString(compactClip(line, room-1))
		facts.WriteByte('\n')
	}
	for _, line := range recent {
		if facts.Len()+len(line)+1 > limit {
			break
		}
		facts.WriteString(line)
		facts.WriteByte('\n')
		omitted--
	}
	facts.WriteString(footer(omitted))
	return facts.String()
}
