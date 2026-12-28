package db

import (
	"context"
	"database/sql"
	"encoding/json"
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

// Limit the actual JSON, accounting for escaping and multibyte text. Leave
// headroom below the roughly 25K-token tool response ceiling.
const briefingBytes = 24 * 1024
const briefingHint = "Use svp_detail with project_id or thread_id for a narrower report."

type briefingSnapshot struct {
	Hours     int                         `json:"hours"`
	Projects  map[string]*briefingProject `json:"projects"`
	Truncated bool                        `json:"truncated"`
	Hint      string                      `json:"hint,omitempty"`
}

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

	totals := make(map[string]usage.Totals)
	for _, u := range ledger.ByProject {
		totals[u.ProjectID] = u.Totals
	}
	recent := 3
	if project != "" {
		recent = 12
	}
	// Rank decisions and live work before history across all projects. Old
	// running markers without recent activity remain available by thread ID.
	rows, err := d.roConn.QueryContext(ctx, `WITH ranked AS (
 SELECT p.id,substr(p.name,1,120) AS name,t.id AS tid,substr(t.title,1,160) AS title,t.role,t.status,t.updated_at,
 t.last_summary,r.owner,r.kind,substr(r.question,1,500) AS ask,
 row_number() OVER(PARTITION BY p.id ORDER BY t.updated_at DESC,t.id) AS recent,
 max(t.updated_at) OVER(PARTITION BY p.id) AS last_activity,
 CASE WHEN r.owner='user' THEN 0 WHEN r.owner IS NOT NULL THEN 1
 WHEN t.status IN ('running','queued','blocked','waiting_user') AND t.updated_at>=? THEN 2
 ELSE 3 END AS priority
 FROM projects p JOIN threads t ON t.project_id=p.id
 LEFT JOIN thread_requests r ON r.thread_id=t.id AND r.status='pending'
 WHERE p.kind='workspace' AND (?='' OR p.id=?) AND (?='' OR t.id=?))
 SELECT id,name,tid,title,role,status,updated_at,last_activity,
 coalesce((SELECT substr(m.content,1,600) FROM messages m
   WHERE m.thread_id=ranked.tid AND m.role='assistant' AND m.status='done'
   ORDER BY m.created_at DESC,m.rowid DESC LIMIT 1),substr(last_summary,1,600)),
 coalesce(owner,''),coalesce(kind,''),coalesce(ask,''),
 EXISTS(SELECT 1 FROM ranked WHERE recent>? AND priority=3)
 FROM ranked WHERE recent<=? OR priority<3
 ORDER BY priority,updated_at DESC,tid`, now.Add(-24*time.Hour).Format(time.RFC3339Nano), project, project, thread, thread, recent, recent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := briefingSnapshot{Hours: hours, Projects: map[string]*briefingProject{}, Hint: briefingHint}
	// Reserve the envelope and hint up front. Marshal each row only once.
	envelope, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	remaining := briefingBytes - len(envelope) - 1
	for rows.Next() {
		var id, name, tid, title, role, status, at, last, report, owner, kind, ask string
		var omitted bool
		if err := rows.Scan(&id, &name, &tid, &title, &role, &status, &at, &last, &report, &owner, &kind, &ask, &omitted); err != nil {
			return nil, err
		}
		out.Truncated = out.Truncated || omitted
		item := map[string]string{"id": tid, "title": title, "role": role, "status": status, "updated_at": at, "report": report}
		if owner != "" {
			item["owner"], item["kind"], item["ask"] = owner, kind, ask
		}
		p := out.Projects[id]
		var encoded []byte
		if p == nil {
			p = &briefingProject{Name: name, LastActivity: last, Usage: totals[id], Threads: []map[string]string{item}}
			encoded, err = json.Marshal(map[string]*briefingProject{id: p})
		} else {
			encoded, err = json.Marshal(item)
		}
		if err != nil {
			return nil, err
		}
		if len(encoded)+1 > remaining {
			out.Truncated = true
			break
		}
		remaining -= len(encoded) + 1
		if out.Projects[id] == nil {
			out.Projects[id] = p
		} else {
			p.Threads = append(p.Threads, item)
		}
	}
	if !out.Truncated {
		out.Hint = ""
	}
	return out, rows.Err()
}

const svpVersion = 40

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
