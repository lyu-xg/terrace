package db

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeScheduleMigration(t *testing.T, d *Database) {
	t.Helper()
	removeChatMigration(t, d)
	_, err := d.conn.Exec("DROP TABLE project_schedule_runs; DROP TABLE project_schedules; DELETE FROM schema_migrations WHERE version=54")
	check(t, err)
}
func TestScheduleMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path, "")
	check(t, err)
	p, _ := createProject(t, d)
	removeScheduleMigration(t, d)
	_, err = d.conn.Exec("CREATE TABLE project_schedule_runs(bad)")
	check(t, err)
	if d.migrate() == nil {
		t.Fatal("broken migration committed")
	}
	var v, n int
	check(t, d.conn.QueryRow("SELECT max(version),(SELECT count(*) FROM sqlite_schema WHERE name='project_schedules') FROM schema_migrations").Scan(&v, &n))
	equal(t, v, 53)
	equal(t, n, 0)
	_, err = d.conn.Exec("DROP TABLE project_schedule_runs")
	check(t, err)
	check(t, d.Close())
	for range 2 {
		d, err = Open(path, "")
		check(t, err)
		check(t, d.conn.QueryRow("SELECT max(version),(SELECT count(*) FROM project_schedules) FROM schema_migrations").Scan(&v, &n))
		equal(t, v, autoBindPolicyVersion)
		equal(t, n, 0)
		for _, values := range []string{"'interval',NULL,NULL", "'interval',299,NULL", "'interval',604801,NULL", "'event',300,'task.blocked'", "'event',NULL,NULL", "'event',NULL,'arbitrary'"} {
			if _, err = d.conn.Exec("INSERT INTO project_schedules(id,project_id,name,config_json,created_at,updated_at,trigger_kind,interval_seconds,event_kind) VALUES('bad',?,'','','','',"+values+")", p.ID); err == nil {
				t.Fatal(values)
			}
		}
		check(t, d.Close())
	}
	d, err = Open(path, "")
	check(t, err)
	_, err = d.conn.Exec("INSERT INTO schema_migrations(version,applied_at) VALUES(?,'')", autoBindPolicyVersion+1)
	check(t, err)
	check(t, d.Close())
	if _, err = Open(path, ""); err == nil {
		t.Fatal("accepted newer schema")
	}
}

func TestScheduleClaimCoalescing(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	step := 300
	at := time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)
	c := model.ScheduleConfig{Name: "test", Enabled: true, Trigger: "interval", Interval: &step}
	s, err := d.SaveSchedule(p.ID, "", 0, c, at)
	check(t, err)
	at = at.Add(2*time.Hour + time.Minute)
	var wg sync.WaitGroup
	runs := make(chan *model.ScheduleRun, 12)
	for range cap(runs) {
		wg.Go(func() {
			r, err := d.ClaimSchedule(*s, at, false)
			if err != nil {
				t.Error(err)
			}
			if r != nil {
				runs <- r
			}
		})
	}
	wg.Wait()
	equal(t, len(runs), 1)
	r := <-runs
	equal(t, r.Key, "1:2026-07-03T14:00:00.000000Z")
	if !r.Cause.ScheduledRoot() {
		t.Fatal("floor")
	}
	fresh, err := d.Schedule(p.ID, s.ID)
	check(t, err)
	equal(t, fresh.NextDue, "2026-07-03T14:05:00.000000Z")
	if _, err = d.ClaimSchedule(*s, at, true); !errors.Is(err, model.ErrScheduleConflict) {
		t.Fatal(err)
	}
	check(t, d.FinishSchedule(*r, "quiet", "", "", at))
	if d.FinishSchedule(*r, "delta", "forged", "", at) == nil {
		t.Fatal("duplicate completion")
	}
	for range 65 {
		next, err := d.ClaimSchedule(*s, at, true)
		check(t, err)
		if next.Cause.SameCause(r.Cause) {
			t.Fatal("reused cause")
		}
		check(t, d.FinishSchedule(*next, "quiet", "", "", at))
	}
	var count int
	check(t, d.conn.QueryRow("SELECT count(*) FROM project_schedule_runs").Scan(&count))
	equal(t, count, 64)
	r, err = d.ClaimSchedule(*s, at, true)
	check(t, err)
	c.Enabled = false
	_, err = d.SaveSchedule(p.ID, s.ID, s.Revision, c, at)
	check(t, err)
	if d.FinishSchedule(*r, "quiet", "", "", at) == nil {
		t.Fatal("late finish")
	}
	if _, err = d.ClaimSchedule(*s, at, true); err == nil {
		t.Fatal("stale revision")
	}
	_, err = d.DeleteProject(p.ID)
	check(t, err)
	check(t, d.conn.QueryRow("SELECT count(*) FROM project_schedule_runs").Scan(&count))
	equal(t, count, 0)
}

