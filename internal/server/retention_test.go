package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const retentionPath = "/ops/hygiene/retention"

func TestRetentionBackupRotation(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "backups")
	write := func(path string) {
		p := filepath.Join(root, path)
		must(t, os.MkdirAll(filepath.Dir(p), 0700))
		must(t, os.WriteFile(p, []byte("test"), 0600))
	}
	at := time.Date(2026, 5, 1, 15, 0, 0, 0, time.UTC)
	stamp := func(i int) string { return at.AddDate(0, 0, -i).Format(backupStamp) }
	file := func(i int) string { return "projects-" + stamp(i) + ".db" }
	pre := func(i int) string { return "pre-v1.2.3-" + stamp(i) }
	for i := 0; i < 40; i++ {
		write(file(i))
	}
	write(file(30) + "-wal")
	write(file(30) + "-shm")
	for i := 1; i <= 5; i++ {
		write(pre(i) + "/projects.db")
	}
	unmanaged := []string{"old.tar.zst", "run.sh", "note.log", "projects-test.db", "projects-20250230-120000Z.db",
		"pre-release-" + stamp(1) + "/projects.db", "extra/" + file(12), file(41) + "-wal",
		pre(6) + "/projects.db", pre(6) + "/note.txt"}
	for _, path := range unmanaged {
		write(path)
	}
	must(t, os.Symlink(filepath.Join(root, "note.log"), filepath.Join(root, file(42))))
	for _, apply := range []bool{false, true} {
		result, err := rotateBackups(t.Context(), dir, defaultDiskPolicy, at, apply)
		must(t, err)
		if result.Kept != 14 || result.Candidates != 31 || result.ManagedBytes != 47*4 || result.UnmanagedBytes != int64(len(unmanaged))*4 || result.ReclaimableBytes != 33*4 {
			t.Fatal(result)
		}
		if apply && result.Removed != 31 {
			t.Fatal(result)
		}
		if !apply {
			_, err = os.Stat(filepath.Join(root, file(39)))
			must(t, err)
		}
	}
	for _, path := range append(unmanaged, file(42)) {
		_, err := os.Lstat(filepath.Join(root, path))
		must(t, err)
	}
	for i := 0; i < 40; i++ {
		_, err := os.Stat(filepath.Join(root, file(i)))
		if (err == nil) != (i < 7 || i <= 28 && i%7 == 0) {
			t.Fatal(i, err)
		}
	}
	for i := 1; i <= 5; i++ {
		_, err := os.Stat(filepath.Join(root, pre(i)))
		if (err == nil) != (i <= 3) {
			t.Fatal(i, err)
		}
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(filepath.Join(root, file(30)+suffix)); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	r, err := rotateBackups(t.Context(), dir, diskPolicy{}, at, true)
	must(t, err)
	if r.Kept != 1 {
		t.Fatal(r)
	}
	_, err = os.Stat(filepath.Join(root, file(0)))
	must(t, err)
	other := t.TempDir()
	must(t, os.Symlink(root, filepath.Join(other, "backups")))
	if _, err := rotateBackups(t.Context(), other, diskPolicy{}, at, true); err == nil {
		t.Fatal("followed symlink")
	}
}

func TestRetentionDiskOwner(t *testing.T) {
	const origin = "https://test.example"
	t.Setenv("TERRACE_OWNER_SUBJECT", "  sso:owner  ")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.AllowLocalSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = origin
	}, "")
	headers := func(subject, site string) map[string]string {
		return map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": subject, "Origin": site}
	}
	owner := headers("sso:owner", origin)
	other := headers("sso:other", origin)
	policy := defaultDiskPolicy
	policy.CompactEnabled = true
	settings, err := json.Marshal(response{"mode": "settings", "policy": policy})
	must(t, err)
	deny := func(auth map[string]string) {
		t.Helper()
		f.raw("GET", hygienePolicyPath, nil, auth, 403)
		f.raw("POST", hygieneWebPath, strings.NewReader("{}"), auth, 403)
		f.raw("GET", "/api/disk", nil, auth, 403)
		for _, body := range []string{string(settings), `{"mode":"compact"}`, `{"mode":"rotate-backups"}`, `{"mode":"retention"}`} {
			f.raw("POST", "/api/disk", strings.NewReader(body), auth, 403)
		}
	}
	deny(nil)
	deny(other)
	deny(headers("sso:owner", "https://other.example"))
	deny(headers("local:owner", origin))
	t.Setenv("TERRACE_OWNER_SUBJECT", "local:owner")
	deny(headers("local:owner", origin))
	t.Setenv("TERRACE_OWNER_SUBJECT", "  sso:owner  ")
	if _, err := os.Stat(filepath.Join(f.cfg.DataDir, "janitor.json")); !os.IsNotExist(err) {
		t.Fatal("unauthorized settings persisted")
	}
	f.raw("GET", hygienePolicyPath, nil, owner, 200)
	_, h := f.raw("GET", "/api/disk", nil, owner, 200)
	eq(t, h.Get("Cache-Control"), "no-store")
	f.raw("POST", "/api/disk", strings.NewReader(string(settings)), owner, 200)
	data, _ := f.raw("GET", "/api/disk", nil, owner, 200)
	got := decodeResponse[struct{ Policy diskPolicy }](t, data)
	eq(t, got.Policy, policy)
	t.Setenv("TERRACE_OWNER_SUBJECT", "  ")
	f.raw("GET", hygienePolicyPath, nil, other, 403)
	f.raw("GET", "/api/disk", nil, other, 200)
}

