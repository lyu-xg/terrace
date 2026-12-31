package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const workerAccessModeVersion = 48

func migrateWorkerAccessMode(tx *sql.Tx) error {
	_, err := tx.Exec(`
 ALTER TABLE threads ADD COLUMN access_mode TEXT NOT NULL DEFAULT 'write' CHECK (access_mode IN ('write','read_only'));
 ALTER TABLE threads ADD COLUMN base_sha TEXT NOT NULL DEFAULT '';
 ALTER TABLE threads ADD COLUMN pin_runtime INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE project_repos ADD COLUMN check_cmd TEXT NOT NULL DEFAULT '';
 UPDATE threads SET access_mode='read_only' WHERE id GLOB 'thr_explain_*';
 `)
	return err
}

const threadInsertColumns = `id, project_id, parent_thread_id, role, title, brief, status, driver, model, effort,
    workspace_mode, workdir, branch_name, base_branch, remote_session_id, unread_count,
    last_read_message_id, read_watermark_set, total_input_tokens, total_output_tokens, context_tokens, context_window, last_summary, created_at, updated_at, repo_id, repo_name, repo_path, checkout_path, worktree_cleaned, landed_head, landing_head, is_default, charter, access_mode, base_sha, pin_runtime`

// Idle covers both a fresh thread and a finished Coordinator or stopped turn.
// Read just the indexed tail, including for threads created before this UI.
const idleTurnStatus = `CASE WHEN t.status = 'idle' THEN COALESCE((
 SELECT m.status FROM messages AS m WHERE m.thread_id = t.id AND m.role = 'assistant'
 ORDER BY m.created_at DESC, m.rowid DESC LIMIT 1), '') ELSE '' END`

// The outer thread determines both project and thread identity. The time
// range uses idx_messages_thread. Ignore malformed or non-numeric usage.
const contextBurn = `SELECT CAST(total(CASE WHEN json_valid(m.usage_json) THEN
 CASE WHEN json_type(m.usage_json,'$.context_tokens') IN ('integer','real')
 THEN max(0,json_extract(m.usage_json,'$.context_tokens')) END END) AS INTEGER)
 FROM messages m INDEXED BY idx_messages_thread WHERE m.thread_id=t.id AND m.role='assistant' AND m.created_at >= `

const lastMessageAt = `(SELECT max(m.created_at) FROM messages m WHERE m.thread_id=t.id)`

const threadColumns = threadInsertColumns + `, plan_json, read_watermark_manual, runtime_notice, history_after,
 COALESCE((SELECT bridge_id FROM bridge_workers WHERE thread_id=t.id),''),
 COALESCE((SELECT running_mode FROM channel_threads WHERE thread_id=t.id LIMIT 1),''),
 COALESCE((SELECT b.outbound_mode FROM channel_threads c JOIN channel_bindings b ON b.id=c.binding_id WHERE c.thread_id=t.id LIMIT 1),''),
 (SELECT count(*) FROM channel_outbox WHERE thread_id=t.id AND status='dead'),
 EXISTS(SELECT 1 FROM channel_bindings WHERE thread_id=t.id AND disabled_at=''),
 COALESCE((SELECT handle_key FROM coordinator_handles WHERE thread_id=t.id AND retired_at IS NULL),''), ` + idleTurnStatus + `,
 CASE WHEN t.status='done' THEN coalesce(` + lastMessageAt + `,t.created_at) ELSE '' END,
 CASE WHEN t.context_window>0 AND t.context_tokens>=t.context_window*0.5 AND t.context_tokens<t.context_window*0.75
 THEN (` + contextBurn + `strftime('%Y-%m-%dT%H:%M:%f000Z','now','-1 day') AND m.created_at<=strftime('%Y-%m-%dT%H:%M:%f999Z','now')) ELSE 0 END`

// ErrMessageNotFound indicates the requested read watermark belongs to no message in the thread.
var ErrMessageNotFound = errors.New("Message not found in thread")

