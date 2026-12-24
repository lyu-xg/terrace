package server

import (
	"errors"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestProjectTasksAPI(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Tasks", f.cfg.WorkspaceScanRoot)
	base := "/api/projects/" + p.Project.ID + "/tasks"
	headers := map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": f.web.URL, "Content-Type": "application/json"}
	const body = `{"title":"One","brief":"Make a change","writer":{"driver":"codex","model":"gpt-5"},"reviewer":{"driver":"claude","model":"claude-sonnet-4"}}`
	f.raw("POST", base, strings.NewReader(body), nil, 403)
	f.raw("POST", base, strings.NewReader(strings.Replace(body, "{", `{"check_cmd":"true",`, 1)), headers, 400)
	data, _ := f.raw("POST", base, strings.NewReader(body), headers, 200)
	task := decodeResponse[struct{ Task model.ProjectTask }](t, data).Task
	eq(t, task.OwnerThreadID, p.Coordinator.ID)
	eq(t, task.State, "draft")
	f.request("GET", base, nil, 200)
	f.request("GET", base+"/"+task.ID, nil, 200)
	f.request("GET", base+"/missing", nil, 404)
	f.request("GET", "/api/projects/missing/tasks/"+task.ID, nil, 404)
	f.raw("POST", base+"/"+task.ID+"/start", strings.NewReader(`{"expected_revision":3}`), headers, 409)
	data, _ = f.raw("POST", base+"/"+task.ID+"/start", strings.NewReader(`{"expected_revision":1}`), headers, 200)
	blocked := decodeResponse[struct{ Task model.ProjectTask }](t, data).Task
	eq(t, blocked.State, "blocked")
	eq(t, len(blocked.Attempts), 0)
	f.raw("POST", base+"/"+task.ID+"/cancel", strings.NewReader(`{"expected_revision":2}`), headers, 200)
	f.raw("POST", base+"/"+task.ID+"/resume", strings.NewReader(`{"expected_revision":1}`), headers, 409)
}

func TestTaskAPIErrors(t *testing.T) {
	for _, err := range []error{orchestrator.ErrClosed, errors.New("sensitive internal details")} {
		e := taskAPIError(err).(*apiError)
		eq(t, e.status, 500)
		eq(t, e.detail, "Internal server error")
	}
	eq(t, taskAPIError(model.ErrTaskInvalid).(*apiError).status, 400)
	eq(t, taskAPIError(orchestrator.ErrThreadNotFound).(*apiError).status, 404)
}
func TestTaskLandingConflict(t *testing.T) {
	f, p, w := reviewFixture(t, "")
	store := f.store
	task, err := store.CreateProjectTask(model.ProjectTask{ProjectID: p.Project.ID, OwnerThreadID: p.Coordinator.ID, RepoID: *w.RepoID, Spec: []byte("{}")})
	must(t, err)
	after := *task
	after.WorkerThreadID = w.ID
	_, err = store.ChangeTask(model.TaskChange{Before: *task, After: after})
	must(t, err)
	data := f.branchRequest("/api/threads/"+w.ID+"/land", response{"mode": "ff", "expected_head": w.BaseSHA, "expected_base": w.BaseSHA}, 409)
	eq(t, decodeResponse[struct{ Code string }](t, data).Code, "task_conflict")
}