func TestRetentionOperatorBackupAndFTS(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = "https://test.example"
	}, "")
	auth := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example"}
	for _, method := range []string{"GET", "POST"} {
		f.raw(method, retentionPath, nil, nil, http.StatusForbidden)
		req := httptest.NewRequest(method, retentionPath, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		for k, v := range auth {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, req)
		eq(t, w.Code, http.StatusNotFound)
	}
	for _, mode := range []string{"retention", "compact", "rotate-backups"} {
		f.raw("POST", "/api/disk", strings.NewReader(fmt.Sprintf(`{"mode":%q}`, mode)), nil, 403)
	}
	f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"vacuum"}`), auth, 400)
	project, thread, err := f.store.CreateProject(model.Project{Name: "Sample", WorkspacePath: t.TempDir()})
	must(t, err)
	m, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Content: "sample searchable text",
		ToolCalls: []model.ToolCall{{Name: "sample", Status: "done", Output: strings.Repeat("xyz", 4000)}},
		WorkTrace: []model.WorkTraceItem{{Kind: "commentary", Text: "detail"}}, Usage: map[string]any{"tokens": 45}}, nil)
	must(t, err)
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer conn.Close()
	var versionBefore int
	must(t, conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&versionBefore))
	_, err = conn.Exec("UPDATE messages SET created_at=? WHERE id=?", time.Now().UTC().AddDate(0, 0, -8).Format(time.RFC3339), m.ID)
	must(t, err)
	read := func(c *sql.DB) (string, string) {
		var raw, details string
		must(t, c.QueryRow(`SELECT tool_calls_json,json_array(m.content,m.work_trace_json,m.usage_json,
			f.rowid,f.message_id,f.project_id,f.thread_id,f.role,f.author_label,f.content)
			FROM messages m JOIN messages_fts f ON f.rowid=m.rowid WHERE m.id=?`, m.ID).Scan(&raw, &details))
		return raw, details
	}
	raw, before := read(conn)
	hits, err := f.store.SearchMessages(project.ID, "searchable", false, 10)
	must(t, err)
	if len(hits) != 1 {
		t.Fatal(hits)
	}
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	op.expect(t, "POST", retentionPath, retentionRequest{Apply: true}, 400)
	var preview retentionReport
	data := op.expect(t, "GET", retentionPath, nil, 200)
	if strings.Contains(string(data), "searchable") || strings.Contains(string(data), "xyz") {
		t.Fatal("private report data")
	}
	must(t, json.Unmarshal(data, &preview))
	if !preview.DryRun || preview.Compact.Messages != 1 || preview.Compact.Bytes <= 0 || preview.CompactDays != 7 {
		t.Fatal(preview)
	}
	if got, _ := read(conn); got != raw {
		t.Fatal("dry-run wrote payload")
	}
	manifest := filepath.Join(f.cfg.DataDir, "housekeeping", "manifest.jsonl")
	if _, err := os.Stat(manifest); !os.IsNotExist(err) {
		t.Fatal("dry-run journaled")
	}
	var done retentionReport
	action := retentionRequest{Apply: true, Compact: true}
	must(t, json.Unmarshal(op.expect(t, "POST", retentionPath, action, 200), &done))
	if done.Compact != preview.Compact || done.Backup == "" {
		t.Fatal(done)
	}
	backup, err := sql.Open("sqlite", "file:"+filepath.Join(f.cfg.DataDir, "backups", done.Backup)+"?mode=ro")
	must(t, err)
	defer backup.Close()
	if original, details := read(backup); original != raw || details != before {
		t.Fatal("backup must predate compaction")
	}
	next, after := read(conn)
	if next == raw || after != before || int64(len(raw)-len(next)) != done.Compact.Bytes {
		t.Fatal("compaction changed transcript or estimate")
	}
	again, err := f.store.SearchMessages(project.ID, "searchable", false, 10)
	must(t, err)
	if !reflect.DeepEqual(hits, again) {
		t.Fatal("FTS search changed")
	}
	var repeat retentionReport
	must(t, json.Unmarshal(op.expect(t, "POST", retentionPath, action, 200), &repeat))
	if repeat.Compact.Messages != 0 || repeat.Backup != "" {
		t.Fatal(repeat)
	}
	journal, err := os.ReadFile(manifest)
	must(t, err)
	if strings.Count(string(journal), `"action":"compact"`) != 1 || !strings.Contains(string(journal), `"actor":"operator-uds"`) {
		t.Fatal("missing batch manifest")
	}
	var writes, version int
	must(t, conn.QueryRow("SELECT (SELECT count(*) FROM channel_outbox),max(version) FROM schema_migrations").Scan(&writes, &version))
	if writes != 0 || version != versionBefore {
		t.Fatalf("outbox writes = %d, schema version before = %d, after = %d", writes, versionBefore, version)
	}
}

func TestRetentionVacuum(t *testing.T) {
	f := setup(t, nil, "")
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	action := retentionRequest{Apply: true, Vacuum: true}
	_, thread, err := f.store.CreateProject(model.Project{Name: "Sample", WorkspacePath: t.TempDir()})
	must(t, err)
	msg, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Status: "streaming"}, nil)
	must(t, err)
	op.expect(t, "POST", retentionPath, action, 409)
	status := "done"
	must(t, f.store.UpdateMessage(msg.ID, model.MessagePatch{Status: &status}))
	f.s.disk.freeBytes = func(string) (uint64, error) { return 1, nil }
	op.expect(t, "POST", retentionPath, action, 409)
	if files, _ := filepath.Glob(filepath.Join(f.cfg.DataDir, "backups", "*.db")); len(files) > 0 {
		t.Fatal("backup on refusal")
	}
	f.s.disk.freeBytes = nil
	var result retentionReport
	must(t, json.Unmarshal(op.expect(t, "POST", retentionPath, action, 200), &result))
	if !result.VacuumReady || !result.Vacuumed || result.Backup == "" {
		t.Fatal(result)
	}
	_, err = os.Stat(filepath.Join(f.cfg.DataDir, "backups", result.Backup))
	must(t, err)
	if info, err := os.Stat(f.cfg.DBPath + "-wal"); err != nil || info.Size() != 0 {
		t.Fatal("WAL was not truncated")
	}
	_, _, err = f.store.CreateDetachedMessage(model.Message{ThreadID: thread.ID, Role: "assistant"}, model.DetachedTurn{State: "running"}, nil, nil)
	must(t, err)
	idle := "idle"
	_, err = f.store.UpdateThread(thread.ID, model.ThreadPatch{Status: &idle})
	must(t, err)
	op.expect(t, "POST", retentionPath, action, 409)
}

func TestRetentionVacuumWALAndRecheck(t *testing.T) {
	f := setup(t, nil, "")
	_, thread, err := f.store.CreateProject(model.Project{Name: "Fixture", WorkspacePath: t.TempDir()})
	must(t, err)
	msg, err := f.store.CreateMessage(model.Message{
		ThreadID: thread.ID, Role: "assistant",
		ToolCalls: []model.ToolCall{{Name: "fixture", Status: "done", Output: strings.Repeat("x", 16<<10)}},
	}, nil)
	must(t, err)
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer conn.Close()
	_, err = conn.Exec("UPDATE messages SET created_at='2020-01-01T00:00:00Z' WHERE id=?", msg.ID)
	must(t, err)

	op := fakeAdapter{f.s.OperatorHandler(), ""}
	preview := func() retentionReport {
		return decodeResponse[retentionReport](t, op.expect(t, "GET", retentionPath, nil, 200))
	}
	initial := preview()
	if initial.WALBytes <= 0 || initial.Busy || initial.Compact.Messages != 1 {
		t.Fatal(initial)
	}
	// Enough for the main file alone must not allow even the backup to start.
	free := (uint64(initial.DBBytes)*11 + 4) / 5
	f.s.disk.freeBytes = func(string) (uint64, error) { return free, nil }
	low := preview()
	eq(t, low.VacuumRequired, (uint64(low.DBBytes+low.WALBytes)*11+4)/5)
	eq(t, low.VacuumReady, false)
	action := retentionRequest{Apply: true, Vacuum: true}
	op.expect(t, "POST", retentionPath, action, 409)
	backups := filepath.Join(f.cfg.DataDir, "backups", "projects-*.db")
	if files, _ := filepath.Glob(backups); len(files) != 0 {
		t.Fatal("backup started with insufficient space")
	}

	// Exactly enough for the initial preflight. The compact batch then writes
	// new WAL frames. Even with constant free space, the second check must fail.
	_, err = conn.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	must(t, err)
	before := preview()
	eq(t, before.WALBytes, int64(0))
	measurements := 0
	f.s.disk.freeBytes = func(string) (uint64, error) {
		measurements++
		return before.VacuumRequired, nil
	}
	action.Compact = true
	op.expect(t, "POST", retentionPath, action, 409)
	eq(t, measurements, 2)
	after := preview()
	if after.WALBytes <= 0 || after.VacuumReady || after.Compact.Messages != 0 {
		t.Fatal(after)
	}
	files, err := filepath.Glob(backups)
	must(t, err)
	eq(t, len(files), 1)

	// An independent VACUUM must also recheck if only free space changed.
	measurements = 0
	f.s.disk.freeBytes = func(string) (uint64, error) {
		measurements++
		if measurements == 1 {
			return after.VacuumRequired, nil
		}
		return 0, nil
	}
	action.Compact = false
	op.expect(t, "POST", retentionPath, action, 409)
	eq(t, measurements, 2)
}

func TestRetentionScheduleAndLegacySettings(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
	legacy := `{"enabled":false,"tmp_enabled":false,"idle_days":10,"retention_days":20,"warning_percent":15,"tmp_hours":24}`
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = "https://test.example"
		must(t, os.WriteFile(filepath.Join(c.DataDir, "janitor.json"), []byte(legacy), 0600))
	}, "")
	p := f.s.disk.policy
	if p.Idle != 10 || p.ResolvedIdleHours != 24 || p.TempEnabled || p.RotateEnabled || p.CompactEnabled || p.CompactDays != 7 || p.KeepPre != 3 || p.KeepDaily != 7 || p.KeepWeekly != 4 {
		t.Fatal(p)
	}
	auth := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example"}
	for _, invalid := range []string{`"resolved_idle_hours":-1`, `"resolved_idle_hours":8761`, `"compact_after_days":0`, `"compact_after_days":3651`, `"backup_keep_daily":-1`} {
		f.raw("POST", "/api/disk", strings.NewReader(`{"mode":"settings","policy":`+strings.TrimSuffix(legacy, "}")+","+invalid+"}}"), auth, 400)
	}
	_, thread, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	msg, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", ToolCalls: []model.ToolCall{{ID: "j", Name: "example", Output: strings.Repeat("sample", 500)}}}, nil)
	must(t, err)
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	_, err = conn.Exec("UPDATE messages SET created_at='2020-01-01T00:00:00Z' WHERE id=?", msg.ID)
	must(t, err)
	must(t, conn.Close())
	dir := filepath.Join(f.cfg.DataDir, "backups")
	must(t, os.MkdirAll(dir, 0700))
	stale := filepath.Join(dir, "projects-20200102-030405Z.db")
	must(t, os.WriteFile(stale, []byte("sample"), 0600))
	// A backup failure must prevent every rewrite and any subsequent rotation.
	other := t.TempDir()
	must(t, os.Rename(dir, dir+".saved"))
	must(t, os.Symlink(other, dir))
	req := retentionRequest{Compact: true, Rotate: true, Apply: true}
	if _, err := f.s.monitorRetention(t.Context(), p, req, "scheduled"); err == nil {
		t.Fatal("unsafe backup root")
	}
	got, err := f.store.GetThreadToolCalls(thread.ID, msg.ID)
	must(t, err)
	if got[0].Compacted {
		t.Fatal("compacted without backup")
	}
	must(t, os.Remove(dir))
	must(t, os.Rename(dir+".saved", dir))
	p.CompactEnabled, p.RotateEnabled = true, true
	f.s.disk.policy = p
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.s.monitorDisk(ctx, nil) }()
	defer func() { cancel(); <-done }()
	deadline := time.After(30 * time.Second)
	for {
		f.s.disk.mu.Lock()
		snap, ret := f.s.disk.snapshot, f.s.disk.retention
		f.s.disk.mu.Unlock()
		if snap != nil {
			if ret == nil || ret.Compact.Messages != 0 || ret.Backups.Kept != 1 {
				t.Fatal(ret)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("missing retention snapshot")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale backup retained")
	}
	got, err = f.store.GetThreadToolCalls(thread.ID, msg.ID)
	must(t, err)
	if !got[0].Compacted {
		t.Fatal("compaction not scheduled independently")
	}
}
