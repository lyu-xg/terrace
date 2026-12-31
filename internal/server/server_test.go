package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/usage"
	"github.com/lyu-xg/terrace/internal/worktree"
	"golang.org/x/sys/unix"
)

type fixture struct {
	t     *testing.T
	s     *Server
	web   *httptest.Server
	cfg   *config.Config
	store *db.Database
	bus   *orchestrator.EventBus
	wm    *worktree.Manager
	run   *testDriver
}

func setup(t *testing.T, configure func(*config.Config), devStatic string) *fixture {
	t.Helper()
	return setupWithSigner(t, configure, devStatic, nil)
}

func setupWithSigner(t *testing.T, configure func(*config.Config), devStatic string, signer *identity.Signer) *fixture {
	t.Helper()
	cfg := &config.Config{FileScope: "workspace", WorkspaceScanRoot: t.TempDir(), CodexBin: "/bin/sh"}
	cfg.SetDataDir(t.TempDir())
	must(t, cfg.EnsureDataDirs())
	if configure != nil {
		configure(cfg)
	}
	store, err := db.Open(cfg.DBPath, cfg.MemoryDir)
	must(t, err)
	bus, wm := orchestrator.NewEventBus(), &worktree.Manager{}
	d := &testDriver{
		started: make(chan model.TurnRequest, 8), finish: make(chan string, 8),
		releaseStop: make(chan struct{}, 1),
	}
	orch := orchestrator.New(orchestrator.Options{
		TurnSigner:    signer,
		ApprovalCards: cfg.RequireSSO && len(cfg.TrustedProxies) > 0,
		Store:         store, Worktrees: wm, Bus: bus, UnrestrictedAgents: cfg.UnrestrictedAgents, DefaultModelForDriver: cfg.DefaultModelForDriver,
		IsDriverDisabled:    cfg.IsDriverDisabled,
		ValidateModelEffort: cfg.IsValidModelEffort,
		Drivers:             func(string) (model.AgentDriver, error) { return d, nil },
		DataDirs: orchestrator.DataDirs{
			CtxDir: cfg.CtxDir, MemoryDir: cfg.MemoryDir, WorktreesDir: cfg.WorktreesDir,
			LibraryDir: cfg.LibraryDir, NotesDir: cfg.NotesDir, UploadsDir: cfg.UploadsDir, HubSockPath: cfg.HubSockPath,
		},
	})
	fed, err := NewFederation(cfg, store)
	must(t, err)
	handler, err := New(Options{Config: cfg, Store: store, Orchestrator: orch, Worktrees: wm, Bus: bus, DevStaticDir: devStatic, Federation: fed})
	must(t, err)
	web := httptest.NewServer(handler)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		must(t, handler.Shutdown(ctx))
		web.Close()
		must(t, orch.StopHubServer(ctx))
		must(t, store.Close())
	})
	return &fixture{t, handler, web, cfg, store, bus, wm, d}
}

type testDriver struct {
	run         func(context.Context, model.TurnRequest, func(model.DriverEvent)) error
	steers      chan string
	draft       string
	started     chan model.TurnRequest
	finish      chan string
	releaseStop chan struct{}
	usage       map[string]any
}

func (*testDriver) Name() string                { return "codex" }
func (d *testDriver) SupportsNativeSteer() bool { return d.steers != nil }
func (d *testDriver) SteerActiveTurn(ctx context.Context, _ string, prompt string) (bool, error) {
	if d.steers == nil {
		return false, nil
	}
	select {
	case d.steers <- prompt:
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
func (d *testDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	if d.run != nil {
		return d.run(ctx, req, emit)
	}
	emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "old-session"}})
	if req.Role != "chat" {
		emit(model.DriverEvent{Type: "tool_start", Data: map[string]any{
			"id": "t1", "name": "read", "parameters": map[string]any{"Path": "plan.md"}, "input": map[string]any{"path": "plan.md"},
		}})
	}
	draft := d.draft
	if draft != "" {
		emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": draft}})
	}
	select {
	case d.started <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case text := <-d.finish:
		if req.Role != "chat" {
			emit(model.DriverEvent{Type: "tool_done", Data: map[string]any{
				"id": "t1", "output": "tool output", "error": map[string]any{"message": "tool error"}, "duration_seconds": 0.5,
			}})
		}
		emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": text}})
		if d.usage != nil {
			emit(model.DriverEvent{Type: "usage", Data: d.usage})
		}
		done := model.DriverEvent{Type: "done"}
		if draft != "" {
			// A native steer can leave the earlier output in done.response.
			done.Data = map[string]any{"response": draft + "\n\n" + text}
		} else if req.ChannelBound {
			done.Data = map[string]any{"response": text}
		}
		emit(done)
		return nil
	case <-ctx.Done():
		if req.Prompt == "write on stop" {
			<-d.releaseStop
			return os.WriteFile(filepath.Join(req.Workdir, "late.txt"), []byte("written while cancelling"), 0644)
		}
		return ctx.Err()
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func eq[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func decodeResponse[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	must(t, json.Unmarshal(data, &v))
	return v
}

func (f *fixture) request(method, path string, body any, status int) []byte {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		must(f.t, err)
		reader = bytes.NewReader(data)
	}
	data, _ := f.raw(method, path, reader, nil, status)
	return data
}

func (f *fixture) raw(method, path string, body io.Reader, headers map[string]string, status int) ([]byte, http.Header) {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), method, f.web.URL+path, body)
	must(f.t, err)
	for key, val := range headers {
		req.Header.Set(key, val)
	}
	res, err := f.web.Client().Do(req)
	must(f.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	must(f.t, err)
	if res.StatusCode != status {
		f.t.Fatalf("%s %s returned %d, want %d: %.400s", method, path, res.StatusCode, status, data)
	}
	if status >= 400 && !bytes.Contains(data, []byte(`"detail"`)) {
		f.t.Fatalf("%s %s missing JSON error: %.400s", method, path, data)
	}
	return data, res.Header
}

type projectResult struct {
	Project     model.Project `json:"project"`
	Coordinator model.Thread  `json:"coordinator"`
}

func (f *fixture) project(name, path string) projectResult {
	f.t.Helper()
	return decodeResponse[projectResult](f.t, f.request("POST", "/api/projects", response{
		"name": name, "workspace_path": path,
	}, http.StatusOK))
}

func (f *fixture) ws(headers http.Header) *websocket.Conn {
	f.t.Helper()
	conn := f.dialWS("", headers)
	event(f.t, conn, "ws.hello", nil)
	return conn
}

func (f *fixture) dialWS(query string, headers http.Header) *websocket.Conn {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 4*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, strings.Replace(f.web.URL, "http", "ws", 1)+"/ws"+query, &websocket.DialOptions{HTTPHeader: headers})
	must(f.t, err)
	f.t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func event(t *testing.T, conn *websocket.Conn, kind string, matches func(response) bool) model.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		var e model.Event
		must(t, wsjson.Read(ctx, conn, &e))
		if e.Type == kind && (matches == nil || matches(e.Data)) {
			return e
		}
	}
}

func receiveRun(t *testing.T, d *testDriver) model.TurnRequest {
	t.Helper()
	select {
	case req := <-d.started:
		return req
	case <-time.After(4 * time.Second):
		t.Fatal("driver did not start")
		return model.TurnRequest{}
	}
}

func setFixtureGitIdentity(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_AUTHOR_NAME", "Terrace Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Terrace Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

func TestWorktreeSettingsPrepareBeforeWorkerStarts(t *testing.T) {
	setFixtureGitIdentity(t)
	f := setup(t, nil, "")
	project := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "Prepared", "workspace_path": "prepared", "create_workspace": true,
		"worktree_copy_paths": []string{".env"}, "worktree_setup_cmd": "test -f .env && touch setup-ran",
	}, 200)).Project
	if !slices.Equal(project.WorktreeCopyPaths, []string{".env"}) || project.WorktreeSetupCmd == "" {
		t.Fatalf("worktree settings were not returned: %+v", project)
	}
	must(t, os.WriteFile(filepath.Join(project.WorkspacePath, ".gitignore"), []byte(".env\n"), 0600))
	if result := f.wm.CommitWorktree(project.WorkspacePath, "ignore local file"); !result.OK {
		t.Fatalf("commit fixture .gitignore: %s", result.Error)
	}
	const testValue = "test-only env value"
	must(t, os.WriteFile(filepath.Join(project.WorkspacePath, ".env"), []byte(testValue), 0600))
	path := "/api/projects/" + project.ID
	f.request("PATCH", path, response{"worktree_copy_paths": []string{"**/.env"}}, 400)
	f.request("POST", path+"/threads", response{
		"title": "Prepared", "brief": "Run with setup", "workspace_mode": "worktree",
	}, 200)
	run := receiveRun(t, f.run)
	_, err := os.Stat(filepath.Join(run.Workdir, "setup-ran"))
	must(t, err)
	copied, err := os.ReadFile(filepath.Join(run.Workdir, ".env"))
	must(t, err)
	eq(t, string(copied), testValue)
	f.run.finish <- "done"

	f.request("PATCH", path, response{"worktree_setup_cmd": "cat .env >&2; exit 3"}, 200)
	body := f.request("POST", path+"/threads", response{
		"title": "Preparation failure", "brief": "This must never start", "workspace_mode": "worktree",
	}, http.StatusConflict)
	failure := decodeResponse[response](t, body)
	eq(t, failure["code"], any("worktree_preparation_failed"))
	eq(t, failure["step"], any("setup"))
	if bytes.Contains(body, []byte(testValue)) || !bytes.Contains(body, []byte("exit status 3")) {
		t.Fatalf("unexpected redacted setup failure: %s", body)
	}
	select {
	case req := <-f.run.started:
		t.Fatalf("unprepared worker was started: %s", req.ThreadID)
	default:
	}
	threads, err := f.store.ListThreads(project.ID)
	must(t, err)
	eq(t, len(threads), 2)
	checkouts, err := os.ReadDir(filepath.Join(f.cfg.WorktreesDir, project.ID))
	must(t, err)
	eq(t, len(checkouts), 1)

	other := f.project("Same repository, separate settings", project.WorkspacePath).Project
	eq(t, len(other.WorktreeCopyPaths), 0)
	thread := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", "/api/projects/"+other.ID+"/threads", response{
		"title": "No preparation", "workspace_mode": "worktree", "auto_start": false,
	}, 200)).Thread
	if _, err := os.Stat(filepath.Join(thread.Workdir, ".env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("separate project inherited copied files: %v", err)
	}
}

func TestRESTWebSocketWorkflow(t *testing.T) {
	setFixtureGitIdentity(t)
	f := setup(t, nil, "")
	f.web.Client().Timeout = 15 * time.Second
	defer close(f.run.releaseStop)
	ws := f.ws(nil)
	must(t, ws.Write(t.Context(), websocket.MessageText, []byte("ping")))
	root := filepath.Join(f.cfg.WorkspaceScanRoot, "project")
	p := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "Project", "workspace_path": "project", "create_workspace": true,
	}, 200))
	eq(t, p.Project.WorkspacePath, root)
	eq(t, p.Project.CoordinatorDriver, "codex")
	eq(t, p.Project.WorkerModel, f.cfg.DefaultModelForDriver("codex"))
	created := event(t, ws, "project.created", nil)
	eq(t, created.Data["project"].(map[string]any)["id"], any(p.Project.ID))
	base := "/api/projects/" + p.Project.ID

	f.request("POST", "/api/projects", response{
		"name": "Unavailable", "workspace_path": "unused", "create_workspace": true, "worker_driver": "unknown",
	}, 400)
	if _, err := os.Stat(filepath.Join(f.cfg.WorkspaceScanRoot, "unused")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid runtime caused workspace creation: %v", err)
	}
	f.request("POST", base+"/threads", response{"title": "Invalid", "driver": "claude"}, 400)
	f.request("POST", base+"/threads", response{"title": "Invalid", "workspace_mode": "bad"}, 400)

	type threadResult struct{ Thread model.Thread }
	thread := decodeResponse[threadResult](t, f.request("POST", base+"/threads", response{
		"title": "Worker", "workspace_mode": "worktree", "auto_start": false,
	}, 200)).Thread
	if thread.Workdir == root || thread.BranchName == "" {
		t.Fatalf("wrong worktree: %+v", thread)
	}
	event(t, ws, "thread.created", nil)
	path := "/api/threads/" + thread.ID
	f.request("PATCH", path, response{"title": "Workbench"}, 200)
	event(t, ws, "thread.updated", nil)
	f.request("GET", base+"/threads", nil, 200)
	f.request("GET", base, nil, 200)
	f.request("GET", path+"/queue", nil, 200)
	f.request("POST", path+"/messages", response{"content": "hello", "mode": "unknown"}, 400)
	start := decodeResponse[response](t, f.request("POST", path+"/messages", response{"content": "hello"}, 200))
	eq(t, start["action"], any("started"))
	eq(t, receiveRun(t, f.run).ThreadID, thread.ID)
	e := event(t, ws, "message.tool", nil)
	calls := e.Data["tool_calls"].([]any)
	eq(t, calls[0].(map[string]any)["parameters"].(map[string]any)["Path"], any("plan.md"))
	live := decodeResponse[struct {
		Thread   threadView
		Messages []model.Message
	}](t, f.request("GET", path, nil, 200))
	eq(t, live.Thread.IsRunning, true)
	eq(t, *live.Thread.CurrentTool, "read")
	active := live.Messages[len(live.Messages)-1]
	eq(t, active.Status, "streaming")
	eq(t, active.ToolCallsCount, 1)
	eq(t, active.ToolCallsOmitted, false)
	eq(t, len(active.ToolCalls), 1)
	eq(t, active.ToolCalls[0].Name, "read")

	enqueue := func(content string) string {
		p := decodeResponse[response](t, f.request("POST", path+"/messages", response{"content": content, "mode": "queue"}, 200))
		eq(t, p["action"], any("queued"))
		return p["queued_item"].(map[string]any)["id"].(string)
	}
	id := enqueue("queued")
	f.request("PATCH", path+"/queue/"+id, response{"content": "edited"}, 200)
	f.request("PATCH", path+"/queue/"+id, response{"content": " "}, 400)
	idToDelete := enqueue("discard")
	f.request("DELETE", path+"/queue/"+idToDelete, nil, 200)
	f.request("DELETE", path+"/queue/"+idToDelete, nil, 404)
	f.request("POST", path+"/cancel", nil, 200)
	event(t, ws, "thread.updated", func(data response) bool {
		thread := data["thread"].(map[string]any)
		return thread["id"] == live.Thread.ID && thread["status"] != "running"
	})
	eq(t, decodeResponse[response](t, f.request("POST", path+"/queue/run-next", nil, 200))["started"], any(true))
	eq(t, receiveRun(t, f.run).Prompt, "edited")
	steer := enqueue("steer now")
	f.request("POST", path+"/queue/"+steer+"/steer", nil, 200)
	if req := receiveRun(t, f.run); !strings.Contains(req.Prompt, "steer now") {
		t.Fatalf("steered prompt: %q", req.Prompt)
	}
	f.run.finish <- "answer"
	event(t, ws, "thread.updated", func(data response) bool {
		return data["thread"].(map[string]any)["status"] == "done"
	})
	transcript := decodeResponse[struct{ Messages []model.Message }](t, f.request("GET", path+"?include_tool_calls=1", nil, 200))
	last := transcript.Messages[len(transcript.Messages)-1]
	eq(t, last.Content, "answer")
	eq(t, last.ToolCalls[0].Name, "read")
	eq(t, last.ToolCalls[0].Output, "tool output")
	eq(t, last.ToolCalls[0].Error.(map[string]any)["message"], any("tool error"))
	eq(t, last.ToolCalls[0].Input.(map[string]any)["path"], any("plan.md"))
	eq(t, last.ToolCalls[0].Parameters.(map[string]any)["Path"], any("plan.md"))

	export, headers := f.raw("GET", path+"/export", nil, nil, 200)
	if !bytes.Contains(export, []byte("# Workbench (Worker)")) || !strings.HasPrefix(headers.Get("Content-Disposition"), "attachment") {
		t.Fatalf("unexpected export: %s", export)
	}
	must(t, os.WriteFile(filepath.Join(thread.Workdir, "plan.md"), []byte("plan"), 0644))
	diff := decodeResponse[model.DiffSummary](t, f.request("GET", path+"/diff", nil, 200))
	eq(t, diff.Files[0].Path, "plan.md")
	eq(t, decodeResponse[model.GitActionResult](t, f.request("POST", path+"/commit", response{}, 200)).OK, true)
	f.request("POST", path+"/messages", response{"content": "write on stop"}, 200)
	eq(t, receiveRun(t, f.run).Prompt, "write on stop")
	review := f.branchReview(path)
	f.branchRequest(path+"/land", response{"mode": "ff", "expected_head": review.HeadSHA, "expected_base": review.BaseSHA}, 409)
	// The previous commit can leave a "done" update buffered on this socket.
	// Observe this turn starting before waiting for its cancellation to settle.
	threadStatus := func(status string) func(response) bool {
		return func(data response) bool {
			update := data["thread"].(map[string]any)
			return update["id"] == thread.ID && update["status"] == status
		}
	}
	event(t, ws, "thread.updated", threadStatus("running"))
	f.request("POST", path+"/cancel", nil, 200)
	busy := decodeResponse[response](t, f.request("POST", path+"/commit", response{}, http.StatusConflict))
	eq(t, busy["code"], any("thread_busy"))
	f.run.releaseStop <- struct{}{}
	event(t, ws, "message.done", func(data response) bool {
		message := data["message"].(map[string]any)
		return data["thread_id"] == thread.ID && message["status"] == "interrupted"
	})
	event(t, ws, "thread.updated", threadStatus("idle"))
	eq(t, decodeResponse[model.GitActionResult](t, f.request("POST", path+"/commit", response{}, 200)).OK, true)
	review = f.branchReview(path)
	f.branchRequest(path+"/land", response{"mode": "ff", "expected_head": review.HeadSHA, "expected_base": review.BaseSHA}, 200)
	late, err := os.ReadFile(filepath.Join(root, "late.txt"))
	must(t, err)
	eq(t, string(late), "written while cancelling")
	_, err = os.Stat(filepath.Join(root, "plan.md"))
	must(t, err)
	eq(t, decodeResponse[threadResult](t, f.request("POST", path+"/reopen", nil, 200)).Thread.Status, "idle")
	eq(t, decodeResponse[threadResult](t, f.request("POST", path+"/reset", nil, 200)).Thread.RemoteSessionID, "")
	eq(t, decodeResponse[threadResult](t, f.request("POST", path+"/resolve", nil, 200)).Thread.ReadWatermarkSet, true)
	f.request("DELETE", path, nil, 200)
	f.request("GET", path, nil, 404)

	coordinator := p.Coordinator
	session := "resume-old-workspace"
	_, err = f.store.UpdateThread(coordinator.ID, model.ThreadPatch{RemoteSessionID: &session})
	must(t, err)
	f.request("PATCH", base, response{"workspace_path": "moved", "create_workspace": true, "init_git": false}, 200)
	coord, err := f.store.GetThread(coordinator.ID)
	must(t, err)
	eq(t, coord.Workdir, filepath.Join(f.cfg.WorkspaceScanRoot, "moved"))
	eq(t, coord.RemoteSessionID, "")
	f.request("DELETE", base, nil, 200)
	f.request("GET", base, nil, 404)
	f.request("POST", base, nil, 405)
}

func TestProjectsReorderPersistsAndPublishes(t *testing.T) {
	f := setup(t, nil, "")
	ws := f.ws(nil)
	p1 := f.project("First", f.cfg.WorkspaceScanRoot)
	p2 := f.project("Second", f.cfg.WorkspaceScanRoot)
	p3 := f.project("Third", f.cfg.WorkspaceScanRoot)
	type list struct{ Projects []model.Project }
	assertOrder := func(data []byte, ids ...string) {
		t.Helper()
		projects := decodeResponse[list](t, data).Projects
		eq(t, len(projects), len(ids))
		for i := range ids {
			eq(t, projects[i].ID, ids[i])
			eq(t, projects[i].SortOrder, i+1)
		}
	}
	assertOrder(f.request("GET", "/api/projects", nil, 200), p1.Project.ID, p2.Project.ID, p3.Project.ID)
	f.request("PATCH", "/api/projects/"+p1.Project.ID, response{"description": "recent edit"}, 200)
	assertOrder(f.request("GET", "/api/projects", nil, 200), p1.Project.ID, p2.Project.ID, p3.Project.ID)
	path := "/api/projects/reorder"
	assertOrder(f.request("PUT", path, response{"project_ids": []string{p3.Project.ID}}, 200), p3.Project.ID, p1.Project.ID, p2.Project.ID)
	reorder := event(t, ws, "projects.reordered", nil)
	eq(t, reorder.Data["project_ids"].([]any)[0], any(p3.Project.ID))
	f.request("PUT", path, response{"project_ids": []string{p1.Project.ID, p1.Project.ID}}, 400)
	f.request("PUT", path, response{"project_ids": []string{"unknown"}}, 400)
	p4 := f.project("Fourth", f.cfg.WorkspaceScanRoot)
	assertOrder(f.request("GET", "/api/projects", nil, 200), p3.Project.ID, p1.Project.ID, p2.Project.ID, p4.Project.ID)
}

func TestProjectPinPersistsAndPublishes(t *testing.T) {
	f := setup(t, nil, "")
	first := f.project("First", f.cfg.WorkspaceScanRoot).Project
	second := f.project("Second", f.cfg.WorkspaceScanRoot).Project
	ws := f.ws(nil)

	type project struct {
		ID     string
		Pinned *bool
	}
	type result struct {
		Project  project
		Projects []project
	}
	checkPin := func(p project, id string, pinned bool) {
		t.Helper()
		eq(t, p.ID, id)
		if p.Pinned == nil {
			t.Fatal("missing pinned property")
		}
		eq(t, *p.Pinned, pinned)
	}
	path := "/api/projects/" + first.ID
	checkPin(decodeResponse[result](t, f.request("GET", path, nil, 200)).Project, first.ID, false)
	checkPin(decodeResponse[result](t, f.request("GET", "/api/projects", nil, 200)).Projects[0], first.ID, false)

	for _, pinned := range []bool{true, false} {
		checkPin(decodeResponse[result](t, f.request("PATCH", path, response{"pinned": pinned}, 200)).Project, first.ID, pinned)
		updated := event(t, ws, "project.updated", nil).Data["project"].(map[string]any)
		eq(t, updated["id"], any(first.ID))
		eq(t, updated["pinned"], any(pinned))
		checkPin(decodeResponse[result](t, f.request("GET", path, nil, 200)).Project, first.ID, pinned)

		order := []string{second.ID, first.ID}
		projects := decodeResponse[result](t, f.request("PUT", "/api/projects/reorder", response{"project_ids": order}, 200)).Projects
		checkPin(projects[0], second.ID, false)
		checkPin(projects[1], first.ID, pinned)
		projects = decodeResponse[result](t, f.request("GET", "/api/projects", nil, 200)).Projects
		checkPin(projects[0], second.ID, false)
		checkPin(projects[1], first.ID, pinned)
	}
	created := decodeResponse[result](t, f.request("POST", "/api/projects", response{
		"name": "Pinned on creation", "workspace_path": f.cfg.WorkspaceScanRoot, "pinned": true,
	}, 200)).Project
	checkPin(decodeResponse[result](t, f.request("GET", "/api/projects/"+created.ID, nil, 200)).Project, created.ID, true)
}

