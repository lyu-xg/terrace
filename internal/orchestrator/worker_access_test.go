package orchestrator

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

func TestWorkerAccessSharedDefaultsAndValidation(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, _ := coordinatorPair(t, store)
	args := map[string]any{"title": "Audit", "brief": "", "workspace_mode": "shared"}
	result := toolCall(t, o, coord.ID, coord.Role, "spawn_worker_thread", args)
	if result["access_mode"] != "write" || result["pin_runtime"] != false || result["base_sha"] != "" {
		t.Fatal(result)
	}
	id := mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: coord.Role}
	for k, v := range map[string]any{"access_mode": "readonly", "pin_runtime": "true", "base_sha": strings.Repeat("a", 40)} {
		args[k] = v
		if _, err := o.DispatchMCPTool(t.Context(), id, "spawn_worker_thread", args); err == nil {
			t.Fatalf("accepted %s", k)
		}
		delete(args, k)
	}
}

func TestReadOnlyDetachedWorkspaceNotice(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	worker, err := store.CreateThread(model.Thread{
		ProjectID: testProject, AccessMode: model.AccessReadOnly, Workdir: repo, Status: "running",
	})
	if err != nil {
		t.Fatal(err)
	}
	manager, id, files := detachedFixtureFiles(t)
	state, err := json.Marshal(detachedState{InitialStatus: worktree.StatusFingerprint(repo)})
	if err != nil {
		t.Fatal(err)
	}
	record := model.DetachedTurn{
		MessageID: id, ThreadID: worker.ID, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: string(state),
	}
	if _, _, err := store.CreateDetachedMessage(model.Message{
		ID: id, ThreadID: worker.ID, Role: "assistant", Status: "streaming",
	}, record, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "unexpected"), []byte("change"), 0600); err != nil {
		t.Fatal(err)
	}
	spool := `{"seq":1,"start":{"pid":99999,"version":"fixture"}}
{"seq":2,"event":{"type":"done","data":{"response":"Reviewed."}}}
{"seq":3,"exit":{}}
`
	if err := os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.runner = manager
	err = o.reattachTurnLocked(record)
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, worker.ID)
	saved, err := store.GetThread(worker.ID)
	if err != nil || saved == nil || saved.Status != "done" || saved.RuntimeNotice == nil ||
		saved.RuntimeNotice.Reason != "workspace_changed" || !saved.RuntimeNotice.WorkspaceChanged {
		t.Fatalf("detached thread notice: %+v, %v", saved, err)
	}
	msg, err := store.GetThreadMessage(worker.ID, id)
	if err != nil || msg == nil || msg.RuntimeNotice == nil || !msg.RuntimeNotice.WorkspaceChanged {
		t.Fatalf("detached message notice: %+v, %v", msg, err)
	}
}

func TestReadOnlyBridgeWorkspaceNotice(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	f.git(f.w.Workdir, "init", "-q")
	mode := model.AccessReadOnly
	_, err := f.d.UpdateThread(f.w.ID, model.ThreadPatch{AccessMode: &mode})
	f.check(err)
	c, _ := f.connect("test", 0)
	offer, done := f.offer(c)
	if offer["access_mode"] != mode {
		t.Fatal("bridge offer missing read-only mode")
	}
	f.accept(c, offer)
	f.check(os.WriteFile(filepath.Join(f.w.Workdir, "unexpected"), []byte("change"), 0600))
	f.send(c, wire{"type": "turn.events", "turn_id": offer["turn_id"], "records": []wire{
		{"seq": 2, "event": wire{"type": "done"}},
	}})
	f.read(c, "turn.ack")
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	f.wait(done)
	saved, err := f.d.GetThread(f.w.ID)
	f.check(err)
	if saved.Status != "done" || saved.RuntimeNotice == nil || !saved.RuntimeNotice.WorkspaceChanged {
		t.Fatalf("bridge thread notice: %+v", saved)
	}
}

func TestReadOnlyWorkerTurnAndMCP(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, _ := coordinatorPair(t, store)
	o.unrestrictedAgents = true
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, "existing"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	bound, err := store.CreateProjectRepo(model.ProjectRepo{ProjectID: testProject, Name: "code", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	result := toolCall(t, o, coord.ID, coord.Role, "spawn_worker_thread", map[string]any{
		"title": "Audit", "brief": "Inspect", "repo": bound.ID, "workspace_mode": "shared", "driver": "agy", "access_mode": "read_only", "pin_runtime": true,
	})
	id := mcp.Identity{ProjectID: testProject, ThreadID: result["thread_id"].(string), Role: "worker"}
	run := receive(t, driver.runs)
	if !run.request.ReadOnly || run.request.UnrestrictedMode || !strings.HasPrefix(run.request.SystemContext, "# Read-only worker") {
		t.Fatal("missing read-only contract")
	}
	for _, tool := range []string{"project_memory_write", "project_memory_patch", "update_board", "project_library_promote_file", "project_library_promote_artifact", "request_approval", "channel_send", "report_to_coordinator"} {
		if _, err := o.DispatchMCPTool(t.Context(), id, tool, map[string]any{"kind": "authorization"}); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	for tool, args := range map[string]map[string]any{
		"read_board": nil, "project_memory_list": nil,
		"report_to_coordinator": {"status": "progress", "summary": "reviewing"},
		"update_plan":           {"mode": "replace", "steps": []any{map[string]any{"id": "1", "title": "Audit", "status": "done"}}},
	} {
		if _, err := o.DispatchMCPTool(t.Context(), id, tool, args); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "unexpected"), []byte("change"), 0600); err != nil {
		t.Fatal(err)
	}
	run.finish <- "review complete"
	waitIdle(t, o, id.ThreadID)
	worker, err := store.GetThread(id.ThreadID)
	if err != nil || worker.Status != "done" || worker.RuntimeNotice == nil || !worker.RuntimeNotice.WorkspaceChanged || !worker.PinRuntime {
		t.Fatalf("thread: %+v, %v", worker, err)
	}
	messages, err := store.ListMessages(id.ThreadID, 10)
	if err != nil || len(messages) == 0 {
		t.Fatal(err)
	}
	last := messages[len(messages)-1]
	if last.RuntimeNotice == nil || !last.RuntimeNotice.WorkspaceChanged || last.Status != "done" {
		t.Fatalf("message: %+v", last)
	}
	update := receive(t, driver.runs)
	if !strings.Contains(update.request.Prompt+update.request.TurnContext, "workspace_changed") {
		t.Fatal("report missing notice")
	}
	update.finish <- "received"
	waitIdle(t, o, coord.ID)
	userSend(t, o, id.ThreadID, "inspect again", "queue", "started")
	next := receive(t, driver.runs)
	next.finish <- "no changes"
	waitIdle(t, o, id.ThreadID)
	worker, err = store.GetThread(id.ThreadID)
	if err != nil || worker.RuntimeNotice != nil {
		t.Fatal("unchanged dirty tree should not trigger notice", err)
	}
}
