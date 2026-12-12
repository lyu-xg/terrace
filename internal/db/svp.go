package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/usage"
)

type briefingProject struct {
	Name         string              `json:"name"`
	LastActivity string              `json:"last_activity"`
	Threads      []map[string]string `json:"threads"`
	Usage        usage.Totals        `json:"usage"`
}

// SVPSnapshot reads bounded report excerpts. Pending and active work is never
// displaced by the recent history limit.
func (d *Database) SVPSnapshot(ctx context.Context, caller, project, thread string, hours int) (any, error) {
	t, err := d.GetThread(caller)
	if err != nil {
		return nil, err
	}
	if !t.IsSVP() {
		return nil, errors.New("SVP required")
	}
	if hours < 1 || hours > 744 {
		return nil, errors.New("hours must be between 1 and 744")
	}
	now := time.Now().UTC()
	ledger, err := d.UsageLedger(ctx, now.Add(-time.Duration(hours)*time.Hour), now)
	if err != nil {
		return nil, err
	}
	projects := map[string]*briefingProject{}
	rows, err := d.roConn.QueryContext(ctx, `WITH ranked AS (
 SELECT p.id,p.name,t.id AS tid,t.title,t.role,t.status,t.updated_at,
 t.last_summary,r.owner,r.kind,substr(r.question,1,500) AS ask,
 row_number() OVER(PARTITION BY p.id ORDER BY t.updated_at DESC) AS recent
 FROM projects p JOIN threads t ON t.project_id=p.id
 LEFT JOIN thread_requests r ON r.thread_id=t.id AND r.status='pending'
 WHERE (?='' OR p.id=?) AND (?='' OR t.id=?))
 SELECT id,name,tid,title,role,status,updated_at,
 coalesce((SELECT substr(m.content,1,600) FROM messages m
   WHERE m.thread_id=ranked.tid AND m.role='assistant' AND m.status='done'
   ORDER BY m.created_at DESC,m.rowid DESC LIMIT 1),substr(last_summary,1,600)),
 coalesce(owner,''),coalesce(kind,''),coalesce(ask,'')
 FROM ranked WHERE recent<=3 OR owner IS NOT NULL OR status NOT IN ('idle','resolved','done') OR ?<>''
 ORDER BY updated_at DESC`, project, project, thread, thread, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, tid, title, role, status, at, report, owner, kind, ask string
		if err := rows.Scan(&id, &name, &tid, &title, &role, &status, &at, &report, &owner, &kind, &ask); err != nil {
			return nil, err
		}
		p := projects[id]
		if p == nil {
			p = &briefingProject{Name: name, LastActivity: at}
			projects[id] = p
		}
		item := map[string]string{"id": tid, "title": title, "role": role, "status": status, "updated_at": at, "report": report}
		if owner != "" {
			item["owner"], item["kind"], item["ask"] = owner, kind, ask
		}
		p.Threads = append(p.Threads, item)
	}
	for _, u := range ledger.ByProject {
		if p := projects[u.ProjectID]; p != nil {
			p.Usage = u.Totals
		}
	}
	return map[string]any{"hours": hours, "projects": projects}, rows.Err()
}

const svpVersion = 38

// Widen only the storage ceiling. reservePeerLeg still enforces the ordinary
// limits unless the root is a persisted direct user message to the SVP.
func migrateSVP(tx *sql.Tx) error {
	_, err := tx.Exec(`
 ALTER TABLE peer_root_budgets RENAME TO previous_root_budgets;
 CREATE TABLE peer_root_budgets(root_id TEXT PRIMARY KEY, used INTEGER NOT NULL CHECK(used BETWEEN 1 AND 64));
 INSERT INTO peer_root_budgets SELECT root_id,used FROM previous_root_budgets;
 DROP TABLE previous_root_budgets;
 ALTER TABLE peer_sender_budgets RENAME TO previous_sender_budgets;
 CREATE TABLE peer_sender_budgets(root_id TEXT NOT NULL,sender TEXT NOT NULL,used INTEGER NOT NULL CHECK(used BETWEEN 1 AND 32),PRIMARY KEY(root_id,sender));
 INSERT INTO peer_sender_budgets SELECT root_id,sender,used FROM previous_sender_budgets;
 DROP TABLE previous_sender_budgets;`)
	return err
}
