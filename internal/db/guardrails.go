package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// Guard incidents live on the original assistant, independent of later quota
// or workspace notices. One project trip may interrupt several assistants.
func (d *Database) GuardIncidents() ([]model.GuardIncident, error) {
	return collect(d.roConn, func(s scanner) (model.GuardIncident, error) {
		var i model.GuardIncident
		var raw string
		if err := s.Scan(&i.ProjectID, &i.ThreadID, &i.MessageID, &raw); err != nil {
			return i, err
		}
		err := json.Unmarshal([]byte(raw), &i.GuardTrip)
		return i, err
	}, `SELECT t.project_id,m.thread_id,m.id,json_extract(m.runtime_notice,'$.guardrail')
 FROM messages m JOIN threads t ON t.id=m.thread_id AND t.role!='chat'
 WHERE t.id NOT GLOB 'thr_heartbeat_*' AND m.role='assistant' AND m.runtime_notice LIKE '%"guardrail"%'
 AND CASE WHEN json_valid(m.runtime_notice) THEN json_type(m.runtime_notice,'$.guardrail')='object' END
 ORDER BY m.rowid DESC`)
}

// Acknowledge the exact incident the operator inspected, including all
// affected project members. Never clear a later trip.
func (d *Database) AcknowledgeGuard(incident string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if incident == "" {
		return errors.New("missing guardrail incident")
	}
	_, err := d.conn.Exec(`UPDATE messages SET runtime_notice=json_set(runtime_notice,'$.guardrail.acknowledged',json('true'))
 WHERE role='assistant' AND runtime_notice LIKE '%"guardrail"%'
 AND CASE WHEN json_valid(runtime_notice) THEN json_extract(runtime_notice,'$.guardrail.incident')=? END`, incident)
	return err // Deletion or an earlier acknowledgement is already settled.
}

// When final telemetry arrives at completion, retain the successful status,
// content and any existing runtime notice.
func (d *Database) MarkBudgetTrip(project, thread string, trip model.GuardTrip) (model.GuardIncident, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.GuardIncident, error) {
		i := model.GuardIncident{GuardTrip: trip, ProjectID: project, ThreadID: thread}
		raw, err := json.Marshal(trip)
		if err != nil {
			return i, err
		}
		err = tx.QueryRow(`UPDATE messages SET runtime_notice=json_set(
   CASE WHEN NOT json_valid(runtime_notice) THEN '{"reason":"guardrail"}'
        WHEN json_type(runtime_notice)<>'object' THEN '{"reason":"guardrail"}'
        WHEN json_type(runtime_notice,'$.reason')='text' AND trim(json_extract(runtime_notice,'$.reason'))<>''
        THEN runtime_notice ELSE json_set(runtime_notice,'$.reason','guardrail') END,
   '$.guardrail',json(?))
   WHERE rowid=(SELECT m.rowid FROM messages m JOIN threads t ON t.id=m.thread_id AND t.role!='chat'
   WHERE t.project_id=? AND (?='' OR m.thread_id=?) AND m.role='assistant'
   AND t.id NOT GLOB 'thr_heartbeat_*' AND m.status<>'streaming'
   ORDER BY m.rowid DESC LIMIT 1)
   AND CASE WHEN json_valid(runtime_notice) THEN NOT (
     json_type(runtime_notice,'$.guardrail') IS 'object'
     AND NOT coalesce(json_extract(runtime_notice,'$.guardrail.acknowledged'),0)
   ) ELSE 1 END RETURNING thread_id,id`, string(raw), project, thread, thread).Scan(&i.ThreadID, &i.MessageID)
		return i, err
	})
}

// Claim only while the source is still open. A project incident can have
// multiple source rows but only one owner notification.
func (d *Database) ClaimGuardAlert(subject string, i model.GuardIncident, at time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	stamp := at.UTC().Format(timestampLayout)
	return affected(d.conn.Exec(`INSERT INTO notifications
 (id,subject,dedupe_key,kind,project_id,thread_id,title,body,state,created_at,resolved_at)
 SELECT ?,?,?,'guardrail',t.project_id,t.id,'','','resolved',?,?
 FROM messages m JOIN threads t ON m.thread_id=t.id AND t.role!='chat'
 WHERE m.id=? AND t.project_id=? AND t.id=? AND t.id NOT GLOB 'thr_heartbeat_*' AND t.status!='resolved'
 AND json_extract(m.runtime_notice,'$.guardrail.incident')=?
 AND NOT coalesce(json_extract(m.runtime_notice,'$.guardrail.acknowledged'),0)
 ON CONFLICT(subject,dedupe_key) DO NOTHING`, newID("ntf"), subject, "guardrail:"+i.Incident, stamp, stamp, i.MessageID, i.ProjectID, i.ThreadID, i.Incident))
}
