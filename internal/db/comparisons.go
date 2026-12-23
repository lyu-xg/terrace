package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

const workerComparisonsVersion = 49

func migrateWorkerComparisons(tx *sql.Tx) error {
	_, err := tx.Exec(`
 CREATE TABLE worker_comparisons (
 id TEXT PRIMARY KEY,
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 parent_thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
 title TEXT NOT NULL, prompt TEXT NOT NULL,
 mode TEXT NOT NULL DEFAULT 'read_only' CHECK(mode='read_only'),
 access_mode TEXT NOT NULL DEFAULT 'read_only' CHECK(access_mode='read_only'),
 repo_id TEXT NOT NULL DEFAULT '', subdir TEXT NOT NULL DEFAULT '', base_sha TEXT NOT NULL DEFAULT '',
 turn_snapshot_json TEXT NOT NULL,
 blind INTEGER NOT NULL DEFAULT 0, revealed_at TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'running' CHECK(status IN ('running','ready','resolved','cancelled')),
 winner_candidate_id TEXT NOT NULL DEFAULT '', winner_label TEXT NOT NULL DEFAULT '',
 resolution_summary TEXT NOT NULL DEFAULT '', notified_at TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL, resolved_at TEXT NOT NULL DEFAULT ''
 );
 CREATE INDEX idx_comparisons_project ON worker_comparisons(project_id, created_at DESC);
 CREATE TABLE worker_comparison_candidates (
 id TEXT PRIMARY KEY,
 comparison_id TEXT NOT NULL REFERENCES worker_comparisons(id) ON DELETE CASCADE,
 thread_id TEXT NOT NULL UNIQUE REFERENCES threads(id) ON DELETE CASCADE,
 slot_index INTEGER NOT NULL, blind_label TEXT NOT NULL,
 driver TEXT NOT NULL, model TEXT NOT NULL, effort TEXT NOT NULL DEFAULT '', bridge_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'running' CHECK(status IN ('running','done','error','cancelled')),
 finished_at TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
 final_message_id TEXT NOT NULL DEFAULT '', metrics_json TEXT NOT NULL DEFAULT '{}',
 UNIQUE(comparison_id,slot_index)
 );`)
	return err
}

