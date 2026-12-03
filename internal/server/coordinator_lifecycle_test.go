package server

import (
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestPeerCoordinatorLifecycleAPI(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("Ownership", f.cfg.WorkspaceScanRoot)
	base := "/api/projects/" + project.Project.ID
	primary := "/api/threads/" + project.Coordinator.ID
	f.request("POST", primary+"/resolve", nil, 400)
	f.request("DELETE", primary, nil, 400)
	f.request("PATCH", primary, response{"status": "resolved"}, 409)
	f.request("POST", base+"/coordinators", response{"title": " "}, 400)
	peer := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", base+"/coordinators", response{"title": "Planning"}, 200)).Thread
	eq(t, peer.IsDefault, false)
	eq(t, project.Coordinator.IsDefault, true)
	eq(t, peer.ParentThreadID, (*string)(nil))
	thread := "/api/threads/" + peer.ID
	f.request("GET", base+"/activity?coordinator_id="+peer.ID, nil, 200)
	other := f.project("Other", f.cfg.WorkspaceScanRoot)
	f.request("GET", base+"/activity?coordinator_id="+other.Coordinator.ID, nil, 404)
	w, err := f.store.CreateThread(model.Thread{ProjectID: project.Project.ID, ParentThreadID: &peer.ID, Status: "running"})
	must(t, err)
	blocked := func() {
		t.Helper()
		f.request("POST", thread+"/resolve", nil, 409)
		f.request("PATCH", thread, response{"status": "resolved"}, 409)
		f.request("DELETE", thread, nil, 409)
	}
	blocked()
	idle := "idle"
	_, err = f.store.UpdateThread(w.ID, model.ThreadPatch{Status: &idle})
	must(t, err)
	request, err := f.store.UpsertThreadRequest(model.ThreadRequest{ProjectID: w.ProjectID, ThreadID: w.ID, Kind: "clarification", Owner: "user", Question: "Which path?"}, model.PendingCoordinatorUpdate{})
	must(t, err)
	blocked()
	_, err = f.store.FinishPendingRequest(w.ID, request.PendingRequest.ID, "dismissed", "idle", "")
	must(t, err)
	message, err := f.store.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant"}, nil)
	must(t, err)
	update := model.PendingCoordinatorUpdate{ID: "update_block", ProjectID: w.ProjectID, WorkerThreadID: w.ID, PayloadJSON: `{"Body":"Finished"}`}
	must(t, f.store.UpdateMessage(message.ID, model.MessagePatch{CoordinatorUpdate: &update}))
	blocked()
	_, err = f.store.CreateMessage(model.Message{ThreadID: peer.ID, Role: "worker_report", CoordinatorUpdateIDs: []string{update.ID}}, nil)
	must(t, err)
	blocked()
	done, err := f.store.CreateMessage(model.Message{ThreadID: peer.ID, Role: "assistant"}, nil)
	must(t, err)
	must(t, f.store.UpdateMessage(done.ID, model.MessagePatch{CoordinatorUpdateAcks: []string{update.ID}}))
	f.request("POST", thread+"/resolve", nil, 200)
	f.request("POST", thread+"/reopen", nil, 200)
	f.request("DELETE", thread, nil, 200)
	w, err = f.store.GetThread(w.ID)
	must(t, err)
	eq(t, w.ParentThreadID, (*string)(nil))
	must(t, f.store.UpdateMessage(message.ID, model.MessagePatch{CoordinatorUpdate: &update}))
	rows, err := f.store.ListCoordinatorUpdates(project.Coordinator.ID)
	must(t, err)
	eq(t, len(rows), 1)
}