func TestProjectThemeColorPersistsValidatesAndPublishes(t *testing.T) {
	f := setup(t, nil, "")
	ws := f.ws(nil)

	// Invalid theme_color on POST returns 400.
	for _, invalid := range []any{"chartreuse", "#2563ez", "#123", "var(--accent)", "auto", 123} {
		f.request("POST", "/api/projects", response{
			"name": "Bad Color", "workspace_path": f.cfg.WorkspaceScanRoot, "theme_color": invalid,
		}, 400)
	}

	// Default POST includes explicit theme_color: "" in JSON and project.created WS event.
	defaultRaw := f.request("POST", "/api/projects", response{
		"name": "Default Color", "workspace_path": f.cfg.WorkspaceScanRoot,
	}, 200)
	defaultMap := decodeResponse[map[string]any](t, defaultRaw)["project"].(map[string]any)
	defaultID := defaultMap["id"].(string)
	if color, exists := defaultMap["theme_color"]; !exists || color != "" {
		t.Fatalf("expected explicit empty theme_color on default create, got exists=%v color=%#v", exists, color)
	}
	createdDefaultEvt := event(t, ws, "project.created", nil).Data["project"].(map[string]any)
	eq(t, createdDefaultEvt["id"], any(defaultID))
	eq(t, createdDefaultEvt["theme_color"], any(""))

	// POST with mixed-case/padded valid theme_color trims + lowercases and persists.
	coloredRaw := f.request("POST", "/api/projects", response{
		"name": "Teal Project", "workspace_path": f.cfg.WorkspaceScanRoot, "theme_color": "  TeAl ",
	}, 200)
	coloredProject := decodeResponse[map[string]any](t, coloredRaw)["project"].(map[string]any)
	coloredID := coloredProject["id"].(string)
	eq(t, coloredProject["theme_color"], any("teal"))
	createdColoredEvt := event(t, ws, "project.created", nil).Data["project"].(map[string]any)
	eq(t, createdColoredEvt["id"], any(coloredID))
	eq(t, createdColoredEvt["theme_color"], any("teal"))

	assertColor := func(id, want string) {
		t.Helper()
		for _, path := range []string{"/api/projects/" + id, "/api/projects/" + id + "?summary=1"} {
			got := decodeResponse[map[string]any](t, f.request("GET", path, nil, 200))["project"].(map[string]any)
			color, exists := got["theme_color"]
			if !exists {
				t.Fatalf("GET %s missing theme_color key", path)
			}
			eq(t, color, any(want))
		}
		listed := decodeResponse[map[string]any](t, f.request("GET", "/api/projects", nil, 200))["projects"].([]any)
		for _, item := range listed {
			p := item.(map[string]any)
			if p["id"] == id {
				eq(t, p["theme_color"], any(want))
				return
			}
		}
		t.Fatalf("project %s missing from GET /api/projects", id)
	}
	assertColor(defaultID, "")
	assertColor(coloredID, "teal")

	// PATCH sets normalized color and publishes project.updated WS event.
	patched := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+defaultID, response{
		"theme_color": "  RoSe ",
	}, 200))["project"].(map[string]any)
	eq(t, patched["theme_color"], any("rose"))
	updatedEvt := event(t, ws, "project.updated", nil).Data["project"].(map[string]any)
	eq(t, updatedEvt["id"], any(defaultID))
	eq(t, updatedEvt["theme_color"], any("rose"))
	assertColor(defaultID, "rose")

	// PATCH omitting theme_color does NOT clear existing color.
	kept := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+defaultID, response{
		"description": "preserve rose",
	}, 200))["project"].(map[string]any)
	eq(t, kept["theme_color"], any("rose"))
	keptEvt := event(t, ws, "project.updated", nil).Data["project"].(map[string]any)
	eq(t, keptEvt["theme_color"], any("rose"))
	assertColor(defaultID, "rose")

	// Reorder preserves theme_color in both HTTP response and projects.reordered WS event.
	reordered := decodeResponse[map[string]any](t, f.request("PUT", "/api/projects/reorder", response{
		"project_ids": []string{coloredID, defaultID},
	}, 200))["projects"].([]any)
	eq(t, reordered[0].(map[string]any)["theme_color"], any("teal"))
	eq(t, reordered[1].(map[string]any)["theme_color"], any("rose"))
	reorderedEvt := event(t, ws, "projects.reordered", nil).Data["projects"].([]any)
	eq(t, reorderedEvt[0].(map[string]any)["theme_color"], any("teal"))
	eq(t, reorderedEvt[1].(map[string]any)["theme_color"], any("rose"))

	// Invalid theme_color on PATCH returns 400 and leaves existing color unchanged.
	for _, invalid := range []any{"magenta", "#ff000080", "red;display:none", "ff0000", "auto", 42} {
		f.request("PATCH", "/api/projects/"+defaultID, response{"theme_color": invalid}, 400)
	}
	assertColor(defaultID, "rose")

	for _, color := range []string{"orchid", "#000000", "#ffffff", "#a2b4c6"} {
		updated := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+defaultID, response{
			"theme_color": strings.ToUpper(color),
		}, 200))["project"].(map[string]any)
		eq(t, updated["theme_color"], any(color))
		eq(t, event(t, ws, "project.updated", nil).Data["project"].(map[string]any)["theme_color"], any(color))
		assertColor(defaultID, color)
	}

	// Explicit empty string resets theme_color to Auto ("") and publishes project.updated WS event.
	reset := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+defaultID, response{
		"theme_color": "",
	}, 200))["project"].(map[string]any)
	eq(t, reset["theme_color"], any(""))
	resetEvt := event(t, ws, "project.updated", nil).Data["project"].(map[string]any)
	eq(t, resetEvt["id"], any(defaultID))
	eq(t, resetEvt["theme_color"], any(""))
	assertColor(defaultID, "")
}

func TestWorkspaceCreationAndWorktreeFailure(t *testing.T) {
	f := setup(t, nil, "")
	root := f.cfg.WorkspaceScanRoot
	path := "/api/fs/workspaces"
	route := func(n string, status int) workspaceInfo {
		t.Helper()
		data := f.request("POST", path, response{"path": n}, status)
		return decodeResponse[struct{ Workspace workspaceInfo }](t, data).Workspace
	}
	target := route("group/repo", 200)
	eq(t, target.Path, filepath.Join(root, "group", "repo"))
	eq(t, target.Created, true)
	eq(t, target.IsGit, true)
	eq(t, route("group/repo", 200).Created, false)
	must(t, os.Mkdir(filepath.Join(root, "empty"), 0755))
	eq(t, route("empty", 200).IsGit, true)
	must(t, os.Mkdir(filepath.Join(root, "nonempty"), 0755))
	must(t, os.WriteFile(filepath.Join(root, "nonempty", "keep"), []byte("keep"), 0644))
	eq(t, route("nonempty", 200).IsGit, false)

	outside := t.TempDir()
	must(t, os.Symlink(outside, filepath.Join(root, "escape")))
	must(t, os.Symlink(filepath.Join(outside, "missing"), filepath.Join(root, "dangling")))
	must(t, os.Symlink(filepath.Join(root, "group"), filepath.Join(root, "alias")))
	must(t, os.WriteFile(filepath.Join(root, "file"), nil, 0600))
	route("../outside", 403)
	route(outside, 403)
	route("escape/missing", 403)
	route("escape/../missing", 403)
	route("dangling/child", 409)
	route("file/child", 409)
	eq(t, route("alias/repo", 200).Path, target.Path)
	// Directly exercise the descriptor walk with a link substituted for a
	// canonical component after the caller has chosen the target.
	if dir, _, err := openDirectory(filepath.Join(root, "escape", "miss"), true); err == nil {
		dir.Close()
		t.Fatal("descriptor walk followed a symlink")
	}
	_, err := os.Stat(filepath.Join(outside, "miss"))
	eq(t, errors.Is(err, os.ErrNotExist), true)
	suggestions := decodeResponse[response](t, f.request("GET", "/api/fs/suggest", nil, 200))
	eq(t, suggestions["default_root"], any(root))

	p := f.project("Non repository", filepath.Join(root, "nonempty"))
	f.request("POST", "/api/projects/"+p.Project.ID+"/threads", response{"title": "Isolated"}, 409)
	threads, err := f.store.ListThreads(p.Project.ID)
	must(t, err)
	eq(t, len(threads), 1)
}

func TestUnreadThreadReadWatermarkLookahead(t *testing.T) {
	f := setup(t, nil, "")
	ws := f.ws(nil)
	p := f.project("Project", f.cfg.WorkspaceScanRoot)
	path := "/api/threads/" + p.Coordinator.ID
	type detail struct {
		Thread            model.Thread
		Messages          []model.Message
		PreviousMessageID string `json:"previous_message_id"`
		Queue             []model.PublicQueuedTurn
	}
	var ids []string
	for range 203 {
		m, err := f.store.CreateMessage(model.Message{ThreadID: p.Coordinator.ID, Role: "assistant", Content: "row"}, nil)
		must(t, err)
		ids = append(ids, m.ID)
	}
	d := decodeResponse[detail](t, f.request("GET", path, nil, 200))
	eq(t, d.PreviousMessageID, ids[162])
	eq(t, len(d.Messages), 40)
	eq(t, d.Messages[0].ID, ids[163])
	eq(t, d.Thread.ReadWatermarkSet, false)
	if d.Queue == nil {
		t.Fatal("queue must be an empty JSON array")
	}
	fullPage := decodeResponse[detail](t, f.request("GET", path+"?limit=200", nil, 200))
	eq(t, fullPage.PreviousMessageID, ids[2])
	eq(t, len(fullPage.Messages), 200)
	eq(t, fullPage.Messages[0].ID, ids[3])
	f.request("POST", path+"/read", response{"message_id": "missing"}, 404)
	d = decodeResponse[detail](t, f.request("POST", path+"/read", response{"message_id": ids[5]}, 200))
	eq(t, d.Thread.ReadWatermarkSet, true)
	eq(t, d.Thread.LastReadMessageID, ids[5])
	eq(t, d.Thread.UnreadCount, 197)
	e := event(t, ws, "thread.read", nil)
	eq(t, e.Data["project_id"], any(p.Project.ID))
	eq(t, e.Data["unread_count"], any(float64(197)))
	assertProjectUnread := func(want int) {
		t.Helper()
		result := decodeResponse[struct{ Projects []map[string]any }](t, f.request("GET", "/api/projects", nil, 200))
		eq(t, result.Projects[0]["unread_count"], any(float64(want)))
	}
	worker, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID, Role: "worker"})
	must(t, err)
	must(t, f.store.IncrementUnread(worker.ID))
	assertProjectUnread(197)
	eq(t, e.Data["read_watermark_set"], any(true))
	d = decodeResponse[detail](t, f.request("POST", path+"/read", response{"message_id": ""}, 200))
	assertProjectUnread(0)
	eq(t, d.Thread.LastReadMessageID, ids[202])
	d = decodeResponse[detail](t, f.request("POST", path+"/read", response{"message_id": "", "force": true}, 200))
	eq(t, d.Thread.LastReadMessageID, "")
	eq(t, d.Thread.ReadWatermarkSet, true)
	assertProjectUnread(203)
	eq(t, d.Thread.UnreadCount, 203)
	reloaded := decodeResponse[detail](t, f.request("GET", path, nil, 200))
	eq(t, reloaded.Thread.LastReadMessageID, "")
	eq(t, reloaded.Thread.UnreadCount, 203)
}

func TestUploadsStreamingReferencesAndLibrary(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Project", f.cfg.WorkspaceScanRoot)
	other := f.project("Other", f.cfg.WorkspaceScanRoot)
	base := "/api/projects/" + p.Project.ID
	path := base + "/uploads"
	f.raw("POST", path, nil, nil, 400)
	f.raw("POST", path, strings.NewReader("hello"), map[string]string{"X-Thread-ID": other.Coordinator.ID}, 400)
	// An unseekable body is sent chunked so the server cannot rely on Content-Length.
	oversized := io.LimitReader(zeroReader{}, maxUploadBytes+1)
	f.raw("POST", path, oversized, nil, 413)
	f.raw("POST", base+"/library/upload", io.LimitReader(zeroReader{}, maxUploadBytes+1), nil, 413)
	dirs, err := os.ReadDir(filepath.Join(f.cfg.UploadsDir, p.Project.ID))
	must(t, err)
	eq(t, len(dirs), 0)

	html := "<!doctype html><script>document.title='test'</script>"
	data, _ := f.raw("POST", path, strings.NewReader(html), map[string]string{
		"X-Filename": "report.png", "X-Thread-ID": p.Coordinator.ID, "Content-Type": "image/png", "X-Save-To-Library": "1",
	}, 200)
	a := decodeResponse[struct{ Attachment model.Attachment }](t, data).Attachment
	eq(t, a.IsImage, false)
	eq(t, a.MimeType, "text/html")
	eq(t, a.FilePath, "")
	served, headers := f.raw("GET", path+"/"+a.ID, nil, nil, 200)
	eq(t, string(served), html)
	eq(t, headers.Get("Content-Type"), "application/octet-stream")
	eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
	if !strings.HasPrefix(headers.Get("Content-Disposition"), "attachment;") {
		t.Fatal(headers.Get("Content-Disposition"))
	}
	f.request("GET", "/api/projects/"+other.Project.ID+"/uploads/"+a.ID, nil, 404)
	legacyPath := filepath.Join("legacy-data", "uploads", p.Project.ID, "original.txt")
	actual := filepath.Join(f.cfg.UploadsDir, p.Project.ID, "original.txt")
	must(t, os.WriteFile(actual, []byte("legacy bytes"), 0600))
	legacy, err := f.store.AddAttachment(model.Attachment{
		ProjectID: p.Project.ID, Filename: "original.txt", FilePath: legacyPath, SizeBytes: 12,
	})
	must(t, err)
	eq(t, string(f.request("GET", path+"/"+legacy.ID, nil, 200)), "legacy bytes")
	f.request("GET", path, nil, 200)
	library := decodeResponse[struct{ Items []model.LibraryItem }](t, f.request("GET", base+"/library", nil, 200)).Items
	eq(t, len(library), 1)
	f.request("DELETE", path+"/"+a.ID, nil, 200)
	_, err = os.Stat(library[0].FilePath)
	must(t, err)
	f.request("GET", base+"/library/"+library[0].ID, nil, 200)
	eq(t, string(f.request("GET", base+"/library/"+library[0].ID+"/download", nil, 200)), html)
	otherItemPath := "/api/projects/" + other.Project.ID + "/library/" + library[0].ID
	f.request("GET", otherItemPath, nil, 404)
	f.request("GET", otherItemPath+"/download", nil, 404)
	f.request("DELETE", base+"/library/"+library[0].ID, nil, 200)
	_, err = os.Stat(library[0].FilePath)
	eq(t, errors.Is(err, os.ErrNotExist), true)

	data, _ = f.raw("POST", base+"/library/upload", strings.NewReader("searchable upload"), map[string]string{
		"X-Filename": "readme.txt", "X-Title": "Test%20Title", "X-Tags": "one,two",
	}, 200)
	item := decodeResponse[struct{ Item model.LibraryItem }](t, data).Item
	eq(t, item.Title, "Test Title")
	eq(t, item.ContentText, "searchable upload")
	if !slices.Equal(item.Tags, []string{"one", "two"}) {
		t.Fatal(item.Tags)
	}
	f.request("GET", base+"/library?q=searchable", nil, 200)
	note := decodeResponse[struct{ Item model.LibraryItem }](t, f.request("POST", base+"/library/note",
		response{"title": "Note", "content": "saved note"}, 200)).Item
	eq(t, string(f.request("GET", base+"/library/"+note.ID+"/download", nil, 200)), "saved note")

	mem := decodeResponse[struct{ Item model.MemoryItem }](t, f.request("POST", base+"/memory",
		response{"key": "topic", "content": "shared fact"}, 200)).Item
	eq(t, mem.Category, "notes")
	f.request("GET", base+"/memory", nil, 200)
	f.request("GET", base+"/memory?q=shared", nil, 200)
	f.request("DELETE", base+"/memory/"+mem.ID, nil, 200)

	// Project cleanup preserves targets of symlinks in managed storage.
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0600))
	ctxDir := filepath.Join(f.cfg.CtxDir, p.Coordinator.ID)
	must(t, os.Symlink(outside, ctxDir))
	f.request("DELETE", base, nil, 200)
	for _, dir := range []string{filepath.Join(f.cfg.LibraryDir, p.Project.ID), filepath.Join(f.cfg.UploadsDir, p.Project.ID),
		filepath.Join(f.cfg.MemoryDir, p.Project.ID), ctxDir} {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("project cleanup left directory %s: %v", dir, err)
		}
	}
	_, err = os.Stat(filepath.Join(outside, "keep"))
	must(t, err)
}