// CreateComparison publishes the whole group or nothing, including bridge bindings.
func (d *Database) CreateComparison(g model.WorkerComparison, workers []model.Thread) (*model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.WorkerComparison, error) {
		stamp := now()
		snapshot, err := json.Marshal(g.Snapshot)
		if err != nil {
			return nil, err
		}
		g.ID = newID("cmp")
		_, err = tx.Exec(`INSERT INTO worker_comparisons
   (id,project_id,parent_thread_id,title,prompt,repo_id,subdir,base_sha,turn_snapshot_json,blind,created_at,updated_at)
   VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, g.ID, g.ProjectID, g.ParentThreadID, g.Title, g.Prompt, g.RepoID, g.Subdir, g.BaseSHA, string(snapshot), g.Blind, stamp, stamp)
		if err != nil {
			return nil, err
		}
		for i, w := range workers {
			if w.ProjectID != g.ProjectID || w.ParentThreadID == nil || *w.ParentThreadID != g.ParentThreadID || w.Role != "worker" || !w.ReadOnly() || !w.PinRuntime || w.WorkspaceMode != "shared" || w.BaseSHA != g.BaseSHA {
				return nil, errors.New("invalid comparison worker placement")
			}
			t, err := createThread(tx, w)
			if err != nil {
				return nil, err
			}
			workers[i] = *t
			_, err = tx.Exec(`INSERT INTO worker_comparison_candidates
    (id,comparison_id,thread_id,slot_index,blind_label,driver,model,effort,bridge_id,created_at)
    VALUES(?,?,?,?,?,?,?,?,?,?)`, newID("cand"), g.ID, t.ID, i, fmt.Sprintf("Candidate %c", 'A'+i), t.Driver, t.Model, t.Effort, t.BridgeID, stamp)
			if err != nil {
				return nil, err
			}
		}
		return getComparison(tx, g.ID, false)
	})
}

const comparisonColumns = `id,project_id,parent_thread_id,title,prompt,mode,access_mode,repo_id,subdir,base_sha,
 turn_snapshot_json,blind,revealed_at,status,winner_candidate_id,winner_label,resolution_summary,notified_at,created_at,updated_at,resolved_at`

func scanComparison(s scanner) (model.WorkerComparison, error) {
	var g model.WorkerComparison
	var raw string
	err := s.Scan(&g.ID, &g.ProjectID, &g.ParentThreadID, &g.Title, &g.Prompt, &g.Mode, &g.AccessMode, &g.RepoID, &g.Subdir, &g.BaseSHA,
		&raw, &g.Blind, &g.RevealedAt, &g.Status, &g.WinnerCandidateID, &g.WinnerLabel, &g.ResolutionSummary, &g.NotifiedAt, &g.CreatedAt, &g.UpdatedAt, &g.ResolvedAt)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &g.Snapshot)
	}
	return g, err
}

type storedComparisonMetrics struct {
	model.ComparisonMetrics
	Accounting string `json:"accounting"`
}

func loadCandidates(q queryer, g *model.WorkerComparison, outputs bool) error {
	content := "NULL"
	if outputs {
		content = `(SELECT content FROM messages m WHERE m.id=c.final_message_id AND m.thread_id=c.thread_id AND m.role='assistant')`
	}
	var legacy []int
	var err error
	g.Candidates, err = collect(q, func(s scanner) (model.ComparisonCandidate, error) {
		var c model.ComparisonCandidate
		var raw string
		err := s.Scan(&c.ID, &c.ThreadID, &c.SlotIndex, &c.BlindLabel, &c.Driver, &c.Model, &c.Effort, &c.BridgeID, &c.Status, &c.FinishedAt, &c.CreatedAt, &c.FinalMessageID, &raw, &c.RawOutput)
		if err == nil {
			var m storedComparisonMetrics
			err = json.Unmarshal([]byte(raw), &m)
			c.ComparisonMetrics = m.ComparisonMetrics
			if m.Accounting != "delta" && c.FinalMessageID != "" && (c.Driver == "agy" || c.Driver == "codex") {
				legacy = append(legacy, c.SlotIndex)
			}
		}
		return c, err
	}, `SELECT id,thread_id,slot_index,blind_label,driver,model,effort,bridge_id,status,finished_at,created_at,final_message_id,metrics_json,`+content+` FROM worker_comparison_candidates c WHERE comparison_id=? ORDER BY slot_index`, g.ID)
	if err != nil {
		return err
	}
	// Old snapshots predate turn accounting. Retained candidates can have
	// later messages, so stop at the original frozen message, even on ties.
	for i := range g.Candidates {
		c := &g.Candidates[i]
		if !slices.Contains(legacy, c.SlotIndex) {
			continue
		}
		rows, err := q.Query(threadUsageQuery+` AND m.thread_id=? AND m.rowid <=
			(SELECT rowid FROM messages WHERE thread_id=? AND id=?)`+usageOrderBy,
			c.ThreadID, c.ThreadID, c.FinalMessageID)
		if err != nil {
			return err
		}
		totals := make(map[string]usage.ThreadTotals)
		if err := scanThreadUsageRows(rows, totals, nil); err != nil {
			return err
		}
		if t, ok := totals[c.ThreadID]; ok {
			c.InputTokens, c.OutputTokens = t.InputTokens, t.OutputTokens
			c.CacheReadTokens, c.CacheCreationTokens, c.CostUSD = t.CacheReadTokens, t.CacheCreationTokens, t.ReportedCostUSD
		}
	}
	return nil
}

func getComparison(q queryer, id string, outputs bool) (*model.WorkerComparison, error) {
	g, err := one(q.QueryRow("SELECT "+comparisonColumns+" FROM worker_comparisons WHERE id=?", id), scanComparison)
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, model.ErrComparisonNotFound
	}
	return g, loadCandidates(q, g, outputs)
}

func (d *Database) GetComparison(id string, outputs bool) (*model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return getComparison(d.conn, id, outputs)
}

func (d *Database) ComparisonForThread(threadID string) (*model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var id string
	err := d.conn.QueryRow("SELECT comparison_id FROM worker_comparison_candidates WHERE thread_id=?", threadID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return getComparison(d.conn, id, false)
}

// BlindComparisonLabels reads only public aliases, without loading prompts,
// snapshots or outputs. Single-thread reads use the unique thread_id index.
func (d *Database) BlindComparisonLabels(projectID, threadID string) (map[string]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	query := `SELECT c.thread_id, c.blind_label FROM worker_comparison_candidates c
 JOIN worker_comparisons g ON g.id=c.comparison_id WHERE g.blind=1 AND g.revealed_at=''`
	var args []any
	if projectID != "" {
		query += " AND g.project_id=?"
		args = append(args, projectID)
	}
	if threadID != "" {
		query += " AND c.thread_id=?"
		args = append(args, threadID)
	}
	rows, err := d.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := make(map[string]string)
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, err
		}
		labels[id] = label
	}
	return labels, rows.Err()
}

func (d *Database) ListComparisons(projectID string, runningOnly bool) ([]model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	query := "SELECT " + comparisonColumns + " FROM worker_comparisons WHERE project_id=?"
	if runningOnly {
		query += " AND status='running'"
	}
	groups, err := collect(d.conn, scanComparison, query+" ORDER BY created_at DESC", projectID)
	if err != nil {
		return nil, err
	}
	for i := range groups {
		if err := loadCandidates(d.conn, &groups[i], false); err != nil {
			return nil, err
		}
	}
	return groups, nil
}

// Freeze the message reference and the metering at completion. Follow-up turns
// on a retained worker must not replace its entry in a comparison.
func finishCandidate(tx *sql.Tx, id, threadID, status, stamp string) error {
	var messageID, notice string
	err := tx.QueryRow(`SELECT id,runtime_notice FROM messages WHERE thread_id=? AND role='assistant'
 ORDER BY created_at DESC,rowid DESC LIMIT 1`, threadID).Scan(&messageID, &notice)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	totals := make(map[string]usage.ThreadTotals)
	if err := readThreadUsageBatch(context.Background(), tx, []string{threadID}, totals); err != nil {
		return err
	}
	t := totals[threadID]
	m := model.ComparisonMetrics{InputTokens: t.InputTokens, OutputTokens: t.OutputTokens, CacheReadTokens: t.CacheReadTokens,
		CacheCreationTokens: t.CacheCreationTokens, CostUSD: t.ReportedCostUSD, WorkedMS: t.WorkedMS}
	if err := decodeJSON(notice, &m.RuntimeNotice, nil); err != nil {
		return err
	}
	raw, err := json.Marshal(storedComparisonMetrics{ComparisonMetrics: m, Accounting: "delta"})
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE worker_comparison_candidates SET status=?,finished_at=?,final_message_id=?,metrics_json=?
 WHERE comparison_id=? AND thread_id=? AND status='running'`, status, stamp, messageID, string(raw), id, threadID)
	return err
}

