package server

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCoordinatorForkAPI(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Example", f.cfg.WorkspaceScanRoot)
	primary := p.Coordinator.ID
	path := "/api/threads/" + primary + "/fork"
	first, err := f.store.CreateMessage(model.Message{ThreadID: primary, Role: "user", Content: "one"}, nil)
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{ThreadID: primary, Role: "assistant", Content: "two"}, nil)
	must(t, err)
	other := f.project("Other", f.cfg.WorkspaceScanRoot)
	foreign, err := f.store.CreateMessage(model.Message{ThreadID: other.Coordinator.ID, Role: "user", Content: "foreign"}, nil)
	must(t, err)
	worker, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID})
	must(t, err)
	f.request("POST", "/api/threads/"+worker.ID+"/fork", nil, 400)
	f.request("POST", "/api/threads/missing/fork", nil, 404)
	f.request("POST", path, response{"up_to_message_id": foreign.ID}, 404)
	f.request("POST", path, response{"title": strings.Repeat("a", 161)}, 400)
	type result struct {
		Thread threadView
		Mode   string `json:"fork_mode"`
		Count  int    `json:"copied_messages"`
	}
	full := decodeResponse[result](t, f.request("POST", path, nil, 200))
	eq(t, full.Mode, "history")
	eq(t, full.Count, 2)
	eq(t, full.Thread.IsRunning, false)
	eq(t, full.Thread.IsDefault, false)
	eq(t, full.Thread.ProjectID, p.Project.ID)
	mid := decodeResponse[result](t, f.request("POST", path, response{"title": "Plan", "up_to_message_id": first.ID}, 200))
	eq(t, mid.Count, 1)
	eq(t, mid.Thread.Title, "Plan")
	peer := "/api/threads/" + mid.Thread.ID
	f.request("POST", peer+"/resolve", nil, 200)
	f.request("POST", peer+"/fork", nil, 400)
	f.request("DELETE", peer, nil, 200)
	f.request("POST", peer+"/fork", nil, 404)
}