func TestVideoAttachmentUploadInlineAndSecurity(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("VideoUploads", f.cfg.WorkspaceScanRoot)
	uploadsURL := "/api/projects/" + p.Project.ID + "/uploads"

	mp4 := "\x00\x00\x00\x18ftypisom\x00\x00\x00\x00isommp41" + "sample mp4 payload"
	m4v := "\x00\x00\x00\x10ftypM4V \x00\x00\x00\x00" + "sample m4v payload"
	mov := "\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  " + "sample mov payload"
	webm := "\x1a\x45\xdf\xa3\x87\x42\x82\x84webm" + "sample webm payload"

	for _, tc := range []struct {
		name, declared, content, wantMIME string
	}{
		{"demo.mp4", "application/octet-stream", mp4, "video/mp4"},
		{"clip.m4v", "application/octet-stream", m4v, "video/mp4"},
		{"screen.mov", "video/quicktime", mov, "video/quicktime"},
		{"screen-raw.mov", "application/octet-stream", mov, "video/quicktime"},
		{"capture.webm", "application/octet-stream", webm, "video/webm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := f.raw("POST", uploadsURL, strings.NewReader(tc.content), map[string]string{
				"X-Filename":   tc.name,
				"X-Thread-ID":  p.Coordinator.ID,
				"Content-Type": tc.declared,
			}, 200)
			a := decodeResponse[struct{ Attachment model.Attachment }](t, raw).Attachment
			eq(t, a.IsImage, false)
			eq(t, a.MimeType, tc.wantMIME)

			fileURL := uploadsURL + "/" + a.ID
			body, headers := f.raw("GET", fileURL, nil, nil, 200)
			eq(t, string(body), tc.content)
			eq(t, headers.Get("Content-Type"), tc.wantMIME)
			eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
			eq(t, headers.Get("Accept-Ranges"), "bytes")
			eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "inline; filename*="), true)

			part, headers := f.raw("GET", fileURL, nil, map[string]string{"Range": "bytes=0-15"}, 206)
			eq(t, string(part), tc.content[:16])
			eq(t, headers.Get("Content-Range"), fmt.Sprintf("bytes 0-15/%d", len(tc.content)))
			eq(t, headers.Get("Accept-Ranges"), "bytes")
			eq(t, headers.Get("Content-Type"), tc.wantMIME)
			eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
			eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "inline; filename*="), true)

			tail, headers := f.raw("GET", fileURL, nil, map[string]string{"Range": "bytes=-4"}, 206)
			eq(t, string(tail), tc.content[len(tc.content)-4:])
			eq(t, headers.Get("Content-Range"), fmt.Sprintf("bytes %d-%d/%d", len(tc.content)-4, len(tc.content)-1, len(tc.content)))

			dlBody, headers := f.raw("GET", fileURL+"?download=1", nil, nil, 200)
			eq(t, string(dlBody), tc.content)
			eq(t, headers.Get("Content-Type"), "application/octet-stream")
			eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
			eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "attachment; filename*="), true)
		})
	}

	for _, tc := range []struct {
		name, declared, content, wantStoredMIME string
	}{
		{"evil.mp4", "video/mp4", "<!doctype html><script>alert(1)</script>", "text/html"},
		{"evil.mov", "video/quicktime", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`, "text/plain"},
		{"evil.webm", "video/webm", "alert(1);", "text/plain"},
		{"matroska.webm", "video/webm", "\x1a\x45\xdf\xa3\x8b\x42\x82\x88matroska", "application/octet-stream"},
		{"voice.m4a", "audio/mp4", "\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00isomiso2", "audio/mp4"},
		{"polyglot.html", "video/mp4", mp4, "text/html"},
		{"polyglot.svg", "video/mp4", mp4, "image/svg+xml"},
		{"polyglot.js", "video/mp4", mp4, "text/javascript"},
		{"declared-html.mp4", "text/html", mp4, "text/html"},
		{"declared-xjs.mp4", "application/x-javascript", mp4, "application/x-javascript"},
	} {
		t.Run("reject-"+tc.name, func(t *testing.T) {
			raw, _ := f.raw("POST", uploadsURL, strings.NewReader(tc.content), map[string]string{
				"X-Filename":   tc.name,
				"X-Thread-ID":  p.Coordinator.ID,
				"Content-Type": tc.declared,
			}, 200)
			a := decodeResponse[struct{ Attachment model.Attachment }](t, raw).Attachment
			eq(t, a.IsImage, false)
			if tc.wantStoredMIME != "" {
				eq(t, a.MimeType, tc.wantStoredMIME)
			}
			body, headers := f.raw("GET", uploadsURL+"/"+a.ID, nil, nil, 200)
			eq(t, string(body), tc.content)
			eq(t, headers.Get("Content-Type"), "application/octet-stream")
			eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
			eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "attachment; filename*="), true)
		})
	}

	// OS MIME databases (for example Ubuntu's /etc/mime.types) may map .webm to
	// audio/webm or .m4v to video/x-m4v. Known inline extensions must still use
	// their canonical inlineFileTypes entry so invalid bytes fall back to sniffed
	// types instead of returning an OS-specific audio/x-video guess.
	t.Run("os-mime-audio-webm-table", func(t *testing.T) {
		osTable := func(ext string) string {
			switch ext {
			case ".webm":
				return "audio/webm"
			case ".m4v":
				return "video/x-m4v"
			default:
				return ""
			}
		}
		for _, tc := range []struct {
			name, declared, content, wantMIME string
			wantInline                        bool
		}{
			{"evil.webm", "video/webm", "alert(1);", "text/plain", false},
			{"evil.webm", "application/octet-stream", "alert(1);", "text/plain", false},
			{"matroska.webm", "video/webm", "\x1a\x45\xdf\xa3\x8b\x42\x82\x88matroska", "application/octet-stream", false},
			{"evil.m4v", "video/mp4", "alert(1);", "text/plain", false},
			{"capture.webm", "application/octet-stream", webm, "video/webm", true},
		} {
			gotMIME, gotInline := fileMIMEWithExt(tc.name, tc.declared, []byte(tc.content), false, osTable)
			eq(t, gotMIME, tc.wantMIME)
			eq(t, gotInline, tc.wantInline)
		}
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestManagedPDFExtraction(t *testing.T) {
	f := setup(t, nil, "")
	fake := filepath.Join(t.TempDir(), "pdftotext")
	must(t, os.WriteFile(fake, []byte("#!/bin/sh\nread -r header\n[ \"$header\" = '%PDF-1.7' ] || exit 1\nprintf 'Extracted test text'\n"), 0700))
	t.Setenv("PATH", filepath.Dir(fake)+string(os.PathListSeparator)+os.Getenv("PATH"))
	p := f.project("Project", f.cfg.WorkspaceScanRoot)
	data, _ := f.raw("POST", "/api/projects/"+p.Project.ID+"/uploads", strings.NewReader("%PDF-1.7\nbody"), map[string]string{
		"X-Filename": "document.pdf",
	}, 200)
	a := decodeResponse[struct{ Attachment model.Attachment }](t, data).Attachment
	item, err := f.store.GetAttachment(p.Project.ID, a.ID)
	must(t, err)
	eq(t, item.ExtractedText, "Extracted test text")
}

func TestFileReadWriteAndList(t *testing.T) {
	f := setup(t, nil, "")
	root := f.cfg.WorkspaceScanRoot
	p := f.project("Project", root)
	base := "/api/projects/" + p.Project.ID + "/files"
	preview := func(path string, status int) fileMetadata {
		t.Helper()
		return decodeResponse[fileMetadata](t, f.request("GET", base+"/info?path="+url.QueryEscape(path), nil, status))
	}
	file := filepath.Join(root, "notes.md")
	must(t, os.WriteFile(file, []byte("# Original"), 0640))
	meta := preview("notes.md#L4", 200)
	eq(t, meta.PreviewKind, "markdown")
	eq(t, meta.LineAnchor, "L4")
	for _, anchor := range []string{"L116-128", "116", "116-128", "116-l128", "l5-l2", "L0", "0002-9999"} {
		eq(t, preview("notes.md#"+anchor, 200).LineAnchor, anchor)
	}
	for _, suffix := range []string{"#L1-x", "#", "#L-1", "#L1-L2 onclick=x"} {
		path, anchor, ok := splitLineAnchor("notes.md" + suffix)
		eq(t, ok, false)
		eq(t, path, "notes.md"+suffix)
		eq(t, anchor, "")
	}
	eq(t, meta.Editable, true)
	eq(t, *meta.ContentText, "# Original")
	eq(t, meta.OutsideWorkspace, false)
	eq(t, len(meta.SHA256), 64)
	eq(t, string(f.request("GET", meta.RawURL, nil, 200)), "# Original")

	type fileWrite struct {
		Created bool
		SHA256  string
	}
	// Keep an old open descriptor to verify the destination is replaced.
	old, err := os.Open(file)
	must(t, err)
	defer old.Close()
	result := decodeResponse[fileWrite](t, f.request("PUT", base+"/content", response{
		"path": file, "content": "# Edited", "expected_mtime_ns": meta.MtimeNS, "expected_sha256": meta.SHA256,
	}, 200))
	eq(t, result.Created, false)
	snapshot, err := io.ReadAll(old)
	must(t, err)
	eq(t, string(snapshot), "# Original")
	info, err := os.Stat(file)
	must(t, err)
	eq(t, info.Mode().Perm(), os.FileMode(0640))
	eq(t, preview(file, 200).SHA256, result.SHA256)

	stale := decodeResponse[response](t, f.request("PUT", base+"/content", response{
		"path": file, "content": "stale", "expected_sha256": meta.SHA256,
	}, 409))
	eq(t, stale["conflict"], any(true))
	eq(t, stale["content_text"], any("# Edited"))
	eq(t, stale["sha256"], any(result.SHA256))
	f.request("PUT", base+"/content", response{
		"path": file, "content": "stale", "expected_mtime_ns": 1,
	}, 409)
	f.request("PUT", base+"/content", response{
		"path": file, "content": "forced", "expected_sha256": meta.SHA256, "force": true,
	}, 200)

	f.request("PUT", base+"/content", response{"path": "new.txt", "content": "new"}, 404)
	f.request("PUT", base+"/content", response{"path": "missing/new.txt", "content": "", "create": true}, 404)
	created := decodeResponse[fileWrite](t, f.request("PUT", base+"/content",
		response{"path": "new.txt", "content": "", "create": true}, 200))
	eq(t, created.Created, true)
	info, err = os.Stat(filepath.Join(root, "new.txt"))
	must(t, err)
	eq(t, info.Mode().Perm(), os.FileMode(0644))
	must(t, os.WriteFile(filepath.Join(root, "big.txt"), bytes.Repeat([]byte("x"), maxTextBytes+1), 0600))
	meta = preview("big.txt", 200)
	eq(t, meta.Truncated, true)
	eq(t, meta.Editable, false)
	f.request("PUT", base+"/content", response{"path": "big.txt", "content": "replace", "force": true}, 400)
	f.request("PUT", base+"/content", response{"path": "new.txt", "content": strings.Repeat("x", maxTextBytes+1)}, 413)
	must(t, os.WriteFile(filepath.Join(root, "picture.svg"), []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>"), 0600))
	_, headers := f.raw("GET", base+"/raw?path=picture.svg", nil, nil, 200)
	eq(t, headers.Get("Content-Type"), "application/octet-stream")
	eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
	must(t, unix.Mkfifo(filepath.Join(root, "pipe"), 0600))
	preview("pipe", 404)
	preview(".", 404)

	must(t, os.Mkdir(filepath.Join(root, "z-folder"), 0755))
	must(t, os.Mkdir(filepath.Join(root, ".git"), 0755))
	must(t, os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref"), 0600))
	type list struct {
		Entries   []fileListEntry
		Truncated bool
	}
	entries := decodeResponse[list](t, f.request("GET", base+"/list", nil, 200)).Entries
	eq(t, entries[0].Name, "z-folder")
	eq(t, entries[0].IsDir, true)
	for _, entry := range entries {
		if entry.Name == ".git" || entry.Name == "pipe" {
			t.Fatal(entry)
		}
	}
	filtered := decodeResponse[list](t, f.request("GET", base+"/list?q=NOTES", nil, 200)).Entries
	eq(t, len(filtered), 1)
	eq(t, filtered[0].Name, "notes.md")
	eq(t, decodeResponse[list](t, f.request("GET", base+"/list?dir=.git", nil, 200)).Entries[0].Name, "HEAD")
	for i := range maxFileEntries + 5 {
		must(t, os.WriteFile(filepath.Join(root, "z-folder", fmt.Sprintf("%03d", i)), nil, 0600))
	}
	capped := decodeResponse[list](t, f.request("GET", base+"/list?dir=z-folder", nil, 200))
	eq(t, len(capped.Entries), maxFileEntries)
	eq(t, capped.Truncated, true)
	eq(t, capped.Entries[maxFileEntries-1].Name, "199")
}

func TestLocalMediaPreviewAndRangeStreaming(t *testing.T) {
	f := setup(t, nil, "")
	workspace := f.cfg.WorkspaceScanRoot
	p := f.project("Media", workspace)
	base := "/api/projects/" + p.Project.ID + "/files/"
	mp4 := "\x00\x00\x00\x18ftypisom\x00\x00\x00\x00isommp41" + "sample bytes"
	for _, tc := range []struct {
		name, content, kind, mime string
	}{
		{"recording#25%23.mp4", mp4, "video", "video/mp4"},
		{"recording.m4v", "\x00\x00\x00\x10ftypM4V \x00\x00\x00\x00", "video", "video/mp4"},
		{"recording.mov", "\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ", "video", "video/quicktime"},
		{"recording.webm", "\x1a\x45\xdf\xa3\x87\x42\x82\x84webm", "video", "video/webm"},
		{"plot.png", "\x89PNG\r\n\x1a\n", "image", "image/png"},
		{"plot.avif", "\x00\x00\x00\x18ftypavif\x00\x00\x00\x00avifmif1", "image", "image/avif"},
		{"document.pdf", "%PDF-1.7", "pdf", "application/pdf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := filepath.Join(workspace, tc.name)
			must(t, os.WriteFile(name, []byte(tc.content), 0600))
			for _, path := range []string{tc.name, name, (&url.URL{Scheme: "file", Path: name}).String()} {
				query := url.Values{"path": {path}, "thread_id": {p.Coordinator.ID}, "literal": {"1"}}
				meta := decodeResponse[fileMetadata](t, f.request("GET", base+"info?"+query.Encode(), nil, 200))
				eq(t, meta.PreviewKind, tc.kind)
				eq(t, meta.MimeType, tc.mime)
				eq(t, meta.Name, tc.name)
				eq(t, meta.OutsideWorkspace, false)
				eq(t, meta.Editable, false)
				data, headers := f.raw("GET", base+"raw?"+query.Encode(), nil, nil, 200)
				eq(t, string(data), tc.content)
				eq(t, headers.Get("Content-Type"), tc.mime)
				eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
				eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "inline; filename*="), true)
				if tc.content == mp4 {
					for _, rawURL := range []string{base + "raw?" + query.Encode(), meta.RawURL} {
						data, headers := f.raw("GET", rawURL, nil, map[string]string{"Range": "bytes=0-15"}, 206)
						eq(t, string(data), mp4[:16])
						eq(t, headers.Get("Content-Range"), fmt.Sprintf("bytes 0-15/%d", len(mp4)))
						eq(t, headers.Get("Accept-Ranges"), "bytes")
						eq(t, headers.Get("Content-Type"), "video/mp4")
						eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
						eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "inline; filename*="), true)
					}
					data, headers = f.raw("GET", meta.RawURL, nil, map[string]string{"Range": "bytes=-4"}, 206)
					eq(t, string(data), mp4[len(mp4)-4:])
					eq(t, headers.Get("Content-Range"), fmt.Sprintf("bytes %d-%d/%d", len(mp4)-4, len(mp4)-1, len(mp4)))
				}
				_, headers = f.raw("GET", meta.DownloadURL, nil, nil, 200)
				eq(t, headers.Get("Content-Type"), "application/octet-stream")
				eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "attachment; filename*="), true)
			}
		})
	}

	for name, content := range map[string]string{
		"vector.svg":      "<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>",
		"page.html":       "<!doctype html><title>Example</title>",
		"app.js":          "const name = 'terrace'",
		"fake.mp4":        "<!doctype html><title>Example</title>",
		"wrong-media.png": mp4,
		"matroska.webm":   "\x1a\x45\xdf\xa3\x8b\x42\x82\x88matroska",
		"unknown.bin":     mp4,
		"vector.svgz":     "\x89PNG\r\n\x1a\n",
	} {
		t.Run(name, func(t *testing.T) {
			must(t, os.WriteFile(filepath.Join(workspace, name), []byte(content), 0600))
			query := url.Values{"path": {name}}
			_, headers := f.raw("GET", base+"raw?"+query.Encode(), nil, nil, 200)
			eq(t, headers.Get("Content-Type"), "application/octet-stream")
			eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
			eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "attachment; filename*="), true)
		})
	}

	t.Run("escaped URI and literal percent names", func(t *testing.T) {
		escapedName := filepath.Join(workspace, "chart%23.png")
		hashName := filepath.Join(workspace, "chart#.png")
		png := "\x89PNG\r\n\x1a\n"
		must(t, os.WriteFile(escapedName, []byte(png+"percent"), 0600))
		must(t, os.WriteFile(hashName, []byte(png+"hash"), 0600))
		uri := (&url.URL{Scheme: "file", Path: hashName}).String()
		for _, tc := range []struct{ path, suffix string }{{escapedName, "percent"}, {uri, "hash"}} {
			query := url.Values{"path": {tc.path}, "literal": {"1"}}
			eq(t, string(f.request("GET", base+"raw?"+query.Encode(), nil, 200)), png+tc.suffix)
		}
	})

	t.Run("model previews precede text and keep exact attachment bytes", func(t *testing.T) {
		binarySTL := "solid" + strings.Repeat("\x00", 75) + "\x01" + strings.Repeat("\x00", 53)
		for _, tc := range []struct {
			name, data, mime string
			valid            bool
		}{
			{"gear.GLB", "glTF\x02\x00", "model/gltf-binary", true},
			{"part.stl", binarySTL, "model/stl", true},
			{"ascii.STL", "solid sample\nendsolid sample", "model/stl", true},
			{"bolt.3mf", "PK\x03\x04\x00", "model/3mf", true},
			{"cube.obj", "# 立方体\nv 0 1 2", "model/obj", true},
			{"bad.glb", "glTf", "model/gltf-binary", false},
			{"bad.stl", binarySTL[:133], "model/stl", false},
			{"bad.3mf", "PK\x05\x06", "model/3mf", false},
			{"nul.obj", "v 0\x00", "model/obj", false},
			{"bad.obj", "\xff", "model/obj", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := filepath.Join(workspace, tc.name)
				must(t, os.WriteFile(path, []byte(tc.data), 0600))
				route := base + "info?path=" + url.QueryEscape(tc.name)
				meta := decodeResponse[fileMetadata](t, f.request("GET", route, nil, 200))
				want := "binary"
				if tc.valid {
					want = "model3d"
				}
				eq(t, meta.PreviewKind, want)
				eq(t, meta.MimeType, tc.mime)
				eq(t, meta.Editable, false)
				eq(t, meta.ContentText == nil, true)
				for _, u := range []string{meta.RawURL, meta.DownloadURL} {
					body, h := f.raw("GET", u, nil, nil, 200)
					eq(t, string(body), tc.data)
					eq(t, h.Get("X-Content-Type-Options"), "nosniff")
					eq(t, h.Get("Content-Type"), "application/octet-stream")
					eq(t, strings.HasPrefix(h.Get("Content-Disposition"), "attachment;"), true)
				}
				must(t, os.Truncate(path, maxModel3DPreviewBytes+1))
				meta = decodeResponse[fileMetadata](t, f.request("GET", route, nil, 200))
				eq(t, meta.PreviewKind, "binary")
			})
		}
		eq(t, isModel3DPreview("big.glb", []byte("glTF"), maxModel3DPreviewBytes), true)
		eq(t, isModel3DPreview("split.obj", []byte("# \xe4\xb8"), 5), true)
		eq(t, isModel3DPreview("split.obj", []byte("# \xe4\xb8"), 4), false)
	})

	t.Run("word documents preview in the browser and stay downloads", func(t *testing.T) {
		zip := "PK\x03\x04\x14\x00\x00\x00\x08\x00" + "word/document.xml"
		for _, tc := range []struct{ name, content, kind string }{
			{"report.docx", zip, "docx"},
			{"REPORT.DOCX", zip, "docx"},
			{"renamed.docx", "plain text that is not an archive", "text"},
			{"archive.zip", zip, "binary"},
			{"legacy.doc", "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1", "binary"},
		} {
			must(t, os.WriteFile(filepath.Join(workspace, tc.name), []byte(tc.content), 0600))
			query := url.Values{"path": {tc.name}}
			meta := decodeResponse[fileMetadata](t, f.request("GET", base+"info?"+query.Encode(), nil, 200))
			eq(t, meta.PreviewKind, tc.kind)
			eq(t, meta.Editable, tc.kind == "text")
			eq(t, meta.ContentText == nil, tc.kind != "text")
			_, headers := f.raw("GET", meta.RawURL, nil, nil, 200)
			if tc.kind != "text" {
				// Browsers never render the archive itself; the client fetches the bytes.
				eq(t, headers.Get("Content-Type"), "application/octet-stream")
				eq(t, strings.HasPrefix(headers.Get("Content-Disposition"), "attachment; filename*="), true)
			}
			eq(t, headers.Get("X-Content-Type-Options"), "nosniff")
		}
		eq(t, isDocxPreview("big.docx", []byte(zip), maxDocxPreviewBytes), true)
		eq(t, isDocxPreview("big.docx", []byte(zip), maxDocxPreviewBytes+1), false)
		eq(t, isDocxPreview("short.docx", []byte("PK"), 2), false)
	})
}

func TestFileScopesAndThreadRelativePaths(t *testing.T) {
	for _, mode := range []string{"host", "home", "workspace"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, func(cfg *config.Config) { cfg.FileScope = mode }, "")
			workspace := filepath.Join(f.cfg.WorkspaceScanRoot, "workspace")
			must(t, os.Mkdir(workspace, 0755))
			extra := filepath.Join(t.TempDir(), "extra")
			must(t, os.Mkdir(extra, 0755))
			p := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
				"name": "Project", "workspace_path": workspace, "extra_dirs": []string{extra},
			}, 200))
			path := "/api/projects/" + p.Project.ID + "/files/info?path="
			files := []struct {
				name    string
				allowed bool
				outside bool
			}{
				{filepath.Join(workspace, "workspace.txt"), true, false},
				{filepath.Join(extra, "extra.txt"), true, false},
				{filepath.Join(f.cfg.WorkspaceScanRoot, "home.txt"), mode != "workspace", true},
				{filepath.Join(t.TempDir(), "tmp.txt"), mode != "workspace", true},
				{"/etc/hosts", mode == "host", true},
			}
			for _, file := range files {
				if file.name != "/etc/hosts" {
					must(t, os.WriteFile(file.name, []byte("text"), 0600))
				}
				status := 403
				if file.allowed {
					status = 200
				}
				data := f.request("GET", path+url.QueryEscape(file.name), nil, status)
				raw := strings.Replace(path, "info?path=", "raw?path=", 1)
				f.request("GET", raw+url.QueryEscape(file.name), nil, status)
				if file.allowed {
					eq(t, decodeResponse[fileMetadata](t, data).OutsideWorkspace, file.outside)
				}
			}
			must(t, os.Symlink(files[2].name, filepath.Join(workspace, "link")))
			if mode == "workspace" {
				f.request("GET", path+"link", nil, 403)
				f.request("PUT", strings.Replace(path, "info?path=", "content", 1),
					response{"path": "link", "content": "blocked"}, 403)
			} else {
				eq(t, decodeResponse[fileMetadata](t, f.request("GET", path+"link", nil, 200)).OutsideWorkspace, true)
			}
			if mode == "host" {
				f.request("GET", path+url.QueryEscape("/dev/null"), nil, 404)
			}

			workerDir := filepath.Join(t.TempDir(), "worker")
			must(t, os.Mkdir(workerDir, 0755))
			must(t, os.WriteFile(filepath.Join(workerDir, "thread.txt"), []byte("worker"), 0644))
			worker, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID, Workdir: workerDir})
			must(t, err)
			meta := decodeResponse[fileMetadata](t, f.request("GET", path+"thread.txt&thread_id="+worker.ID, nil, 200))
			eq(t, *meta.ContentText, "worker")
			eq(t, meta.OutsideWorkspace, false)
			f.request("GET", path+"thread.txt&thread_id=missing", nil, 404)
			must(t, os.Rename(workerDir, workerDir+"-moved"))
			write := strings.Replace(path, "info?path=", "content", 1)
			f.request("PUT", write, response{"path": "thread.txt", "thread_id": worker.ID,
				"content": "wrong workspace", "create": true}, 404)
			_, err = os.Stat(filepath.Join(workspace, "thread.txt"))
			eq(t, errors.Is(err, os.ErrNotExist), true)

			if mode == "workspace" {
				must(t, os.Rename(extra, extra+"-moved"))
				must(t, os.Symlink(f.cfg.WorkspaceScanRoot, extra))
				f.request("GET", path+url.QueryEscape(filepath.Join(extra, "home.txt")), nil, 403)
			}
		})
	}
}

func TestSSOOriginAndProxyTrust(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.AuthUserHeader = "X-User"
		cfg.AuthSubHeader = "X-Subject"
		cfg.ExpectedOrigin = "https://terrace.example"
		cfg.UnrestrictedAgents = true
	}, "")
	f.request("GET", "/healthz", nil, 200)
	f.request("GET", "/api/meta", nil, 403)
	auth := map[string]string{"X-User": "Example%20User", "X-Subject": "sso:subject"}
	data, _ := f.raw("GET", "/api/meta?refresh_models=1", nil, auth, 200)
	meta := decodeResponse[response](t, data)
	eq(t, meta["user"], any("Example User"))
	eq(t, meta["sub"], any("sso:subject"))
	eq(t, meta["file_scope"], any("workspace"))
	eq(t, meta["unrestricted_agents"], any(true))
	_, thread, err := f.store.CreateProject(model.Project{Name: "Protected tool history", WorkspacePath: t.TempDir()})
	must(t, err)
	msg, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant"}, nil)
	must(t, err)
	threadPath := "/api/threads/" + thread.ID
	for _, path := range []string{threadPath, threadPath + "/messages/" + msg.ID + "/tool-calls"} {
		f.request("GET", path, nil, 403)
		f.raw("GET", path, nil, auth, 200)
	}
	f.raw("GET", "/api/meta", nil, map[string]string{"X-User": "Local", "X-Subject": "local:account"}, 403)
	f.raw("PUT", "/api/projects/reorder", strings.NewReader(`{"project_ids":[]}`), map[string]string{
		"X-User": "Example", "X-Subject": "sso:subject", "Origin": "https://other.example",
	}, 403)
	f.raw("PUT", "/api/projects/reorder", strings.NewReader(`{"project_ids":[]}`), auth, 200)

	wsURL := "ws" + strings.TrimPrefix(f.web.URL, "http") + "/ws"
	checkWS := func(origin string, expected int) {
		t.Helper()
		headers := http.Header{"X-User": {"Example"}, "X-Subject": {"sso:subject"}}
		if origin != "" {
			headers.Add("Origin", origin)
		}
		conn, res, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{HTTPHeader: headers})
		if expected != http.StatusSwitchingProtocols {
			if err == nil {
				conn.CloseNow()
				t.Fatal("WebSocket unexpectedly accepted")
			}
			eq(t, res.StatusCode, expected)
			return
		}
		must(t, err)
		defer conn.CloseNow()
		f.bus.Publish("test.event", response{"ok": true})
		eq(t, event(t, conn, "test.event", nil).Data["ok"], any(true))
	}
	checkWS("", 403)
	checkWS("https://elsewhere.example", 403)
	checkWS("https://terrace.example", 101)
}

func TestTrustedProxyCIDRAndUnixSocket(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.AllowLocalSSO = true
		cfg.TrustedProxies = []string{"192.0.2.0/24"}
	}, "")
	check := func(peer string, local net.Addr, status int) {
		t.Helper()
		req := httptest.NewRequest("GET", "http://terrace.example/api/meta", nil)
		req.RemoteAddr = peer
		req.Header.Set("X-Sso-User", "Local")
		req.Header.Set("X-Sso-Sub", "local:account")
		req.Header.Set("X-Forwarded-For", "192.0.2.15")
		if local != nil {
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, local))
		}
		res := httptest.NewRecorder()
		f.s.ServeHTTP(res, req)
		eq(t, res.Code, status)
	}
	check("127.0.0.1:1234", nil, 403)
	check("198.51.100.5:1234", nil, 403)
	check("192.0.2.15:1234", nil, 200)
	check("198.51.100.5:1234", &net.UnixAddr{Name: "server.sock", Net: "unix"}, 200)
	_, err := newSecurity(&config.Config{TrustedProxies: []string{"bad cidr"}})
	eq(t, err != nil, true)
}

func TestSameOriginAndEmbeddedStatic(t *testing.T) {
	f := setup(t, nil, "")
	for _, path := range []string{"/", "/static/index.html", "/static/app.js", "/static/manifest.webmanifest", "/static/icons/icon.svg"} {
		body, hdrs := f.raw("GET", path, nil, nil, 200)
		if len(body) == 0 {
			t.Fatalf("empty static asset %s", path)
		}
		if path == "/static/manifest.webmanifest" && !strings.HasPrefix(hdrs.Get("Content-Type"), "application/manifest+json") {
			t.Fatalf("manifest Content-Type = %q, want application/manifest+json", hdrs.Get("Content-Type"))
		}
	}
	f.raw("POST", "/api/fs/workspaces", strings.NewReader(`{"path":"bad"}`), map[string]string{"Origin": "http://elsewhere.example"}, 403)
	req := httptest.NewRequest("GET", "http://unconfigured.example/api/meta", nil)
	req.RemoteAddr = "127.0.0.1:9000"
	req.Header.Set("Origin", "http://unconfigured.example")
	recorder := httptest.NewRecorder()
	f.s.ServeHTTP(recorder, req)
	eq(t, recorder.Code, 403)
	f.raw("POST", "/api/fs/workspaces", strings.NewReader(`{"path":"valid","init_git":false}`), map[string]string{"Origin": f.web.URL}, 200)
	conn, res, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(f.web.URL, "http")+"/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {"http://elsewhere.example"}},
	})
	if err == nil {
		conn.CloseNow()
		t.Fatal("cross-origin WebSocket accepted")
	}
	eq(t, res.StatusCode, 403)
}

func TestDevStaticOverride(t *testing.T) {
	assets := t.TempDir()
	must(t, os.WriteFile(filepath.Join(assets, "index.html"), []byte("dev index"), 0600))
	must(t, os.WriteFile(filepath.Join(assets, "app.js"), []byte("dev script"), 0600))
	f := setup(t, nil, assets)
	eq(t, string(f.request("GET", "/", nil, 200)), "dev index")
	eq(t, string(f.request("GET", "/static/app.js", nil, 200)), "dev script")
}

type writeGateListener struct {
	net.Listener
	arm     chan struct{}
	blocked chan struct{}
	release <-chan struct{}
}

func (l *writeGateListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &writeGateConn{Conn: conn, gate: l}, nil
}

type writeGateConn struct {
	net.Conn
	gate *writeGateListener
}

func (c *writeGateConn) Write(p []byte) (int, error) {
	select {
	case <-c.gate.arm:
		close(c.gate.blocked)
		<-c.gate.release
	default:
	}
	return c.Conn.Write(p)
}

func TestWebSocketOverflowClosesSubscriber(t *testing.T) {
	f := setup(t, nil, "")
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	writeCtx, releaseWrite := context.WithCancel(ctx)
	defer releaseWrite()
	web := httptest.NewUnstartedServer(f.s)
	gate := &writeGateListener{
		Listener: web.Listener,
		arm:      make(chan struct{}, 1),
		blocked:  make(chan struct{}),
		release:  writeCtx.Done(),
	}
	web.Listener = gate
	web.Start()
	t.Cleanup(web.Close)
	conn, _, err := websocket.Dial(ctx, strings.Replace(web.URL, "http", "ws", 1)+"/ws", nil)
	must(t, err)
	defer conn.CloseNow()
	event(t, conn, "ws.hello", nil)

	// Hold the next transport write so subscriber overflow is independent of
	// the TCP buffer size and the time spent serializing an oversized payload.
	gate.arm <- struct{}{}
	f.bus.Publish("first", response{})
	select {
	case <-gate.blocked:
	case <-ctx.Done():
		t.Fatal("the event did not reach the transport write")
	}
	for range 1024 {
		f.bus.Publish("small", response{})
	}
	releaseWrite()
	event(t, conn, "first", nil)
	_, _, err = conn.Read(ctx)
	eq(t, websocket.CloseStatus(err), websocket.StatusTryAgainLater)
}

func TestWebSocketResume(t *testing.T) {
	f := setup(t, nil, "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	read := func(conn *websocket.Conn) model.Event {
		t.Helper()
		var frame model.Event
		must(t, wsjson.Read(ctx, conn, &frame))
		return frame
	}
	conn := f.dialWS("", nil)
	first := read(conn)
	eq(t, first.Type, "ws.hello")
	eq(t, first.Data["resync_required"], true)
	epoch := first.Data["epoch"].(string)
	f.bus.Publish("before-disconnect", response{})
	marker := read(conn)
	eq(t, marker.Type, "before-disconnect")
	eq(t, marker.Epoch, epoch)
	must(t, conn.CloseNow())

	f.bus.Publish("missed-one", response{})
	f.bus.Publish("missed-two", response{})
	url := func(epoch, cursor string) string {
		return "?epoch=" + epoch + "&after_seq=" + cursor
	}
	resumed := f.dialWS(url(epoch, strconv.FormatUint(marker.Seq, 10)), nil)
	f.bus.Publish("live", response{})
	hello := read(resumed)
	eq(t, hello.Type, "ws.hello")
	eq(t, hello.Data["resync_required"], false)
	eq[any](t, hello.Data["replayed"], float64(2))
	eq[any](t, hello.Data["latest_seq"], float64(marker.Seq+2))
	for i, kind := range []string{"missed-one", "missed-two", "live"} {
		frame := read(resumed)
		eq(t, frame.Type, kind)
		eq(t, frame.Epoch, epoch)
		eq(t, frame.Seq, marker.Seq+uint64(i)+1)
	}
	must(t, resumed.CloseNow())

	for range 513 {
		f.bus.Publish("advance", nil)
	}
	for _, tc := range []struct{ name, epoch, cursor string }{
		{"restarted", "previous-epoch", "0"},
		{"evicted", epoch, strconv.FormatUint(marker.Seq, 10)},
		{"future", epoch, "99999"},
		{"malformed", epoch, "-1"},
		{"missing", epoch, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := f.dialWS(url(tc.epoch, tc.cursor), nil)
			hello := read(conn)
			eq(t, hello.Type, "ws.hello")
			eq(t, hello.Data["resync_required"], true)
			eq[any](t, hello.Data["replayed"], float64(0))
			f.bus.Publish(tc.name, nil)
			frame := read(conn)
			eq(t, frame.Type, tc.name)
			eq(t, frame.Seq, uint64(hello.Data["latest_seq"].(float64))+1)
			must(t, conn.CloseNow())
		})
	}
}

func TestCoordinatorUsesUpdatedWorkspaceAndExplicitCLIDefault(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("Move while running", f.cfg.WorkspaceScanRoot)
	base := "/api/projects/" + project.Project.ID
	thread := "/api/threads/" + project.Coordinator.ID
	f.request("POST", thread+"/messages", response{"content": "first"}, 200)
	before := receiveRun(t, f.run)
	eq(t, before.Workdir, f.cfg.WorkspaceScanRoot)
	eq(t, before.Model, project.Project.CoordinatorModel)

	f.request("PATCH", base, response{
		"workspace_path": "new-root", "create_workspace": true, "init_git": false,
	}, 200)
	current, err := f.store.GetThread(project.Coordinator.ID)
	must(t, err)
	eq(t, current.Workdir, before.Workdir)

	f.request("POST", thread+"/messages", response{"content": "queued", "driver": "codex", "model": "", "mode": "queue"}, 200)
	f.run.finish <- "done"
	next := receiveRun(t, f.run)
	eq(t, next.Workdir, filepath.Join(f.cfg.WorkspaceScanRoot, "new-root"))
	eq(t, next.RemoteSessionID, "")
	eq(t, next.Model, "")
	worker := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", base+"/threads", response{
		"title": "CLI default", "workspace_mode": "shared", "driver": "codex", "model": "", "auto_start": false,
	}, 200))
	eq(t, worker.Thread.Model, "")
}

func TestWebSocketShutdownClosesEstablishedConnection(t *testing.T) {
	f := setup(t, nil, "")
	conn := f.ws(nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	shutdown := make(chan error, 1)
	go func() { shutdown <- f.s.Shutdown(ctx) }()
	_, _, err := conn.Read(ctx)
	eq(t, websocket.CloseStatus(err), websocket.StatusGoingAway)
	must(t, <-shutdown)
}

func TestWebSocketHeartbeatPingPong(t *testing.T) {
	f := setup(t, nil, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn := f.dialWS("", nil)
	defer conn.CloseNow()
	var hello model.Event
	must(t, wsjson.Read(ctx, conn, &hello))
	eq(t, hello.Type, "ws.hello")
	epoch, _ := hello.Data["epoch"].(string)
	if epoch == "" {
		t.Fatalf("expected non-empty epoch in ws.hello, got %+v", hello.Data)
	}

	for _, payload := range []string{"ping", `{"type":"ping"}`} {
		must(t, conn.Write(ctx, websocket.MessageText, []byte(payload)))
		var pong model.Event
		must(t, wsjson.Read(ctx, conn, &pong))
		eq(t, pong.Type, "pong")
		eq(t, pong.Epoch, epoch)
		eq(t, pong.Seq, uint64(0))
	}

	// Live events continue with monotonic sequence after heartbeats.
	f.bus.Publish("after-heartbeat", response{"ok": true})
	var live model.Event
	must(t, wsjson.Read(ctx, conn, &live))
	eq(t, live.Type, "after-heartbeat")
	eq(t, live.Epoch, epoch)
	eq(t, live.Seq, uint64(hello.Data["latest_seq"].(float64))+1)
}

func TestWriteErrorSteerDeliveryUnknown(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/threads/sample/messages", nil)
	for _, err := range []error{model.ErrSteerDeliveryUnknown, fmt.Errorf("send: %w", model.ErrSteerDeliveryUnknown)} {
		w := httptest.NewRecorder()
		writeError(w, req, err)
		eq(t, w.Code, http.StatusConflict)
		body := decodeResponse[response](t, w.Body.Bytes())
		eq(t, body["detail"], any(err.Error()))
	}
}

func TestWorkerRunningModeNativeSteerAndQueue(t *testing.T) {
	for _, mode := range []string{"steer", "queue"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, nil, "")
			f.run.steers = make(chan string, 2)
			p := f.project("Worker steering", f.cfg.WorkspaceScanRoot)
			base := "/api/projects/" + p.Project.ID
			f.request("PATCH", base, response{"coordinator_running_mode": mode}, 200)
			worker := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", base+"/threads", response{
				"title": "Worker", "workspace_mode": "shared", "auto_start": false,
			}, 200)).Thread
			send := func(body response, action string) {
				t.Helper()
				result := decodeResponse[response](t, f.request("POST", "/api/threads/"+worker.ID+"/messages", body, 200))
				eq(t, result["action"], any(action))
			}
			send(response{"content": "Start"}, "started")
			eq(t, receiveRun(t, f.run).ThreadID, worker.ID)
			send(response{"content": "Later", "mode": "queue"}, "queued")
			send(response{"content": "First correction"}, "steered")
			send(response{"content": "Second correction", "mode": "auto"}, "steered")
			eq(t, len(f.run.steers), 2)
			eq(t, <-f.run.steers, "[New instruction from the user]\nFirst correction")
			eq(t, <-f.run.steers, "[New instruction from the user]\nSecond correction")
			f.run.finish <- "Done"
			eq(t, receiveRun(t, f.run).Prompt, "Later")
			f.run.finish <- "Done"
		})
	}
}

func TestSendMessageReturnsAuthoritativeUserMessageAndSteerItem(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Immediate send visibility", f.cfg.WorkspaceScanRoot)
	coordPath := "/api/threads/" + p.Coordinator.ID

	start := decodeResponse[response](t, f.request("POST", coordPath+"/messages", response{
		"content": "draft",
	}, 200))
	eq(t, start["action"], any("started"))
	userID, _ := start["user_message_id"].(string)
	if userID == "" {
		t.Fatalf("expected user_message_id on started response, got %+v", start)
	}
	userMsg, ok := start["user_message"].(map[string]any)
	if !ok {
		t.Fatalf("expected authoritative user_message on started response, got %+v", start)
	}
	eq(t, userMsg["id"], any(userID))
	eq(t, userMsg["role"], any("user"))
	eq(t, userMsg["content"], any("draft"))

	firstRun := receiveRun(t, f.run)
	eq(t, firstRun.Prompt, "draft")

	// While running, steering with a non-native driver returns steer_item so the
	// client can keep and reconcile the steered user message even if WS is silent.
	steer := decodeResponse[response](t, f.request("POST", coordPath+"/messages", response{
		"content": "发布检查清单进展如何？",
		"mode":    "steer",
	}, 200))
	eq(t, steer["action"], any("steered"))
	if _, hasQueued := steer["queued_item"]; hasQueued {
		t.Fatalf("steered response must not advertise queued_item: %+v", steer)
	}
	steerItem, ok := steer["steer_item"].(map[string]any)
	if !ok || steerItem["id"] == "" {
		t.Fatalf("expected steer_item on async steered response, got %+v", steer)
	}
	eq(t, steerItem["content"], any("发布检查清单进展如何？"))

	steeredRun := receiveRun(t, f.run)
	if !strings.Contains(steeredRun.Prompt, "发布检查清单进展如何？") {
		t.Fatalf("steered run prompt = %q", steeredRun.Prompt)
	}
	f.run.finish <- "已处理"
}

func TestHandoffRequestRoutesAndBulkResolve(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("Handoffs", f.cfg.WorkspaceScanRoot)
	pid := project.Project.ID
	create := func(status string) *model.Thread {
		t.Helper()
		thread, err := f.store.CreateThread(model.Thread{ProjectID: pid, Role: "worker",
			Title: "Review draft", Status: status, Driver: "codex", Workdir: project.Project.WorkspacePath})
		must(t, err)
		return thread
	}
	register := func(thread *model.Thread, owner string) *model.Thread {
		t.Helper()
		message, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Content: "Approve draft?"}, nil)
		must(t, err)
		updated, err := f.store.UpsertThreadRequest(model.ThreadRequest{
			ProjectID: pid, ThreadID: thread.ID, SourceMessageID: message.ID, Kind: "review",
			Owner: owner, Question: "Approve draft?", NotifyCoordinator: true,
		}, model.PendingCoordinatorUpdate{})
		must(t, err)
		return updated
	}
	answering := register(create("idle"), "user")
	stale := register(create("idle"), "user")
	blocked := register(create("idle"), "sibling")
	done := "done"
	_, err := f.store.UpdateThread(blocked.ID, model.ThreadPatch{Status: &done})
	must(t, err)
	legacy := create("waiting_user")
	ready := create("done")

	snapshot := decodeResponse[struct{ Project model.Project }](t, f.request("GET", "/api/projects/"+pid, nil, http.StatusOK))
	eq(t, snapshot.Project.NeedsInputCount, 3)

	result := decodeResponse[struct{ Threads []model.Thread }](t,
		f.request("POST", "/api/projects/"+pid+"/resolve-done", nil, http.StatusOK))
	eq(t, len(result.Threads), 1)
	eq(t, result.Threads[0].ID, ready.ID)
	for _, target := range []*model.Thread{answering, stale, blocked, legacy} {
		current, err := f.store.GetThread(target.ID)
		must(t, err)
		if current.Status == "resolved" {
			t.Fatalf("bulk Resolve closed waiting thread %+v", current)
		}
	}

	messageURL := "/api/threads/" + answering.ID + "/messages"
	f.request("GET", messageURL+"/"+stale.PendingRequest.SourceMessageID, nil, http.StatusNotFound)
	f.request("GET", messageURL+"/"+answering.PendingRequest.SourceMessageID, nil, http.StatusOK)
	f.request("POST", messageURL, response{"content": "No", "request_id": stale.PendingRequest.ID}, http.StatusConflict)
	// The browser sent ordinary input before it could see the gate. An
	// explicit empty ID keeps it in FIFO; legacy clients may still omit the ID.
	ordinary := decodeResponse[struct{ Action string }](t, f.request("POST", messageURL,
		response{"content": "Ordinary input", "request_id": ""}, http.StatusOK))
	eq(t, ordinary.Action, "queued")
	stillWaiting, err := f.store.GetThread(answering.ID)
	must(t, err)
	eq(t, stillWaiting.PendingRequest.Status, "pending")
	f.request("POST", messageURL, response{"content": "No", "request_id": answering.PendingRequest.ID}, http.StatusOK)
	turn := receiveRun(t, f.run)
	if turn.ThreadID != answering.ID || !strings.Contains(turn.SystemContext, "direct user message") ||
		!strings.Contains(turn.Prompt, answering.PendingRequest.ID) {
		t.Fatalf("answer was misrouted or lost provenance: %+v", turn)
	}
	f.request("POST", messageURL, response{"content": "Again", "request_id": answering.PendingRequest.ID}, http.StatusConflict)
	dismissURL := "/api/threads/" + stale.ID + "/requests/" + stale.PendingRequest.ID + "/dismiss"
	f.request("POST", dismissURL, nil, http.StatusOK)
	f.request("POST", dismissURL, nil, http.StatusConflict)
	current, err := f.store.GetThread(stale.ID)
	must(t, err)
	eq(t, current.Status, "idle")
	eq(t, current.PendingRequest, nil)
	f.run.finish <- "Held the draft for review."
	coord, queued := receiveRun(t, f.run), receiveRun(t, f.run)
	if coord.ThreadID != project.Coordinator.ID {
		coord, queued = queued, coord
	}
	if coord.ThreadID != project.Coordinator.ID || !strings.Contains(coord.Prompt, "Held the draft for review.") {
		t.Fatalf("reply outcome was misrouted: %+v", coord)
	}
	eq(t, queued.ThreadID, answering.ID)
	eq(t, queued.Prompt, "Ordinary input")
}

// Keep server fixtures independent of the host's Pi account.
func TestMain(m *testing.M) {
	os.Unsetenv("KIMI_CODING_API_KEY")
	os.Unsetenv("DEEPSEEK_API_KEY")
	os.Setenv("PI_CODING_AGENT_DIR", os.DevNull)
	m.Run()
}

func TestUsageHTTPPiKimiAuth(t *testing.T) {
	for _, override := range []string{"absolute", "relative"} {
		t.Run(override, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			dir := filepath.Join(home, ".pi", "agent")
			if override == "absolute" {
				dir = filepath.Join(home, "custom")
				t.Setenv("PI_CODING_AGENT_DIR", dir)
			} else {
				t.Setenv("PI_CODING_AGENT_DIR", "relative")
			}
			must(t, os.MkdirAll(dir, 0700))
			must(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaultProvider":"kimi-coding"}`), 0600))
			bin := filepath.Join(dir, "pi")
			must(t, os.WriteFile(bin, fmt.Appendf(nil, `#!/bin/sh
[ "$PI_CODING_AGENT_DIR" = %q ] || exit 1
echo '{"status":"not_ready","credentials":"fixture-private"}'
`, dir), 0700))
			f := setup(t, func(cfg *config.Config) { cfg.PiBin = bin }, "")
			type response struct {
				Quotas []usage.Quota `json:"quotas"`
			}
			data, _ := f.raw("GET", "/api/usage", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusOK)
			eq(t, decodeResponse[response](t, data).Quotas[2].Reason, "refresh_required")
			data = f.request("GET", "/api/usage?refresh_quota=1", nil, http.StatusOK)
			if bytes.Contains(data, []byte("fixture-private")) {
				t.Fatal("Pi credentials leaked")
			}
			q := decodeResponse[response](t, data).Quotas[2]
			eq(t, q.Driver, "pi")
			eq(t, q.Reason, "auth_required")
		})
	}
}