// FinishComparisonCandidate commits the last completion, ready transition and
// durable outbox entry together. A blank thread ID reconciles an already terminal group.
func (d *Database) FinishComparisonCandidate(id, threadID, status string, report func(model.WorkerComparison) string) (*model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.WorkerComparison, error) {
		stamp := now()
		g, err := getComparison(tx, id, false)
		if err != nil || g.Status != "running" || g.NotifiedAt != "" {
			return nil, err
		}
		if threadID != "" {
			if !slices.ContainsFunc(g.Candidates, func(c model.ComparisonCandidate) bool { return c.ThreadID == threadID && c.Status == "running" }) {
				return nil, nil
			}
			if err := finishCandidate(tx, id, threadID, status, stamp); err != nil {
				return nil, err
			}
			if err := loadCandidates(tx, g, false); err != nil {
				return nil, err
			}
		}
		g.UpdatedAt = stamp
		if len(g.Candidates) == 0 {
			// All candidate threads were deleted. There is nothing to review.
			g.Status = "cancelled"
		} else if slices.ContainsFunc(g.Candidates, func(c model.ComparisonCandidate) bool { return c.Status == "running" }) {
			if threadID == "" {
				return nil, nil
			}
		} else {
			g.Status, g.NotifiedAt = "ready", stamp
			payload, err := json.Marshal(model.WorkerUpdatePayload{Origin: g.Snapshot.Origin.Inherit(), Cause: g.Snapshot.Cause, Body: report(*g), WorkerTitle: g.Title})
			if err != nil {
				return nil, err
			}
			// Address the original parent directly, even if a worker changes owner.
			_, err = tx.Exec(`INSERT INTO pending_coordinator_updates
    (id,project_id,worker_thread_id,payload_json,created_at,target_thread_id) VALUES (?,?,?,?,?,?)`,
				"update_"+id, g.ProjectID, id, string(payload), stamp, g.ParentThreadID)
			if err != nil {
				return nil, err
			}
		}
		_, err = tx.Exec(`UPDATE worker_comparisons SET status=?,notified_at=?,updated_at=? WHERE id=?`, g.Status, g.NotifiedAt, stamp, id)
		return g, err
	})
}

