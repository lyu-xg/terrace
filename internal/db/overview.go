package db

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

func scanOverviewNeedsYou(s scanner) (model.OverviewNeedsYouItem, error) {
	var item model.OverviewNeedsYouItem
	err := s.Scan(
		&item.ProjectID, &item.ProjectName, &item.ProjectThemeColor,
		&item.ThreadID, &item.ThreadTitle, &item.ThreadRole, &item.ThreadIsDefault,
		&item.RequestID, &item.Kind, &item.Action, &item.Question, &item.SourceMessageID, &item.CreatedAt,
	)
	return item, err
}

func scanOverviewRunning(s scanner) (model.OverviewRunningItem, error) {
	var item model.OverviewRunningItem
	var planJSON string
	err := s.Scan(
		&item.ProjectID, &item.ProjectName, &item.ProjectThemeColor,
		&item.ThreadID, &item.ThreadTitle, &item.ThreadRole, &item.ThreadIsDefault,
		&item.Driver, &item.Model, &planJSON, &item.UpdatedAt,
	)
	if err != nil {
		return item, err
	}
	var plan *model.ThreadPlan
	if err := decodeJSON(planJSON, &plan, nil); err != nil {
		return item, err
	}
	item.PlanProgress = summarizeTaskPlanProgress(plan)
	return item, nil
}

func scanOverviewRecentDone(s scanner) (model.OverviewRecentDoneItem, error) {
	var item model.OverviewRecentDoneItem
	err := s.Scan(
		&item.ProjectID, &item.ProjectName, &item.ProjectThemeColor,
		&item.ThreadID, &item.ThreadTitle, &item.Status, &item.LastSummary, &item.UpdatedAt,
	)
	return item, err
}

func summarizeTaskPlanProgress(plan *model.ThreadPlan) *model.TaskPlanProgress {
	if plan == nil || len(plan.Steps) == 0 {
		return nil
	}
	progress := &model.TaskPlanProgress{Total: len(plan.Steps)}
	for _, step := range plan.Steps {
		switch step.Status {
		case "done":
			progress.Done++
		case "in_progress":
			if progress.CurrentStep == "" {
				progress.CurrentStep = step.Title
			}
		}
	}
	return progress
}

