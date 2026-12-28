package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const projectSchedulesVersion = 54

var _ model.ScheduleStore = (*Database)(nil)

func migrateProjectSchedules(tx *sql.Tx) error {
	_, err := tx.Exec(`
 CREATE TABLE project_schedules(
 id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 name TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0,1)),
 trigger_kind TEXT NOT NULL, interval_seconds INTEGER, event_kind TEXT, config_json TEXT NOT NULL,
 revision INTEGER NOT NULL DEFAULT 1, next_due_at TEXT, pending INTEGER NOT NULL DEFAULT 0,
 last_fingerprint TEXT NOT NULL DEFAULT '', last_observed_key TEXT NOT NULL DEFAULT '',
 last_snapshot TEXT NOT NULL DEFAULT '[]', last_status TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 CHECK((trigger_kind='interval' AND typeof(interval_seconds)='integer' AND interval_seconds BETWEEN 300 AND 604800 AND event_kind IS NULL)
 OR (trigger_kind='event' AND interval_seconds IS NULL AND event_kind IS NOT NULL AND
 event_kind IN ('task.blocked','task.ready_to_land','check.failed','guardrail.tripped','request.opened'))));
 CREATE TABLE project_schedule_runs(
 id TEXT PRIMARY KEY,schedule_id TEXT NOT NULL REFERENCES project_schedules(id) ON DELETE CASCADE,
 schedule_revision INTEGER NOT NULL, occurrence_key TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('claimed','running','quiet','delta','blocked','failed','cancelled','skipped')),
 cause_json TEXT NOT NULL,thread_id TEXT REFERENCES threads(id) ON DELETE SET NULL,message_id TEXT,
 fingerprint TEXT NOT NULL DEFAULT '',snapshot TEXT NOT NULL DEFAULT '[]',delta INTEGER NOT NULL DEFAULT 0,
 summary TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT '',push_pending INTEGER NOT NULL DEFAULT 0,
 started_at TEXT NOT NULL, finished_at TEXT, UNIQUE(schedule_id,occurrence_key));
 CREATE UNIQUE INDEX idx_schedule_active ON project_schedule_runs(schedule_id) WHERE state IN ('claimed','running');
 CREATE INDEX idx_schedule_due ON project_schedules(enabled,next_due_at);
 CREATE INDEX idx_schedule_history ON project_schedule_runs(schedule_id,started_at DESC);
 `)
	return err
}

const scheduleFields = `id,project_id,name,enabled,trigger_kind,interval_seconds,event_kind,config_json,revision,coalesce(next_due_at,''),pending,last_fingerprint,last_observed_key,last_status,last_error,last_snapshot`

func scanSchedule(row scanner) (s model.Schedule, err error) {
	var conf, prev string
	err = row.Scan(&s.ID, &s.ProjectID, &s.Name, &s.Enabled, &s.Trigger, &s.Interval, &s.Event, &conf, &s.Revision, &s.NextDue, &s.Pending, &s.Fingerprint, &s.Observed, &s.LastStatus, &s.LastError, &prev)
	var runtime model.Runtime
	if err == nil {
		err = json.Unmarshal([]byte(conf), &runtime)
	}
	if err == nil {
		err = json.Unmarshal([]byte(prev), &s.Previous)
	}
	s.Driver, s.Model = runtime.Driver, runtime.Model
	return
}

func schedule(q queryer, p, id string) (*model.Schedule, error) {
	s, err := one(q.QueryRow("SELECT "+scheduleFields+" FROM project_schedules WHERE project_id=? AND id=?", p, id), scanSchedule)
	if err == nil && s == nil {
		return nil, model.ErrScheduleMissing
	}
	return s, err
}
func (d *Database) Schedule(p, id string) (*model.Schedule, error) { return schedule(d.roConn, p, id) }
func (d *Database) Schedules(p string) ([]model.Schedule, error) {
	if p == "" {
		return collect(d.roConn, scanSchedule, "SELECT "+scheduleFields+" FROM project_schedules WHERE enabled=1 ORDER BY rowid")
	}
	return collect(d.roConn, scanSchedule, "SELECT "+scheduleFields+" FROM project_schedules WHERE project_id=? ORDER BY rowid", p)
}