func TestScheduleEventAndPrivateThread(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	other, _ := createProject(t, d)
	event := "task.blocked"
	at := time.Now()
	c := model.ScheduleConfig{Name: "test", Trigger: "event", Event: &event, Enabled: true, Driver: "codex", Model: "demo"}
	s, err := d.SaveSchedule(p.ID, "", 0, c, at)
	check(t, err)
	add := func(project, id string) {
		_, err := d.conn.Exec(`INSERT INTO project_tasks(id,project_id,title,brief,state,spec_json,cause_json,blocked_reason,created_at,updated_at) VALUES(?,?,'','','blocked','{}','{}','private data','','')`, id, project)
		check(t, err)
	}
	add(other.ID, "other")
	r, err := d.ClaimSchedule(*s, at, false)
	check(t, err)
	if r != nil {
		t.Fatal("foreign task")
	}
	add(p.ID, "first")
	r, err = d.ClaimSchedule(*s, at, false)
	check(t, err)
	if !r.Delta || len(r.Snapshot) != 1 || r.Snapshot[0].State == "private data" {
		t.Fatal("bad snapshot")
	}
	th, err := d.AllocateHeartbeat(*s, *r)
	check(t, err)
	for _, cause := range []*model.RoutingCause{nil, model.NewRoutingCause(), model.NewRoutingCause().WithApprovalFloor(model.ApprovalFloorScheduled)} {
		if _, err := d.CreateMessage(model.Message{ThreadID: th.ID, Role: "assistant", Cause: cause}, nil); err == nil {
			t.Fatal("forged cause")
		}
	}
	m, err := d.CreateMessage(model.Message{ThreadID: th.ID, Role: "assistant", Cause: r.Cause}, nil)
	check(t, err)
	check(t, d.ValidateHeartbeat(th.ID, m.ID, r.Revision, r.Cause))
	if _, err := d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: th.ID, Content: "inject"}); err == nil {
		t.Fatal("queued")
	}
	list, err := d.ListThreads(p.ID)
	check(t, err)
	equal(t, len(list), 1)
	add(p.ID, "second")
	for range 3 {
		next, err := d.ClaimSchedule(*s, at, false)
		check(t, err)
		if next != nil {
			t.Fatal("overlap")
		}
	}
	fresh, err := d.Schedule(p.ID, s.ID)
	check(t, err)
	equal(t, fresh.Pending, true)
	check(t, d.FinishSchedule(*r, "delta", "first", "", at))
	next, err := d.ClaimSchedule(*s, at, false)
	check(t, err)
	equal(t, len(next.Snapshot), 2)
	check(t, d.FinishSchedule(*next, "delta", "second", "", at))
	for _, n := range []int{2, 0} {
		alerts, err := d.ClaimHeartbeatAlerts("owner", at)
		check(t, err)
		equal(t, len(alerts), n)
	}
	_, err = d.conn.Exec("UPDATE project_tasks SET updated_at='new', revision=revision+1")
	check(t, err)
	next, err = d.ClaimSchedule(*s, at, false)
	check(t, err)
	if next != nil {
		t.Fatal("volatile data")
	}
	_, err = d.DeleteProject(p.ID)
	check(t, err)
}