func scanThread(s scanner) (model.Thread, error) {
	var t model.Thread
	var plan, notice string
	var burn int64
	err := s.Scan(&t.ID, &t.ProjectID, &t.ParentThreadID, &t.Role, &t.Title, &t.Brief, &t.Status,
		&t.Driver, &t.Model, &t.Effort, &t.WorkspaceMode, &t.Workdir, &t.BranchName, &t.BaseBranch,
		&t.RemoteSessionID, &t.UnreadCount, &t.LastReadMessageID, &t.ReadWatermarkSet, &t.TotalInputTokens,
		&t.TotalOutputTokens, &t.ContextTokens, &t.ContextWindow, &t.LastSummary, &t.CreatedAt, &t.UpdatedAt, &t.RepoID, &t.Repo, &t.RepoPath, &t.CheckoutPath, &t.WorktreeCleaned, &t.LandedHead, &t.LandingHead, &t.IsDefault, &t.Charter, &t.AccessMode, &t.BaseSHA, &t.PinRuntime, &plan, &t.ManualReadMarker, &notice, &t.HistoryAfter, &t.BridgeID, &t.ChannelMode, &t.OutboundMode, &t.ChannelDead, &t.ChannelMain, &t.Handle, &t.LastTurnStatus, &t.LastMessageAt, &burn)
	t.SetContextPressure(burn)
	if err != nil {
		return t, err
	}
	if err := decodeJSON(notice, &t.RuntimeNotice, nil); err != nil {
		return t, err
	}
	return t, decodeJSON(plan, &t.Plan, nil)
}

func (d *Database) ListThreads(projectID string) ([]model.Thread, error) {
	return d.listProjectThreads(projectID, "")
}

// Repair only the cleanup flag. An old transcript must retain its last
// activity timestamp, and a concurrent turn or reopen must win the race.
func (d *Database) MarkMissingWorktreeCleaned(t model.Thread) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := d.conn.Exec(`UPDATE threads SET worktree_cleaned=1
		WHERE id=? AND project_id=? AND role='worker' AND status='resolved'
		AND workspace_mode='worktree' AND worktree_cleaned=0 AND landing_head=''
		AND workdir=? AND checkout_path=? AND repo_path=? AND branch_name=? AND updated_at=?
		AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=threads.id)
		AND NOT EXISTS (SELECT 1 FROM queued_turns WHERE thread_id=threads.id)
		AND NOT EXISTS (SELECT 1 FROM thread_requests WHERE thread_id=threads.id AND status IN ('pending','answering'))`,
		t.ID, t.ProjectID, t.Workdir, t.CheckoutPath, t.RepoPath, t.BranchName, t.UpdatedAt)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (d *Database) ListCoordinatorThreads(projectID string) ([]model.Thread, error) {
	return d.listProjectThreads(projectID, " AND role='coordinator'")
}

