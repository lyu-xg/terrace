package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const reportPath = "/ops/hygiene/report"

func TestOperatorHygieneSSOAndPrivacy(t *testing.T) {
	t.Setenv("TERRACE_REQUIRE_SSO", "1")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = config.Load().RequireSSO
		c.TrustedProxies = []string{"127.0.0.1/32"}
	}, "")
	p, coord, err := f.store.CreateProject(model.Project{Name: "example-title", WorkspacePath: t.TempDir()})
	must(t, err)
	other, foreign, err := f.store.CreateProject(model.Project{Name: "other-title", WorkspacePath: t.TempDir()})
	must(t, err)
	for _, id := range []string{p.ID, other.ID} {
		_, err = f.store.UpsertMemory(id, "notes", "example-key", "private-memory", "", model.MemoryPatch{})
		must(t, err)
	}
	_, err = f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: coord.ID, AdapterID: "fixture", ConversationID: "chat", ConversationKind: "direct"}, false)
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{ThreadID: coord.ID, Role: "assistant", Content: "private-message", Usage: map[string]any{"context_tokens": 90}}, nil)
	must(t, err)
	tokens, window := 90, 100
	_, err = f.store.UpdateThread(coord.ID, model.ThreadPatch{ContextTokens: &tokens, ContextWindow: &window})
	must(t, err)
	dir := filepath.Join(f.cfg.DataDir, "backups", "nested")
	must(t, os.MkdirAll(dir, 0700))
	must(t, os.WriteFile(filepath.Join(dir, "copy"), []byte("fixture"), 0600))
	must(t, os.Symlink(f.cfg.DBPath, filepath.Join(dir, "link")))
	f.raw("GET", reportPath, nil, nil, http.StatusForbidden)
	req := httptest.NewRequest("GET", reportPath, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-SSO-User", "fixture")
	req.Header.Set("X-SSO-Sub", "subject")
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, req)
	eq(t, w.Code, http.StatusNotFound)
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	op.expect(t, "POST", reportPath, nil, 405)
	op.expect(t, "GET", reportPath+"?project=missing", nil, 404)
	op.expect(t, "GET", reportPath+"?keys=nope", nil, 400)
	op.expect(t, "GET", reportPath+"?project=%ZZ", nil, 400)
	op.expect(t, "GET", reportPath+"?project=", nil, 400)
	op.expect(t, "GET", reportPath+"?project="+p.ID+"&project="+other.ID, nil, 400)
	data := op.expect(t, "GET", reportPath, nil, 200)
	for _, bad := range []string{"example-title", "example-key", "private-memory", "private-message", p.WorkspacePath} {
		if strings.Contains(string(data), bad) {
			t.Fatalf("default report leaked %s", bad)
		}
	}
	all := decodeResponse[model.HygieneReport](t, data)
	eq(t, len(all.Projects), 2)
	info := all.Instance
	eq(t, info.Version, f.s.version)
	eq(t, info.Schema, 54)
	eq(t, info.BackupsBytes, int64(7))
	if info.DBBytes <= 0 || info.WALBytes <= 0 || info.FreelistBytes < 0 {
		t.Fatalf("sizes %+v", info)
	}
	data = op.expect(t, "GET", reportPath+"?project="+p.ID+"&keys=1&titles=true", nil, 200)
	for _, bad := range []string{other.ID, foreign.ID, "other-title", "private-memory", "private-message", p.WorkspacePath} {
		if strings.Contains(string(data), bad) {
			t.Fatalf("scoped report leaked %s", bad)
		}
	}
	report := decodeResponse[model.HygieneReport](t, data)
	eq(t, len(report.Projects), 1)
	project := report.Projects[0]
	eq(t, project.ProjectID, p.ID)
	eq(t, project.Title, p.Name)
	eq(t, project.Memory.Live, 1)
	eq(t, project.Memory.Keys[0], "example-key")
	eq(t, len(project.Threads), 1)
	th := project.Threads[0]
	eq(t, th.Title, coord.Title)
	eq(t, th.ChannelBound, true)
	eq(t, th.Pressure, "critical")
	eq(t, th.Burn24h, int64(90))
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer conn.Close()
	var writes int
	must(t, conn.QueryRow("SELECT (SELECT count(*) FROM channel_outbox)+(SELECT count(*) FROM notifications)").Scan(&writes))
	eq(t, writes, 0)
}

func TestHygieneDoneWorkerReadOnlyChecks(t *testing.T) {
	f, p, worker := reviewFixture(t, "")
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer conn.Close()
	exec := func(query string, args ...any) { t.Helper(); _, err := conn.Exec(query, args...); must(t, err) }
	old := time.Now().UTC().Add(-9 * 24 * time.Hour).Format(time.RFC3339Nano)
	exec("UPDATE threads SET status='done' WHERE id=?", worker.ID)
	exec(`INSERT INTO messages(id,thread_id,role,created_at) VALUES('prior',?,'assistant',?)`, worker.ID, old)
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	get := func() model.HygieneWorkers {
		t.Helper()
		data := op.expect(t, "GET", reportPath+"?project="+p.Project.ID, nil, 200)
		if strings.Contains(string(data), worker.GitDir()) {
			t.Fatal("checkout path leaked")
		}
		return decodeResponse[model.HygieneReport](t, data).Projects[0].DoneWorkers
	}
	report := get()
	eq(t, report.Unresolved, 1)
	eq(t, report.Eligible, 1)
	eq(t, int(report.List[0].ActivityAgeDays), 9)
	file := filepath.Join(worker.GitDir(), "change")
	must(t, os.WriteFile(file, []byte("one"), 0600))
	eq(t, get().SkippedByReason["dirty_worktree"], 1)
	gitReviewTest(t, worker.GitDir(), "add", "change")
	eq(t, get().SkippedByReason["dirty_worktree"], 1)
	head := reviewCommit(t, worker.GitDir(), "change", "two")
	eq(t, get().SkippedByReason["unmerged_branch"], 1)
	gitReviewTest(t, worker.GitDir(), "update-ref", "refs/remotes/example/topic", head)
	eq(t, get().Eligible, 1)
	exec(`INSERT INTO thread_requests(id,project_id,thread_id,kind,owner,question,created_at,updated_at)
	 VALUES('request',?,?,'review','user','example',?,?)`, p.Project.ID, worker.ID, old, old)
	eq(t, get().SkippedByReason["open_request"], 1)
	exec("UPDATE thread_requests SET status='completed',updated_at=? WHERE id='request'", time.Now().UTC().Format(time.RFC3339Nano))
	eq(t, get().SkippedByReason["cooldown"], 1)
	exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<201)
	 INSERT INTO threads(id,project_id,title,workdir,created_at,updated_at,status)
	 SELECT 'w'||i,?,'Example','',?,?,'done' FROM seq`, p.Project.ID, old, old)
	exec(`INSERT INTO messages(id,thread_id,role,created_at)
	 SELECT 'm-'||id,id,'assistant',? FROM threads WHERE project_id=? AND id LIKE 'w%'`, old, p.Project.ID)
	report = get()
	eq(t, len(report.List), 200)
	eq(t, report.Eligible, 201)
	eq(t, report.Unresolved, 202)
	saved, err := f.store.GetThread(worker.ID)
	must(t, err)
	eq(t, saved.Status, "done")
	eq(t, gitReviewTest(t, worker.GitDir(), "rev-parse", "HEAD"), head)
}
