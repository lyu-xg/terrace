package db

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const coordinatorFocusVersion = 36

func validateCharter(role, text string) (string, error) {
	if role != "coordinator" {
		return "", fmt.Errorf("%w: only Coordinators have charters", model.ErrInvalidCharter)
	}
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > model.MaxCharterLength || strings.IndexFunc(text, unicode.IsControl) >= 0 || strings.ContainsAny(text, "\u2028\u2029") {
		return "", model.ErrInvalidCharter
	}
	return text, nil
}

// Return the first nonblank candidate as a bounded, single-line directory field.
func directoryLine(limit int, candidates ...string) string {
	for _, text := range candidates {
		line := strings.Join(strings.Fields(text), " ")
		if line != "" {
			return directoryPrefix(line, limit)
		}
	}
	return ""
}

func directoryPrefix(text string, limit int) string {
	for i := range text {
		if limit == 0 {
			return text[:i]
		}
		limit--
	}
	return text
}

// Only read timestamps from the latest settled assistant message. Reads, settings
// edits and streaming turns also update threads.updated_at.
const focusJoins = `
    LEFT JOIN channel_bindings b ON b.id=coalesce(
        (SELECT id FROM channel_bindings WHERE thread_id=t.id AND disabled_at=''),
        (SELECT k.binding_id FROM channel_keys k JOIN channel_bindings active ON active.id=k.binding_id
         WHERE k.thread_id=t.id AND active.disabled_at='' LIMIT 1))
    LEFT JOIN messages finished ON finished.rowid=(
        SELECT m.rowid FROM messages m WHERE m.thread_id=t.id AND m.role='assistant'
        AND (m.status='done' OR (m.status='error' AND m.author_label!=''))
        AND NOT EXISTS(SELECT 1 FROM thread_requests r JOIN approvals a ON a.request_id=r.id
            WHERE r.thread_id=m.thread_id AND r.source_message_id=m.id AND a.decision_source IN ('','direct'))
        ORDER BY m.created_at DESC,m.rowid DESC LIMIT 1)`

// Pre-upgrade last_summary could be an approval question instead of a turn
// summary. Limit this check to old approvals so new ones cannot hide a valid
// existing summary. Recovered legacy rows may have no recorded duration.
const currentSummary = `CASE WHEN finished.id IS NOT NULL AND NOT EXISTS(
    SELECT 1 FROM thread_requests r JOIN approvals a ON a.request_id=r.id
    JOIN schema_migrations migration ON migration.version=?
    WHERE r.thread_id=t.id AND r.question=t.last_summary AND a.decision_source IN ('','direct')
    AND r.created_at<migration.applied_at AND (finished.worked_ms=0 OR r.created_at>=finished.created_at)
    ) THEN t.last_summary ELSE '' END`

func listCoordinatorFocus(q queryer, project string, includeResolved bool) ([]model.DirectoryCoordinator, error) {
	return collect(q, func(s scanner) (model.DirectoryCoordinator, error) {
		var c model.DirectoryCoordinator
		var charter, channel, description, current, titles string
		err := s.Scan(append(identityFields(&c.CoordinatorEntry), &charter, &channel, &description, &current, &c.LastActiveAt, &c.Workers.Count, &titles)...)
		if err != nil {
			return c, err
		}
		c.Address = c.ProjectID + "/" + c.Handle
		c.Charter = directoryLine(model.MaxCharterLength, charter, channel, description, c.Title)
		c.Current = directoryPrefix(current, 200)
		err = decodeJSON(titles, &c.Workers.Titles, []string{})
		return c, err
	}, `WITH owned_workers AS (
        SELECT coalesce(owner.id,desk.id) AS owner_id,w.id,w.title,w.updated_at
        FROM threads w JOIN threads desk ON desk.project_id=w.project_id AND desk.is_default=1
        LEFT JOIN threads owner ON owner.id=w.parent_thread_id AND owner.project_id=w.project_id AND owner.role='coordinator'
        WHERE w.project_id=? AND w.role='worker' AND w.status!='resolved'
    ), ranked_workers AS (
        SELECT owner_id,title,row_number() OVER (PARTITION BY owner_id ORDER BY updated_at DESC,id) AS rank,
            count(*) OVER (PARTITION BY owner_id) AS total FROM owned_workers
    ), workers AS (
        SELECT owner_id,max(total) AS count,json_group_array(substr(title,1,200) ORDER BY rank) AS titles
        FROM ranked_workers WHERE rank<=3 GROUP BY owner_id
    )
    SELECT `+directoryIdentity+`,b.id IS NOT NULL,t.status,t.charter,coalesce(b.conversation_title,''),p.description,`+currentSummary+`,
        CASE WHEN finished.worked_ms>0 THEN strftime('%Y-%m-%dT%H:%M:%fZ',finished.created_at,printf('%+.3f seconds',finished.worked_ms/1000.0)) END,
        coalesce(workers.count,0),coalesce(workers.titles,'[]')
    FROM threads t JOIN projects p ON p.id=t.project_id
    JOIN coordinator_handles h ON h.thread_id=t.id AND h.retired_at IS NULL `+focusJoins+`
    LEFT JOIN workers ON workers.owner_id=t.id
    WHERE p.kind='workspace' AND t.project_id=? AND t.role='coordinator' AND (? OR t.status!='resolved') ORDER BY t.is_default DESC,h.handle_key,t.id`, project, coordinatorFocusVersion, project, includeResolved)
}

func (d *Database) ListPeerProjects(excludeProject string) ([]model.PeerProject, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.roConn, func(s scanner) (model.PeerProject, error) {
		var p model.PeerProject
		var charter, channel, current, title string
		err := s.Scan(&p.ID, &p.Name, &p.Description, &charter, &channel, &current, &title)
		if strings.TrimSpace(p.Description) == "" {
			// A finished summary is more informative than the generic default thread title.
			p.Description = directoryLine(200, charter, channel, current, title)
		} else {
			p.Description = directoryPrefix(p.Description, 240)
		}
		return p, err
	}, `SELECT p.id,p.name,p.description,t.charter,coalesce(b.conversation_title,''),`+currentSummary+`,`+directoryTitle+`
        FROM projects p JOIN threads t ON t.project_id=p.id AND t.is_default=1
        JOIN coordinator_handles h ON h.thread_id=t.id AND h.retired_at IS NULL `+focusJoins+`
        WHERE p.kind='workspace' AND t.role='coordinator' AND p.id!=? ORDER BY p.sort_order,p.created_at,p.id`, coordinatorFocusVersion, excludeProject)
}
