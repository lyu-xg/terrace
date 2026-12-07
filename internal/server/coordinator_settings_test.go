package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestCoordinatorHandleSettings(t *testing.T) {
	f := setup(t, func(cfg *config.Config) { cfg.ClaudeBin = "/bin/sh" }, "")
	p := f.project("Directory", f.cfg.WorkspaceScanRoot)
	base := "/api/projects/" + p.Project.ID
	peer := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", base+"/coordinators", response{"title": "Team"}, 200)).Thread
	worker := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", base+"/threads", response{"title": "A worker", "workspace_mode": "shared", "auto_start": false}, 200)).Thread
	f.request("PATCH", "/api/threads/"+worker.ID, response{"handle": "wrong"}, 400)
	f.request("PATCH", "/api/threads/"+worker.ID, response{"charter": "wrong"}, 400)
	f.request("PATCH", "/api/threads/"+peer.ID, response{"charter": nil}, 400)
	f.request("PATCH", "/api/threads/"+peer.ID, response{"charter": "a\nb", "handle": "new-team"}, 400)
	read := decodeResponse[struct{ Thread model.Thread }](t, f.request("GET", "/api/threads/"+peer.ID, nil, 200)).Thread
	eq(t, read.Handle, peer.Handle)
	f.request("PATCH", "/api/threads/"+worker.ID, response{"handle": nil}, 400)
	f.request("PATCH", "/api/threads/"+peer.ID, response{"handle": p.Coordinator.Handle, "title": "must roll back"}, 409)
	for _, c := range []model.Thread{p.Coordinator, peer} {
		path := "/api/threads/" + c.ID
		patched := decodeResponse[struct{ Thread model.Thread }](t, f.request("PATCH", path, response{"handle": "new-" + c.Handle, "charter": "Release planning"}, 200)).Thread
		eq(t, patched.Handle, "new-"+c.Handle)
		eq(t, patched.Title, c.Title)
		eq(t, patched.Charter, "Release planning")
	}
}

func TestPeerCoordinatorRuntimeAndRepositorySettings(t *testing.T) {
	f := setup(t, func(cfg *config.Config) { cfg.ClaudeBin = "/bin/sh" }, "")
	root := f.cfg.WorkspaceScanRoot
	project := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "Builds", "workspace_path": root,
		"coordinator_driver": "codex", "coordinator_model": "gpt-5.4", "coordinator_effort": "medium",
	}, 200))
	base := "/api/projects/" + project.Project.ID
	peer := func(title string) model.Thread {
		t.Helper()
		result := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", base+"/coordinators", response{"title": title}, 200))
		eq(t, result.Thread.Driver, project.Project.CoordinatorDriver)
		eq(t, result.Thread.Model, project.Project.CoordinatorModel)
		eq(t, result.Thread.Effort, project.Project.CoordinatorEffort)
		return result.Thread
	}
	same, custom, busy := peer("Nightly builds"), peer("Dependencies"), peer("Releases")
	load := func(id string) model.Thread {
		t.Helper()
		return decodeResponse[struct{ Thread model.Thread }](t, f.request("GET", "/api/threads/"+id, nil, 200)).Thread
	}

	f.request("PATCH", "/api/threads/"+custom.ID, response{"driver": "claude", "model": "opus", "effort": "max"}, 200)
	f.request("PATCH", base, response{"coordinator_driver": "claude", "coordinator_model": "sonnet", "coordinator_effort": "high"}, 200)
	for _, id := range []string{project.Coordinator.ID, same.ID, busy.ID} {
		thread := load(id)
		eq(t, thread.Driver, "claude")
		eq(t, thread.Model, "sonnet")
		eq(t, thread.Effort, "high")
	}
	override := load(custom.ID)
	eq(t, override.Driver, "claude")
	eq(t, override.Model, "opus")
	eq(t, override.Effort, "max")

	messages := "/api/threads/" + busy.ID + "/messages"
	f.request("POST", messages, response{"content": "Check release"}, 200)
	eq(t, receiveRun(t, f.run).Workdir, root)
	path := filepath.Join(root, "next")
	must(t, os.Mkdir(path, 0700))
	added := decodeResponse[struct{ Repo repoView }](t, f.request("POST", base+"/repos", response{"name": "Next", "path": path}, 200))
	ws := f.ws(nil)
	f.request("POST", base+"/repos/"+added.Repo.ID+"/default", nil, 200)

	want := map[string]bool{project.Coordinator.ID: true, same.ID: true, custom.ID: true}
	for range len(want) {
		e := event(t, ws, "thread.updated", nil)
		thread := e.Data["thread"].(map[string]any)
		id := thread["id"].(string)
		if !want[id] {
			t.Fatalf("unexpected repository change for thread %s", id)
		}
		delete(want, id)
		eq(t, thread["workdir"], any(path))
		eq(t, load(id).Workdir, path)
	}
	eq(t, load(busy.ID).Workdir, root)

	f.request("POST", messages, response{"content": "Check the next release", "mode": "queue"}, 200)
	f.run.finish <- "Release checked."
	next := receiveRun(t, f.run)
	eq(t, next.ThreadID, busy.ID)
	eq(t, next.Workdir, path)
	eq(t, next.RemoteSessionID, "")
	f.run.finish <- "Next release checked."
}