func TestUsageHTTPCombinedPiProviders(t *testing.T) {
	f := setup(t, nil, "")
	t.Setenv("KIMI_CODING_API_KEY", "fixture-private-kimi")
	t.Setenv("DEEPSEEK_API_KEY", "fixture-private-deepseek")
	providers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/usages":
			io.WriteString(w, `{"usages":{"limit_5h":{"used_ratio":0.25}}}`)
		case "/user/balance":
			io.WriteString(w, `{"balance_infos":[{"currency":"CNY","total_balance":"41.79","note":"fixture-private"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer providers.Close()
	f.s.quotas = usage.NewQuotaReader(usage.QuotaOptions{
		KimiUsageURL:       providers.URL + "/usages",
		DeepSeekBalanceURL: providers.URL + "/user/balance",
	})
	data := f.request("GET", "/api/usage?refresh_quota=1", nil, http.StatusOK)
	if bytes.Contains(data, []byte("fixture-private")) {
		t.Fatal("private provider response leaked")
	}
	type response struct {
		Quotas []usage.Quota `json:"quotas"`
	}
	quotas := decodeResponse[response](t, data).Quotas
	eq(t, len(quotas), 3)
	q := quotas[2]
	eq(t, q.Driver, "pi")
	eq(t, q.Source, "pi_providers")
	eq(t, len(q.Meters), 1)
	eq(t, *q.Meters[0].RemainingPercent, 75.0)
	eq(t, len(q.Balances), 1)
	eq(t, q.Balances[0], usage.ProviderBalance{Provider: "deepseek", Currency: "CNY", Amount: 41.79})
}

func TestUsageHTTPAllowlistAndQuery(t *testing.T) {
	dir := t.TempDir()
	codexSessions := filepath.Join(dir, "rollouts")
	must(t, os.Mkdir(codexSessions, 0700))
	statusFile := filepath.Join(dir, "snapshot.json")
	agy := filepath.Join(dir, "agy")
	t.Setenv("TERRACE_CODEX_SESSIONS", codexSessions)
	t.Setenv("TERRACE_CLAUDE_PROJECTS", filepath.Join(dir, "empty"))
	t.Setenv("TERRACE_CLAUDE_STATUS_FILE", statusFile)
	must(t, os.WriteFile(filepath.Join(codexSessions, "rollout-fixture.jsonl"), fmt.Appendf(nil,
		`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","access_token":"mock-access-key","rate_limits":{"primary":{"used_percent":25,"window_minutes":300,"resets_at":1790970000},"account_id":"mock-account-id","credits":{"balance":"mock-secret-credit-string","has_credits":true}}}}`,
		time.Now().UTC().Format(time.RFC3339Nano)), 0600))
	must(t, os.WriteFile(statusFile, fmt.Appendf(nil,
		`{"rate_limits":{"seven_day":{"used_percentage":20,"resets_at":1791370000}},"transcript_path":%q,"email":"sample@example.invalid"}`, statusFile), 0600))
	must(t, os.WriteFile(agy, []byte(`#!/bin/sh
if [ "$1" = "--version" ]; then echo 1.5.14; exit 0; fi
printf '%s
' '{"quota":{"private-bucket-id":{"remaining_fraction":0.5}},"cwd":"fixture-private-path","email":"sample@example.invalid"}'
`), 0700))
	f := setup(t, func(cfg *config.Config) { cfg.AgyBin = agy }, "")
	project := f.project("Example", f.cfg.WorkspaceScanRoot)
	_, err := f.store.CreateMessage(model.Message{
		ThreadID:    project.Coordinator.ID,
		Role:        "assistant",
		AuthorLabel: "claude:sonnet",
		Usage: map[string]any{"input_tokens": 8, "output_tokens": 2, "cache_creation_tokens": 3,
			"cost_usd": 0.25, "session_id": "mock-ledger-session", "other": "fixture-private-path"},
	}, nil)
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{ThreadID: project.Coordinator.ID, Role: "assistant", AuthorLabel: "pi:provider/model"}, nil)
	must(t, err)

	d, headers := f.raw("GET", "/api/usage?window=all&refresh_quota=1", nil, nil, http.StatusOK)
	eq(t, headers.Get("Cache-Control"), "no-store")
	type usageResponse struct {
		Window      string        `json:"window"`
		GeneratedAt time.Time     `json:"generated_at"`
		Ledger      usage.Ledger  `json:"ledger"`
		Quotas      []usage.Quota `json:"quotas"`
	}
	res := decodeResponse[usageResponse](t, d)
	eq(t, res.Window, "all")
	if res.GeneratedAt.IsZero() {
		t.Fatal("generated_at is missing")
	}
	eq(t, res.Ledger.Totals.Turns, 2)
	eq(t, res.Ledger.Totals.TelemetryCoverage, 0.5)
	eq(t, res.Ledger.Totals.CacheCreationTokens, int64(3))
	eq(t, res.Ledger.Totals.ReportedCostUSD, 0.25)
	eq(t, res.Ledger.ByDriver[0].Driver, "claude")
	eq(t, res.Ledger.ByProject[0].ProjectName, "Example")
	eq(t, len(res.Quotas), 4)
	eq(t, res.Quotas[0].Driver, "claude")
	eq(t, *res.Quotas[0].Meters[0].RemainingPercent, 80.0)
	eq(t, res.Quotas[1].Driver, "codex")
	eq(t, *res.Quotas[1].Meters[0].RemainingPercent, 75.0)
	eq(t, res.Quotas[2].Driver, "pi")
	eq(t, res.Quotas[2].Status, "unavailable")
	eq(t, res.Quotas[3].Driver, "agy")
	eq(t, *res.Quotas[3].Meters[0].RemainingPercent, 50.0)
	for _, sensitive := range []string{dir, "private-bucket-id", "fixture-private-path", "sample@example.invalid",
		"mock-access-key", "mock-account-id", "mock-secret-credit-string", "mock-ledger-session",
		"transcript_path", "access_token", "session_id", "account_id", "email", "cwd"} {
		if bytes.Contains(d, []byte(sensitive)) {
			t.Errorf("usage response leaked %q", sensitive)
		}
	}

	for _, path := range []string{"/api/usage?window=nope", "/api/usage?window=",
		"/api/usage?window=7d&window=all", "/api/usage?refresh_quota=true", "/api/usage?refresh_quota="} {
		f.request("GET", path, nil, http.StatusBadRequest)
	}
	f.raw("GET", "/api/usage?refresh_quota=1", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden)
	f.raw("GET", "/api/usage?refresh_quota=1", nil, map[string]string{"Origin": "https://example.invalid"}, http.StatusForbidden)
	eq(t, decodeResponse[usageResponse](t, f.request("GET", "/api/usage", nil, http.StatusOK)).Window, "7d")
}