func (d *Database) listProjectThreads(projectID, roleFilter string) ([]model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	threads, err := collect(d.conn, scanThread, `SELECT `+threadColumns+` FROM threads AS t WHERE project_id=? AND t.role!='chat' AND t.id NOT GLOB 'thr_heartbeat_*'`+roleFilter+`
		ORDER BY is_default DESC, CASE WHEN role='coordinator' THEN 0 ELSE 1 END, updated_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	if err := d.projectThreadTokens(threads); err != nil {
		return nil, err
	}
	requests, err := collect(d.conn, scanThreadRequest, "SELECT "+requestColumns+" FROM thread_requests WHERE project_id=? AND status IN ('pending', 'answering')", projectID)
	if err != nil {
		return nil, err
	}
	byThread := make(map[string]*model.ThreadRequest, len(requests))
	for i := range requests {
		request := &requests[i]
		if request.Kind == "authorization" {
			request.Approval, err = getApproval(d.conn, request.ThreadID, request.ID)
			if err != nil {
				return nil, err
			}
		}
		byThread[request.ThreadID] = request
	}
	for i := range threads {
		threads[i].PendingRequest = byThread[threads[i].ID]
	}
	return threads, nil
}

func scanRecentThread(s scanner) (model.RecentThread, error) {
	var t model.RecentThread
	err := s.Scan(&t.ID, &t.ProjectID, &t.ProjectName, &t.IsDefault, &t.Role, &t.Title, &t.Status,
		&t.UnreadCount, &t.WorkspaceMode, &t.BranchName, &t.LastSummary, &t.UpdatedAt, &t.LastTurnStatus)
	return t, err
}

// ListRecentThreads returns the most recently updated threads across all projects.
// Untouched coordinators without messages are omitted so empty projects do not crowd recents.
// When excludeProjectID is non-empty, that project is filtered out before applying LIMIT.
func (d *Database) ListRecentThreads(excludeProjectID string, includeResolved bool, limit int) ([]model.RecentThread, error) {
	if limit < 1 {
		return []model.RecentThread{}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanRecentThread, `
		SELECT t.id, t.project_id, p.name, t.is_default, t.role, t.title, t.status,
			t.unread_count, t.workspace_mode, t.branch_name, t.last_summary, t.updated_at, `+idleTurnStatus+`
		FROM threads AS t
		JOIN projects AS p ON p.id = t.project_id
		WHERE p.kind='workspace' AND t.role!='chat' AND t.id NOT GLOB 'thr_heartbeat_*' AND (? OR t.status <> 'resolved')
			AND (? = '' OR t.project_id <> ?)
			AND (t.is_default=0 OR EXISTS (SELECT 1 FROM messages AS m WHERE m.thread_id = t.id))
		ORDER BY t.updated_at DESC, t.rowid DESC
		LIMIT ?`, includeResolved, excludeProjectID, excludeProjectID, limit)
}

func (d *Database) GetThread(threadID string) (*model.Thread, error) {
	return d.GetWorkspaceThread(threadID)
}
func (d *Database) GetWorkspaceThread(threadID string) (*model.Thread, error) {
	if model.IsHeartbeatThread(threadID) {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.withThreadTokens(getThread(d.conn, threadID))
}

func getThread(q queryer, threadID string) (*model.Thread, error) {
	thread, err := one(q.QueryRow("SELECT "+threadColumns+" FROM threads AS t WHERE role!='chat' AND id=?", threadID), scanThread)
	if err != nil || thread == nil {
		return thread, err
	}
	thread.PendingRequest, err = getOpenRequest(q, threadID)
	return thread, err
}

func (d *Database) GetCoordinatorThread(projectID string) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.withThreadTokens(defaultCoordinator(d.conn, projectID))
}

func defaultCoordinator(q queryer, projectID string) (*model.Thread, error) {
	thread, err := one(q.QueryRow("SELECT "+threadColumns+" FROM threads AS t WHERE project_id=? AND role='coordinator' AND is_default=1",
		projectID), scanThread)
	if err == nil && thread != nil {
		thread.PendingRequest, err = getOpenRequest(q, thread.ID)
	}
	return thread, err
}

func insertThread(tx *sql.Tx, t model.Thread) error {
	_, err := tx.Exec("INSERT INTO threads ("+threadInsertColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		t.ID, t.ProjectID, t.ParentThreadID, t.Role, t.Title, t.Brief, t.Status, t.Driver, t.Model, t.Effort,
		t.WorkspaceMode, t.Workdir, t.BranchName, t.BaseBranch, t.RemoteSessionID, t.UnreadCount,
		t.LastReadMessageID, t.ReadWatermarkSet, t.TotalInputTokens, t.TotalOutputTokens, t.ContextTokens, t.ContextWindow, t.LastSummary, t.CreatedAt, t.UpdatedAt, t.RepoID, t.Repo, t.RepoPath, t.CheckoutPath, t.WorktreeCleaned, t.LandedHead, t.LandingHead, t.IsDefault, t.Charter, defaultString(t.AccessMode, model.AccessWrite), t.BaseSHA, t.PinRuntime)
	return err
}

func insertWebThread(tx *sql.Tx, t *model.Thread) error {
	t.SetContextPressure(0)
	if err := insertThread(tx, *t); err != nil {
		return err
	}
	if t.Role == "coordinator" {
		handle, err := assignHandle(tx, t.ProjectID, t.ID, t.Title, "web")
		t.Handle = handle
		return err
	}
	return nil
}

func (d *Database) CreateThread(t model.Thread) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		return createThread(tx, t)
	})
}

func createThread(tx *sql.Tx, t model.Thread) (*model.Thread, error) {
	if t.Role == "chat" || t.ProjectID == model.ChatProjectID {
		return nil, errors.New("chat requires CreateChatThread")
	}
	t.ID = defaultString(t.ID, newID("thr"))
	t.Title = defaultString(strings.TrimSpace(t.Title), "Untitled Thread")
	t.Role = defaultString(t.Role, "worker")
	if t.Role != "coordinator" && t.Handle != "" {
		return nil, model.ErrInvalidHandle
	}
	if t.Charter != "" {
		charter, err := validateCharter(t.Role, t.Charter)
		if err != nil {
			return nil, err
		}
		t.Charter = charter
	}
	t.Status = defaultString(t.Status, "idle")
	if t.Driver == "" {
		t.Driver = "claude"
	}
	t.ReadWatermarkSet = t.ReadWatermarkSet || t.LastReadMessageID != ""
	t.AccessMode = defaultString(t.AccessMode, model.AccessWrite)
	if model.IsExplainWorker(t.ID) {
		t.AccessMode = model.AccessReadOnly
	}
	t.WorkspaceMode = defaultString(t.WorkspaceMode, "shared")
	t.CreatedAt = now()
	t.UpdatedAt = t.CreatedAt

	if t.IsDefault || (t.Role == "coordinator" && t.ParentThreadID != nil) {
		return nil, errors.New("a peer Coordinator cannot have a parent or replace the default")
	}
	if t.ParentThreadID != nil {
		if err := requireActiveCoordinator(tx, t.ProjectID, *t.ParentThreadID); err != nil {
			return nil, err
		}
	}
	if t.RepoID != nil {
		repo, err := getProjectRepo(tx, t.ProjectID, *t.RepoID)
		if err != nil {
			return nil, err
		}
		if repo == nil || repo.Path != t.RepoPath {
			return nil, model.ErrRepoChanged
		}
		t.Repo = repo.Name
	}
	if err := insertWebThread(tx, &t); err != nil {
		return nil, err
	}
	if t.BridgeID != "" {
		if err := requireChanged(tx.Exec(`INSERT INTO bridge_workers(thread_id,bridge_id,updated_at)
				SELECT ?,id,? FROM agent_bridges WHERE id=? AND status!='revoked' AND ?='worker'`, t.ID, now(), t.BridgeID, t.Role)); err != nil {
			return nil, err
		}
	}
	_, err := tx.Exec("UPDATE projects SET updated_at=? WHERE id=?", t.UpdatedAt, t.ProjectID)
	return &t, err
}

func (d *Database) UpdateThread(threadID string, patch model.ThreadPatch) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.withThreadTokens(transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		return updateThread(tx, threadID, patch)
	}))
}

func updateThread(conn queryer, threadID string, patch model.ThreadPatch) (*model.Thread, error) {
	var chat bool
	if err := conn.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE id=? AND role='chat')", threadID).Scan(&chat); err != nil || chat {
		return nil, err
	}
	if patch.DismissRequestID != "" {
		if patch.Status == nil || *patch.Status != "resolved" {
			return nil, model.ErrRequestUnavailable
		}
		summary := "Closed by parent on resolution"
		if patch.DismissByUser {
			summary = "Closed on resolution"
			// Only an explicit user resolution may abandon an unstarted answer.
			// Leave independent assignments queued for a possible reopen.
			if _, err := conn.Exec("DELETE FROM queued_turns WHERE thread_id=? AND request_id=?", threadID, patch.DismissRequestID); err != nil {
				return nil, err
			}
		} else if err := requireWorkerOwner(conn, threadID, patch.DismissCoordinatorID); err != nil {
			return nil, err
		}
		changed, err := affected(conn.Exec(`UPDATE thread_requests SET status='dismissed',
			resolution_summary=?, updated_at=?
			WHERE thread_id=? AND id=? AND status IN ('pending','answering')
			AND EXISTS (SELECT 1 FROM threads WHERE id=thread_requests.thread_id AND role='worker'
				AND is_default=0 AND status IN ('idle','done','waiting_user','error'))
			AND NOT EXISTS (SELECT 1 FROM approvals WHERE request_id=thread_requests.id)
			AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=thread_requests.thread_id)
			AND NOT EXISTS (SELECT 1 FROM queued_turns WHERE thread_id=thread_requests.thread_id
				AND (request_id=thread_requests.id OR (dependency_id=thread_requests.id AND NOT ?)))`,
			summary, now(), threadID, patch.DismissRequestID, patch.DismissByUser))
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, model.ErrRequestUnavailable
		}
		if err := discardRequestUpdates(conn, patch.DismissRequestID); err != nil {
			return nil, err
		}
	}
	if patch.Handle != nil {
		if err := renameCoordinator(conn, threadID, *patch.Handle); err != nil {
			return nil, err
		}
	}
	if patch.TopicHygiene != nil {
		if err := guardTopicHygieneResolution(conn, threadID, &patch); err != nil {
			return nil, err
		}
	} else if patch.Hygiene != nil {
		if err := guardHygieneResolution(conn, threadID, &patch); err != nil {
			return nil, err
		}
	} else if patch.Status != nil && *patch.Status == "resolved" {
		if err := checkCoordinatorLifecycle(conn, threadID); err != nil {
			return nil, err
		}
	}
	if patch.Status != nil && *patch.Status != "resolved" {
		var cleaned, unavailable bool
		err := conn.QueryRow(`SELECT worktree_cleaned, status='resolved' AND repo_path!=''
			AND NOT EXISTS (SELECT 1 FROM project_repos AS r WHERE r.id=t.repo_id AND r.path=t.repo_path)
			FROM threads AS t WHERE t.id=?`, threadID).Scan(&cleaned, &unavailable)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if cleaned {
			return nil, model.ErrWorktreeCleaned
		}
		if unavailable {
			return nil, model.ErrWorkerRepoUnavailable
		}
	}
	var fields patchFields
	if patch.Charter != nil {
		var role string
		err := conn.QueryRow("SELECT role FROM threads WHERE id=?", threadID).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		charter, err := validateCharter(role, *patch.Charter)
		if err != nil {
			return nil, err
		}
		fields.add("charter", charter)
	}
	if patch.Title != nil {
		// A topic's automatic title is an excerpt. Only expose an explicitly
		// edited title in the directory, even after its binding is disabled.
		if _, err := conn.Exec("UPDATE threads SET channel_generated_title=0 WHERE id=? AND title!=? AND channel_generated_title=1", threadID, *patch.Title); err != nil {
			return nil, err
		}
	}
	if patch.RuntimeNotice != nil {
		raw, err := json.Marshal(*patch.RuntimeNotice)
		if err != nil {
			return nil, err
		}
		fields.add("runtime_notice", string(raw))
	}
	addOptional(&fields, "history_after", patch.HistoryAfter)
	addOptional(&fields, "title", patch.Title)
	addOptional(&fields, "brief", patch.Brief)
	addOptional(&fields, "status", patch.Status)
	addOptional(&fields, "driver", patch.Driver)
	addOptional(&fields, "model", patch.Model)
	addOptional(&fields, "effort", patch.Effort)
	addOptional(&fields, "workspace_mode", patch.WorkspaceMode)
	addOptional(&fields, "workdir", patch.Workdir)
	addOptional(&fields, "branch_name", patch.BranchName)
	addOptional(&fields, "base_branch", patch.BaseBranch)
	addOptional(&fields, "access_mode", patch.AccessMode)
	addOptional(&fields, "base_sha", patch.BaseSHA)
	addOptional(&fields, "pin_runtime", patch.PinRuntime)
	addOptional(&fields, "remote_session_id", patch.RemoteSessionID)
	addOptional(&fields, "unread_count", patch.UnreadCount)
	if patch.LastReadMessageID != nil {
		fields.add("last_read_message_id", *patch.LastReadMessageID)
		fields.add("read_watermark_set", 1)
		fields.add("read_watermark_manual", 0)
	}
	addOptional(&fields, "total_input_tokens", patch.TotalInputTokens)
	addOptional(&fields, "total_output_tokens", patch.TotalOutputTokens)
	addOptional(&fields, "context_tokens", patch.ContextTokens)
	addOptional(&fields, "context_window", patch.ContextWindow)
	addOptional(&fields, "last_summary", patch.LastSummary)
	addOptional(&fields, "landed_head", patch.LandedHead)
	addOptional(&fields, "landing_head", patch.LandingHead)
	addOptional(&fields, "worktree_cleaned", patch.WorktreeCleaned)
	updatedAt := now()
	if patch.Plan != nil {
		if err := model.ValidatePlan(patch.Plan.Steps); err != nil {
			return nil, err
		}
		plan := model.ThreadPlan{Steps: nonNil(patch.Plan.Steps), UpdatedAt: updatedAt}
		encoded, err := json.Marshal(plan)
		if err != nil {
			return nil, err
		}
		fields.add("plan_json", string(encoded))
	}
	if len(fields.assignments) > 0 || patch.Handle != nil {
		fields.add("updated_at", updatedAt)
	}

	if g := patch.Hygiene; g != nil {
		args := append(fields.values, g.ProjectID, threadID)
		if _, err := conn.Exec("UPDATE threads SET "+strings.Join(fields.assignments, ", ")+" WHERE project_id=? AND id=?", args...); err != nil {
			return nil, err
		}
		return one(conn.QueryRow("SELECT "+threadColumns+" FROM threads AS t WHERE t.project_id=? AND t.id=?", g.ProjectID, threadID), scanThread)
	}
	if err := fields.apply(conn, "threads", threadID); err != nil {
		return nil, err
	}
	return getThread(conn, threadID)
}

func (d *Database) AddThreadTokens(threadID string, inputTokens, outputTokens int) error {
	if inputTokens <= 0 && outputTokens <= 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec(`UPDATE threads SET total_input_tokens=total_input_tokens+?,
		total_output_tokens=total_output_tokens+?, updated_at=? WHERE id=?`,
		inputTokens, outputTokens, now(), threadID)
	return err
}

func (d *Database) IncrementUnread(threadID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.conn.Exec("UPDATE threads SET unread_count=unread_count+1 WHERE id=?", threadID)
	return err
}

func (d *Database) MarkThreadRead(threadID string, messageID *string, force bool) (*model.Thread, error) {
	if model.IsHeartbeatThread(threadID) {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		t, err := getThread(tx, threadID)
		if err != nil || t == nil {
			return nil, err
		}
		type position struct {
			id, createdAt string
			sequence      int64
		}
		find := func(query string, args ...any) (*position, error) {
			return one(tx.QueryRow(query, args...), func(row scanner) (position, error) {
				var p position
				err := row.Scan(&p.id, &p.createdAt, &p.sequence)
				return p, err
			})
		}
		const lookup = "SELECT id, created_at, rowid FROM messages WHERE thread_id=? AND id=?"
		var target *position
		switch {
		case messageID != nil && *messageID != "":
			target, err = find(lookup, threadID, *messageID)
			if err == nil && target == nil {
				err = ErrMessageNotFound
			}
		case messageID != nil && force:
			// An explicit empty marker resets the read boundary.
		default:
			target, err = find(`SELECT id, created_at, rowid FROM messages WHERE thread_id=?
				ORDER BY (status = 'streaming'), created_at DESC, rowid DESC LIMIT 1`, threadID)
		}
		if err != nil {
			return nil, err
		}
		if t.Status == "resolved" {
			return t, nil
		}
		if !force && t.LastReadMessageID != "" {
			previous, err := find(lookup, threadID, t.LastReadMessageID)
			if err != nil {
				return nil, err
			}
			if previous != nil && (target == nil || previous.createdAt > target.createdAt ||
				(previous.createdAt == target.createdAt && previous.sequence > target.sequence)) {
				target = previous
			}
		}

		const countUnread = "SELECT COUNT(*) FROM messages WHERE thread_id=? AND role NOT IN ('user','peer_audit','handoff') AND status!='streaming'"
		var unread *sql.Row
		previousMarker := t.LastReadMessageID
		t.LastReadMessageID = ""
		if target != nil {
			t.LastReadMessageID = target.id
			unread = tx.QueryRow(countUnread+" AND (created_at, rowid) > (?, ?)", threadID, target.createdAt, target.sequence)
		} else {
			unread = tx.QueryRow(countUnread, threadID)
		}
		if err := unread.Scan(&t.UnreadCount); err != nil {
			return nil, err
		}
		t.ReadWatermarkSet = true
		if force || t.LastReadMessageID != previousMarker {
			t.ManualReadMarker = force && messageID != nil
		}
		_, err = tx.Exec("UPDATE threads SET last_read_message_id=?, read_watermark_set=1, read_watermark_manual=?, unread_count=? WHERE id=?",
			t.LastReadMessageID, t.ManualReadMarker, t.UnreadCount, threadID)
		return t, err
	})
}

func (d *Database) DeleteThread(threadID string) (bool, error) {
	if model.IsHeartbeatThread(threadID) {
		return false, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.meters, threadID)
	return transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		if err := checkCoordinatorLifecycle(tx, threadID); err != nil {
			if errors.Is(err, model.ErrDefaultCoordinator) {
				return false, nil
			}
			return false, err
		}
		if _, err := tx.Exec(`UPDATE threads SET parent_thread_id=NULL WHERE parent_thread_id=? AND role='worker'
   AND project_id=(SELECT project_id FROM threads WHERE id=? AND role='coordinator')`, threadID, threadID); err != nil {
			return false, err
		}
		var bound bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM channel_bindings WHERE thread_id=? AND disabled_at='')", threadID).Scan(&bound); err != nil {
			return false, err
		}
		if bound {
			return false, model.ErrCoordinatorInUse
		}
		if _, err := tx.Exec("UPDATE channel_bindings SET thread_id=NULL WHERE thread_id=? AND disabled_at!=''", threadID); err != nil {
			return false, err
		}
		deleted, err := affected(tx.Exec("DELETE FROM threads WHERE id=? AND role!='chat' AND is_default=0", threadID))
		if err != nil || !deleted {
			return deleted, err
		}
		_, err = tx.Exec("DELETE FROM pending_coordinator_updates WHERE worker_thread_id=?", threadID)
		return deleted, err
	})
}

func (d *Database) ResetRunningThreadsOnBoot() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		if err := recoverChannelOutputs(tx); err != nil {
			return struct{}{}, err
		}
		if err := releaseWorkerReports(tx, ""); err != nil {
			return struct{}{}, err
		}
		if err := recoverApprovalReplies(tx); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(`UPDATE thread_requests AS request SET
			status=CASE WHEN EXISTS (SELECT 1 FROM approvals WHERE request_id=request.id) THEN 'completed' ELSE 'pending' END,
			resolution_summary=CASE WHEN EXISTS (SELECT 1 FROM approvals WHERE request_id=request.id)
				THEN ? ELSE resolution_summary END,
			updated_at=? WHERE status='answering' AND NOT EXISTS (SELECT 1 FROM queued_turns
				WHERE thread_id=request.thread_id AND request_id=request.id)
			AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=request.thread_id)`, approvalDeliveryInterrupted, now()); err != nil {
			return struct{}{}, err
		}
		if err := retireLegacyLandRequests(tx); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(`UPDATE threads AS thread SET status='waiting_user' WHERE status!='resolved' AND EXISTS (
			SELECT 1 FROM thread_requests WHERE thread_id=thread.id AND status='pending' AND owner='user')`); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec("UPDATE thread_checks SET status='unknown', summary='Check interrupted by server restart', finished_at=? WHERE status IN ('pending', 'running')", now()); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(`UPDATE threads SET status='idle',
			remote_session_id=CASE WHEN role='chat' THEN '' ELSE remote_session_id END
			WHERE status='running' AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=threads.id)`); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(`UPDATE threads AS t SET unread_count=unread_count+(
			SELECT count(*) FROM messages AS m
			LEFT JOIN messages AS marker ON marker.id=t.last_read_message_id AND marker.thread_id=t.id
			WHERE m.thread_id=t.id AND m.status='streaming' AND m.role!='user'
				AND (marker.id IS NULL OR (m.created_at, m.rowid) > (marker.created_at, marker.rowid))
		) WHERE t.status!='resolved' AND t.id NOT GLOB 'thr_heartbeat_*'
			AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=t.id)
			AND EXISTS (SELECT 1 FROM messages WHERE thread_id=t.id AND status='streaming')`); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(`UPDATE threads SET context_tokens=0
			WHERE context_tokens < 0
				OR (context_window > 0 AND context_tokens > context_window)
				OR (
					context_tokens > 0
					AND EXISTS (
						SELECT 1 FROM messages m
						WHERE m.thread_id = threads.id AND m.role = 'assistant'
							AND m.usage_json != '' AND m.usage_json != '{}'
					)
					AND NOT EXISTS (
						SELECT 1 FROM messages m
						WHERE m.thread_id = threads.id AND m.role = 'assistant'
							AND json_valid(m.usage_json)
							AND CAST(json_extract(m.usage_json, '$.context_tokens') AS INTEGER) > 0
					)
				)`); err != nil {
			return struct{}{}, err
		}
		_, err := tx.Exec(`UPDATE messages SET status=CASE WHEN channel_interrupted=1 OR thread_id GLOB 'thr_heartbeat_*' OR
            EXISTS(SELECT 1 FROM threads t WHERE t.id=messages.thread_id AND t.role='chat') OR
            (role='assistant' AND EXISTS(SELECT 1 FROM threads t WHERE t.id=messages.thread_id AND t.role='coordinator'))
            THEN 'interrupted' ELSE 'done' END WHERE status='streaming'
			AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE message_id=messages.id)`)
		return struct{}{}, err
	})
	return err
}