func (d *Database) RevealComparison(id string) (*model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	stamp := now()
	if _, err := d.conn.Exec("UPDATE worker_comparisons SET revealed_at=?,updated_at=? WHERE id=? AND revealed_at=''", stamp, stamp, id); err != nil {
		return nil, err
	}
	return getComparison(d.conn, id, false)
}

func (d *Database) CancelComparison(id string) (*model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.WorkerComparison, error) {
		stamp := now()
		changed, err := affected(tx.Exec("UPDATE worker_comparisons SET status='cancelled',updated_at=? WHERE id=? AND status='running'", stamp, id))
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, model.ErrComparisonState
		}
		// A Bridge that was waiting for capacity can reconnect after cancellation.
		// Remove only its initial unclaimed assignment, never a user follow-up.
		_, err = tx.Exec(`DELETE FROM queued_turns WHERE id IN (
   SELECT (SELECT q.id FROM queued_turns q WHERE q.thread_id=c.thread_id AND q.sender_role='coordinator' AND q.content=g.prompt AND q.request_id='' ORDER BY q.rowid LIMIT 1)
   FROM worker_comparison_candidates c JOIN worker_comparisons g ON g.id=c.comparison_id
   WHERE c.comparison_id=? AND c.status='running' AND c.bridge_id!='' AND NOT EXISTS(SELECT 1 FROM messages m WHERE m.thread_id=c.thread_id)
  )`, id)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(`UPDATE worker_comparison_candidates SET status='cancelled',finished_at=? WHERE comparison_id=? AND status='running'`, stamp, id)
		if err != nil {
			return nil, err
		}
		return getComparison(tx, id, false)
	})
}

func (d *Database) ResolveComparison(id, winner, summary string, resolveThreads bool) (*model.WorkerComparison, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.WorkerComparison, error) {
		g, err := getComparison(tx, id, false)
		if err != nil {
			return nil, err
		}
		if g.Status != "ready" {
			return nil, model.ErrComparisonState
		}
		label := "none"
		if winner != "none" {
			i := slices.IndexFunc(g.Candidates, func(c model.ComparisonCandidate) bool { return c.ID == winner })
			if i < 0 {
				return nil, model.ErrComparisonWinner
			}
			label = g.Candidates[i].BlindLabel
		}
		if resolveThreads {
			for _, c := range g.Candidates {
				t, err := getThread(tx, c.ThreadID)
				if err != nil {
					return nil, err
				}
				if t == nil || t.PendingRequest != nil || t.Status == "running" {
					return nil, model.ErrComparisonState
				}
				var last string
				if err := tx.QueryRow(`SELECT COALESCE((SELECT id FROM messages WHERE thread_id=? ORDER BY created_at DESC,rowid DESC LIMIT 1),'')`, c.ThreadID).Scan(&last); err != nil {
					return nil, err
				}
				status, unread := "resolved", 0
				if _, err := updateThread(tx, c.ThreadID, model.ThreadPatch{Status: &status, UnreadCount: &unread, LastReadMessageID: &last}); err != nil {
					return nil, err
				}
			}
		}
		stamp := now()
		_, err = tx.Exec(`UPDATE worker_comparisons SET status='resolved',winner_candidate_id=?,winner_label=?,resolution_summary=?,updated_at=?,resolved_at=? WHERE id=?`, winner, label, summary, stamp, stamp, id)
		if err != nil {
			return nil, err
		}
		return getComparison(tx, id, false)
	})
}