func TestUsageEfficiencyOperatorAndWeb(t *testing.T) {
	const path = "/ops/usage/efficiency"
	f := setup(t, nil, "")
	webResponse, err := f.web.Client().Get(f.web.URL + path)
	must(t, err)
	webResponse.Body.Close()
	eq(t, webResponse.StatusCode, http.StatusNotFound)
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	op.expect(t, "POST", path, nil, http.StatusMethodNotAllowed)
	for _, query := range []string{"window=24h", "window=", "window=all&window=today", "window=%ZZ", "refresh_quota=1", "window=all&project=test"} {
		op.expect(t, "GET", path+"?"+query, nil, http.StatusBadRequest)
	}
	empty := decodeResponse[usage.EfficiencyReport](t, op.expect(t, "GET", path, nil, http.StatusOK))
	eq(t, empty.Window, usage.Window("7d"))
	eq(t, empty.Efficiency.ByModel == nil, false)
	eq(t, len(empty.Efficiency.ByModel), 0)
	p, _, err := f.store.CreateProject(model.Project{Name: "fixture-title", WorkspacePath: t.TempDir()})
	must(t, err)
	th, err := f.store.CreateThread(model.Thread{ProjectID: p.ID, Status: "done"})
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{ThreadID: th.ID, Role: "assistant", Status: "interrupted",
		AuthorLabel: "pi:sample", Usage: map[string]any{"output_tokens": 12, "session_id": "fixture-session"}}, nil)
	must(t, err)
	for _, window := range []string{"today", "7d", "30d", "all"} {
		raw := op.expect(t, "GET", path+"?window="+window, nil, http.StatusOK)
		for _, key := range []string{"ledger", "quotas", p.Name, th.ID, "fixture-session"} {
			if bytes.Contains(raw, []byte(key)) {
				t.Errorf("unexpected field or value %q", key)
			}
		}
		report := decodeResponse[usage.EfficiencyReport](t, raw)
		eq(t, string(report.Window), window)
		eq(t, report.GeneratedAt.IsZero(), false)
		eq(t, report.Efficiency.Workers.Done, 1)
		eq(t, report.Efficiency.WasteRatio, 1.0)
		eq(t, report.Efficiency.WastedTokens, int64(12))
		web, _ := f.raw("GET", "/api/usage?window="+window, nil, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusOK)
		got := decodeResponse[usage.EfficiencyReport](t, web)
		a, err := json.Marshal(got.Efficiency)
		must(t, err)
		b, err := json.Marshal(report.Efficiency)
		must(t, err)
		eq(t, string(a), string(b))
	}
	f.s.store = &nonUsageStore{Store: f.store}
	op.expect(t, "GET", path, nil, http.StatusServiceUnavailable)
}

func TestUsageHTTPRefreshHonorsAgyTimeoutBeyondFourSeconds(t *testing.T) {
	dir := t.TempDir()
	agy := filepath.Join(dir, "agy")
	t.Setenv("TERRACE_CODEX_SESSIONS", filepath.Join(dir, "empty-codex"))
	t.Setenv("TERRACE_CLAUDE_PROJECTS", filepath.Join(dir, "empty-claude"))
	t.Setenv("TERRACE_CLAUDE_STATUS_FILE", filepath.Join(dir, "missing-status.json"))
	must(t, os.WriteFile(agy, []byte(`#!/bin/sh
if [ "$1" = "--version" ]; then echo 1.5.17; exit 0; fi
sleep 4.2
printf '%s\n' '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.9}]}]}}}'
`), 0700))
	f := setup(t, func(cfg *config.Config) { cfg.AgyBin = agy }, "")
	d := f.request("GET", "/api/usage?refresh_quota=1", nil, http.StatusOK)
	type usageResponse struct {
		Quotas []usage.Quota `json:"quotas"`
	}
	res := decodeResponse[usageResponse](t, d)
	eq(t, len(res.Quotas), 4)
	eq(t, res.Quotas[3].Driver, "agy")
	eq(t, res.Quotas[3].Status, "ok")
	eq(t, len(res.Quotas[3].Meters), 1)
	eq(t, res.Quotas[3].Meters[0].Group, "gemini")
	eq(t, *res.Quotas[3].Meters[0].RemainingPercent, 90.0)
}

func TestUsageHTTPAutomaticallyLoadsProviderSnapshots(t *testing.T) {
	dir := t.TempDir()
	agy := filepath.Join(dir, "agy")
	claude := filepath.Join(dir, "claude")
	release := filepath.Join(dir, "release")
	t.Setenv("TERRACE_CODEX_SESSIONS", filepath.Join(dir, "empty-codex"))
	t.Setenv("TERRACE_CLAUDE_PROJECTS", filepath.Join(dir, "empty-claude"))
	t.Setenv("TERRACE_CLAUDE_STATUS_FILE", "")
	must(t, os.WriteFile(agy, fmt.Appendf(nil, `#!/bin/sh
if [ "$1" = "--version" ]; then echo 1.5.18; exit 0; fi
while [ ! -f %q ]; do sleep .02; done
echo '{"quota":{"remaining_fraction":0.9,"window":"5h"}}'
`, release), 0700))
	must(t, os.WriteFile(claude, fmt.Appendf(nil, `#!/bin/sh
if [ "$1" = "--version" ]; then echo '2.1.80 (Claude Code)'; exit 0; fi
while [ ! -f %q ]; do sleep .02; done
cat <<'JSON'
{"type":"result","subtype":"success","is_error":false,"num_turns":0,"duration_api_ms":0,"total_cost_usd":0,
 "usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},
 "modelUsage":{},"result":"Current week (all models): 8%% used\nCurrent week (Sonnet): 0%% used"}
JSON
`, release), 0700))
	f := setup(t, func(cfg *config.Config) { cfg.AgyBin, cfg.ClaudeBin = agy, claude }, "")
	type usageResponse struct {
		Quotas []usage.Quota `json:"quotas"`
	}
	data, _ := f.raw("GET", "/api/usage", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusOK)
	eq(t, decodeResponse[usageResponse](t, data).Quotas[0].Reason, "refresh_required")
	eq(t, decodeResponse[usageResponse](t, data).Quotas[3].Reason, "refresh_required")
	get := func() []usage.Quota {
		return decodeResponse[usageResponse](t, f.request("GET", "/api/usage", nil, http.StatusOK)).Quotas
	}
	quotas := get()
	eq(t, quotas[0].Status, "pending")
	eq(t, quotas[0].Refreshing, true)
	eq(t, quotas[3].Status, "pending")
	eq(t, quotas[3].Refreshing, true)
	must(t, os.WriteFile(release, nil, 0600))
	for deadline := time.Now().Add(2 * time.Second); (quotas[0].Refreshing || quotas[3].Refreshing) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		quotas = get()
	}
	eq(t, quotas[3].Status, "ok")
	eq(t, *quotas[3].Meters[0].RemainingPercent, 90.0)
	eq(t, quotas[0].Status, "ok")
	eq(t, quotas[0].Source, "headless_cli")
	must(t, usage.RecordClaudeRateLimit(f.cfg.DataDir, map[string]any{
		"rateLimitType": "five_hour", "utilization": 0.4,
	}, time.Now()))
	quotas = get()
	eq(t, quotas[0].Source, "cli_stream")
	eq(t, *quotas[0].Meters[0].RemainingPercent, 60.0)

	quotas = decodeResponse[usageResponse](t, f.request("GET", "/api/usage?refresh_quota=1", nil, http.StatusOK)).Quotas
	eq(t, quotas[0].Status, "ok")
	eq(t, quotas[0].Source, "headless_cli")
	eq(t, len(quotas[0].Meters), 2)
	eq(t, *quotas[0].Meters[0].RemainingPercent, 92.0)
	eq(t, quotas[0].Meters[1].Meter, "seven_day_sonnet")
}

type stubUsageStore struct {
	model.Store
	reportFn func(context.Context, time.Time, time.Time) (usage.Ledger, error)
	ledgerFn func(context.Context, time.Time, time.Time) (usage.Ledger, error)
}

func (s *stubUsageStore) UsageReport(ctx context.Context, since, until time.Time) (usage.Ledger, usage.UsageEfficiency, error) {
	ledger, err := s.reportFn(ctx, since, until)
	return ledger, usage.UsageEfficiency{}, err
}

func (s *stubUsageStore) UsageLedger(ctx context.Context, since, until time.Time) (usage.Ledger, error) {
	return s.ledgerFn(ctx, since, until)
}

type nonUsageStore struct {
	model.Store
}

func TestUsageHTTPReportTimeoutKeepsLedger(t *testing.T) {
	f := setup(t, nil, "")
	f.s.ledgerBudget = time.Millisecond
	var start, end time.Time
	fallbacks := 0
	f.s.store = &stubUsageStore{
		Store: f.store,
		reportFn: func(ctx context.Context, since, until time.Time) (usage.Ledger, error) {
			start, end = since, until
			<-ctx.Done()
			return usage.Ledger{}, ctx.Err()
		},
		ledgerFn: func(ctx context.Context, since, until time.Time) (usage.Ledger, error) {
			fallbacks++
			eq(t, since, start)
			eq(t, until, end)
			deadline, ok := ctx.Deadline()
			if !ok || ctx.Err() != nil || time.Until(deadline) > usageLedgerFallbackTimeout {
				t.Fatalf("expected a fresh bounded ledger context, got %v", ctx)
			}
			return usage.Ledger{Totals: usage.Totals{Turns: 3}}, nil
		},
	}
	req := httptest.NewRequest("GET", f.web.URL+"/api/usage?window=30d", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, req)
	eq(t, w.Code, http.StatusOK)
	got := decodeResponse[struct {
		Ledger      *usage.Ledger   `json:"ledger"`
		Efficiency  json.RawMessage `json:"efficiency"`
		LedgerError string          `json:"ledger_error"`
	}](t, w.Body.Bytes())
	if got.Ledger == nil || got.Ledger.Totals.Turns != 3 {
		t.Fatalf("missing fallback ledger: %+v", got)
	}
	eq(t, string(got.Efficiency), "null")
	eq(t, got.LedgerError, "")
	eq(t, end.Sub(start), 30*24*time.Hour)
	eq(t, fallbacks, 1)

	// A ledger-only result cannot satisfy the operator's efficiency request.
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	op.expect(t, "GET", "/ops/usage/efficiency", nil, http.StatusServiceUnavailable)
	eq(t, fallbacks, 1)
}

func TestUsageRequestCancellation(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	for _, path := range []string{"/api/usage", "/ops/usage/efficiency"} {
		t.Run(path, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &Server{store: &stubUsageStore{
				reportFn: func(context.Context, time.Time, time.Time) (usage.Ledger, error) {
					cancel()
					return usage.Ledger{}, context.DeadlineExceeded
				},
				ledgerFn: func(context.Context, time.Time, time.Time) (usage.Ledger, error) {
					t.Fatal("retried a cancelled request")
					return usage.Ledger{}, nil
				},
			}}
			handle := s.getUsage
			if path == "/ops/usage/efficiency" {
				handle = s.getUsageEfficiency
			}
			req := httptest.NewRequestWithContext(ctx, "GET", path, nil)
			w := httptest.NewRecorder()
			_, err := handle(w, req)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected parent cancellation, got %v", err)
			}
			writeError(w, req, err)
			eq(t, w.Body.Len(), 0)
			eq(t, logs.String(), "")
		})
	}
}

func TestUsageHTTPDegradesGracefullyWhenLedgerFailsOrTimesOut(t *testing.T) {
	dir := t.TempDir()
	codexSessions := filepath.Join(dir, "rollouts")
	must(t, os.Mkdir(codexSessions, 0700))
	statusFile := filepath.Join(dir, "snapshot.json")
	t.Setenv("TERRACE_CODEX_SESSIONS", codexSessions)
	t.Setenv("TERRACE_CLAUDE_PROJECTS", filepath.Join(dir, "empty"))
	t.Setenv("TERRACE_CLAUDE_STATUS_FILE", statusFile)
	must(t, os.WriteFile(filepath.Join(codexSessions, "rollout-fixture.jsonl"), fmt.Appendf(nil,
		`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":25,"window_minutes":300,"resets_at":1790970000}}}}`,
		time.Now().UTC().Format(time.RFC3339Nano)), 0600))
	must(t, os.WriteFile(statusFile, []byte(`{"rate_limits":{"seven_day":{"used_percentage":20,"resets_at":1791370000}}}`), 0600))

	f := setup(t, nil, "")
	f.s.ledgerBudget = 30 * time.Millisecond

	type usageResponse struct {
		Window      string        `json:"window"`
		GeneratedAt time.Time     `json:"generated_at"`
		Ledger      *usage.Ledger `json:"ledger"`
		LedgerError string        `json:"ledger_error"`
		Quotas      []usage.Quota `json:"quotas"`
	}

	// 1. Slow ledger hits server ledger timeout -> HTTP 200 with quotas + ledger_error="timeout".
	f.s.store = &stubUsageStore{
		Store: f.store,
		reportFn: func(ctx context.Context, _, _ time.Time) (usage.Ledger, error) {
			<-ctx.Done()
			return usage.Ledger{}, ctx.Err()
		},
		ledgerFn: func(context.Context, time.Time, time.Time) (usage.Ledger, error) {
			return usage.Ledger{}, context.DeadlineExceeded
		},
	}
	rawTimeout := f.request("GET", "/api/usage?window=7d", nil, http.StatusOK)
	resTimeout := decodeResponse[usageResponse](t, rawTimeout)
	eq(t, resTimeout.Window, "7d")
	eq(t, resTimeout.LedgerError, "timeout")
	if resTimeout.Ledger != nil {
		t.Fatalf("expected nil ledger on timeout, got %+v", resTimeout.Ledger)
	}
	eq(t, len(resTimeout.Quotas), 3)
	eq(t, resTimeout.Quotas[0].Driver, "claude")
	eq(t, *resTimeout.Quotas[0].Meters[0].RemainingPercent, 80.0)
	eq(t, resTimeout.Quotas[1].Driver, "codex")
	eq(t, *resTimeout.Quotas[1].Meters[0].RemainingPercent, 75.0)

	// 2. Non-timeout DB error -> HTTP 200 with quotas + ledger_error="unavailable" and zero secret/path leaks.
	secretPath := "/private/db/secret-projects.db"
	f.s.store = &stubUsageStore{
		Store: f.store,
		reportFn: func(context.Context, time.Time, time.Time) (usage.Ledger, error) {
			return usage.Ledger{}, errors.New("sqlite error reading " + secretPath)
		},
	}
	rawErr := f.request("GET", "/api/usage?window=all", nil, http.StatusOK)
	if bytes.Contains(rawErr, []byte(secretPath)) {
		t.Fatalf("usage response leaked raw ledger error: %s", string(rawErr))
	}
	resErr := decodeResponse[usageResponse](t, rawErr)
	eq(t, resErr.Window, "all")
	eq(t, resErr.LedgerError, "unavailable")
	if resErr.Ledger != nil {
		t.Fatalf("expected nil ledger on error, got %+v", resErr.Ledger)
	}
	eq(t, len(resErr.Quotas), 3)
	eq(t, *resErr.Quotas[1].Meters[0].RemainingPercent, 75.0)

	// 3. Store without usageStore capability still returns quotas + ledger_error="unavailable".
	f.s.store = &nonUsageStore{Store: f.store}
	resNoStore := decodeResponse[usageResponse](t, f.request("GET", "/api/usage", nil, http.StatusOK))
	eq(t, resNoStore.LedgerError, "unavailable")
	if resNoStore.Ledger != nil {
		t.Fatalf("expected nil ledger when store lacks usageStore, got %+v", resNoStore.Ledger)
	}
	eq(t, len(resNoStore.Quotas), 3)
	eq(t, *resNoStore.Quotas[1].Meters[0].RemainingPercent, 75.0)

	// 4. Client request cancellation does not produce a degraded 200.
	f.s.ledgerBudget = 2 * time.Second
	f.s.store = &stubUsageStore{
		Store: f.store,
		reportFn: func(ctx context.Context, _, _ time.Time) (usage.Ledger, error) {
			<-ctx.Done()
			return usage.Ledger{}, ctx.Err()
		},
	}
	reqCtx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, f.web.URL+"/api/usage", nil)
	must(t, err)
	cancel()
	resp, err := f.web.Client().Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected client context.Canceled, got resp=%v err=%v", resp, err)
	}
}

func TestProjectMessageSearchAndHistoricalJump(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("Transcript search", f.cfg.WorkspaceScanRoot).Project
	other := f.project("Separate project", f.cfg.WorkspaceScanRoot)
	worker, err := f.store.CreateThread(model.Thread{ProjectID: project.ID, Title: "Archived worker", Status: "resolved"})
	must(t, err)
	m, err := f.store.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Content: "Historical balsam",
		ToolCalls: []model.ToolCall{{Name: "read", Output: "Archived payload"}},
	}, nil)
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{
		ThreadID: other.Coordinator.ID, Role: "assistant", Content: "Historical balsam from another project",
	}, nil)
	must(t, err)
	for range 201 {
		_, err := f.store.CreateMessage(model.Message{ThreadID: worker.ID, Role: "user", Content: "Recent filler"}, nil)
		must(t, err)
	}
	type searchResult struct {
		Results []model.MessageSearchResult `json:"results"`
	}
	path := "/api/projects/" + project.ID + "/search?q=balsam"
	defaultScope := decodeResponse[searchResult](t, f.request("GET", path, nil, 200))
	eq(t, len(defaultScope.Results), 0)
	withResolved := decodeResponse[searchResult](t, f.request("GET", path+"&include_resolved=1&limit=20", nil, 200))
	eq(t, len(withResolved.Results), 1)
	eq(t, withResolved.Results[0].MessageID, m.ID)
	eq(t, withResolved.Results[0].ThreadID, worker.ID)
	eq(t, withResolved.Results[0].ThreadStatus, "resolved")
	eq(t, withResolved.Results[0].ThreadTitle, "Archived worker")
	eq(t, strings.Contains(withResolved.Results[0].Snippet, "balsam"), true)
	f.request("GET", path+"&limit=-1", nil, 400)
	f.request("GET", path+"&include_resolved=foo", nil, 400)
	f.request("GET", "/api/projects/nonexistent/search?q=balsam", nil, 404)

	path = "/api/threads/" + worker.ID + "?message_id=" + url.QueryEscape(m.ID)
	type historyResponse struct {
		Messages []model.Message `json:"messages"`
		Earlier  []model.Message `json:"earlier_messages"`
	}
	history := decodeResponse[historyResponse](t, f.request("GET", path, nil, 200))
	eq(t, len(history.Messages), 40)
	eq(t, len(history.Earlier), 5)
	eq(t, history.Earlier[0].ID, m.ID)
	eq(t, history.Earlier[0].ToolCallsCount, 1)
	eq(t, history.Earlier[0].ToolCallsOmitted, true)
	eq(t, len(history.Earlier[0].ToolCalls), 0)
	fullHistory := decodeResponse[historyResponse](t, f.request("GET", path+"&include_tool_calls=1", nil, 200))
	eq(t, len(fullHistory.Earlier[0].ToolCalls), 1)
	eq(t, fullHistory.Earlier[0].ToolCalls[0].Output, "Archived payload")
}

func TestThreadToolCallsLoadOnDemand(t *testing.T) {
	f := setup(t, nil, "")
	thread := f.project("Tool history", f.cfg.WorkspaceScanRoot).Coordinator
	other := f.project("Other thread", f.cfg.WorkspaceScanRoot).Coordinator
	payload := strings.Repeat("historical tool output ", 10000)
	for _, status := range []string{"done", "error", "stopped", "streaming"} {
		tools := []model.ToolCall{{Name: status, Output: payload}, {Name: "second"}}
		if status == "streaming" {
			tools[0].Output = "live output"
		}
		_, err := f.store.CreateMessage(model.Message{ID: status, ThreadID: thread.ID, Role: "assistant",
			Status: status, ToolCalls: tools}, nil)
		must(t, err)
	}
	_, err := f.store.CreateMessage(model.Message{ID: "empty", ThreadID: thread.ID, Role: "user"}, nil)
	must(t, err)

	type threadResponse struct {
		Messages []struct {
			ID      string           `json:"id"`
			Tools   []model.ToolCall `json:"tool_calls"`
			Count   int              `json:"tool_calls_count"`
			Omitted bool             `json:"tool_calls_omitted"`
		} `json:"messages"`
	}
	path := "/api/threads/" + thread.ID
	summary := f.request("GET", path, nil, 200)
	eq(t, bytes.Contains(summary, []byte(payload)), false)
	messages := decodeResponse[threadResponse](t, summary).Messages
	eq(t, len(messages), 5)
	for _, message := range messages {
		if message.Tools == nil {
			t.Errorf("%s returned null tool_calls", message.ID)
		}
		switch message.ID {
		case "empty":
			eq(t, message.Count, 0)
			eq(t, message.Omitted, false)
			eq(t, len(message.Tools), 0)
		case "streaming":
			eq(t, message.Count, 2)
			eq(t, message.Omitted, false)
			eq(t, len(message.Tools), 2)
			eq(t, message.Tools[0].Output, "live output")
		default:
			eq(t, message.Count, 2)
			eq(t, message.Omitted, true)
			eq(t, len(message.Tools), 0)
		}
	}
	full := decodeResponse[threadResponse](t, f.request("GET", path+"?include_tool_calls=1", nil, 200)).Messages
	eq(t, len(full), len(messages))
	for _, message := range full {
		eq(t, message.Omitted, false)
		eq(t, message.Count, len(message.Tools))
		if message.ID == "empty" {
			eq(t, len(message.Tools), 0)
		} else {
			eq(t, len(message.Tools), 2)
			eq(t, message.Tools[0].Name, message.ID)
			if message.ID != "streaming" {
				eq(t, message.Tools[0].Output == payload, true)
			}
		}
	}

	type toolResponse struct {
		MessageID string           `json:"message_id"`
		ThreadID  string           `json:"thread_id"`
		Count     int              `json:"tool_calls_count"`
		Tools     []model.ToolCall `json:"tool_calls"`
	}
	const suffix = "/messages/done/tool-calls"
	detail := decodeResponse[toolResponse](t, f.request("GET", path+suffix, nil, 200))
	eq(t, detail.MessageID, "done")
	eq(t, detail.ThreadID, thread.ID)
	eq(t, detail.Count, 2)
	eq(t, len(detail.Tools), 2)
	eq(t, detail.Tools[0].Output == payload, true)
	empty := decodeResponse[toolResponse](t, f.request("GET", path+"/messages/empty/tool-calls", nil, 200))
	eq(t, empty.Count, 0)
	eq(t, empty.Tools != nil, true)
	f.request("GET", path+"/messages/unknown/tool-calls", nil, 404)
	f.request("GET", "/api/threads/"+other.ID+suffix, nil, 404)
	f.request("GET", "/api/threads/unknown"+suffix, nil, 404)
}

func TestThreadMessagePaginationLimit(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Paging", f.cfg.WorkspaceScanRoot)
	path := "/api/threads/" + p.Coordinator.ID

	type pageResponse struct {
		Messages          []model.Message `json:"messages"`
		PreviousMessageID string          `json:"previous_message_id"`
		HasMore           bool            `json:"has_more"`
		Earlier           []model.Message `json:"earlier_messages"`
	}

	var ids []string
	for i := range 210 {
		m, err := f.store.CreateMessage(model.Message{
			ThreadID: p.Coordinator.ID,
			Role:     "assistant",
			Content:  "msg-" + strconv.Itoa(i),
		}, nil)
		must(t, err)
		ids = append(ids, m.ID)
	}

	// Default returns the latest 40 messages with previous_message_id and has_more set.
	page := decodeResponse[pageResponse](t, f.request("GET", path, nil, 200))
	eq(t, len(page.Messages), 40)
	eq(t, page.Messages[0].ID, ids[170])
	eq(t, page.Messages[39].ID, ids[209])
	eq(t, page.PreviousMessageID, ids[169])
	eq(t, page.HasMore, true)

	// Explicit smaller limit is respected.
	small := decodeResponse[pageResponse](t, f.request("GET", path+"?limit=15", nil, 200))
	eq(t, len(small.Messages), 15)
	eq(t, small.Messages[0].ID, ids[195])
	eq(t, small.PreviousMessageID, ids[194])
	eq(t, small.HasMore, true)

	// Explicit larger limit is clamped at 200.
	clamped := decodeResponse[pageResponse](t, f.request("GET", path+"?limit=500", nil, 200))
	eq(t, len(clamped.Messages), 200)
	eq(t, clamped.Messages[0].ID, ids[10])
	eq(t, clamped.PreviousMessageID, ids[9])
	eq(t, clamped.HasMore, true)

	// Non-positive or malformed limit falls back safely to default 40.
	for _, query := range []string{"?limit=0", "?limit=-5", "?limit=abc"} {
		fallback := decodeResponse[pageResponse](t, f.request("GET", path+query, nil, 200))
		eq(t, len(fallback.Messages), 40)
		eq(t, fallback.PreviousMessageID, ids[169])
		eq(t, fallback.HasMore, true)
	}

	// Historical context lookup still works when target is outside the 40-message page.
	jumped := decodeResponse[pageResponse](t, f.request("GET", path+"?message_id="+url.QueryEscape(ids[0]), nil, 200))
	eq(t, len(jumped.Messages), 40)
	eq(t, jumped.PreviousMessageID, ids[169])
	eq(t, jumped.HasMore, true)
	eq(t, len(jumped.Earlier), 5)
	eq(t, jumped.Earlier[0].ID, ids[0])

	// Thread with <= 40 messages has empty previous_message_id and has_more=false.
	shortWorker, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID, Title: "Short"})
	must(t, err)
	for i := range 40 {
		_, err := f.store.CreateMessage(model.Message{
			ThreadID: shortWorker.ID, Role: "user", Content: "short-" + strconv.Itoa(i),
		}, nil)
		must(t, err)
	}
	exact := decodeResponse[pageResponse](t, f.request("GET", "/api/threads/"+shortWorker.ID, nil, 200))
	eq(t, len(exact.Messages), 40)
	eq(t, exact.PreviousMessageID, "")
	eq(t, exact.HasMore, false)
}

