package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const (
	hygienePolicyPath = "/api/hygiene/policy"
	hygieneWebPath    = "/api/hygiene/resolve-done"
	hygieneOpsPath    = "/ops/hygiene/resolve-done"
)

func hygieneSQL(t *testing.T, f *fixture) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestHygieneResolveOwnerBoundary(t *testing.T) {
	for _, sso := range []bool{false, true} {
		t.Setenv("TERRACE_OWNER_SUBJECT", "sso:fixture")
		f := setup(t, func(c *config.Config) {
			c.RequireSSO = sso
			c.TrustedProxies = []string{"127.0.0.1/32"}
		}, "")
		h := map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:other", "Origin": f.web.URL}
		for method, path := range map[string]string{"GET": hygienePolicyPath, "PATCH": hygienePolicyPath, "POST": hygieneWebPath} {
			f.raw(method, path, strings.NewReader("{}"), nil, 403)
			f.raw(method, path, strings.NewReader("{}"), h, 403)
		}
		h["X-SSO-Sub"] = "sso:fixture"
		if !sso {
			f.raw("POST", hygieneWebPath, strings.NewReader(`{"apply":true}`), h, 403)
			continue
		}
		op := fakeAdapter{f.s.OperatorHandler(), ""}
		op.expect(t, "GET", hygienePolicyPath, nil, 404)
		op.expect(t, "POST", hygieneWebPath, response{}, 404)
		op.expect(t, "GET", hygieneOpsPath, nil, 405)
		op.expect(t, "POST", hygieneOpsPath, response{"project_id": "unknown"}, 404)
		op.expect(t, "POST", hygieneOpsPath, response{"project_id": "  "}, 400)
		op.expect(t, "POST", hygieneOpsPath, response{"project_id": nil, "apply": true}, 400)
		op.expect(t, "POST", hygieneOpsPath, response{"thread_ids": nil, "apply": true}, 400)
		// The Web mux has no operator route, even for an authenticated owner.
		req := httptest.NewRequest("POST", f.web.URL+hygieneOpsPath, strings.NewReader("{}"))
		req.RemoteAddr = "127.0.0.1:1234"
		for key, value := range h {
			req.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, req)
		eq(t, w.Code, 404)
		f.raw("POST", hygieneWebPath, strings.NewReader(`{"older_than_days":1}`), h, 400)
		f.raw("POST", hygieneWebPath, strings.NewReader(`{"actor":"operator-uds"}`), h, 400)
		data, _ := f.raw("GET", hygienePolicyPath, nil, h, 200)
		eq(t, decodeResponse[model.HygienePolicy](t, data).DoneWorkers, model.DefaultDoneWorkerPolicy())
		f.raw("PATCH", hygienePolicyPath, strings.NewReader(`{"done_workers":{"auto":true,"cooldown_days":0}}`), h, 400)
		f.raw("PATCH", hygienePolicyPath, strings.NewReader(`{"projects":{"example":{"max_per_run":-1}}}`), h, 400)
		f.raw("POST", hygieneWebPath, strings.NewReader("{}"), h, 200)
	}
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
	}, "")
	f.raw("GET", hygienePolicyPath, nil, map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:owner"}, 403)
}

