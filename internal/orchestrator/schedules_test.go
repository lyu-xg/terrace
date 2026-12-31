package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type heartbeatDriver struct{ *testDriver }

func (heartbeatDriver) Name() string { return "codex" }

func heartbeatFixture(t *testing.T) (*Orchestrator, *db.Database, *testDriver, *model.Schedule) {
	t.Helper()
	o, d, driver, _ := handoffFixture(t)
	o.unrestrictedAgents = true
	o.drivers = func(string) (model.AgentDriver, error) { return heartbeatDriver{driver}, nil }
	step := 300
	s, err := o.SaveSchedule(testProject, "", 0, model.ScheduleConfig{Name: "test", Enabled: true, Trigger: "interval", Interval: &step, Driver: "codex", Model: "gpt-5"})
	if err != nil {
		t.Fatal(err)
	}
	return o, d, driver, s
}

func heartbeatFailure(t *testing.T, d *db.Database) string {
	t.Helper()
	c, err := d.StartThreadCheck(model.ThreadCheck{ThreadID: testWorker, HeadSHA: "abc", Command: "private"})
	if err != nil {
		t.Fatal(err)
	}
	c.Status = "failed"
	c.Summary = "private"
	if err = d.FinishThreadCheck(*c); err != nil {
		t.Fatal(err)
	}
	return c.ID
}
func TestHeartbeatIsolation(t *testing.T) {
	o, d, driver, s := heartbeatFixture(t)
	o.SetGlobalInstructions("Use short replies.")
	if _, err := d.UpdateProject(testProject, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist"}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := o.RunSchedule(*s); err != nil {
			t.Fatal(err)
		}
	}
	assertNoRun(t, driver)
	id := heartbeatFailure(t, d)
	r, err := o.RunSchedule(*s)
	if err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	q := run.request
	if q.SystemContext != heartbeatInstruction || !q.ExecPolicy.ConfiguresEnv() {
		t.Fatal("heartbeat must use its isolated instructions")
	}
	if !r.Cause.ScheduledRoot() || q.Scheduled != model.ProjectHeartbeat || !q.ReadOnly || !q.PinRuntime || q.UnrestrictedMode || q.SVP || q.ScheduledBrief || q.MCPToken != "" || q.HubSock != "" || q.Attachments != nil || q.ExtraDirs != nil || q.RemoteSessionID != "" || q.FederationTools || !strings.Contains(q.Prompt, id) || strings.Contains(q.Prompt, "private") {
		t.Fatalf("unsafe request %#v", q)
	}
	if _, err = o.DispatchMCPTool(t.Context(), mcp.Identity{ThreadID: q.ThreadID, ProjectID: testProject, Role: "worker"}, "svp_overview", nil); err == nil {
		t.Fatal("MCP accepted")
	}
	if _, err = o.SubmitUserMessage(t.Context(), q.ThreadID, "steer", "", nil, "", "", "steer"); err == nil {
		t.Fatal("steer accepted")
	}
	if o.StartIdleCompact(t.Context(), q.ThreadID, model.IdleCompactGuard{}, nil) == nil {
		t.Fatal("compaction accepted")
	}
	if _, err = o.RunSchedule(*s); !errors.Is(err, model.ErrScheduleConflict) {
		t.Fatal(err)
	}
	run.finish <- " HEARTBEAT_OK "
	waitIdle(t, o, q.ThreadID)
	if _, err = o.RunSchedule(*s); err != nil {
		t.Fatal(err)
	}
	assertNoRun(t, driver)
	history, err := d.ScheduleRuns(testProject, s.ID)
	if err != nil || len(history) != 4 || history[0].State != "quiet" || history[1].State != "delta" || !strings.Contains(history[1].Summary, id) {
		t.Fatal(history, err)
	}
	threads, err := d.ListThreads(testProject)
	if err != nil || len(threads) != 2 {
		t.Fatal(threads, err)
	}
	for _, th := range threads {
		if th.UnreadCount != 0 {
			t.Fatal(th.ID)
		}
	}
	overview, err := d.TasksOverview(10, nil)
	if err != nil || len(overview.RecentDone) > 0 || len(overview.Running) > 0 || len(overview.Heartbeats) != 1 || !strings.Contains(overview.Heartbeats[0].Summary, id) {
		t.Fatal(overview, err)
	}
	alerts, err := d.ClaimHeartbeatAlerts("owner", time.Now())
	if err != nil || len(alerts) != 1 {
		t.Fatal(err, alerts)
	}
}
func TestHeartbeatReportsAndRuntime(t *testing.T) {
	r := model.ScheduleRun{Delta: true, Snapshot: []model.HeartbeatEvidence{{ID: "ok", Kind: "task.blocked"}}}
	for text, want := range map[string]bool{" HEARTBEAT_OK ": true, "HEARTBEAT_OK.": false, `{"evidence_ids":["ok"]}`: true, `{"evidence_ids":["unknown"]}`: false, `{"evidence_ids":["ok"],"text":"inject"}`: false} {
		if summary, valid := heartbeatSummary(r, text); valid != want || summary != "task.blocked ok" {
			t.Fatal(text, valid, summary)
		}
	}
	o, _, _, s := heartbeatFixture(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	bin := stubDriverBin(t)
	cfg := &config.Config{ClaudeBin: bin, CodexBin: bin, AgyBin: bin}
	o.cachedDrivers = cfg.CachedDrivers
	o.listedModels = cfg.ListedModels
	o.validateWorkerModel = cfg.ValidateWorkerModel
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(`{"models":[{"slug":"gpt-5.77","visibility":"list"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		driver, name string
		valid        bool
	}{{"agy", "gemini", false}, {"codex", "gpt-5.77", true}, {"claude", "claude-sonnet-4", true}, {"codex", "absent", false}} {
		s.Driver, s.Model = test.driver, test.name
		if err := o.heartbeatRuntime(*s); (err == nil) != test.valid {
			t.Fatal(test, err)
		}
	}
}
func TestHeartbeatRevocationAndRecovery(t *testing.T) {
	for _, action := range []string{"disable", "delete", "recover", "guard", "compact", "budget"} {
		t.Run(action, func(t *testing.T) {
			o, d, driver, s := heartbeatFixture(t)
			heartbeatFailure(t, d)
			id := "thr_heartbeat_" + s.ID
			switch action {
			case "recover":
				if _, err := d.ClaimSchedule(*s, time.Now(), true); err != nil {
					t.Fatal(err)
				}
				events, unsubscribe := o.bus.Subscribe()
				defer unsubscribe()
				o.recoverSchedules()
				o.recoverSchedules()
				event := receive(t, events)
				if event.Type != "schedule.delta" || event.Data["project_id"] != testProject {
					t.Fatal(event)
				}
				history, err := d.ScheduleRuns(testProject, s.ID)
				if err != nil || len(history) != 1 || history[0].State != "blocked" {
					t.Fatal(history, err)
				}
				return
			case "guard":
				o.ConfigureGuards(GuardPolicy{}, "invalid")
			case "compact":
				o.stateLocked(id).active = &activeTurn{idleCompact: true}
			case "budget":
				m, err := d.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", AuthorLabel: "codex:gpt-5"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = d.RecordTurnUsage(testWorker, m.ID, "codex", map[string]any{"input_tokens": 10}); err != nil {
					t.Fatal(err)
				}
				o.ConfigureGuards(GuardPolicy{Enabled: true, ProjectTokens: 1, WindowMinutes: 60}, "")
			}
			if _, err := o.RunSchedule(*s); err != nil {
				t.Fatal(err)
			}
			if action == "compact" || action == "guard" || action == "budget" {
				if action == "compact" {
					delete(o.threads, id)
				}
				assertNoRun(t, driver)
				history, err := d.ScheduleRuns(testProject, s.ID)
				if err != nil || len(history) != 1 || history[0].State != "delta" || history[0].Error == "" {
					t.Fatal(history, err)
				}
				return
			}
			receive(t, driver.runs)
			if action == "disable" {
				s.Enabled = false
				if _, err := o.SaveSchedule(testProject, s.ID, s.Revision, s.ScheduleConfig); err != nil {
					t.Fatal(err)
				}
			} else if err := o.DeleteSchedule(testProject, s.ID, s.Revision); err != nil {
				t.Fatal(err)
			}
			waitIdle(t, o, id)
			alerts, err := d.ClaimHeartbeatAlerts("owner", time.Now())
			if err != nil || len(alerts) != 0 {
				t.Fatal(err, alerts)
			}
		})
	}
}

func TestHeartbeatDetachedRecovery(t *testing.T) {
	o, d, driver, s := heartbeatFixture(t)
	heartbeatFailure(t, d)
	r, err := d.ClaimSchedule(*s, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	th, err := d.AllocateHeartbeat(*s, *r)
	if err != nil {
		t.Fatal(err)
	}
	manager, id, files := detachedFixtureFiles(t)
	guard := model.StartGuard(model.Timing{WallMinutes: 5}, id, th.ID, time.Now())
	snapshot, _ := json.Marshal(detachedState{Scheduled: model.ProjectHeartbeat, ScheduleRevision: r.Revision, Restricted: true, Cause: r.Cause, Driver: s.Driver, Model: s.Model, Guard: guard})
	spool := "{\"seq\":1,\"start\":{\"pid\":1,\"version\":\"test\"}}\n{\"seq\":2,\"exit\":{}}\n"
	if err = os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
		t.Fatal(err)
	}
	record := model.DetachedTurn{MessageID: id, ThreadID: th.ID, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: string(snapshot)}
	if _, _, err = d.CreateDetachedMessage(model.Message{ID: id, ThreadID: th.ID, Role: "assistant", Status: "streaming", Cause: r.Cause}, record, nil, nil); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.runner = manager
	err = o.reattachTurnLocked(record)
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, th.ID)
	o.recoverSchedules()
	assertNoRun(t, driver)
	history, err := d.ScheduleRuns(testProject, s.ID)
	if err != nil || len(history) != 1 || history[0].State != "delta" {
		t.Fatal(history, err)
	}
}

func TestHeartbeatEventBusAndMissedWake(t *testing.T) {
	o, d, driver, s := heartbeatFixture(t)
	event := "check.failed"
	c := model.ScheduleConfig{Enabled: true, Name: "Events", Trigger: "event", Event: &event}
	s, err := o.SaveSchedule(testProject, s.ID, s.Revision, c)
	if err != nil {
		t.Fatal(err)
	}
	heartbeatFailure(t, d)
	// The failure predates the subscription. Startup must observe it.
	events, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); o.MonitorSchedules(ctx) }()
	defer func() { cancel(); <-done }()
	next := func() {
		for {
			select {
			case e := <-events:
				if e.Type == "schedule.delta" {
					return
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing wake")
			}
		}
	}
	next()
	heartbeatFailure(t, d)
	for range 8 {
		o.bus.Publish("thread.updated", map[string]any{"project_id": testProject})
	}
	next()
	cancel()
	<-done
	rows, err := d.ScheduleRuns(testProject, s.ID)
	if err != nil || len(rows) != 2 || rows[0].Cause.SameCause(rows[1].Cause) {
		t.Fatal(rows, err)
	}
	assertNoRun(t, driver)
}

func TestHeartbeatBudgetResume(t *testing.T) {
	o, d, driver, s := heartbeatFixture(t)
	public, err := d.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", Status: "done"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	heartbeatFailure(t, d)
	o.ConfigureGuards(GuardPolicy{Enabled: true, WindowMinutes: 60, ThreadTokens: 5}, "")
	if _, err = o.RunSchedule(*s); err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	run.finish <- "HEARTBEAT_OK"
	waitIdle(t, o, run.request.ThreadID)
	o.scanGuards()
	if incidents, err := d.GuardIncidents(); err != nil || len(incidents) != 0 || o.GuardStatus().LastError != "" {
		t.Fatal(incidents, err, o.GuardStatus())
	}
	o.ConfigureGuards(GuardPolicy{Enabled: true, WindowMinutes: 60, ProjectTokens: 5}, "")
	o.scanGuards()
	incidents, err := d.GuardIncidents()
	if err != nil || len(incidents) != 1 || incidents[0].ThreadID != testWorker || incidents[0].MessageID != public.ID {
		t.Fatal(incidents, err)
	}
	overview, err := d.TasksOverview(10, nil)
	if err != nil || len(overview.NeedsYou) != 1 || overview.NeedsYou[0].ThreadID != testWorker {
		t.Fatal(overview, err)
	}
	if err = o.ResumeGuard(testWorker, incidents[0].Incident); !errors.Is(err, ErrGuardPaused) {
		t.Fatal("project limit bypassed", err)
	}
	restarted, _ := handoffRunner(t, d)
	if err = restarted.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	if err = restarted.ResumeGuard(testWorker, incidents[0].Incident); err != nil {
		t.Fatal(err)
	}
	if overview, err = d.TasksOverview(10, nil); err != nil || len(overview.NeedsYou) != 0 {
		t.Fatal(overview, err)
	}
}

// Capture the last durable result before the project cascade removes it.
type deletionProbe struct {
	*db.Database
	schedule string
	runs     []model.ScheduleRun
	alerts   []model.HeartbeatAlert
}

func (p *deletionProbe) DeleteProject(project string) (bool, error) {
	var err error
	p.runs, err = p.ScheduleRuns(project, p.schedule)
	if err != nil {
		return false, err
	}
	p.alerts, err = p.ClaimHeartbeatAlerts("owner", time.Now())
	if err != nil {
		return false, err
	}
	return p.Database.DeleteProject(project)
}

func TestHeartbeatDeleteWhileSummarizing(t *testing.T) {
	for _, action := range []string{"schedule", "project"} {
		t.Run(action, func(t *testing.T) {
			o, d, driver, s := heartbeatFixture(t)
			store := &deletionProbe{Database: d, schedule: s.ID}
			o.store = store
			o.dirs.CtxDir = t.TempDir()
			heartbeatFailure(t, d)
			if _, err := o.RunSchedule(*s); err != nil {
				t.Fatal(err)
			}
			run := receive(t, driver.runs)
			dir := run.request.CtxDir
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			events, unsubscribe := o.bus.Subscribe()
			defer unsubscribe()
			if action == "project" {
				if deleted, err := o.DeleteProject(t.Context(), testProject); err != nil || !deleted {
					t.Fatal(deleted, err)
				}
				if len(store.runs) != 1 || store.runs[0].State != "cancelled" || store.runs[0].Summary != "" || len(store.alerts) > 0 {
					t.Fatal(store.runs, store.alerts)
				}
			} else if err := o.DeleteSchedule(testProject, s.ID, s.Revision); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("private context left behind", err)
			}
			for len(events) > 0 {
				if event := <-events; event.Type == "schedule.delta" {
					t.Fatal("alert on deletion", event)
				}
			}
		})
	}
}

func TestHeartbeatDeleteWaitsForAllocation(t *testing.T) {
	o, _, _, s := heartbeatFixture(t)
	id := "thr_heartbeat_" + s.ID
	st := o.stateLocked(id)
	st.settling = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if deleted, err := o.DeleteProject(ctx, testProject); deleted || !errors.Is(err, context.Canceled) {
		t.Fatal(deleted, err)
	}
	close(st.settling)
	if deleted, err := o.DeleteProject(t.Context(), testProject); !deleted || err != nil {
		t.Fatal(deleted, err)
	}
}