func TestThreadMessagesBeforeCursorPagination(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Cursor paging", f.cfg.WorkspaceScanRoot)
	coordPath := "/api/threads/" + p.Coordinator.ID
	messagesPath := coordPath + "/messages"

	type messagesPage struct {
		ThreadID          string          `json:"thread_id"`
		Messages          []model.Message `json:"messages"`
		PreviousMessageID string          `json:"previous_message_id"`
		HasMore           bool            `json:"has_more"`
	}

	var ids []string
	for i := range 95 {
		tools := []model.ToolCall{}
		if i == 10 {
			tools = []model.ToolCall{{Name: "read_file", Output: "cursor tool output"}}
		}
		m, err := f.store.CreateMessage(model.Message{
			ThreadID:  p.Coordinator.ID,
			Role:      "assistant",
			Content:   "cursor-msg-" + strconv.Itoa(i),
			ToolCalls: tools,
		}, nil)
		must(t, err)
		ids = append(ids, m.ID)
	}

	// Without before, GET /messages returns the latest 40 messages with has_more=true.
	latest := decodeResponse[messagesPage](t, f.request("GET", messagesPath, nil, 200))
	eq(t, latest.ThreadID, p.Coordinator.ID)
	eq(t, len(latest.Messages), 40)
	eq(t, latest.Messages[0].ID, ids[55])
	eq(t, latest.Messages[39].ID, ids[94])
	eq(t, latest.PreviousMessageID, ids[54])
	eq(t, latest.HasMore, true)

	// Walk backwards using before cursor until has_more is false.
	collected := append([]model.Message{}, latest.Messages...)
	cursor := latest.Messages[0].ID
	pages := 1
	hasMore := latest.HasMore
	for hasMore {
		next := decodeResponse[messagesPage](t, f.request("GET", messagesPath+"?before="+url.QueryEscape(cursor)+"&limit=40", nil, 200))
		pages++
		if len(next.Messages) == 0 {
			t.Fatalf("expected non-empty older page before %s", cursor)
		}
		collected = append(next.Messages, collected...)
		cursor = next.Messages[0].ID
		hasMore = next.HasMore
		if hasMore {
			eq(t, next.PreviousMessageID != "", true)
		} else {
			eq(t, next.PreviousMessageID, "")
		}
	}
	eq(t, pages, 3)
	eq(t, len(collected), len(ids))
	for i, wantID := range ids {
		eq(t, collected[i].ID, wantID)
	}
	// Summary mode omits heavy tool calls by default, include_tool_calls=1 restores them.
	eq(t, collected[10].ToolCallsCount, 1)
	eq(t, collected[10].ToolCallsOmitted, true)
	eq(t, len(collected[10].ToolCalls), 0)
	withTools := decodeResponse[messagesPage](t, f.request("GET", messagesPath+"?before="+url.QueryEscape(ids[15])+"&limit=40&include_tool_calls=1", nil, 200))
	eq(t, len(withTools.Messages), 15)
	eq(t, len(withTools.Messages[10].ToolCalls), 1)
	eq(t, withTools.Messages[10].ToolCalls[0].Output, "cursor tool output")

	// Requesting before the very first message returns 200 with empty non-nil list and has_more=false.
	atStart := decodeResponse[messagesPage](t, f.request("GET", messagesPath+"?before="+url.QueryEscape(ids[0]), nil, 200))
	eq(t, len(atStart.Messages), 0)
	eq(t, atStart.Messages != nil, true)
	eq(t, atStart.PreviousMessageID, "")
	eq(t, atStart.HasMore, false)

	// Exact-multiple boundary (80 messages -> second page of 40 has has_more=false, no extra round-trip).
	exactWorker, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID, Title: "Exact 80"})
	must(t, err)
	var workerIDs []string
	for i := range 80 {
		m, err := f.store.CreateMessage(model.Message{
			ThreadID: exactWorker.ID, Role: "user", Content: "exact-" + strconv.Itoa(i),
		}, nil)
		must(t, err)
		workerIDs = append(workerIDs, m.ID)
	}
	wPage1 := decodeResponse[messagesPage](t, f.request("GET", "/api/threads/"+exactWorker.ID+"/messages?limit=40", nil, 200))
	eq(t, len(wPage1.Messages), 40)
	eq(t, wPage1.Messages[0].ID, workerIDs[40])
	eq(t, wPage1.PreviousMessageID, workerIDs[39])
	eq(t, wPage1.HasMore, true)

	wPage2 := decodeResponse[messagesPage](t, f.request("GET", "/api/threads/"+exactWorker.ID+"/messages?before="+url.QueryEscape(workerIDs[40])+"&limit=40", nil, 200))
	eq(t, len(wPage2.Messages), 40)
	eq(t, wPage2.Messages[0].ID, workerIDs[0])
	eq(t, wPage2.Messages[39].ID, workerIDs[39])
	eq(t, wPage2.PreviousMessageID, "")
	eq(t, wPage2.HasMore, false)

	// Invalid cursor, cross-thread cursor, and unknown thread all return 404.
	f.request("GET", messagesPath+"?before=msg_unknown", nil, 404)
	f.request("GET", messagesPath+"?before="+url.QueryEscape(workerIDs[0]), nil, 404)
	f.request("GET", "/api/threads/thr_unknown/messages", nil, 404)
}

type forbidAssetListStore struct {
	*db.Database
	t *testing.T
}

func (s *forbidAssetListStore) ListMemory(string, string) ([]model.MemoryItem, error) {
	s.t.Errorf("summary mode must not call ListMemory")
	return nil, errors.New("ListMemory forbidden in summary mode")
}

func (s *forbidAssetListStore) ListLibrary(string) ([]model.LibraryItem, error) {
	s.t.Errorf("summary mode must not call ListLibrary")
	return nil, errors.New("ListLibrary forbidden in summary mode")
}

func TestProjectSummaryMode(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Summary Target", f.cfg.WorkspaceScanRoot)
	other := f.project("Isolated Other", f.cfg.WorkspaceScanRoot)

	worker, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID, Title: "Worker A"})
	must(t, err)
	must(t, f.store.AddThreadTokens(p.Coordinator.ID, 1200, 300))
	must(t, f.store.AddThreadTokens(worker.ID, 450, 50))

	const memMarker = "SECRET_LARGE_MEMORY_PAYLOAD"
	const libMarker = "SECRET_LARGE_LIBRARY_PAYLOAD"
	_, err = f.store.UpsertMemory(p.Project.ID, "decisions", "arch", memMarker+" one", p.Coordinator.ID, model.MemoryPatch{})
	must(t, err)
	_, err = f.store.UpsertMemory(p.Project.ID, "notes", "perf", memMarker+" two", worker.ID, model.MemoryPatch{})
	must(t, err)
	_, err = f.store.UpsertMemory(other.Project.ID, "notes", "other", "unrelated", other.Coordinator.ID, model.MemoryPatch{})
	must(t, err)

	for i := range 3 {
		_, err = f.store.AddLibraryItem(model.LibraryItem{
			ProjectID:   p.Project.ID,
			Title:       "Doc " + strconv.Itoa(i),
			ContentText: libMarker + " " + strconv.Itoa(i),
		})
		must(t, err)
	}
	_, err = f.store.AddLibraryItem(model.LibraryItem{
		ProjectID:   other.Project.ID,
		Title:       "Other Doc",
		ContentText: "unrelated doc",
	})
	must(t, err)

	base := "/api/projects/" + p.Project.ID

	// Summary mode omits full memory/library payloads and returns fast counts + total tokens.
	summaryBytes := f.request("GET", base+"?summary=1", nil, 200)
	eq(t, bytes.Contains(summaryBytes, []byte(memMarker)), false)
	eq(t, bytes.Contains(summaryBytes, []byte(libMarker)), false)

	rawSummary := decodeResponse[map[string]json.RawMessage](t, summaryBytes)
	if _, hasMemory := rawSummary["memory"]; hasMemory {
		t.Fatalf("summary response must omit memory key, got %s", string(rawSummary["memory"]))
	}
	if _, hasLibrary := rawSummary["library"]; hasLibrary {
		t.Fatalf("summary response must omit library key, got %s", string(rawSummary["library"]))
	}

	type projectResp struct {
		Project            model.Project       `json:"project"`
		IsGit              bool                `json:"is_git"`
		Threads            []model.Thread      `json:"threads"`
		Memory             []model.MemoryItem  `json:"memory"`
		Library            []model.LibraryItem `json:"library"`
		MemoryCount        int                 `json:"memory_count"`
		LibraryCount       int                 `json:"library_count"`
		ProjectTotalTokens int64               `json:"project_total_tokens"`
	}
	summary := decodeResponse[projectResp](t, summaryBytes)
	eq(t, summary.Project.ID, p.Project.ID)
	eq(t, len(summary.Threads), 2)
	eq(t, summary.MemoryCount, 2)
	eq(t, summary.LibraryCount, 3)
	eq(t, summary.ProjectTotalTokens, int64(2000))

	// Default mode remains backward-compatible with full memory & library slices plus counts.
	fullBytes := f.request("GET", base, nil, 200)
	eq(t, bytes.Contains(fullBytes, []byte(memMarker)), true)
	eq(t, bytes.Contains(fullBytes, []byte(libMarker)), true)
	full := decodeResponse[projectResp](t, fullBytes)
	eq(t, full.Project.ID, p.Project.ID)
	eq(t, len(full.Threads), 2)
	eq(t, len(full.Memory), 2)
	eq(t, len(full.Library), 3)
	eq(t, full.MemoryCount, 2)
	eq(t, full.LibraryCount, 3)
	eq(t, full.ProjectTotalTokens, int64(2000))

	// Verify summary mode never calls ListMemory or ListLibrary when the store supports CountProjectAssets.
	strictStore := &forbidAssetListStore{Database: f.store, t: t}
	strictOrch := orchestrator.New(orchestrator.Options{
		Store: strictStore, Worktrees: f.wm, Bus: f.bus, DefaultModelForDriver: f.cfg.DefaultModelForDriver,
		Drivers: func(string) (model.AgentDriver, error) { return f.run, nil },
		DataDirs: orchestrator.DataDirs{
			CtxDir: f.cfg.CtxDir, MemoryDir: f.cfg.MemoryDir, WorktreesDir: f.cfg.WorktreesDir,
			LibraryDir: f.cfg.LibraryDir, NotesDir: f.cfg.NotesDir, UploadsDir: f.cfg.UploadsDir, HubSockPath: f.cfg.HubSockPath,
		},
	})
	strictSrv, err := New(Options{Config: f.cfg, Store: strictStore, Orchestrator: strictOrch, Worktrees: f.wm, Bus: f.bus})
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		must(t, strictSrv.Shutdown(ctx))
		must(t, strictOrch.StopHubServer(ctx))
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+base+"?summary=1", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	strictSrv.ServeHTTP(rec, req)
	eq(t, rec.Code, http.StatusOK)
	strictSummary := decodeResponse[projectResp](t, rec.Body.Bytes())
	eq(t, strictSummary.MemoryCount, 2)
	eq(t, strictSummary.LibraryCount, 3)
	eq(t, strictSummary.ProjectTotalTokens, int64(2000))
}

func TestConfigEffortPatchContextTrackingAndDiffStat(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	mockAgy := filepath.Join(t.TempDir(), "agy")
	must(t, os.WriteFile(mockAgy, []byte("#!/bin/sh\n"+
		"if [ \"$1\" = models ]; then\n"+
		"  printf 'gemini-2.5-pro-low\\tGemini 2.5 Pro (Low)\\n'\n"+
		"  printf 'gemini-2.5-pro-medium\\tGemini 2.5 Pro (Medium)\\n'\n"+
		"  printf 'gemini-2.5-pro-high\\tGemini 2.5 Pro (High)\\n'\n"+
		"  printf 'gemini-2.5-pro-xhigh\\tGemini 2.5 Pro (XHigh)\\n'\n"+
		"  printf 'gemini-2.5-router\\tRouter (Auto)\\n'\n"+
		"  exit 0\n"+
		"fi\nexit 0\n"), 0700))
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = false
		cfg.AgyBin = mockAgy
		cfg.CodexBin = "/bin/sh"
		cfg.ClaudeBin = "/bin/sh"
		cfg.PiBin = "/bin/sh"
	}, "")
	// GET /api/config exposes supported effort tiers per harness.
	cfgBody := f.request("GET", "/api/config", nil, 200)
	var cfgResp struct {
		Efforts map[string][]string `json:"efforts"`
		Catalog struct {
			Drivers []struct {
				ID      string   `json:"id"`
				Efforts []string `json:"efforts"`
			} `json:"drivers"`
		} `json:"catalog"`
	}
	must(t, json.Unmarshal(cfgBody, &cfgResp))
	for _, drv := range []string{"agy", "codex", "claude", "pi"} {
		for _, tier := range []string{"low", "medium", "high", "xhigh", "max"} {
			if !slices.Contains(cfgResp.Efforts[drv], tier) {
				t.Fatalf("driver %q missing effort %q in /api/config: %+v", drv, tier, cfgResp.Efforts)
			}
		}
	}
	if len(cfgResp.Catalog.Drivers) < 4 {
		t.Fatalf("missing drivers in /api/config catalog: %+v", cfgResp.Catalog.Drivers)
	}
	// GET /api/meta also exposes efforts map and per-driver catalog efforts.
	metaBody := f.request("GET", "/api/meta", nil, 200)
	var metaResp struct {
		Efforts map[string][]string `json:"efforts"`
		Catalog struct {
			Drivers []struct {
				ID      string   `json:"id"`
				Efforts []string `json:"efforts"`
			} `json:"drivers"`
		} `json:"catalog"`
	}
	must(t, json.Unmarshal(metaBody, &metaResp))
	for _, drv := range []string{"agy", "codex", "claude", "pi"} {
		if !slices.Contains(metaResp.Efforts[drv], "max") {
			t.Fatalf("/api/meta missing max effort for %q: %+v", drv, metaResp.Efforts)
		}
	}
	for _, entry := range metaResp.Catalog.Drivers {
		if !slices.Contains(entry.Efforts, "high") || !slices.Contains(entry.Efforts, "max") {
			t.Fatalf("/api/meta catalog driver %q efforts incomplete: %+v", entry.ID, entry.Efforts)
		}
	}

	repo := filepath.Join(f.cfg.WorkspaceScanRoot, "effort-repo")
	must(t, os.Mkdir(repo, 0700))
	must(t, f.wm.InitGitRepo(repo))
	gitReviewTest(t, repo, "config", "user.name", "Terrace Fixture")
	gitReviewTest(t, repo, "config", "user.email", "fixture@example.invalid")
	must(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("initial\n"), 0600))
	if res := f.wm.CommitWorktree(repo, "init"); !res.OK {
		t.Fatalf("initial commit failed: %+v", res)
	}

	p := f.project("Effort & DiffStat", repo)
	type threadWrap struct {
		Thread model.Thread `json:"thread"`
	}
	// Patch effort on coordinator (agy): valid succeeds, invalid returns 400.
	patched := decodeResponse[threadWrap](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"effort": "max"}, 200))
	eq(t, patched.Thread.Effort, "max")
	f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"effort": "ultra"}, 400)

	// Switching driver from claude (effort=max) to codex preserves valid effort; legacy incompatible effort is cleared cleanly.
	switched := decodeResponse[threadWrap](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "codex", "model": "gpt-5.4"}, 200))
	eq(t, switched.Thread.Driver, "codex")
	eq(t, switched.Thread.Effort, "max")
	legacyEffort := "legacy-unsupported"
	if _, err := f.store.UpdateThread(p.Coordinator.ID, model.ThreadPatch{Effort: &legacyEffort}); err != nil {
		t.Fatal(err)
	}
	cleared := decodeResponse[threadWrap](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "claude", "model": "opus"}, 200))
	eq(t, cleared.Thread.Driver, "claude")
	eq(t, cleared.Thread.Effort, "")
	// Setting claude and codex efforts directly and combined driver+effort patches persist cleanly.
	patchedClaude := decodeResponse[threadWrap](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"effort": "xhigh"}, 200))
	eq(t, patchedClaude.Thread.Effort, "xhigh")
	// Per-model validation: codex gpt-5.4 supports max, while o3 rejects max and auto-clears stale max on model switch.
	patchedMax := decodeResponse[threadWrap](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "codex", "model": "gpt-5.4", "effort": "max"}, 200))
	eq(t, patchedMax.Thread.Effort, "max")
	f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "codex", "model": "gpt-5.4", "effort": "ultra"}, 400)
	f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "codex", "model": "o3", "effort": "max"}, 400)
	switchedO3 := decodeResponse[threadWrap](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"model": "o3"}, 200))
	eq(t, switchedO3.Thread.Model, "o3")
	eq(t, switchedO3.Thread.Effort, "")
	// Non-effort agy router and legacy Claude 4.5 models reject non-empty effort.
	f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "agy", "model": "gemini-2.5-router", "effort": "high"}, 400)
	f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "claude", "model": "claude-haiku-4-5", "effort": "high"}, 400)
	patchedCodex := decodeResponse[threadWrap](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "codex", "model": "gpt-5.4", "effort": "medium"}, 200))
	eq(t, patchedCodex.Thread.Driver, "codex")
	eq(t, patchedCodex.Thread.Effort, "medium")
	f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{"driver": "claude", "effort": "bogus"}, 400)

	// Creating a worker with codex/claude effort persists cleanly; invalid effort fails with 400.
	codexWorker := decodeResponse[threadWrap](t, f.request("POST", "/api/projects/"+p.Project.ID+"/threads", response{
		"title": "Codex Worker", "workspace_mode": "shared", "driver": "codex", "model": "gpt-5.4", "effort": "xhigh", "auto_start": false,
	}, 200)).Thread
	eq(t, codexWorker.Driver, "codex")
	eq(t, codexWorker.Effort, "xhigh")
	f.request("POST", "/api/projects/"+p.Project.ID+"/threads", response{
		"title": "Bad Effort Worker", "workspace_mode": "shared", "driver": "claude", "effort": "bogus", "auto_start": false,
	}, 400)

	// Context window tracking via driver usage event updates thread fields and broadcasts thread.updated.
	// Billing input_tokens (250k cumulative) stays distinct from single-call context_tokens (42k).
	ws := f.ws(nil)
	f.run.usage = map[string]any{
		"input_tokens": 250000, "output_tokens": 500, "context_tokens": 42000, "context_window": 200000,
	}
	f.request("POST", "/api/threads/"+p.Coordinator.ID+"/messages", response{"content": "ping"}, 200)
	req := receiveRun(t, f.run)
	eq(t, req.Effort, "medium")

	// While running on codex (effort=medium), queue a draft runtime override switching to claude + effort=max,
	// and verify invalid effort is rejected with 400 without enqueuing.
	f.request("POST", "/api/threads/"+p.Coordinator.ID+"/messages", response{
		"content": "bad queued effort", "driver": "claude", "model": "sonnet", "effort": "bogus", "mode": "queue",
	}, 400)
	queued := decodeResponse[response](t, f.request("POST", "/api/threads/"+p.Coordinator.ID+"/messages", response{
		"content": "switch to claude max", "driver": "claude", "model": "opus", "effort": "max", "mode": "queue",
	}, 200))
	eq(t, queued["action"], any("queued"))
	queuedItem := queued["queued_item"].(map[string]any)
	eq(t, queuedItem["driver"], any("claude"))
	eq(t, queuedItem["effort"], any("max"))
	eq(t, queuedItem["effort_set"], any(true))

	f.run.finish <- "pong"
	// The queued turn starts automatically with claude + effort=max.
	req2 := receiveRun(t, f.run)
	eq(t, req2.Model, "opus")
	eq(t, req2.Effort, "max")
	f.run.usage = map[string]any{
		"input_tokens": 250000, "output_tokens": 500, "context_tokens": 42000, "context_window": 200000,
	}
	f.run.finish <- "claude max done"
	event(t, ws, "thread.updated", func(data response) bool {
		thread, _ := data["thread"].(map[string]any)
		return thread["id"] == p.Coordinator.ID && thread["status"] == "idle" &&
			thread["driver"] == "claude" && thread["effort"] == "max" &&
			thread["context_tokens"] == float64(42000) && thread["context_window"] == float64(200000)
	})

	// Corrupted historical context_tokens (> context_window) must be sanitized to 0 on API reads.
	bogusTokens, bogusWindow := 203358441, 1000000
	if _, err := f.store.UpdateThread(p.Coordinator.ID, model.ThreadPatch{
		ContextTokens: &bogusTokens, ContextWindow: &bogusWindow,
	}); err != nil {
		t.Fatal(err)
	}
	gotThread := decodeResponse[threadWrap](t, f.request("GET", "/api/threads/"+p.Coordinator.ID, nil, 200))
	eq(t, gotThread.Thread.ContextTokens, 0)
	eq(t, gotThread.Thread.ContextWindow, 1000000)
	type threadsWrap struct {
		Threads []model.Thread `json:"threads"`
	}
	listed := decodeResponse[threadsWrap](t, f.request("GET", "/api/projects/"+p.Project.ID+"/threads", nil, 200))
	eq(t, listed.Threads[0].ContextTokens, 0)
	projSummary := decodeResponse[threadsWrap](t, f.request("GET", "/api/projects/"+p.Project.ID+"?summary=1", nil, 200))
	eq(t, projSummary.Threads[0].ContextTokens, 0)

	// Diff-stat endpoint for both worktree and shared workers (and ?stat=1 alias).
	wtWorker := decodeResponse[threadWrap](t, f.request("POST", "/api/projects/"+p.Project.ID+"/threads", response{
		"title": "WT Stat", "workspace_mode": "worktree", "auto_start": false,
	}, 200)).Thread
	must(t, os.WriteFile(filepath.Join(wtWorker.Workdir, "new_file.txt"), []byte("hello\nworld\n"), 0600))
	must(t, os.WriteFile(filepath.Join(wtWorker.Workdir, "README.md"), []byte("changed\nline2\n"), 0600))
	wtStat := decodeResponse[model.DiffStat](t, f.request("GET", "/api/threads/"+wtWorker.ID+"/diff-stat", nil, 200))
	eq(t, wtStat.IsGit, true)
	eq(t, wtStat.Branch, wtWorker.BranchName)
	eq(t, wtStat.BaseBranch, wtWorker.BaseBranch)
	eq(t, wtStat.WorktreeMode, "worktree")
	eq(t, wtStat.Dirty, true)
	eq(t, wtStat.Additions, 2)
	eq(t, wtStat.Deletions, 1)
	eq(t, wtStat.FilesChanged, 2)

	// Alias GET /api/threads/{id}/diff?stat=1 returns identical lightweight DiffStat.
	aliasStat := decodeResponse[model.DiffStat](t, f.request("GET", "/api/threads/"+wtWorker.ID+"/diff?stat=1", nil, 200))
	eq(t, aliasStat, wtStat)

	sharedWorker := decodeResponse[threadWrap](t, f.request("POST", "/api/projects/"+p.Project.ID+"/threads", response{
		"title": "Shared Stat", "workspace_mode": "shared", "auto_start": false,
	}, 200)).Thread
	must(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("shared1\nshared2\nshared3\n"), 0600))
	sharedStat := decodeResponse[model.DiffStat](t, f.request("GET", "/api/threads/"+sharedWorker.ID+"/diff-stat", nil, 200))
	eq(t, sharedStat.IsGit, true)
	eq(t, sharedStat.WorktreeMode, "shared")
	eq(t, sharedStat.Dirty, true)
	eq(t, sharedStat.Additions, 3)
	eq(t, sharedStat.Deletions, 1)
	eq(t, sharedStat.FilesChanged, 1)
}