func TestHygieneResolveApplyAutoAndAudit(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:owner")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
	}, "")
	h := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:owner", "Origin": f.web.URL}
	conn := hygieneSQL(t, f)
	p, coord, err := f.store.CreateProject(model.Project{Name: "Meadow", WorkspacePath: t.TempDir()})
	must(t, err)
	other, _, err := f.store.CreateProject(model.Project{Name: "Grove", WorkspacePath: t.TempDir()})
	must(t, err)
	_, err = f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: coord.ID, AdapterID: "sample", ConversationID: "room", ConversationKind: "direct"}, false)
	must(t, err)
	for id, age := range map[string]int{"first": 15, "second": 12, "third": 10, "recent": 2, "open": 14, "foreign": 30} {
		project := p.ID
		if id == "foreign" {
			project = other.ID
		}
		_, err := f.store.CreateThread(model.Thread{ID: id, ProjectID: project, Status: "done", RemoteSessionID: "session", LastSummary: "summary", UnreadCount: 3})
		must(t, err)
		old := time.Now().UTC().AddDate(0, 0, -age).Format(time.RFC3339Nano)
		_, err = conn.Exec(`INSERT INTO messages(id,thread_id,role,created_at,content) VALUES(?,?,'assistant',?,'private text')`, "m-"+id, id, old)
		must(t, err)
		if id == "open" {
			_, err = conn.Exec(`INSERT INTO thread_requests(id,project_id,thread_id,kind,owner,question,created_at,updated_at)
			 VALUES('request',?,?,'review','user','question',?,?)`, project, id, old, old)
			must(t, err)
		}
	}
	manifest := filepath.Join(f.cfg.DataDir, "housekeeping", "manifest.jsonl")
	policyPath := filepath.Join(f.cfg.DataDir, hygieneFile)
	f.s.autoResolveDone(t.Context())
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	read := func(body response) model.DoneWorkerReport {
		t.Helper()
		raw := op.expect(t, "POST", hygieneOpsPath, body, 200)
		for _, bad := range []string{other.ID, "foreign", "private text", "session", p.WorkspacePath} {
			if bytes.Contains(raw, []byte(bad)) {
				t.Fatalf("leaked %q", bad)
			}
		}
		return decodeResponse[model.DoneWorkerReport](t, raw)
	}
	preview := read(response{"project_id": p.ID})
	eq(t, preview.DryRun, true)
	eq(t, preview.Eligible, 3)
	eq(t, preview.SkippedByReason["cooldown"], 1)
	eq(t, preview.SkippedByReason["open_request"], 1)
	eq(t, preview.Workers[0].Note, "shared: no file operations")
	eq(t, read(response{"project_id": p.ID, "older_than_days": 1}).Eligible, 4)
	for _, path := range []string{manifest, policyPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("preview created %s", path)
		}
	}
	save := func(body response) {
		t.Helper()
		b, err := json.Marshal(body)
		must(t, err)
		f.raw("PATCH", hygienePolicyPath, bytes.NewReader(b), h, 200)
	}
	save(response{"done_workers": response{"max_per_run": 1}, "projects": response{other.ID: response{"auto": false}}})
	r := read(response{"apply": true, "project_id": p.ID})
	eq(t, r.Resolved, 1)
	eq(t, r.SkippedByReason["max_per_run"], 2)
	th, err := f.store.GetThread("first")
	must(t, err)
	eq(t, th.Status, "resolved")
	eq(t, th.UnreadCount, 0)
	eq(t, th.LastReadMessageID, "m-first")
	eq(t, th.LastSummary, "summary")
	eq(t, th.RemoteSessionID, "session")
	for _, path := range []string{manifest, policyPath} {
		info, err := os.Stat(path)
		must(t, err)
		eq(t, info.Mode().Perm(), os.FileMode(0600))
	}
	data, err := os.ReadFile(manifest)
	must(t, err)
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	eq(t, len(lines), 5)
	for i, line := range lines {
		row := decodeResponse[map[string]string](t, line)
		eq(t, row["actor"], "operator-uds")
		eq(t, row["project_id"], p.ID)
		eq(t, row["thread_id"], r.Workers[i].ThreadID)
		eq(t, row["reason"], r.Workers[i].Reason)
		eq(t, row["decision"], r.Workers[i].Decision)
		_, err = time.Parse(time.RFC3339Nano, row["timestamp"])
		must(t, err)
	}
	body, _ := json.Marshal(response{"apply": true, "project_id": p.ID, "thread_ids": []string{"third"}})
	data, _ = f.raw("POST", hygieneWebPath, bytes.NewReader(body), h, 200)
	eq(t, decodeResponse[model.DoneWorkerReport](t, data).Resolved, 1)
	save(response{"done_workers": response{"auto": true}})
	f.s.autoResolveDone(t.Context())
	for id, want := range map[string]string{"first": "resolved", "second": "resolved", "third": "resolved", "foreign": "done", "recent": "done", "open": "done"} {
		th, err := f.store.GetThread(id)
		must(t, err)
		eq(t, th.Status, want)
	}
	data, err = os.ReadFile(manifest)
	must(t, err)
	for _, actor := range []string{"owner-sso", "auto"} {
		if !strings.Contains(string(data), `"actor":"`+actor+`"`) {
			t.Fatalf("missing %s", actor)
		}
	}
	if bytes.Contains(data, []byte("foreign")) {
		t.Fatal("override ignored")
	}
	var n int
	must(t, conn.QueryRow("SELECT (SELECT count(*) FROM channel_outbox)+(SELECT count(*) FROM notifications)").Scan(&n))
	eq(t, n, 0)
}