func TestHeartbeatPrivateBootAndGuardProjections(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	th, err := d.CreateThread(model.Thread{ID: "thr_heartbeat_hidden", ProjectID: p.ID, Status: "running"})
	check(t, err)
	// Simulate an earlier server leaving a private incident behind.
	_, err = d.conn.Exec(`INSERT INTO messages(id,thread_id,role,content,status,created_at,runtime_notice)
 VALUES ('private',?,'assistant','','streaming',?,'{"guardrail":{"incident":"old","kind":"project_tokens","at":"2026-01-01T00:00:00Z"}}')`, th.ID, now())
	check(t, err)
	check(t, d.ResetRunningThreadsOnBoot())
	m, err := d.GetThreadMessage(th.ID, "private")
	check(t, err)
	equal(t, m.Status, "interrupted")
	private, err := d.HeartbeatThread(th.ID)
	check(t, err)
	equal(t, private.UnreadCount, 0)
	seen, err := d.MarkThreadRead(th.ID, nil, true)
	check(t, err)
	if seen != nil {
		t.Fatal("private thread marked as read")
	}
	deleted, err := d.DeleteThread(th.ID)
	check(t, err)
	equal(t, deleted, false)
	incidents, err := d.GuardIncidents()
	check(t, err)
	equal(t, len(incidents), 0)
	claimed, err := d.ClaimGuardAlert("owner", model.GuardIncident{GuardTrip: model.GuardTrip{Incident: "old"}, ProjectID: p.ID, ThreadID: th.ID, MessageID: m.ID}, time.Now())
	check(t, err)
	equal(t, claimed, false)
	overview, err := d.TasksOverview(10, nil)
	check(t, err)
	equal(t, len(overview.NeedsYou), 0)
	report, err := d.HygieneReport(t.Context(), model.HygieneOptions{ProjectID: p.ID}, time.Now())
	check(t, err)
	equal(t, len(report.Projects[0].Threads), 1)
}

func TestHeartbeatRequestOwners(t *testing.T) {
	d := openTestDB(t)
	p, th := createProject(t, d)
	event := "request.opened"
	s, err := d.SaveSchedule(p.ID, "", 0, model.ScheduleConfig{Name: "test", Enabled: true, Trigger: "event", Event: &event}, time.Now())
	check(t, err)
	_, err = d.conn.Exec(`INSERT INTO thread_requests(id,project_id,thread_id,kind,owner,question,created_at,updated_at)
 VALUES ('example',?,?,'clarification','coordinator','test',?,?)`, p.ID, th.ID, now(), now())
	check(t, err)
	for _, owner := range []string{"coordinator", "sibling", "user"} {
		_, err = d.conn.Exec("UPDATE thread_requests SET owner=? WHERE id='example'", owner)
		check(t, err)
		r, err := d.ClaimSchedule(*s, time.Now(), false)
		check(t, err)
		if owner == "user" {
			if r == nil || !r.Delta || len(r.Snapshot) != 1 {
				t.Fatal(r)
			}
		} else if r != nil {
			t.Fatal("internal request woke schedule", owner)
		}
	}
}

func TestHeartbeatOverviewRetainsUnresolvedEvidence(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	at := time.Now()
	event := "task.blocked"
	s, err := d.SaveSchedule(p.ID, "", 0, model.ScheduleConfig{Name: "Changes", Enabled: true, Trigger: "event", Event: &event}, at)
	check(t, err)
	for _, id := range []string{"first", "second"} {
		_, err = d.conn.Exec(`INSERT INTO project_tasks(id,project_id,title,brief,state,spec_json,cause_json,blocked_reason,created_at,updated_at)
 VALUES(?,?,'','','blocked','{}','{}','test','','')`, id, p.ID)
		check(t, err)
	}
	observe := func(delta bool) {
		t.Helper()
		at = at.Add(time.Minute)
		r, err := d.ClaimSchedule(*s, at, true)
		check(t, err)
		equal(t, r.Delta, delta)
		summary := ""
		if delta {
			summary = model.HeartbeatSummary(r.Snapshot)
		}
		check(t, d.FinishSchedule(*r, "delta", summary, "", at))
	}
	assertSummary := func(want string) {
		t.Helper()
		overview, err := d.TasksOverview(10, nil)
		check(t, err)
		if want == "" {
			equal(t, len(overview.Heartbeats), 0)
			return
		}
		equal(t, len(overview.Heartbeats), 1)
		equal(t, overview.Heartbeats[0].Summary, want)
	}
	observe(true)
	alerts, err := d.ClaimHeartbeatAlerts("owner", at)
	check(t, err)
	equal(t, len(alerts), 1)
	for range 65 {
		observe(false)
	}
	assertSummary("task.blocked first, task.blocked second")
	_, err = d.conn.Exec("UPDATE project_tasks SET state='done' WHERE id='second'")
	check(t, err)
	observe(false)
	assertSummary("task.blocked first")
	_, err = d.conn.Exec("UPDATE project_tasks SET state='done' WHERE id='first'")
	check(t, err)
	observe(false)
	assertSummary("")
	alerts, err = d.ClaimHeartbeatAlerts("owner", at)
	check(t, err)
	equal(t, len(alerts), 0)
}