func TestRecentThreadsAndGlobalSearchEndpoints(t *testing.T) {
	f := setup(t, nil, "")
	alpha := f.project("Alpha Workspace", f.cfg.WorkspaceScanRoot)
	beta := f.project("Beta Workspace", f.cfg.WorkspaceScanRoot)

	wAlpha, err := f.store.CreateThread(model.Thread{
		ProjectID: alpha.Project.ID, Title: "Alpha Feature", WorkspaceMode: "worktree", BranchName: "feat/alpha",
	})
	must(t, err)
	wBeta, err := f.store.CreateThread(model.Thread{
		ProjectID: beta.Project.ID, Title: "Beta Migration", WorkspaceMode: "shared",
		LastSummary: "Completed auroraquery schema check",
	})
	must(t, err)
	wResolved, err := f.store.CreateThread(model.Thread{
		ProjectID: beta.Project.ID, Title: "Archived Auroraquery", Status: "resolved",
	})
	must(t, err)

	_, err = f.store.CreateMessage(model.Message{
		ThreadID: wAlpha.ID, Role: "assistant", AuthorLabel: "Worker",
		Content: "Verified auroraquery across shards.", Status: "done",
	}, nil)
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{
		ThreadID: wResolved.ID, Role: "assistant", AuthorLabel: "Worker",
		Content: "Old auroraquery note.", Status: "done",
	}, nil)
	must(t, err)

	type recentResp struct {
		Threads []model.RecentThread `json:"threads"`
	}
	recent := decodeResponse[recentResp](t, f.request("GET", "/api/threads/recent?limit=15", nil, 200))
	eq(t, len(recent.Threads), 2)
	// Both workers are present with project metadata and workspace_mode.
	seen := map[string]model.RecentThread{}
	for _, item := range recent.Threads {
		seen[item.ID] = item
	}
	eq(t, seen[wAlpha.ID].ProjectName, "Alpha Workspace")
	eq(t, seen[wAlpha.ID].WorkspaceMode, "worktree")
	eq(t, seen[wBeta.ID].ProjectName, "Beta Workspace")
	eq(t, seen[wBeta.ID].WorkspaceMode, "shared")

	recentCap := decodeResponse[recentResp](t, f.request("GET", "/api/threads/recent?limit=1", nil, 200))
	eq(t, len(recentCap.Threads), 1)

	recentExcluded := decodeResponse[recentResp](t, f.request("GET", "/api/threads/recent?limit=1&exclude_project_id="+alpha.Project.ID, nil, 200))
	eq(t, len(recentExcluded.Threads), 1)
	eq(t, recentExcluded.Threads[0].ID, wBeta.ID)

	recentWithResolved := decodeResponse[recentResp](t, f.request("GET", "/api/threads/recent?include_resolved=1", nil, 200))
	eq(t, len(recentWithResolved.Threads), 3)

	f.request("GET", "/api/threads/recent?limit=0", nil, 400)
	f.request("GET", "/api/threads/recent?limit=101", nil, 400)
	f.request("GET", "/api/threads/recent?include_resolved=yes", nil, 400)

	// Global search endpoint
	found := decodeResponse[model.GlobalSearchResults](t, f.request("GET", "/api/search?q=auroraquery&limit=25", nil, 200))
	eq(t, len(found.Threads), 1)
	eq(t, found.Threads[0].ID, wBeta.ID)
	eq(t, found.Threads[0].ProjectName, "Beta Workspace")
	eq(t, len(found.Messages), 1)
	eq(t, found.Messages[0].ThreadID, wAlpha.ID)
	eq(t, found.Messages[0].ProjectName, "Alpha Workspace")

	foundExcluded := decodeResponse[model.GlobalSearchResults](t, f.request("GET", "/api/search?q=auroraquery&exclude_project_id="+alpha.Project.ID, nil, 200))
	eq(t, len(foundExcluded.Threads), 1)
	eq(t, foundExcluded.Threads[0].ID, wBeta.ID)
	eq(t, len(foundExcluded.Messages), 0)

	foundAll := decodeResponse[model.GlobalSearchResults](t, f.request("GET", "/api/search?q=auroraquery&include_resolved=1", nil, 200))
	eq(t, len(foundAll.Threads), 2)
	eq(t, len(foundAll.Messages), 2)

	blank := decodeResponse[model.GlobalSearchResults](t, f.request("GET", "/api/search?q=", nil, 200))
	eq(t, len(blank.Threads), 0)
	eq(t, len(blank.Messages), 0)

	f.request("GET", "/api/search?q=ok&limit=0", nil, 400)
	f.request("GET", "/api/search?q=ok&limit=101", nil, 400)
	f.request("GET", "/api/search?q=ok&include_resolved=invalid", nil, 400)
	f.request("GET", "/api/search?q="+strings.Repeat("a", 257), nil, 400)
}

func TestProjectActivityAndReuseExisting(t *testing.T) {
	f := setup(t, nil, "")
	workspace := filepath.Join(f.cfg.WorkspaceScanRoot, "reuse-ws")
	must(t, os.MkdirAll(workspace, 0755))

	// 1. Atomic reuse_existing on POST /api/projects avoids duplicates under same-name creation.
	p1 := decodeResponse[struct {
		Project model.Project `json:"project"`
		Reused  bool          `json:"reused"`
	}](t, f.request("POST", "/api/projects", response{
		"name": "shared:ops", "workspace_path": workspace, "reuse_existing": true,
	}, 200))
	eq(t, p1.Reused, false)

	p2 := decodeResponse[struct {
		Project model.Project `json:"project"`
		Reused  bool          `json:"reused"`
	}](t, f.request("POST", "/api/projects", response{
		"name": "shared:ops", "workspace_path": workspace, "reuse_existing": true,
	}, 200))
	eq(t, p2.Reused, true)
	eq(t, p2.Project.ID, p1.Project.ID)

	// 2. Atomic reuse_existing on POST /api/projects/{id}/threads avoids duplicate threads.
	t1 := decodeResponse[struct {
		Thread model.Thread `json:"thread"`
		Reused bool         `json:"reused"`
	}](t, f.request("POST", "/api/projects/"+p1.Project.ID+"/threads", response{
		"title": "topic:alpha", "workspace_mode": "shared", "auto_start": false, "reuse_existing": true,
	}, 200))
	eq(t, t1.Reused, false)
	eq(t, t1.Thread.Status, "idle")

	t2 := decodeResponse[struct {
		Thread model.Thread `json:"thread"`
		Reused bool         `json:"reused"`
	}](t, f.request("POST", "/api/projects/"+p1.Project.ID+"/threads", response{
		"title": "topic:alpha", "workspace_mode": "shared", "auto_start": false, "reuse_existing": true,
	}, 200))
	eq(t, t2.Reused, true)
	eq(t, t2.Thread.ID, t1.Thread.ID)

	// 3. GET /api/projects/{id}/activity returns 404 for unknown project and accurate snake_case JSON when idle vs active.
	f.request("GET", "/api/projects/proj_missing/activity", nil, 404)

	idleRaw := f.request("GET", "/api/projects/"+p1.Project.ID+"/activity", nil, 200)
	var idleMap map[string]any
	must(t, json.Unmarshal(idleRaw, &idleMap))
	for _, key := range []string{
		"active_turns", "coordinator_running", "running_workers",
		"waiting_user_threads", "runnable_queued_turns", "deliverable_coord_updates", "paused_threads",
	} {
		if _, ok := idleMap[key]; !ok {
			t.Fatalf("activity JSON missing key %q: %s", key, string(idleRaw))
		}
	}
	idleAct := decodeResponse[orchestrator.ProjectActivity](t, idleRaw)
	eq(t, idleAct.ActiveTurns, 0)
	eq(t, idleAct.RunningWorkers, 0)

	// Start a turn on t1 and observe running activity, then finish and observe quiescence.
	f.request("POST", "/api/threads/"+t1.Thread.ID+"/messages", response{"content": "ping"}, 200)
	receiveRun(t, f.run)
	activeAct := decodeResponse[orchestrator.ProjectActivity](t, f.request("GET", "/api/projects/"+p1.Project.ID+"/activity", nil, 200))
	eq(t, activeAct.ActiveTurns, 1)
	eq(t, activeAct.RunningWorkers, 1)
	eq(t, activeAct.CoordinatorRunning, false)

	f.run.finish <- "pong"
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		after := decodeResponse[orchestrator.ProjectActivity](t, f.request("GET", "/api/projects/"+p1.Project.ID+"/activity", nil, 200))
		if after.ActiveTurns == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("project activity did not return to 0 active turns after worker finished")
}

func TestProjectCoordinatorRunningModeAPIAndWS(t *testing.T) {
	f := setup(t, nil, "")
	ws := f.ws(nil)

	// Invalid coordinator_running_mode on POST returns 400 (including explicit null).
	for _, invalid := range []any{nil, "", "auto", "STEER", " steer ", "invalid", 123, true} {
		f.request("POST", "/api/projects", response{
			"name": "Bad Mode", "workspace_path": f.cfg.WorkspaceScanRoot, "coordinator_running_mode": invalid,
		}, 400)
	}

	// Default POST returns coordinator_running_mode="steer" in HTTP and project.created WS event.
	defaultRes := decodeResponse[map[string]any](t, f.request("POST", "/api/projects", response{
		"name": "Default Steer", "workspace_path": f.cfg.WorkspaceScanRoot,
	}, 200))
	defaultProj := defaultRes["project"].(map[string]any)
	defaultID := defaultProj["id"].(string)
	defaultCoordID := defaultRes["coordinator"].(map[string]any)["id"].(string)
	eq(t, defaultProj["coordinator_running_mode"], any("steer"))
	createdDefaultEvt := event(t, ws, "project.created", nil).Data["project"].(map[string]any)
	eq(t, createdDefaultEvt["id"], any(defaultID))
	eq(t, createdDefaultEvt["coordinator_running_mode"], any("steer"))

	// Explicit POST with coordinator_running_mode="queue" persists and broadcasts.
	queueRes := decodeResponse[map[string]any](t, f.request("POST", "/api/projects", response{
		"name": "Explicit Queue", "workspace_path": f.cfg.WorkspaceScanRoot, "coordinator_running_mode": "queue",
	}, 200))
	queueProj := queueRes["project"].(map[string]any)
	queueID := queueProj["id"].(string)
	eq(t, queueProj["coordinator_running_mode"], any("queue"))
	createdQueueEvt := event(t, ws, "project.created", nil).Data["project"].(map[string]any)
	eq(t, createdQueueEvt["id"], any(queueID))
	eq(t, createdQueueEvt["coordinator_running_mode"], any("queue"))

	assertMode := func(id, want string) {
		t.Helper()
		for _, path := range []string{"/api/projects/" + id, "/api/projects/" + id + "?summary=1"} {
			got := decodeResponse[map[string]any](t, f.request("GET", path, nil, 200))["project"].(map[string]any)
			eq(t, got["coordinator_running_mode"], any(want))
		}
		listed := decodeResponse[map[string]any](t, f.request("GET", "/api/projects", nil, 200))["projects"].([]any)
		for _, item := range listed {
			p := item.(map[string]any)
			if p["id"] == id {
				eq(t, p["coordinator_running_mode"], any(want))
				return
			}
		}
		t.Fatalf("project %s missing from GET /api/projects", id)
	}
	assertMode(defaultID, "steer")
	assertMode(queueID, "queue")

	// PATCH to "queue" persists and broadcasts project.updated WS event.
	patched := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+defaultID, response{
		"coordinator_running_mode": "queue",
	}, 200))["project"].(map[string]any)
	eq(t, patched["coordinator_running_mode"], any("queue"))
	updatedEvt := event(t, ws, "project.updated", nil).Data["project"].(map[string]any)
	eq(t, updatedEvt["id"], any(defaultID))
	eq(t, updatedEvt["coordinator_running_mode"], any("queue"))
	assertMode(defaultID, "queue")

	// PATCH omitting coordinator_running_mode preserves "queue".
	kept := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+defaultID, response{
		"description": "preserve queue",
	}, 200))["project"].(map[string]any)
	eq(t, kept["coordinator_running_mode"], any("queue"))
	_ = event(t, ws, "project.updated", nil)

	// Invalid coordinator_running_mode on PATCH returns 400 and leaves "queue" unchanged.
	for _, invalid := range []any{nil, "", "auto", "QUEUE", "bad", 42} {
		f.request("PATCH", "/api/projects/"+defaultID, response{"coordinator_running_mode": invalid}, 400)
	}
	assertMode(defaultID, "queue")

	// Running Coordinator in "queue" mode queues mode="auto".
	startRes := decodeResponse[map[string]any](t, f.request("POST", "/api/threads/"+defaultCoordID+"/messages", response{
		"content": "Initial queue-mode message", "mode": "auto",
	}, 200))
	eq(t, startRes["action"], any("started"))
	_ = receiveRun(t, f.run)
	queuedRes := decodeResponse[map[string]any](t, f.request("POST", "/api/threads/"+defaultCoordID+"/messages", response{
		"content": "Auto queued message", "mode": "auto",
	}, 200))
	eq(t, queuedRes["action"], any("queued"))
	f.run.finish <- "first done"
	secondReq := receiveRun(t, f.run)
	eq(t, secondReq.Prompt, "Auto queued message")
	f.run.finish <- "second done"
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		th := decodeResponse[map[string]any](t, f.request("GET", "/api/threads/"+defaultCoordID, nil, 200))["thread"].(map[string]any)
		if th["status"] != "running" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Switch back to "steer" and verify running Coordinator steers on mode="auto" while explicit "queue" still queues.
	back := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+defaultID, response{
		"coordinator_running_mode": "steer",
	}, 200))["project"].(map[string]any)
	eq(t, back["coordinator_running_mode"], any("steer"))
	assertMode(defaultID, "steer")

	startSteerRes := decodeResponse[map[string]any](t, f.request("POST", "/api/threads/"+defaultCoordID+"/messages", response{
		"content": "Initial steer-mode message",
	}, 200))
	eq(t, startSteerRes["action"], any("started"))
	_ = receiveRun(t, f.run)
	steeredRes := decodeResponse[map[string]any](t, f.request("POST", "/api/threads/"+defaultCoordID+"/messages", response{
		"content": "Auto steered message", "mode": "auto",
	}, 200))
	eq(t, steeredRes["action"], any("steered"))
	steeredReq := receiveRun(t, f.run)
	if !strings.Contains(steeredReq.Prompt, "Auto steered message") {
		t.Fatalf("steered prompt = %q", steeredReq.Prompt)
	}
	explicitQueueRes := decodeResponse[map[string]any](t, f.request("POST", "/api/threads/"+defaultCoordID+"/messages", response{
		"content": "Explicit queue in steer mode", "mode": "queue",
	}, 200))
	eq(t, explicitQueueRes["action"], any("queued"))
	f.run.finish <- "steered done"
	explicitReq := receiveRun(t, f.run)
	eq(t, explicitReq.Prompt, "Explicit queue in steer mode")
	f.run.finish <- "explicit queue done"
}

func TestProjectEffortSettingsAPIAndPropagation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	mockAgy := filepath.Join(t.TempDir(), "agy")
	must(t, os.WriteFile(mockAgy, []byte("#!/bin/sh\n"+
		"if [ \"$1\" = models ]; then\n"+
		"  printf 'gemini-2.5-pro-low\\tGemini 2.5 Pro (Low)\\n'\n"+
		"  printf 'gemini-2.5-pro-medium\\tGemini 2.5 Pro (Medium)\\n'\n"+
		"  printf 'gemini-2.5-pro-high\\tGemini 2.5 Pro (High)\\n'\n"+
		"  printf 'gemini-2.5-pro-xhigh\\tGemini 2.5 Pro (XHigh)\\n'\n"+
		"  printf 'gemini-2.5-flash-low\\tGemini 2.5 Flash (Low)\\n'\n"+
		"  printf 'gemini-2.5-flash-medium\\tGemini 2.5 Flash (Medium)\\n'\n"+
		"  printf 'gemini-2.5-flash-high\\tGemini 2.5 Flash (High)\\n'\n"+
		"  printf 'gemini-2.5-router\\tRouter (Auto)\\n'\n"+
		"  exit 0\n"+
		"fi\nexit 0\n"), 0700))
	f := setup(t, func(cfg *config.Config) {
		cfg.AgyBin = mockAgy
		cfg.CodexBin = "/bin/sh"
		cfg.ClaudeBin = "/bin/sh"
	}, "")
	_ = f.cfg.GetModelCatalog(true)
	ws := f.ws(nil)
	type threadWrap struct {
		Thread model.Thread `json:"thread"`
	}

	// Invalid coordinator_effort / worker_effort on POST returns 400.
	for _, body := range []response{
		{"name": "Bad1", "workspace_path": f.cfg.WorkspaceScanRoot, "coordinator_driver": "codex", "coordinator_model": "gpt-5.4", "coordinator_effort": "ultra"},
		{"name": "Bad2", "workspace_path": f.cfg.WorkspaceScanRoot, "worker_driver": "agy", "worker_model": "gemini-2.5-router", "worker_effort": "high"},
		{"name": "Bad3", "workspace_path": f.cfg.WorkspaceScanRoot, "coordinator_driver": "claude", "coordinator_model": "claude-haiku-4-5", "coordinator_effort": "high"},
		{"name": "Bad4", "workspace_path": f.cfg.WorkspaceScanRoot, "worker_driver": "codex", "worker_model": "gpt-5.4", "worker_effort": "bogus"},
	} {
		f.request("POST", "/api/projects", body, 400)
	}

	// POST /api/projects with valid efforts normalizes, persists, initializes Coordinator, and publishes WS event.
	created := decodeResponse[map[string]any](t, f.request("POST", "/api/projects", response{
		"name":               "Effort API",
		"workspace_path":     f.cfg.WorkspaceScanRoot,
		"coordinator_driver": "codex",
		"coordinator_model":  "gpt-5.4",
		"coordinator_effort": "  XHIGH ",
		"worker_driver":      "codex",
		"worker_model":       "gpt-5.4",
		"worker_effort":      " MAX ",
	}, 200))
	proj := created["project"].(map[string]any)
	coord := created["coordinator"].(map[string]any)
	pid := proj["id"].(string)
	cid := coord["id"].(string)
	eq(t, proj["coordinator_effort"], any("xhigh"))
	eq(t, proj["worker_effort"], any("max"))
	eq(t, coord["effort"], any("xhigh"))

	createdEvt := event(t, ws, "project.created", nil).Data["project"].(map[string]any)
	eq(t, createdEvt["id"], any(pid))
	eq(t, createdEvt["coordinator_effort"], any("xhigh"))
	eq(t, createdEvt["worker_effort"], any("max"))

	// GET project detail, summary, and project list all expose persisted effort settings.
	for _, path := range []string{"/api/projects/" + pid, "/api/projects/" + pid + "?summary=1"} {
		got := decodeResponse[map[string]any](t, f.request("GET", path, nil, 200))["project"].(map[string]any)
		eq(t, got["coordinator_effort"], any("xhigh"))
		eq(t, got["worker_effort"], any("max"))
	}

	// Worker creation inherits project.worker_effort when effort is omitted,
	// falls back cleanly to "" when incompatible with overridden model,
	// respects explicit "" / explicit tier override, and rejects invalid effort.
	wInherited := decodeResponse[threadWrap](t, f.request("POST", "/api/projects/"+pid+"/threads", response{
		"title": "Inherited Worker", "workspace_mode": "shared", "auto_start": false,
	}, 200)).Thread
	eq(t, wInherited.Driver, "codex")
	eq(t, wInherited.Model, "gpt-5.4")
	eq(t, wInherited.Effort, "max")

	wFallback := decodeResponse[threadWrap](t, f.request("POST", "/api/projects/"+pid+"/threads", response{
		"title": "Incompatible Model Worker", "workspace_mode": "shared", "driver": "codex", "model": "o3", "auto_start": false,
	}, 200)).Thread
	eq(t, wFallback.Model, "o3")
	eq(t, wFallback.Effort, "")

	wExplicitDefault := decodeResponse[threadWrap](t, f.request("POST", "/api/projects/"+pid+"/threads", response{
		"title": "Explicit Default Worker", "workspace_mode": "shared", "effort": "", "auto_start": false,
	}, 200)).Thread
	eq(t, wExplicitDefault.Effort, "")

	wExplicitLow := decodeResponse[threadWrap](t, f.request("POST", "/api/projects/"+pid+"/threads", response{
		"title": "Explicit Low Worker", "workspace_mode": "shared", "effort": "low", "auto_start": false,
	}, 200)).Thread
	eq(t, wExplicitLow.Effort, "low")

	f.request("POST", "/api/projects/"+pid+"/threads", response{
		"title": "Bad Effort Worker", "workspace_mode": "shared", "driver": "codex", "model": "o3", "effort": "max", "auto_start": false,
	}, 400)

	// PATCH /api/projects/{id} with invalid effort returns 400 and leaves stored values intact.
	f.request("PATCH", "/api/projects/"+pid, response{"coordinator_effort": "bogus"}, 400)
	f.request("PATCH", "/api/projects/"+pid, response{
		"coordinator_driver": "codex", "coordinator_model": "gpt-5.4", "coordinator_effort": "ultra",
	}, 400)
	f.request("PATCH", "/api/projects/"+pid, response{
		"worker_driver": "agy", "worker_model": "gemini-2.5-router", "worker_effort": "high",
	}, 400)

	// PATCH coordinator_effort alone syncs Coordinator thread and emits thread.updated + project.updated.
	patched := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+pid, response{
		"coordinator_effort": " Medium ",
	}, 200))["project"].(map[string]any)
	eq(t, patched["coordinator_effort"], any("medium"))
	eq(t, patched["worker_effort"], any("max"))

	coordAfter := decodeResponse[threadWrap](t, f.request("GET", "/api/threads/"+cid, nil, 200)).Thread
	eq(t, coordAfter.Effort, "medium")

	coordEvt := event(t, ws, "thread.updated", func(data response) bool {
		th, _ := data["thread"].(map[string]any)
		return th["id"] == cid && th["effort"] == "medium"
	})
	eq(t, coordEvt.Data["thread"].(map[string]any)["effort"], any("medium"))

	// PATCH switching model without explicit effort resets incompatible stored effort to "" cleanly.
	resetOnSwitch := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+pid, response{
		"worker_driver": "codex",
		"worker_model":  "o3",
	}, 200))["project"].(map[string]any)
	eq(t, resetOnSwitch["worker_model"], any("o3"))
	eq(t, resetOnSwitch["worker_effort"], any(""))

	// PATCH with agy grouped model + effort works cleanly (both explicit variant and base+effort).
	agyBase := decodeResponse[map[string]any](t, f.request("PATCH", "/api/projects/"+pid, response{
		"coordinator_driver": "agy",
		"coordinator_model":  "gemini-2.5-pro-high",
		"coordinator_effort": "xhigh",
		"worker_driver":      "agy",
		"worker_model":       "gemini-2.5-flash-medium",
		"worker_effort":      "",
	}, 200))["project"].(map[string]any)
	eq(t, agyBase["coordinator_driver"], any("agy"))
	eq(t, agyBase["coordinator_model"], any("gemini-2.5-pro-high"))
	eq(t, agyBase["coordinator_effort"], any("xhigh"))
	eq(t, agyBase["worker_driver"], any("agy"))
	eq(t, agyBase["worker_model"], any("gemini-2.5-flash-medium"))
	eq(t, agyBase["worker_effort"], any(""))
	coordAgy := decodeResponse[threadWrap](t, f.request("GET", "/api/threads/"+cid, nil, 200)).Thread
	eq(t, coordAgy.Driver, "agy")
	eq(t, coordAgy.Model, "gemini-2.5-pro-high")
	eq(t, coordAgy.Effort, "xhigh")

	// Rejecting unsupported effort on agy grouped model (max is not a pro tier).
	f.request("PATCH", "/api/projects/"+pid, response{
		"coordinator_driver": "agy",
		"coordinator_model":  "gemini-2.5-pro-high",
		"coordinator_effort": "max",
	}, 400)
}