func TestHygieneResolveWorktreeSafety(t *testing.T) {
	f, p, w := reviewFixture(t, "")
	conn := hygieneSQL(t, f)
	_, err := conn.Exec("UPDATE threads SET status='done' WHERE id=?", w.ID)
	must(t, err)
	_, err = conn.Exec("INSERT INTO messages(id,thread_id,role,created_at) VALUES('m',?,'assistant','2000-01-01T00:00:00Z')", w.ID)
	must(t, err)
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	check := func(reason string) {
		t.Helper()
		raw := op.expect(t, "POST", hygieneOpsPath, response{"apply": true, "project_id": p.Project.ID}, 200)
		r := decodeResponse[model.DoneWorkerReport](t, raw)
		eq(t, len(r.Workers), 1)
		eq(t, r.Workers[0].Reason, reason)
		if reason != "eligible" {
			eq(t, r.Resolved, 0)
		} else {
			eq(t, r.Resolved, 1)
		}
	}
	policy := model.HygienePolicy{DoneWorkers: model.DefaultDoneWorkerPolicy(), StaleTopics: model.DefaultStaleTopicPolicy()}
	policy.DoneWorkers.IncludeWorktreeWorkers = false
	must(t, saveDiskJSON(f.cfg.DataDir, hygieneFile, policy))
	check("worktree_excluded")
	policy.DoneWorkers.IncludeWorktreeWorkers = true
	must(t, saveDiskJSON(f.cfg.DataDir, hygieneFile, policy))
	dir := w.GitDir()
	gitReviewTest(t, p.Project.WorkspacePath, "worktree", "lock", dir)
	check("locked")
	gitReviewTest(t, p.Project.WorkspacePath, "worktree", "unlock", dir)
	marker := filepath.Join(gitReviewTest(t, dir, "rev-parse", "--absolute-git-dir"), "MERGE_HEAD")
	must(t, os.WriteFile(marker, []byte(gitReviewTest(t, dir, "rev-parse", "HEAD")+"\n"), 0600))
	check("git_op_in_progress")
	must(t, os.Remove(marker))
	must(t, os.WriteFile(filepath.Join(dir, "file"), []byte("one"), 0600))
	check("dirty_worktree")
	gitReviewTest(t, dir, "add", "file")
	check("dirty_worktree")
	head := reviewCommit(t, dir, "file", "two")
	check("unmerged_branch")
	gitReviewTest(t, dir, "update-ref", "refs/remotes/sample/worker", head)
	check("eligible")
	eq(t, gitReviewTest(t, dir, "rev-parse", "HEAD"), head)
	th, err := f.store.GetThread(w.ID)
	must(t, err)
	eq(t, th.WorktreeCleaned, false)
}