// TasksOverview aggregates open user-owned requests, currently running threads,
// and recently completed/errored/interrupted worker threads across all projects.
func (d *Database) TasksOverview(recentDoneLimit int, extraRunningIDs []string) (model.TasksOverview, error) {
	if recentDoneLimit < 0 {
		recentDoneLimit = 0
	}
	overview := model.TasksOverview{
		NeedsYou:   []model.OverviewNeedsYouItem{},
		Running:    []model.OverviewRunningItem{},
		RecentDone: []model.OverviewRecentDoneItem{},
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	needsYou, err := collect(d.conn, scanOverviewNeedsYou, `
		SELECT
			p.id, p.name, p.theme_color,
			t.id, t.title, t.role, t.is_default,
			r.id, r.kind, r.action, r.question, r.source_message_id, r.created_at
		FROM thread_requests AS r
		JOIN threads AS t ON t.id = r.thread_id
		JOIN projects AS p ON p.id = t.project_id AND p.kind='workspace'
		LEFT JOIN approvals AS a ON a.request_id = r.id
		WHERE r.owner = 'user'
			AND r.status = 'pending'
			AND t.status <> 'resolved'
			AND COALESCE(a.decision, '') = ''
		ORDER BY
			CASE WHEN r.kind = 'authorization' THEN 0 ELSE 1 END ASC,
			CASE a.risk WHEN 'high' THEN 0 WHEN 'medium' THEN 1 WHEN 'low' THEN 2 ELSE 3 END ASC,
			r.created_at DESC,
			p.sort_order ASC,
			r.rowid DESC`)
	if err != nil {
		return overview, err
	}
	for i := range needsYou {
		if needsYou[i].Kind == "authorization" {
			approval, err := getApproval(d.conn, needsYou[i].ThreadID, needsYou[i].RequestID)
			if err != nil {
				return overview, err
			}
			needsYou[i].Approval = approval
		}
	}
	guards, err := collect(d.conn, scanOverviewNeedsYou, `SELECT p.id,p.name,p.theme_color,t.id,t.title,t.role,t.is_default,
 json_extract(m.runtime_notice,'$.guardrail.incident'),'guardrail',json_extract(m.runtime_notice,'$.guardrail.kind'),
 '',m.id,json_extract(m.runtime_notice,'$.guardrail.at')
 FROM messages m JOIN threads t ON t.id=m.thread_id JOIN projects p ON p.id=t.project_id AND p.kind='workspace'
 WHERE t.id NOT GLOB 'thr_heartbeat_*' AND m.role='assistant' AND m.runtime_notice LIKE '%"guardrail"%'
 AND CASE WHEN json_valid(m.runtime_notice) THEN json_type(m.runtime_notice,'$.guardrail')='object'
 AND NOT coalesce(json_extract(m.runtime_notice,'$.guardrail.acknowledged'),0) END
 ORDER BY m.rowid DESC`)
	if err != nil {
		return overview, err
	}
	seen := map[string]bool{}
	for _, item := range guards {
		if !seen[item.RequestID] {
			needsYou = append(needsYou, item)
			seen[item.RequestID] = true
		}
	}
	if len(needsYou) > 0 {
		overview.NeedsYou = needsYou
	}

	cleanRunningIDs := make([]string, 0, len(extraRunningIDs))
	for _, id := range extraRunningIDs {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(cleanRunningIDs, id) {
			cleanRunningIDs = append(cleanRunningIDs, id)
		}
	}
	runningWhere := "t.status = 'running'"
	runningArgs := make([]any, 0, len(cleanRunningIDs))
	if len(cleanRunningIDs) > 0 {
		placeholders := strings.Repeat("?,", len(cleanRunningIDs))
		placeholders = placeholders[:len(placeholders)-1]
		runningWhere = "(t.status = 'running' OR t.id IN (" + placeholders + "))"
		for _, id := range cleanRunningIDs {
			runningArgs = append(runningArgs, id)
		}
	}
	running, err := collect(d.conn, scanOverviewRunning, `
		SELECT
			p.id, p.name, p.theme_color,
			t.id, t.title, t.role, t.is_default,
			t.driver, t.model, t.plan_json, t.updated_at
		FROM threads AS t
		JOIN projects AS p ON p.id = t.project_id AND p.kind='workspace'
		WHERE t.id NOT GLOB 'thr_heartbeat_*' AND t.status <> 'resolved'
			AND t.status <> 'waiting_user'
			AND NOT EXISTS (
				SELECT 1 FROM thread_requests AS r
				WHERE r.thread_id = t.id AND r.owner = 'user' AND r.status = 'pending'
			)
			AND `+runningWhere+`
		ORDER BY t.updated_at DESC, p.sort_order ASC, t.rowid DESC`, runningArgs...)
	if err != nil {
		return overview, err
	}
	if len(running) > 0 {
		overview.Running = running
	}

	if recentDoneLimit > 0 {
		excludeClause := ""
		recentArgs := make([]any, 0, len(running)+1)
		if len(running) > 0 {
			placeholders := strings.Repeat("?,", len(running))
			placeholders = placeholders[:len(placeholders)-1]
			excludeClause = " AND t.id NOT IN (" + placeholders + ")"
			for _, item := range running {
				recentArgs = append(recentArgs, item.ThreadID)
			}
		}
		recentArgs = append(recentArgs, recentDoneLimit)
		recentDone, err := collect(d.conn, scanOverviewRecentDone, `
			SELECT
				p.id, p.name, p.theme_color,
				t.id, t.title,
				CASE
					WHEN t.status IN ('done', 'error', 'interrupted') THEN t.status
					ELSE 'interrupted'
				END AS effective_status,
				t.last_summary, t.updated_at
			FROM threads AS t
			JOIN projects AS p ON p.id = t.project_id AND p.kind='workspace'
			WHERE t.id NOT GLOB 'thr_heartbeat_*' AND t.role = 'worker'
				AND t.status <> 'resolved'
				AND NOT EXISTS (
					SELECT 1 FROM thread_requests AS r
					WHERE r.thread_id = t.id AND r.owner = 'user' AND r.status = 'pending'
				)`+excludeClause+`
				AND (
					t.status IN ('done', 'error', 'interrupted')
					OR (t.status = 'idle' AND (`+idleTurnStatus+`) = 'interrupted')
				)
			ORDER BY t.updated_at DESC, p.sort_order ASC, t.rowid DESC
			LIMIT ?`, recentArgs...)
		if err != nil {
			return overview, err
		}
		if len(recentDone) > 0 {
			overview.RecentDone = recentDone
		}
	}

	// The latest snapshot survives history pruning. A partial resolution
	// also changes its fingerprint without creating another delta.
	overview.Heartbeats, err = collect(d.conn, func(row scanner) (item model.HeartbeatUpdate, err error) {
		var raw string
		err = row.Scan(&item.Project, &item.Name, &item.Summary, &item.At, &raw)
		if err == nil && item.Summary == "" {
			var evidence []model.HeartbeatEvidence
			if err = json.Unmarshal([]byte(raw), &evidence); err == nil {
				item.Summary = model.HeartbeatSummary(evidence)
			}
		}
		return
	}, `SELECT p.name,s.name,coalesce(r.summary,''),coalesce(r.finished_at,s.updated_at),s.last_snapshot
		FROM project_schedules s JOIN projects p ON p.id=s.project_id AND p.kind='workspace'
		LEFT JOIN project_schedule_runs r ON r.rowid=(
			SELECT max(rowid) FROM project_schedule_runs
			WHERE schedule_id=s.id AND summary<>'' AND fingerprint=s.last_fingerprint)
		WHERE s.enabled=1 AND s.last_snapshot<>'[]' ORDER BY 4 DESC LIMIT 10`)
	if err != nil {
		return overview, err
	}
	overview.Counts = model.TasksOverviewCounts{
		NeedsYou:   len(overview.NeedsYou),
		Running:    len(overview.Running),
		RecentDone: len(overview.RecentDone),
	}
	return overview, nil
}