func TestNewProjectDefaultDriverOrderAndCodexDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")

	binDir := t.TempDir()
	mockClaude := filepath.Join(binDir, "claude")
	must(t, os.WriteFile(mockClaude, []byte("#!/bin/sh\nexit 0\n"), 0700))
	mockCodex := filepath.Join(binDir, "codex")
	must(t, os.WriteFile(mockCodex, []byte("#!/bin/sh\nexit 0\n"), 0700))
	mockAgy := filepath.Join(binDir, "agy")
	must(t, os.WriteFile(mockAgy, []byte("#!/bin/sh\n"+
		"if [ \"$1\" = models ]; then\n"+
		"  printf 'gemini-2.5-pro-high\\tGemini 2.5 Pro (High)\\n'\n"+
		"  exit 0\n"+
		"fi\nexit 0\n"), 0700))

	t.Run("claude and codex available defaults to claude CLI default + codex CLI default", func(t *testing.T) {
		f := setup(t, func(cfg *config.Config) {
			cfg.ClaudeBin = mockClaude
			cfg.CodexBin = mockCodex
			cfg.AgyBin = mockAgy
		}, "")
		created := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
			"name": "Dual Default", "workspace_path": f.cfg.WorkspaceScanRoot,
		}, 200))
		eq(t, created.Project.CoordinatorDriver, "claude")
		eq(t, created.Project.CoordinatorModel, "")
		eq(t, created.Project.CoordinatorEffort, "")
		eq(t, created.Project.WorkerDriver, "codex")
		eq(t, created.Project.WorkerModel, "")
		eq(t, created.Project.WorkerEffort, "")
		eq(t, created.Coordinator.Driver, "claude")
		eq(t, created.Coordinator.Model, "")
		eq(t, created.Coordinator.Effort, "")

		// Effort validation works for claude CLI default (empty model).
		patched := decodeResponse[struct {
			Thread model.Thread `json:"thread"`
		}](t, f.request("PATCH", "/api/threads/"+created.Coordinator.ID, response{
			"driver": "claude", "model": "", "effort": "xhigh",
		}, 200))
		eq(t, patched.Thread.Model, "")
		eq(t, patched.Thread.Effort, "xhigh")
		f.request("PATCH", "/api/threads/"+created.Coordinator.ID, response{
			"driver": "claude", "model": "", "effort": "ultra",
		}, 400)

		// Switching a thread from another driver to claude without a model lands on CLI default ("").
		f.request("PATCH", "/api/threads/"+created.Coordinator.ID, response{"driver": "codex", "model": "gpt-5.4"}, 200)
		switched := decodeResponse[struct {
			Thread model.Thread `json:"thread"`
		}](t, f.request("PATCH", "/api/threads/"+created.Coordinator.ID, response{"driver": "claude"}, 200))
		eq(t, switched.Thread.Driver, "claude")
		eq(t, switched.Thread.Model, "")
	})

	t.Run("agy only falls back cleanly to agy CLI default", func(t *testing.T) {
		f := setup(t, func(cfg *config.Config) {
			cfg.ClaudeBin = filepath.Join(binDir, "missing-claude")
			cfg.CodexBin = filepath.Join(binDir, "missing-codex")
			cfg.AgyBin = mockAgy
		}, "")
		created := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
			"name": "Agy Only Default", "workspace_path": f.cfg.WorkspaceScanRoot,
		}, 200))
		eq(t, created.Project.CoordinatorDriver, "agy")
		eq(t, created.Project.CoordinatorModel, "")
		eq(t, created.Project.WorkerDriver, "agy")
		eq(t, created.Project.WorkerModel, "")
	})

	t.Run("codex only falls back cleanly to codex CLI default without cache", func(t *testing.T) {
		f := setup(t, func(cfg *config.Config) {
			cfg.ClaudeBin = filepath.Join(binDir, "missing-claude")
			cfg.AgyBin = filepath.Join(binDir, "missing-agy")
			cfg.CodexBin = mockCodex
		}, "")
		created := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
			"name": "Codex Only Default", "workspace_path": f.cfg.WorkspaceScanRoot,
		}, 200))
		eq(t, created.Project.CoordinatorDriver, "codex")
		eq(t, created.Project.CoordinatorModel, "")
		eq(t, created.Project.WorkerDriver, "codex")
		eq(t, created.Project.WorkerModel, "")
	})
}

func TestUploadedAndLibraryMediaUnderWorkspaceFileScope(t *testing.T) {
	f := setup(t, func(cfg *config.Config) { cfg.FileScope = "workspace" }, "")
	wsA := filepath.Join(f.cfg.WorkspaceScanRoot, "ws-a")
	wsB := filepath.Join(f.cfg.WorkspaceScanRoot, "ws-b")
	must(t, os.Mkdir(wsA, 0755))
	must(t, os.Mkdir(wsB, 0755))
	pA := f.project("UploadsWorkspaceA", wsA)
	pB := f.project("UploadsWorkspaceB", wsB)
	baseA := "/api/projects/" + pA.Project.ID
	baseB := "/api/projects/" + pB.Project.ID

	pngBytes := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 24)
	svgBytes := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`

	// 1. Composer photo & text uploads are served cleanly under TERRACE_FILE_SCOPE=workspace.
	photoRaw, _ := f.raw("POST", baseA+"/uploads", strings.NewReader(pngBytes), map[string]string{
		"X-Filename": "snap.png", "X-Thread-Id": pA.Coordinator.ID, "Content-Type": "image/png",
	}, 200)
	photoAtt := decodeResponse[struct{ Attachment model.PublicAttachment }](t, photoRaw).Attachment
	eq(t, photoAtt.IsImage, true)
	storedPhoto, err := f.store.GetAttachment(pA.Project.ID, photoAtt.ID)
	must(t, err)

	body, hdr := f.raw("GET", baseA+"/uploads/"+photoAtt.ID, nil, nil, 200)
	eq(t, string(body), pngBytes)
	eq(t, hdr.Get("Content-Type"), "image/png")
	eq(t, strings.HasPrefix(hdr.Get("Content-Disposition"), "inline;"), true)

	noteRaw, _ := f.raw("POST", baseA+"/uploads", strings.NewReader("hello upload"), map[string]string{
		"X-Filename": "notes.txt", "X-Thread-Id": pA.Coordinator.ID, "Content-Type": "text/plain",
	}, 200)
	noteAtt := decodeResponse[struct{ Attachment model.PublicAttachment }](t, noteRaw).Attachment
	eq(t, noteAtt.IsImage, false)
	storedNote, err := f.store.GetAttachment(pA.Project.ID, noteAtt.ID)
	must(t, err)

	// /files/info and /files/raw must allow accessing project upload files under workspace scope.
	photoMeta := decodeResponse[fileMetadata](t, f.request("GET",
		baseA+"/files/info?path="+url.QueryEscape(storedPhoto.FilePath)+"&literal=1", nil, 200))
	eq(t, photoMeta.PreviewKind, "image")
	eq(t, photoMeta.OutsideWorkspace, false)
	rawPhoto, rawPhotoHdr := f.raw("GET",
		baseA+"/files/raw?path="+url.QueryEscape(storedPhoto.FilePath)+"&literal=1", nil, nil, 200)
	eq(t, string(rawPhoto), pngBytes)
	eq(t, rawPhotoHdr.Get("Content-Type"), "image/png")

	noteMeta := decodeResponse[fileMetadata](t, f.request("GET",
		baseA+"/files/info?path="+url.QueryEscape(storedNote.FilePath)+"&literal=1", nil, 200))
	eq(t, noteMeta.PreviewKind, "text")
	eq(t, *noteMeta.ContentText, "hello upload")
	eq(t, noteMeta.OutsideWorkspace, false)

	// 2. Library uploads support default download (attachment) and ?inline=1 safe image preview.
	libPhotoRaw, _ := f.raw("POST", baseA+"/library/upload", strings.NewReader(pngBytes), map[string]string{
		"X-Filename": "diagram.png", "X-Title": "Diagram", "Content-Type": "image/png",
	}, 200)
	libPhoto := decodeResponse[struct{ Item model.LibraryItem }](t, libPhotoRaw).Item

	dlBody, dlHdr := f.raw("GET", baseA+"/library/"+libPhoto.ID+"/download", nil, nil, 200)
	eq(t, string(dlBody), pngBytes)
	eq(t, dlHdr.Get("Content-Type"), "application/octet-stream")
	eq(t, strings.HasPrefix(dlHdr.Get("Content-Disposition"), "attachment;"), true)

	inlineBody, inlineHdr := f.raw("GET", baseA+"/library/"+libPhoto.ID+"/download?inline=1", nil, nil, 200)
	eq(t, string(inlineBody), pngBytes)
	eq(t, inlineHdr.Get("Content-Type"), "image/png")
	eq(t, strings.HasPrefix(inlineHdr.Get("Content-Disposition"), "inline;"), true)

	// Active types like SVG remain forced to attachment even with ?inline=1.
	libSvgRaw, _ := f.raw("POST", baseA+"/library/upload", strings.NewReader(svgBytes), map[string]string{
		"X-Filename": "unsafe.svg", "X-Title": "Unsafe SVG", "Content-Type": "image/svg+xml",
	}, 200)
	libSvg := decodeResponse[struct{ Item model.LibraryItem }](t, libSvgRaw).Item
	_, svgInlineHdr := f.raw("GET", baseA+"/library/"+libSvg.ID+"/download?inline=1", nil, nil, 200)
	eq(t, svgInlineHdr.Get("Content-Type"), "application/octet-stream")
	eq(t, strings.HasPrefix(svgInlineHdr.Get("Content-Disposition"), "attachment;"), true)

	// Library stored files are also previewable under workspace file scope.
	libMeta := decodeResponse[fileMetadata](t, f.request("GET",
		baseA+"/files/info?path="+url.QueryEscape(libPhoto.FilePath)+"&literal=1", nil, 200))
	eq(t, libMeta.PreviewKind, "image")
	eq(t, libMeta.OutsideWorkspace, false)

	// 3. Cross-project isolation remains enforced under workspace file scope.
	f.request("GET", baseB+"/uploads/"+photoAtt.ID, nil, 404)
	f.request("GET", baseB+"/library/"+libPhoto.ID+"/download?inline=1", nil, 404)
	f.request("GET", baseB+"/files/info?path="+url.QueryEscape(storedPhoto.FilePath)+"&literal=1", nil, 403)
	f.request("GET", baseB+"/files/raw?path="+url.QueryEscape(libPhoto.FilePath)+"&literal=1", nil, 403)
}

func TestMetaAndThreadRuntimeWithDynamicClaudeFamily(t *testing.T) {
	t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "")
	t.Setenv("CLAUDE_CODE_USE_FOUNDRY", "")
	t.Setenv("CLAUDE_CODE_USE_MANTLE", "")
	t.Setenv("CLAUDE_CODE_USE_ANTHROPIC_AWS", "")
	t.Setenv("CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "")
	t.Setenv("CLAUDE_CODE_USE_GATEWAY", "")

	mockClaude := filepath.Join(t.TempDir(), "claude")
	const syntheticBundle = "#!/bin/sh\n" +
		"# catalog={models:[],aliases:{" +
		"opus:{default:\"claude-opus-4-6\",per_provider:{}}," +
		"sonnet:{default:\"claude-sonnet-4-6\",per_provider:{}}," +
		"haiku:{default:\"claude-haiku-4-5\",per_provider:{}}," +
		"zephyr:{default:\"claude-zephyr-5-2\",per_provider:{gateway:\"claude-zephyr-5\"}}" +
		"},defaults:{},latest_per_family:{zephyr:\"claude-zephyr-5-2\",opus:\"claude-opus-4-6\",sonnet:\"claude-sonnet-4-6\",haiku:\"claude-haiku-4-5\"}}\n" +
		"exit 0\n"
	must(t, os.WriteFile(mockClaude, []byte(syntheticBundle), 0700))

	f := setup(t, func(cfg *config.Config) {
		cfg.ClaudeBin = mockClaude
	}, "")

	meta := decodeResponse[struct {
		Catalog config.ModelCatalog `json:"catalog"`
	}](t, f.request("GET", "/api/meta?refresh_models=1", nil, 200))

	var claudeDriver *config.DriverOption
	for i := range meta.Catalog.Drivers {
		if meta.Catalog.Drivers[i].ID == "claude" {
			claudeDriver = &meta.Catalog.Drivers[i]
			break
		}
	}
	if claudeDriver == nil {
		t.Fatal("claude driver missing from /api/meta catalog")
	}
	eq(t, len(claudeDriver.Models), 5)
	eq(t, claudeDriver.Models[4].ID, "zephyr")
	eq(t, claudeDriver.Models[4].Label, "Claude Zephyr 5.2")
	if !slices.Equal(claudeDriver.Models[4].Efforts, config.SupportedEfforts("claude")) {
		t.Fatalf("zephyr efforts = %v, want %v", claudeDriver.Models[4].Efforts, config.SupportedEfforts("claude"))
	}

	p := f.project("DynamicFamily", f.cfg.WorkspaceScanRoot)
	updated := decodeResponse[struct {
		Thread model.Thread `json:"thread"`
	}](t, f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{
		"driver": "claude",
		"model":  "zephyr",
		"effort": "xhigh",
	}, 200))
	eq(t, updated.Thread.Driver, "claude")
	eq(t, updated.Thread.Model, "zephyr")
	eq(t, updated.Thread.Effort, "xhigh")

	// Unsupported effort tier for claude must still be rejected.
	f.request("PATCH", "/api/threads/"+p.Coordinator.ID, response{
		"driver": "claude",
		"model":  "zephyr",
		"effort": "ultra",
	}, 400)
}

func TestResolveWorkerHandoffs(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("Handoffs", f.cfg.WorkspaceScanRoot)
	pid := project.Project.ID
	newRequest := func(owner string) *model.Thread {
		t.Helper()
		w, err := f.store.CreateThread(model.Thread{ProjectID: pid, Role: "worker", UnreadCount: 3})
		must(t, err)
		source, err := f.store.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Content: "Check draft"}, nil)
		must(t, err)
		w, err = f.store.UpsertThreadRequest(model.ThreadRequest{
			ProjectID: pid, ThreadID: w.ID, SourceMessageID: source.ID, Kind: "review", Owner: owner, Question: "Check draft",
		}, model.PendingCoordinatorUpdate{PayloadJSON: `{"Body":"Review"}`})
		must(t, err)
		return w
	}
	for _, tc := range []struct{ owner, status string }{
		{"coordinator", "done"}, {"sibling", "done"}, {"user", "waiting_user"}, {"coordinator", "error"},
	} {
		for _, action := range []string{"resolve", "dismiss"} {
			w := newRequest(tc.owner)
			path := "/api/threads/" + w.ID
			endpoint := path + "/resolve"
			if action == "dismiss" {
				endpoint = path + "/requests/" + w.PendingRequest.ID + "/dismiss"
			}
			if tc.owner != "user" {
				// The handoff is visible before the worker finishes.
				f.request("POST", endpoint, nil, http.StatusConflict)
				_, err := f.store.UpdateThread(w.ID, model.ThreadPatch{Status: &tc.status})
				must(t, err)
			}
			f.request("POST", endpoint, nil, http.StatusOK)
			current, err := f.store.GetThread(w.ID)
			must(t, err)
			eq(t, current.PendingRequest, nil)
			eq(t, current.Status == "resolved", action == "resolve")
			if action == "resolve" {
				eq(t, current.UnreadCount, 0)
				eq(t, current.LastReadMessageID, w.PendingRequest.SourceMessageID)
			}
			updates, err := f.store.ListCoordinatorUpdates(project.Coordinator.ID)
			must(t, err)
			eq(t, len(updates), 0)
		}
	}

	// A failed answer may leave an answering request after the queue item is gone.
	w := newRequest("coordinator")
	id := w.PendingRequest.ID
	reply, err := f.store.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: pid, ThreadID: w.ID,
		SenderRole: "coordinator", AssignmentCoordinatorID: project.Coordinator.ID, RequestID: id, Content: "Check again"})
	must(t, err)
	failed := "error"
	_, err = f.store.UpdateThread(w.ID, model.ThreadPatch{Status: &failed})
	must(t, err)
	dismiss := "/api/threads/" + w.ID + "/requests/" + id + "/dismiss"
	f.request("POST", dismiss, nil, http.StatusConflict)
	_, err = f.store.DeleteQueuedTurn(w.ID, reply.ID)
	must(t, err)
	f.request("POST", dismiss, nil, http.StatusOK)
	current, err := f.store.GetThread(w.ID)
	must(t, err)
	eq(t, current.PendingRequest, nil)
	eq(t, current.Status, "error")

	for _, orphan := range []bool{true, false} {
		w := newRequest("user")
		answer := model.QueuedTurn{ProjectID: pid, ThreadID: w.ID, SenderRole: "user", Content: "Reply", RequestID: w.PendingRequest.ID}
		item, err := f.store.EnqueueQueuedTurn(answer)
		must(t, err)
		if orphan {
			_, err = f.store.DeleteQueuedTurn(w.ID, item.ID)
			must(t, err)
		}
		_, err = f.store.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: pid, ThreadID: w.ID, SenderRole: "user", Content: "Independent"})
		must(t, err)
		f.request("POST", "/api/threads/"+w.ID+"/resolve", nil, http.StatusOK)
		current, err := f.store.GetThread(w.ID)
		must(t, err)
		eq(t, current.PendingRequest, nil)
		eq(t, current.Status, "resolved")
		queue, err := f.store.ListQueuedTurns(w.ID)
		must(t, err)
		eq(t, len(queue), 1)
		eq(t, queue[0].Content, "Independent")
	}
}

func TestUsageHTTPHistoricalAccounting(t *testing.T) {
	f := setup(t, nil, "")
	p, _, err := f.store.CreateProject(model.Project{Name: "usage", WorkspacePath: t.TempDir()})
	must(t, err)
	th, err := f.store.CreateThread(model.Thread{ProjectID: p.ID, Driver: "agy"})
	must(t, err)
	add := func(driver, status string, u map[string]any) {
		_, err := f.store.CreateMessage(model.Message{ThreadID: th.ID, Role: "assistant", Status: status, AuthorLabel: driver + ":sample", Usage: u}, nil)
		must(t, err)
	}
	add("agy", "done", map[string]any{"input_tokens": 100, "output_tokens": 10})
	add("agy", "error", map[string]any{"input_tokens": 120, "output_tokens": 13})
	add("agy", "done", map[string]any{"accounting": "delta", "input_tokens": 5})
	add("codex", "interrupted", map[string]any{"usage_scope": "turn", "input_tokens": 50, "cache_read_tokens": 45, "output_tokens": 2})
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	for _, w := range []string{"today", "7d", "30d", "all"} {
		raw, _ := f.raw("GET", "/api/usage?window="+w, nil, nil, http.StatusOK)
		var web struct {
			Ledger     usage.Ledger
			Efficiency usage.UsageEfficiency
		}
		must(t, json.Unmarshal(raw, &web))
		eq(t, web.Ledger.Totals.InputTokens, int64(130))
		eq(t, web.Ledger.Totals.OutputTokens, int64(15))
		eq(t, web.Ledger.Totals.CacheReadTokens, int64(45))
		raw = op.expect(t, "GET", "/ops/usage/efficiency?window="+w, nil, http.StatusOK)
		report := decodeResponse[usage.EfficiencyReport](t, raw)
		for _, e := range []usage.UsageEfficiency{web.Efficiency, report.Efficiency} {
			eq(t, e.TotalTokens, int64(145))
			eq(t, e.WastedTokens, int64(30))
			eq(t, e.ByModel[0].AvgTokensPerTurn, 46.0)
		}
	}
}

func TestDisabledDriverAPIsAndHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	f := setup(t, func(c *config.Config) {
		c.ClaudeBin = "/bin/sh"
		c.DisabledDrivers = []string{"claude", "pi", "agy"}
	}, "")
	p := f.project("sample", f.cfg.WorkspaceScanRoot)
	eq(t, p.Project.WorkerDriver, "codex")
	projectPath := "/api/projects/" + p.Project.ID
	for _, path := range []string{"/api/meta?refresh_models=1", "/api/config", "/api/chat/capabilities", "/api/chats", "/api/capabilities?project_id=" + p.Project.ID} {
		raw := f.request("GET", path, nil, 200)
		if bytes.Contains(raw, []byte("\"claude\"")) {
			t.Fatalf("disabled driver in %s", path)
		}
		if path != "/api/chats" && !bytes.Contains(raw, []byte("\"codex\"")) {
			t.Fatalf("enabled driver missing from %s", path)
		}
	}
	f.request("POST", "/api/projects", response{"name": "no", "workspace_path": f.cfg.WorkspaceScanRoot, "coordinator_driver": "claude"}, 400)
	f.request("PATCH", projectPath, response{"worker_driver": "claude"}, 400)
	f.request("PATCH", projectPath, response{"worker_fallback": model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "claude"}}}}, 400)
	f.request("PUT", runtimeRoute, response{"driver": "claude", "role": "worker", "model": "", "effort": "", "set_default": true}, 400)
	f.request("POST", "/api/chats", response{"driver": "claude"}, 400)
	chat, err := f.store.CreateChatThread(model.ChatThread{Driver: "claude"})
	must(t, err)
	chatPath := "/api/chats/" + chat.ID
	f.request("GET", chatPath+"/export", nil, 200)
	f.request("POST", chatPath+"/messages", response{"content": "hello"}, 400)
	f.request("PATCH", chatPath, response{"driver": "claude"}, 400)
	f.request("PATCH", chatPath, response{"driver": "codex"}, 200)

	worker, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID, Role: "worker", Driver: "claude", Model: "example", Title: "history", WorkspaceMode: "shared", Workdir: f.cfg.WorkspaceScanRoot})
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Content: "historical answer", Status: "done", AuthorLabel: "claude:example", Usage: map[string]any{"usage_scope": "turn", "input_tokens": 7}}, nil)
	must(t, err)
	base := "/api/threads/" + worker.ID
	for _, path := range []string{"", "/messages", "/export"} {
		if !bytes.Contains(f.request("GET", base+path, nil, 200), []byte("historical answer")) {
			t.Fatalf("missing history on %s", path)
		}
	}
	f.request("GET", base+"/diff", nil, 200)
	var report struct {
		Ledger usage.Ledger
		Quotas []usage.Quota
	}
	must(t, json.Unmarshal(f.request("GET", "/api/usage?window=all&refresh_quota=1", nil, 200), &report))
	if len(report.Quotas) != 1 || report.Quotas[0].Driver != "codex" || len(report.Ledger.ByDriver) != 1 || report.Ledger.ByDriver[0].Driver != "claude" || report.Ledger.Totals.InputTokens != 7 {
		t.Fatalf("usage: %+v", report)
	}
	if !bytes.Contains(f.request("POST", base+"/messages", response{"content": "test"}, 400), []byte("unavailable")) {
		t.Fatal("missing unavailable error")
	}
	f.request("PATCH", base, response{"driver": "claude"}, 400)
	f.request("POST", base+"/resolve", response{}, 200)
	f.request("PATCH", base, response{"driver": "codex"}, 200)
}