func TestStaleTopicPolicyPreviewAndAuto(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:fixture")
	f := setup(t, func(c *config.Config) { c.RequireSSO = true; c.TrustedProxies = []string{"127.0.0.1/32"} }, "")
	h := map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:fixture", "Origin": f.web.URL}
	const web = "/api/hygiene/resolve-stale-topics"
	const ops = "/ops/hygiene/resolve-stale-topics"
	f.raw("POST", web, strings.NewReader("{}"), nil, 403)
	f.raw("POST", web, strings.NewReader(`{"older_than_days":1}`), h, 400)
	f.raw("POST", web, strings.NewReader(`{"apply":true,"thread_ids":null}`), h, 400)
	path := filepath.Join(f.cfg.DataDir, hygieneFile)
	must(t, os.WriteFile(path, []byte(`{"other":{"enabled":true},"done_workers":{"cooldown_days":12},"projects":{"sample":{"auto":true}}}`), 0600))
	p, _, err := f.s.readHygienePolicy()
	must(t, err)
	eq(t, p.StaleTopics, model.DefaultStaleTopicPolicy())
	eq(t, p.ForProject("sample").Auto, true)
	for _, bad := range []string{`{"stale_topics":{"cooldown_days":0}}`, `{"stale_topics":{"max_per_run":10001}}`, `{"projects":{"sample":{"stale_topics":{"cooldown_days":3651}}}}`} {
		f.raw("PATCH", hygienePolicyPath, strings.NewReader(bad), h, 400)
	}
	f.raw("PATCH", hygienePolicyPath, strings.NewReader(`{"stale_topics":{"max_per_run":1}}`), h, 200)
	f.raw("PATCH", hygienePolicyPath, strings.NewReader(`{"done_workers":{"auto":false}}`), h, 200)
	p, doc, err := f.s.readHygienePolicy()
	must(t, err)
	eq(t, p.StaleTopics.MaxPerRun, 1)
	eq(t, p.StaleTopics.CooldownDays, 7)
	eq(t, p.DoneWorkers.CooldownDays, 12)
	eq(t, p.ForProject("sample").Auto, true)
	eq(t, string(doc["other"]), `{"enabled":true}`)
	project, base, err := f.store.CreateProject(model.Project{Name: "Desk", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: project.ID, ThreadID: base.ID, AdapterID: "mock", ConversationID: "chat", ConversationKind: "group", TopicMode: "per_topic"}, false)
	must(t, err)
	conn := hygieneSQL(t, f)
	for _, id := range []string{"first", "second"} {
		_, err = f.store.CreateThread(model.Thread{ID: id, ProjectID: project.ID, Role: "coordinator", Title: id})
		must(t, err)
		_, err = conn.Exec("INSERT INTO channel_keys VALUES(?,'root',?,?,'')", b.ID, id, id)
		must(t, err)
		_, err = conn.Exec("INSERT INTO messages(id,thread_id,role,created_at) VALUES(?,?,'assistant','2000-01-01T00:00:00Z')", "m-"+id, id)
		must(t, err)
	}
	manifest := filepath.Join(f.cfg.DataDir, "housekeeping", "manifest.jsonl")
	f.s.autoResolveStaleTopics(t.Context())
	if _, err := os.Stat(manifest); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	data, _ := f.raw("POST", web, strings.NewReader("{}"), h, 200)
	preview := decodeResponse[model.StaleTopicReport](t, data)
	eq(t, preview.DryRun, true)
	eq(t, preview.Eligible, 1)
	eq(t, preview.SkippedByReason["max_per_run"], 1)
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	op.expect(t, "POST", ops, response{"older_than_days": 0}, 400)
	data = op.expect(t, "POST", ops, response{"older_than_days": 1, "project_id": project.ID}, 200)
	eq(t, decodeResponse[model.StaleTopicReport](t, data).Eligible, 1)
	report, err := f.s.orch.HygieneReport(t.Context(), model.HygieneOptions{Policy: p, ProjectID: project.ID})
	must(t, err)
	eq(t, report.Projects[0].StaleTopics.Eligible, 2)
	data, _ = f.raw("POST", web, strings.NewReader(`{"apply":true,"thread_ids":["second"]}`), h, 200)
	applied := decodeResponse[model.StaleTopicReport](t, data)
	eq(t, applied.Resolved, 1)
	eq(t, applied.SkippedByReason["not_previewed"], 1)
	patchProject := func(value any) model.HygienePolicy {
		t.Helper()
		body, err := json.Marshal(response{"projects": response{project.ID: value}})
		must(t, err)
		raw, _ := f.raw("PATCH", hygienePolicyPath, bytes.NewReader(body), h, 200)
		return decodeResponse[model.HygienePolicy](t, raw)
	}
	patchProject(response{"cooldown_days": 23, "stale_topics": response{"cooldown_days": 11}})
	body, err := json.Marshal(response{"projects": response{project.ID: response{"stale_topics": response{"auto": true}}}})
	must(t, err)
	f.raw("PATCH", hygienePolicyPath, bytes.NewReader(body), h, 200)
	p, _, err = f.s.readHygienePolicy()
	must(t, err)
	eq(t, p.ForProject("sample").Auto, true)
	eq(t, p.ForProject(project.ID).CooldownDays, 23)
	eq(t, p.ForProjectTopics(project.ID).CooldownDays, 11)
	p = patchProject(response{"cooldown_days": 24})
	eq(t, p.ForProjectTopics(project.ID).Auto, true)
	before, err := os.ReadFile(manifest)
	must(t, err)
	_, err = conn.Exec("UPDATE messages SET created_at='2099-01-01T00:00:00Z' WHERE thread_id='first'")
	must(t, err)
	f.s.autoResolveStaleTopics(t.Context())
	skipped, err := os.ReadFile(manifest)
	must(t, err)
	eq(t, string(skipped), string(before))
	_, err = conn.Exec("UPDATE messages SET created_at='2000-01-01T00:00:00Z' WHERE thread_id='first'")
	must(t, err)
	f.s.autoResolveStaleTopics(t.Context())
	p = patchProject(response{"stale_topics": nil})
	eq(t, p.ForProjectTopics(project.ID), p.StaleTopics)
	eq(t, p.ForProject(project.ID).CooldownDays, 24)
	p = patchProject(nil)
	eq(t, len(p.Projects), 1)
	eq(t, p.ForProject("sample").Auto, true)
	cleared, _ := f.raw("PATCH", hygienePolicyPath, strings.NewReader(`{"projects":{}}`), h, 200)
	eq(t, len(decodeResponse[model.HygienePolicy](t, cleared).Projects), 0)
	first, err := f.store.GetThread("first")
	must(t, err)
	eq(t, first.Status, "resolved")
	info, err := os.Stat(manifest)
	must(t, err)
	eq(t, info.Mode().Perm(), os.FileMode(0600))
	audit, err := os.ReadFile(manifest)
	must(t, err)
	lines := bytes.Split(bytes.TrimSpace(audit), []byte("\n"))
	eq(t, len(lines), 3)
	for i, line := range lines {
		var row map[string]any
		must(t, json.Unmarshal(line, &row))
		eq(t, row["kind"], any("stale_topic"))
		if i == 2 {
			eq(t, row["actor"], any("auto"))
			eq(t, row["decision"], any("resolved"))
		}
	}
}
