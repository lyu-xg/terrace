package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// Only instance statistics and the project directory span projects. Every
// detail query below binds exactly one project, even for an unfiltered report.
func (d *Database) HygieneReport(ctx context.Context, opts model.HygieneOptions, at time.Time) (model.HygieneReport, error) {
	at = at.UTC()
	r := model.HygieneReport{GeneratedAt: at.Format(timestampLayout)}
	tx, err := d.roConn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT (SELECT max(version) FROM schema_migrations),
	 (SELECT page_size FROM pragma_page_size)*(SELECT freelist_count FROM pragma_freelist_count)`).Scan(&r.Instance.Schema, &r.Instance.FreelistBytes)
	if err != nil {
		return r, err
	}
	r.Projects, err = collect(tx, func(s scanner) (model.HygieneProject, error) {
		var p model.HygieneProject
		err := s.Scan(&p.ProjectID, &p.Title)
		return p, err
	}, `SELECT id,CASE WHEN ? THEN name ELSE '' END FROM projects WHERE kind='workspace' AND (?='' OR id=?) ORDER BY id LIMIT ?`,
		opts.Titles, opts.ProjectID, opts.ProjectID, model.HygieneListLimit+1)
	if err != nil {
		return r, err
	}
	if len(r.Projects) > model.HygieneListLimit {
		r.Projects = r.Projects[:model.HygieneListLimit]
		r.ProjectsTruncated = true
	}
	for i := range r.Projects {
		if err := readHygieneProject(tx, &r.Projects[i], opts, at); err != nil {
			return r, err
		}
	}
	return r, ctx.Err()
}

const hygieneThreads = `SELECT t.id,CASE WHEN ? THEN t.title ELSE '' END,t.role,t.status,t.context_tokens,t.context_window,
 (` + contextBurn + `? AND m.created_at<=?),
 EXISTS(SELECT 1 FROM channel_threads c JOIN channel_bindings b ON b.id=c.binding_id
 WHERE c.thread_id=t.id AND b.project_id=t.project_id)
 FROM threads t WHERE t.role!='chat' AND t.project_id=? AND t.status!='resolved' AND t.id NOT GLOB 'thr_heartbeat_*'
 ORDER BY (1.0*t.context_tokens/nullif(t.context_window,0)) DESC,t.id LIMIT ?`

// Messages and detached turns have no project column. Correlate them with
// the project-scoped thread. No activity evidence means no elapsed cooldown.
const hygieneCandidates = `SELECT t.id,CASE WHEN ? THEN t.title ELSE '' END,t.workspace_mode,
 coalesce(nullif(t.repo_path,''),p.workspace_path),coalesce(nullif(t.checkout_path,''),t.workdir),t.branch_name,t.base_branch,
 EXISTS(SELECT 1 FROM thread_requests r WHERE r.project_id=t.project_id AND r.thread_id=t.id AND r.status IN ('pending','answering')),
 EXISTS(SELECT 1 FROM detached_turns d WHERE d.thread_id=t.id)
 OR EXISTS(SELECT 1 FROM queued_turns q WHERE q.project_id=t.project_id AND q.thread_id=t.id),
 t.worktree_cleaned OR t.landing_head!='',
 max(coalesce(` + lastMessageAt + `,''),
 coalesce((SELECT max(r.updated_at) FROM thread_requests r WHERE r.project_id=t.project_id AND r.thread_id=t.id),''),
 coalesce((SELECT max(q.created_at) FROM queued_turns q WHERE q.project_id=t.project_id AND q.thread_id=t.id),'')) AS activity
 FROM threads t JOIN projects p ON p.id=t.project_id
 WHERE t.project_id=? AND t.role='worker' AND t.status='done'`

const hygieneCandidateByID = hygieneCandidates + ` AND t.id=?`

func scanHygieneCandidate(at time.Time) func(scanner) (model.HygieneCandidate, error) {
	return func(s scanner) (model.HygieneCandidate, error) {
		var c model.HygieneCandidate
		var stamp string
		err := s.Scan(&c.ThreadID, &c.Title, &c.Workspace, &c.Repo, &c.Checkout, &c.Branch, &c.Base, &c.OpenRequest, &c.Busy, &c.Locked, &stamp)
		if last, parseErr := time.Parse(time.RFC3339Nano, stamp); parseErr == nil {
			c.ActivityAgeDays = max(0, at.Sub(last).Hours()/24)
		}
		return c, err
	}
}

func (d *Database) HygieneProjectIDs(ctx context.Context, id string) ([]string, error) {
	tx, err := d.roConn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return collect(tx, func(s scanner) (string, error) {
		var project string
		err := s.Scan(&project)
		return project, err
	}, `SELECT id FROM projects WHERE kind='workspace' AND (?='' OR id=?) ORDER BY id`, id, id)
}

func (d *Database) DoneWorkers(ctx context.Context, projectID string, at time.Time) ([]model.HygieneCandidate, error) {
	tx, err := d.roConn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return collect(tx, scanHygieneCandidate(at), hygieneCandidates+" ORDER BY activity,t.id", false, projectID)
}

// The caller holds an IMMEDIATE write transaction. Re-read the same scoped
// worker, including the identity of the checkout checked outside SQLite.
func guardHygieneResolution(q queryer, id string, patch *model.ThreadPatch) error {
	g := patch.Hygiene
	if patch.Status == nil || *patch.Status != "resolved" || !g.Policy.Valid() || g.Candidate.ThreadID != id {
		return model.HygieneSkip("locked")
	}
	fresh, err := one(q.QueryRow(hygieneCandidateByID, false, g.ProjectID, id), scanHygieneCandidate(time.Now()))
	if err != nil {
		return err
	}
	c := g.Candidate
	if fresh == nil || c.Workspace != fresh.Workspace || c.Repo != fresh.Repo || c.Checkout != fresh.Checkout || c.Base != fresh.Base || c.Branch != fresh.Branch {
		return model.HygieneSkip("locked")
	}
	if reason := fresh.Skip(g.Policy); reason != "" {
		return model.HygieneSkip(reason)
	}
	return hygieneWatermark(q, g.ProjectID, id, patch)
}
func hygieneWatermark(q queryer, project, id string, patch *model.ThreadPatch) error {
	var last string
	err := q.QueryRow(`SELECT coalesce((SELECT m.id FROM messages m WHERE m.thread_id=t.id
	 ORDER BY m.created_at DESC,m.rowid DESC LIMIT 1),'') FROM threads t WHERE t.role!='chat' AND t.project_id=? AND t.id=?`, project, id).Scan(&last)
	patch.LastReadMessageID = &last
	return err
}

const hygieneTurns = `SELECT count(*) FILTER(WHERE m.status='done'),
 count(*) FILTER(WHERE m.status='error'),count(*) FILTER(WHERE m.status='interrupted'),
 count(*) FILTER(WHERE CASE WHEN json_valid(m.runtime_notice) THEN json_extract(m.runtime_notice,'$.reason')='fallback' END),
 count(*) FILTER(WHERE CASE WHEN json_valid(m.runtime_notice) THEN json_extract(m.runtime_notice,'$.retry')=1 END)
 FROM threads t JOIN messages m ON m.thread_id=t.id
 WHERE t.role!='chat' AND t.project_id=? AND m.role='assistant' AND m.created_at>=? AND m.created_at<=?`

const hygieneMemory = `SELECT category,count(*) FILTER(WHERE superseded_by=''),
 count(*) FILTER(WHERE superseded_by!=''), count(*) FILTER(WHERE superseded_by='' AND pinned),
 count(*) FILTER(WHERE superseded_by='' AND updated_at<?)
 FROM memory_items WHERE project_id=? GROUP BY category`

const hygieneKeys = `SELECT substr(key,1,120) FROM memory_items WHERE project_id=? AND superseded_by=''
 ORDER BY updated_at DESC,id LIMIT ?`

func readHygieneProject(tx *sql.Tx, p *model.HygieneProject, opts model.HygieneOptions, at time.Time) error {
	var err error
	cutoff := func(days int) string { return at.AddDate(0, 0, -days).Format(timestampLayout) }
	p.Threads, err = collect(tx, func(s scanner) (model.HygieneThread, error) {
		var th model.HygieneThread
		err := s.Scan(&th.ThreadID, &th.Title, &th.Role, &th.Status, &th.ContextTokens, &th.ContextWindow, &th.Burn24h, &th.ChannelBound)
		th.Pressure = model.ComputeContextPressure(th.ContextTokens, th.ContextWindow, th.Burn24h).Level
		return th, err
	}, hygieneThreads, opts.Titles, cutoff(1), cutoff(0), p.ProjectID, model.HygieneListLimit)
	if err != nil {
		return err
	}
	p.Candidates, err = collect(tx, scanHygieneCandidate(at), hygieneCandidates+" ORDER BY activity,t.id", opts.Titles, p.ProjectID)
	if err != nil {
		return err
	}
	p.TopicCandidates, err = readStaleTopics(tx, p.ProjectID, opts.Titles, at)
	if err != nil {
		return err
	}
	t := &p.Turns7d
	err = tx.QueryRow(hygieneTurns, p.ProjectID, cutoff(7), cutoff(0)).Scan(&t.Done, &t.Error, &t.Interrupted, &t.Fallbacks, &t.Retries)
	if err != nil {
		return err
	}

	m := &p.Memory
	m.ByCategory = map[string]int{}
	rows, err := tx.Query(hygieneMemory, cutoff(14), p.ProjectID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var category string
		var live, superseded, pinned, stale int
		if err := rows.Scan(&category, &live, &superseded, &pinned, &stale); err != nil {
			return err
		}
		if live > 0 {
			m.ByCategory[category] = live
		}
		m.Live += live
		m.Superseded += superseded
		m.Pinned += pinned
		m.Stale14d += stale
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if opts.Keys {
		m.Keys, err = collect(tx, func(s scanner) (string, error) {
			var key string
			err := s.Scan(&key)
			return key, err
		}, hygieneKeys, p.ProjectID, model.HygieneListLimit)
	}
	return err
}

// Channel keys survive resolution so a reply can reopen the same topic.
// A binding target can also have keys and must always be excluded.
const staleTopicScope = `WITH topics AS (
 SELECT t.id,t.project_id,t.title FROM threads t
 WHERE t.project_id=? AND t.role='coordinator' AND t.is_default=0 AND t.status='idle'
 AND t.id NOT GLOB 'thr_heartbeat_*'
 AND EXISTS(SELECT 1 FROM channel_keys k JOIN channel_bindings b ON b.id=k.binding_id
 WHERE k.thread_id=t.id AND b.project_id=t.project_id AND b.disabled_at='')
 AND NOT EXISTS(SELECT 1 FROM channel_bindings b WHERE b.thread_id=t.id)`

// Neither channel log has a general thread_id index. Aggregate each once
// per scan instead of scanning both logs for every idle topic.
const staleTopicDetails = `), inbound AS (
 SELECT thread_id,max(created_at) AS activity FROM channel_events
 WHERE thread_id IN (SELECT id FROM topics) GROUP BY thread_id
 ), outbound AS (
 SELECT thread_id,max(max(created_at),coalesce(max(updated_at),'')) AS activity,
 max(status IN ('pending','leased')) AS pending,
 max(status='dead' AND dead_notice_claimed=0) AS unclaimed
 FROM channel_outbox WHERE thread_id IN (SELECT id FROM topics) GROUP BY thread_id
 )
 SELECT t.id,CASE WHEN ? THEN t.title ELSE '' END,
 EXISTS(SELECT 1 FROM thread_requests r JOIN threads w ON w.id=r.thread_id
 WHERE w.project_id=t.project_id AND (w.id=t.id OR w.parent_thread_id=t.id) AND r.status IN ('pending','answering')),
 EXISTS(SELECT 1 FROM detached_turns d WHERE d.thread_id=t.id)
 OR EXISTS(SELECT 1 FROM queued_turns q WHERE q.thread_id=t.id),
 coalesce(o.pending,0),coalesce(o.unclaimed,0),
 EXISTS(SELECT 1 FROM threads w WHERE w.project_id=t.project_id AND w.parent_thread_id=t.id AND w.role='worker'
 AND (w.status NOT IN ('done','resolved') OR EXISTS(SELECT 1 FROM detached_turns d WHERE d.thread_id=w.id))),
 max(coalesce(` + lastMessageAt + `,''),
 coalesce((SELECT max(r.updated_at) FROM thread_requests r WHERE r.project_id=t.project_id AND r.thread_id=t.id),''),
 coalesce((SELECT max(q.created_at) FROM queued_turns q WHERE q.thread_id=t.id),''),
 coalesce(e.activity,''),coalesce(o.activity,'')) AS activity
 FROM topics t LEFT JOIN inbound e ON e.thread_id=t.id LEFT JOIN outbound o ON o.thread_id=t.id`

const staleTopicCandidates = staleTopicScope + staleTopicDetails
const staleTopicCandidateByID = staleTopicScope + ` AND t.id=?` + staleTopicDetails

func scanTopic(at time.Time) func(scanner) (model.TopicCandidate, error) {
	return func(s scanner) (model.TopicCandidate, error) {
		var c model.TopicCandidate
		var stamp string
		err := s.Scan(&c.ThreadID, &c.Title, &c.OpenRequest, &c.Busy, &c.PendingOutbox, &c.DeadOutbox, &c.OpenWorker, &stamp)
		if last, e := time.Parse(time.RFC3339Nano, stamp); e == nil {
			c.ActivityAgeDays = max(0, at.Sub(last).Hours()/24)
		}
		return c, err
	}
}

func checkTopicUse(q queryer, c *model.TopicCandidate) error {
	err := checkCoordinatorLifecycle(q, c.ThreadID)
	if errors.Is(err, model.ErrCoordinatorInUse) || errors.Is(err, model.ErrDefaultCoordinator) {
		c.InUse = true
		return nil
	}
	return err
}

func readStaleTopics(q queryer, project string, titles bool, at time.Time) ([]model.TopicCandidate, error) {
	list, err := collect(q, scanTopic(at), staleTopicCandidates+" ORDER BY activity,t.id", project, titles)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if err := checkTopicUse(q, &list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func (d *Database) StaleTopics(ctx context.Context, project string, at time.Time) ([]model.TopicCandidate, error) {
	tx, err := d.roConn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return readStaleTopics(tx, project, false, at)
}

func guardTopicHygieneResolution(q queryer, id string, patch *model.ThreadPatch) error {
	g := patch.TopicHygiene
	if patch.Status == nil || *patch.Status != "resolved" || !g.Policy.Valid() || g.Candidate.ThreadID != id {
		return model.HygieneSkip("locked")
	}
	c, err := one(q.QueryRow(staleTopicCandidateByID, g.ProjectID, id, false), scanTopic(time.Now()))
	if err != nil {
		return err
	}
	if c == nil {
		return model.HygieneSkip("locked")
	}
	if err := checkTopicUse(q, c); err != nil {
		return err
	}
	if reason := c.Skip(g.Policy); reason != "" {
		return model.HygieneSkip(reason)
	}
	return hygieneWatermark(q, g.ProjectID, id, patch)
}