func (d *Database) SaveSchedule(p, id string, revision int, c model.ScheduleConfig, at time.Time) (*model.Schedule, error) {
	if p == model.ChatProjectID {
		return nil, model.ErrScheduleMissing
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !c.Valid() {
		return nil, model.ErrScheduleInvalid
	}
	config, _ := json.Marshal(model.Runtime{Driver: c.Driver, Model: c.Model})
	stamp := at.UTC().Format(timestampLayout)
	var due any
	if c.Interval != nil && c.Enabled {
		due = at.UTC().Add(time.Duration(*c.Interval) * time.Second).Format(timestampLayout)
	}
	return transaction(d.conn, func(tx *sql.Tx) (*model.Schedule, error) {
		if id == "" {
			id = newID("sch")
			_, err := tx.Exec(`INSERT INTO project_schedules(id,project_id,name,enabled,trigger_kind,interval_seconds,event_kind,config_json,next_due_at,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, p, c.Name, c.Enabled, c.Trigger, c.Interval, c.Event, string(config), due, stamp, stamp)
			if err != nil {
				return nil, err
			}
		} else {
			old, err := schedule(tx, p, id)
			if err != nil {
				return nil, err
			}
			if old.Revision != revision {
				return nil, model.ErrScheduleConflict
			}
			_, err = tx.Exec(`UPDATE project_schedules SET name=?,enabled=?,trigger_kind=?,interval_seconds=?,event_kind=?,config_json=?,revision=revision+1,next_due_at=?,pending=0,last_observed_key='',updated_at=? WHERE id=?`, c.Name, c.Enabled, c.Trigger, c.Interval, c.Event, string(config), due, stamp, id)
			if err != nil {
				return nil, err
			}
			if _, err = tx.Exec(`UPDATE project_schedule_runs SET state='cancelled',finished_at=? WHERE schedule_id=? AND state IN ('claimed','running')`, stamp, id); err != nil {
				return nil, err
			}
		}
		return schedule(tx, p, id)
	})
}
func (d *Database) DeleteSchedule(p, id string, rev int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	ok, err := affected(d.conn.Exec("DELETE FROM project_schedules WHERE project_id=? AND id=? AND revision=?", p, id, rev))
	if err == nil && !ok {
		return model.ErrScheduleConflict
	}
	return err
}

const runFields = `id,schedule_id,schedule_revision,occurrence_key,state,started_at,coalesce(finished_at,''),summary,error,coalesce(thread_id,''),coalesce(message_id,''),cause_json,fingerprint,snapshot,delta,
 (SELECT project_id FROM project_schedules WHERE id=project_schedule_runs.schedule_id)`

func scanRun(row scanner) (r model.ScheduleRun, err error) {
	var cause, data string
	err = row.Scan(&r.ID, &r.ScheduleID, &r.Revision, &r.Key, &r.State, &r.Started, &r.Finished, &r.Summary, &r.Error, &r.ThreadID, &r.MessageID, &cause, &r.Fingerprint, &data, &r.Delta, &r.ProjectID)
	if err == nil {
		err = json.Unmarshal([]byte(data), &r.Snapshot)
	}
	if err == nil && (readCause(cause, &r.Cause) != nil || encodeCause(r.Cause) != cause) {
		r.Cause = nil
	}
	return
}
func (d *Database) ScheduleRuns(p, id string) ([]model.ScheduleRun, error) {
	return collect(d.roConn, scanRun, "SELECT "+runFields+" FROM project_schedule_runs WHERE schedule_id=? AND EXISTS(SELECT 1 FROM project_schedules WHERE id=? AND project_id=?) ORDER BY rowid DESC LIMIT 64", id, id, p)
}
func (d *Database) ActiveSchedules() ([]model.ScheduleRun, error) {
	return collect(d.roConn, scanRun, "SELECT "+runFields+" FROM project_schedule_runs WHERE state IN ('claimed','running')")
}

// Only stable identifiers and state codes cross the model boundary. Hash
// arbitrary task error text since it may contain paths or command output.
func heartbeatSnapshot(q queryer, p, kind string) ([]model.HeartbeatEvidence, error) {
	queries := []struct{ kind, sql string }{
		{"check.failed", `SELECT c.id,c.head_sha FROM thread_checks c JOIN threads t ON t.id=c.thread_id WHERE t.project_id=? AND t.status!='resolved' AND c.status='failed' AND c.rowid=(SELECT max(rowid) FROM thread_checks WHERE thread_id=t.id)`},
		{"guardrail.tripped", `SELECT DISTINCT json_extract(m.runtime_notice,'$.guardrail.incident') AS id,json_extract(m.runtime_notice,'$.guardrail.kind') FROM messages m JOIN threads t ON t.id=m.thread_id WHERE t.project_id=? AND t.id NOT GLOB 'thr_heartbeat_*' AND m.role='assistant' AND CASE WHEN json_valid(m.runtime_notice) THEN json_type(m.runtime_notice,'$.guardrail.incident')='text' AND NOT coalesce(json_extract(m.runtime_notice,'$.guardrail.acknowledged'),0) END`},
		{"request.opened", `SELECT r.id,r.status||':'||coalesce(a.decision,'') FROM thread_requests r JOIN threads t ON t.id=r.thread_id LEFT JOIN approvals a ON a.request_id=r.id WHERE r.project_id=? AND r.owner='user' AND t.status!='resolved' AND r.status='pending' AND coalesce(a.decision,'')=''`},
		{"task.blocked", `SELECT id,blocked_reason FROM project_tasks WHERE project_id=? AND state='blocked'`},
		{"task.ready_to_land", `SELECT id,head_sha FROM project_tasks WHERE project_id=? AND state='ready_to_land' AND head_sha!=''`},
	}
	out := []model.HeartbeatEvidence{}
	for _, query := range queries {
		if kind != "" && query.kind != kind {
			continue
		}
		items, err := collect(q, func(row scanner) (e model.HeartbeatEvidence, err error) {
			e.Kind = query.kind
			err = row.Scan(&e.ID, &e.State)
			if e.Kind == "task.blocked" {
				e.State = fmt.Sprintf("%x", sha256.Sum256([]byte(e.State)))[:16]
			}
			if len(e.ID) > 128 || len(e.State) > 128 {
				return e, model.ErrScheduleInvalid
			}
			return
		}, query.sql+" ORDER BY 1,2 LIMIT 32", p)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

func (d *Database) ClaimSchedule(want model.Schedule, at time.Time, manual bool) (*model.ScheduleRun, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at = at.UTC()
	stamp := at.Format(timestampLayout)
	return transaction(d.conn, func(tx *sql.Tx) (*model.ScheduleRun, error) {
		s, err := schedule(tx, want.ProjectID, want.ID)
		if err != nil {
			return nil, err
		}
		if !s.Enabled || s.Revision != want.Revision || !s.Valid() {
			return nil, model.ErrScheduleConflict
		}
		var active bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM project_schedule_runs WHERE schedule_id=? AND state IN ('claimed','running'))", s.ID).Scan(&active); err != nil {
			return nil, err
		}
		if manual && active {
			return nil, model.ErrScheduleConflict
		}
		key := fmt.Sprintf("%d:", s.Revision)
		var due any
		kind := ""
		if s.Interval != nil {
			due = s.NextDue
			if !manual {
				slot, err := time.Parse(timestampLayout, s.NextDue)
				if err != nil || slot.After(at) {
					return nil, err
				}
				step := time.Duration(*s.Interval) * time.Second
				slot = slot.Add(at.Sub(slot) / step * step)
				key += slot.Format(timestampLayout)
				due = slot.Add(step).Format(timestampLayout)
			}
		} else {
			kind = *s.Event
		}
		evidence, err := heartbeatSnapshot(tx, s.ProjectID, kind)
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(evidence)
		fp := fmt.Sprintf("%x", sha256.Sum256(raw))
		observed := s.Observed
		if kind != "" {
			if !manual && (fp == observed || observed == "" && len(evidence) == 0) {
				return nil, nil
			}
			observed = fp
			key += fp + ":" + newID("event")
		}
		if active {
			_, err = tx.Exec("UPDATE project_schedules SET pending=1 WHERE id=? AND pending=0", s.ID)
			return nil, err
		}
		r := &model.ScheduleRun{ID: newID("run"), ProjectID: s.ProjectID, ScheduleID: s.ID, Revision: s.Revision, Key: key, State: "claimed", Started: stamp, Snapshot: evidence, Fingerprint: fp, Cause: model.NewRoutingCause().WithApprovalFloor(model.ApprovalFloorScheduled)}
		if manual {
			r.Key = fmt.Sprintf("%d:manual:%s", s.Revision, r.ID)
		}
		if !r.Cause.ScheduledRoot() {
			return nil, model.ErrScheduleInvalid
		}
		r.Delta = fp != s.Fingerprint && slices.ContainsFunc(evidence, func(e model.HeartbeatEvidence) bool { return !slices.Contains(s.Previous, e) })
		if r.Delta {
			// Hash canonical order, but keep new evidence first for the short
			// alert, including when the supervisor resumes after a restart.
			slices.SortStableFunc(evidence, func(a, b model.HeartbeatEvidence) int {
				oldA, oldB := slices.Contains(s.Previous, a), slices.Contains(s.Previous, b)
				switch {
				case oldA == oldB:
					return 0
				case oldA:
					return 1
				default:
					return -1
				}
			})
			raw, _ = json.Marshal(evidence)
		}
		_, err = tx.Exec(`INSERT INTO project_schedule_runs(id,schedule_id,schedule_revision,occurrence_key,state,cause_json,fingerprint,snapshot,delta,started_at)
 VALUES(?,?,?,?,'claimed',?,?,?,?,?)`, r.ID, s.ID, s.Revision, r.Key, encodeCause(r.Cause), fp, string(raw), r.Delta, stamp)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec("UPDATE project_schedules SET next_due_at=?,pending=0,last_observed_key=? WHERE id=?", due, observed, s.ID)
		return r, err
	})
}

func (d *Database) FinishSchedule(r model.ScheduleRun, status, summary, problem string, at time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch status {
	case "quiet", "delta", "blocked", "failed", "cancelled", "skipped":
	default:
		return model.ErrScheduleInvalid
	}
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		live, err := one(tx.QueryRow("SELECT "+runFields+" FROM project_schedule_runs WHERE id=? AND state IN ('claimed','running')", r.ID), scanRun)
		if err != nil {
			return false, err
		}
		if live == nil || live.ScheduleID != r.ScheduleID || live.Revision != r.Revision {
			return false, model.ErrScheduleConflict
		}
		if !live.Cause.ScheduledRoot() || !live.Cause.SameCause(r.Cause) {
			status, summary, problem = "blocked", "", "Invalid scheduled identity"
			live.Delta = false
		}
		if status == "quiet" || status == "delta" {
			if live.Delta {
				status = "delta"
			} else {
				status, summary = "quiet", ""
			}
		}
		stamp := at.UTC().Format(timestampLayout)
		// Cancellation must not consume the evidence or create a delivery
		// claim, even if project deletion subsequently fails.
		if status == "cancelled" {
			summary, live.Delta = "", false
		}
		ok, err := affected(tx.Exec(`UPDATE project_schedules SET last_status=?1,last_error=?2,pending=0,
			updated_at=CASE WHEN ?1!='cancelled' AND last_fingerprint<>?3 THEN ?4 ELSE updated_at END,
			last_observed_key=CASE WHEN ?1='cancelled' AND trigger_kind='event' THEN last_fingerprint ELSE last_observed_key END,
			last_fingerprint=CASE WHEN ?1='cancelled' THEN last_fingerprint ELSE ?3 END,
			last_snapshot=CASE WHEN ?1='cancelled' THEN last_snapshot ELSE (SELECT snapshot FROM project_schedule_runs WHERE id=?5) END
			WHERE id=?6 AND enabled=1 AND revision=?7`, status, problem, live.Fingerprint, stamp, r.ID, r.ScheduleID, r.Revision))
		if err != nil {
			return false, err
		}
		if !ok {
			return false, model.ErrScheduleConflict
		}
		_, err = tx.Exec("UPDATE project_schedule_runs SET state=?,summary=?,error=?,finished_at=?,push_pending=? WHERE id=?", status, summary, problem, stamp, live.Delta && summary != "", r.ID)
		if err != nil {
			return false, err
		}
		_, err = tx.Exec(`DELETE FROM project_schedule_runs WHERE schedule_id=? AND finished_at IS NOT NULL AND rowid NOT IN (SELECT rowid FROM project_schedule_runs WHERE schedule_id=? ORDER BY rowid DESC LIMIT 64)`, r.ScheduleID, r.ScheduleID)
		return true, err
	})
	return err
}

// A private thread has no conversation input, queue, parent, checkout or
// resumable CLI session. One per schedule keeps normal project usage totals.
func (d *Database) AllocateHeartbeat(s model.Schedule, r model.ScheduleRun) (*model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !r.Cause.ScheduledRoot() || s.Driver == "" || !s.Valid() {
		return nil, model.ErrScheduleInvalid
	}
	return transaction(d.conn, func(tx *sql.Tx) (*model.Thread, error) {
		current, err := schedule(tx, s.ProjectID, s.ID)
		if err != nil {
			return nil, err
		}
		if !current.Enabled || current.Revision != r.Revision || current.Driver != s.Driver || current.Model != s.Model {
			return nil, model.ErrScheduleConflict
		}
		id := "thr_heartbeat_" + s.ID
		t, err := getThread(tx, id)
		if err != nil {
			return nil, err
		}
		if t == nil {
			t, err = createThread(tx, model.Thread{ID: id, ProjectID: s.ProjectID, Title: "Project heartbeat", Driver: s.Driver, Model: s.Model, PinRuntime: true, AccessMode: model.AccessReadOnly})
		} else if t.ProjectID != s.ProjectID || !t.ReadOnly() || !t.PinRuntime || t.BridgeID != "" || t.Role != "worker" || t.PendingRequest != nil {
			return nil, model.ErrScheduleInvalid
		} else {
			_, err = tx.Exec("UPDATE threads SET driver=?,model=? WHERE id=?", s.Driver, s.Model, id)
			t.Driver, t.Model = s.Driver, s.Model
		}
		if err != nil {
			return nil, err
		}
		ok, err := affected(tx.Exec(`UPDATE project_schedule_runs SET thread_id=?,state='running' WHERE id=? AND schedule_id=? AND schedule_revision=? AND cause_json=? AND state='claimed' AND delta=1`, id, r.ID, s.ID, r.Revision, encodeCause(r.Cause)))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, model.ErrScheduleConflict
		}
		return t, nil
	})
}
func (d *Database) HeartbeatThread(id string) (*model.Thread, error) {
	if !model.IsHeartbeatThread(id) {
		return nil, model.ErrScheduleInvalid
	}
	return getThread(d.roConn, id)
}
func validateHeartbeat(q queryer, thread, message string, revision int, cause *model.RoutingCause) error {
	if !model.IsHeartbeatThread(thread) || !cause.ScheduledRoot() {
		return model.ErrScheduleInvalid
	}
	var ok bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM project_schedule_runs r JOIN project_schedules s ON s.id=r.schedule_id
 JOIN threads t ON t.id=r.thread_id AND t.project_id=s.project_id
 JOIN messages m ON m.thread_id=t.id AND m.id=r.message_id AND m.cause_json=r.cause_json
 WHERE r.thread_id=? AND r.message_id=? AND r.cause_json=? AND (?=0 OR r.schedule_revision=?) AND r.state='running' AND s.enabled=1 AND s.revision=r.schedule_revision
 AND t.access_mode='read_only' AND t.pin_runtime=1 AND t.driver=json_extract(s.config_json,'$.driver') AND t.model=json_extract(s.config_json,'$.model'))`, thread, message, encodeCause(cause), revision, revision).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return model.ErrScheduleConflict
	}
	return nil
}
func (d *Database) ValidateHeartbeat(thread, message string, revision int, cause *model.RoutingCause) error {
	return validateHeartbeat(d.roConn, thread, message, revision, cause)
}

func linkHeartbeatMessage(tx *sql.Tx, m model.Message) error {
	if m.Role != "assistant" || !m.Cause.ScheduledRoot() {
		return model.ErrScheduleInvalid
	}
	ok, err := affected(tx.Exec(`UPDATE project_schedule_runs SET message_id=? WHERE thread_id=? AND message_id IS NULL AND state='running' AND cause_json=? AND EXISTS(SELECT 1 FROM project_schedules s WHERE s.id=schedule_id AND s.revision=schedule_revision AND s.enabled=1)`, m.ID, m.ThreadID, encodeCause(m.Cause)))
	if err == nil && !ok {
		return model.ErrScheduleConflict
	}
	return err
}
func heartbeatCheckpoint(tx *sql.Tx, r model.DetachedTurn) error {
	var s struct {
		Cause            *model.RoutingCause
		Scheduled        model.ScheduledKind
		ScheduleRevision int
		Restricted       bool
		Driver, Model    string
	}
	if json.Unmarshal([]byte(r.State), &s) != nil || s.Scheduled != model.ProjectHeartbeat || !s.Restricted || r.NativeSteer || r.BridgeID != "" || r.Token != "" {
		return model.ErrScheduleInvalid
	}
	var matches bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM project_schedule_runs r JOIN threads t ON r.thread_id=t.id
		WHERE r.message_id=? AND r.thread_id=? AND r.schedule_revision=? AND t.driver=? AND t.model=?)`,
		r.MessageID, r.ThreadID, s.ScheduleRevision, s.Driver, s.Model).Scan(&matches)
	if err != nil {
		return err
	}
	if !matches {
		return model.ErrScheduleInvalid
	}
	return validateHeartbeat(tx, r.ThreadID, r.MessageID, s.ScheduleRevision, s.Cause)
}

// Claim before delivery, as for guardrail alerts. Consume muted alerts too.
func (d *Database) ClaimHeartbeatAlerts(subject string, at time.Time) ([]model.HeartbeatAlert, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) ([]model.HeartbeatAlert, error) {
		alerts, err := collect(tx, func(row scanner) (a model.HeartbeatAlert, err error) {
			err = row.Scan(&a.ID, &a.ProjectID, &a.ThreadID, &a.Summary)
			return
		}, `SELECT r.id,s.project_id,t.id,r.summary FROM project_schedule_runs r JOIN project_schedules s ON s.id=r.schedule_id JOIN threads t ON t.project_id=s.project_id AND t.is_default=1 WHERE r.push_pending=1 ORDER BY r.rowid LIMIT 32`)
		if err != nil || len(alerts) == 0 {
			return nil, err
		}
		settings, err := getNotifySettings(tx, subject)
		if err != nil {
			return nil, err
		}
		var out []model.HeartbeatAlert
		stamp := at.UTC().Format(timestampLayout)
		for _, a := range alerts {
			if _, err = tx.Exec("UPDATE project_schedule_runs SET push_pending=0 WHERE id=?", a.ID); err != nil {
				return nil, err
			}
			if settings.Projects[a.ProjectID].Muted {
				continue
			}
			ok, err := affected(tx.Exec(`INSERT INTO notifications(id,subject,dedupe_key,kind,project_id,thread_id,title,body,state,created_at,resolved_at) VALUES(?,?,?,'heartbeat',?,?,'Terrace',?,'resolved',?,?) ON CONFLICT(subject,dedupe_key) DO NOTHING`, newID("ntf"), subject, "heartbeat:"+a.ID, a.ProjectID, a.ThreadID, a.Summary, stamp, stamp))
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, a)
			}
		}
		return out, nil
	})
}
