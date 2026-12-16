package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestTasksOverviewAuthBoundary(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.AllowLocalSSO = false
	}, "")

	// Anonymous requests are rejected with 403, matching GET /api/projects.
	f.raw("GET", "/api/overview/tasks", nil, nil, http.StatusForbidden)

	// Local SSO subjects are rejected when AllowLocalSSO is false.
	f.raw("GET", "/api/overview/tasks", nil, map[string]string{
		"X-SSO-User": "Local Dev", "X-SSO-Sub": "local:dev",
	}, http.StatusForbidden)

	// Valid SSO headers succeed and return non-nil empty arrays without leaking actor subject.
	headers := map[string]string{"X-SSO-User": "Alex", "X-SSO-Sub": "sso:alex"}
	body, _ := f.raw("GET", "/api/overview/tasks", nil, headers, http.StatusOK)
	if bytes.Contains(body, []byte("sso:alex")) {
		t.Fatalf("overview response leaked actor subject: %s", body)
	}
	overview := decodeResponse[model.TasksOverview](t, body)
	if overview.NeedsYou == nil || overview.Running == nil || overview.RecentDone == nil {
		t.Fatalf("expected non-nil slices in empty overview, got %+v", overview)
	}
	eq(t, overview.Counts.NeedsYou, 0)
	eq(t, overview.Counts.Running, 0)
	eq(t, overview.Counts.RecentDone, 0)

	// Invalid limit query parameters return 400.
	f.raw("GET", "/api/overview/tasks?limit=0", nil, headers, http.StatusBadRequest)
	f.raw("GET", "/api/overview/tasks?limit=51", nil, headers, http.StatusBadRequest)
	f.raw("GET", "/api/overview/tasks?limit=abc", nil, headers, http.StatusBadRequest)
}

func TestTasksOverviewMultiProjectLiveActivityAndDecisions(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.TrustedProxies = []string{"127.0.0.1/32", "::1/128"}
	}, "")
	headers := map[string]string{"X-SSO-User": "Alex", "X-SSO-Sub": "sso:alex"}
	originHeaders := map[string]string{
		"X-SSO-User": "Alex", "X-SSO-Sub": "sso:alex", "Origin": f.web.URL,
	}

	// Create two projects via store so we can set up rich cross-project state cleanly.
	harbor, harborCoord, err := f.store.CreateProject(model.Project{
		Name: "Harbor", WorkspacePath: t.TempDir(), ThemeColor: "blue",
		CoordinatorDriver: "codex", WorkerDriver: "codex", ApprovalMode: model.ApprovalModeStandard,
	})
	must(t, err)
	lantern, lanternCoord, err := f.store.CreateProject(model.Project{
		Name: "Lantern", WorkspacePath: t.TempDir(), ThemeColor: "pine",
		CoordinatorDriver: "codex", WorkerDriver: "codex", ApprovalMode: model.ApprovalModeStandard,
	})
	must(t, err)

	// Seed a pending approval on Harbor Coordinator.
	srcMsg, err := f.store.CreateMessage(model.Message{
		ThreadID: harborCoord.ID, Role: "assistant", Content: "Ready to send digest",
	}, nil)
	must(t, err)
	approval, _, err := f.store.RequestApproval(model.Approval{
		ApprovalIntent: model.ApprovalIntent{
			Category:    "external_message",
			Action:      "Send external message",
			Target:      "digest@example.test",
			Scope:       "once",
			Risk:        "medium",
			Alternative: "Save draft only",
		},
		ProjectID:       harbor.ID,
		ThreadID:        harborCoord.ID,
		SourceMessageID: srcMsg.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	must(t, err)

	// Seed a user clarification on a Lantern worker.
	askWorker, err := f.store.CreateThread(model.Thread{
		ProjectID: lantern.ID, Role: "worker", Title: "Clarify retry backoff", Driver: "codex",
	})
	must(t, err)
	askThread, err := f.store.UpsertThreadRequest(model.ThreadRequest{
		ProjectID: lantern.ID,
		ThreadID:  askWorker.ID,
		Kind:      "clarification",
		Owner:     "user",
		Question:  "Use exponential backoff with jitter?",
	}, model.PendingCoordinatorUpdate{})
	must(t, err)

	// Seed a completed worker on Harbor.
	doneWorker, err := f.store.CreateThread(model.Thread{
		ProjectID: harbor.ID, Role: "worker", Title: "Ship metrics summary", Status: "done",
		LastSummary: "Published weekly latency report.", Driver: "codex",
	})
	must(t, err)

	// Start a live running turn on a Lantern worker with a plan so we verify real-time current_tool overlay.
	liveWorker, err := f.store.CreateThread(model.Thread{
		ProjectID: lantern.ID, Role: "worker", Title: "Audit query plans", Driver: "codex", Model: "gpt-5",
	})
	must(t, err)
	_, err = f.store.UpdateThread(liveWorker.ID, model.ThreadPatch{
		Plan: &model.ThreadPlan{
			Steps: []model.PlanStep{
				{ID: "p1", Title: "Collect queries", Status: "done"},
				{ID: "p2", Title: "Inspect indexes", Status: "in_progress"},
			},
			UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		},
	})
	must(t, err)
	// Ignore unused helper; use standard JSON body helper.
	_ = lanternCoord
	f.raw("POST", "/api/threads/"+liveWorker.ID+"/messages",
		jsonBody(t, response{"content": "Inspect the index usage"}), originHeaders, http.StatusOK)
	select {
	case <-f.run.started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for live worker turn to start")
	}
	t.Cleanup(func() {
		select {
		case f.run.finish <- "Completed index audit.":
		default:
		}
	})

	// Fetch GET /api/overview/tasks and inspect all three sections.
	body, _ := f.raw("GET", "/api/overview/tasks", nil, headers, http.StatusOK)
	if bytes.Contains(body, []byte("sso:alex")) {
		t.Fatalf("overview response leaked actor subject: %s", body)
	}
	overview := decodeResponse[model.TasksOverview](t, body)

	eq(t, overview.Counts.NeedsYou, 2)
	eq(t, overview.Counts.Running, 1)
	eq(t, overview.Counts.RecentDone, 1)

	// Authorization sorts ahead of clarification and hydrates full approval object.
	eq(t, overview.NeedsYou[0].RequestID, approval.ID)
	eq(t, overview.NeedsYou[0].ProjectID, harbor.ID)
	eq(t, overview.NeedsYou[0].Kind, "authorization")
	if overview.NeedsYou[0].Approval == nil {
		t.Fatal("expected hydrated approval in HTTP overview response")
	}
	eq(t, overview.NeedsYou[0].Approval.Target, "digest@example.test")
	eq(t, overview.NeedsYou[0].Approval.CanSaveRule, true)
	eq(t, len(overview.NeedsYou[0].Approval.Options), 2)

	eq(t, overview.NeedsYou[1].ThreadID, askWorker.ID)
	eq(t, overview.NeedsYou[1].ProjectID, lantern.ID)
	eq(t, overview.NeedsYou[1].Kind, "clarification")
	eq(t, overview.NeedsYou[1].Question, "Use exponential backoff with jitter?")

	// Live running worker carries live current_tool ("read" from testDriver) and plan_progress.
	eq(t, overview.Running[0].ThreadID, liveWorker.ID)
	eq(t, overview.Running[0].ProjectName, "Lantern")
	eq(t, overview.Running[0].CurrentTool, "read")
	if overview.Running[0].PlanProgress == nil {
		t.Fatal("expected plan_progress on live running worker")
	}
	eq(t, overview.Running[0].PlanProgress.Done, 1)
	eq(t, overview.Running[0].PlanProgress.Total, 2)
	eq(t, overview.Running[0].PlanProgress.CurrentStep, "Inspect indexes")

	// Recent done includes completed worker from Harbor.
	eq(t, overview.RecentDone[0].ThreadID, doneWorker.ID)
	eq(t, overview.RecentDone[0].Status, "done")
	eq(t, overview.RecentDone[0].LastSummary, "Published weekly latency report.")

	// Decide the approval and dismiss the clarification -> both disappear from needs_you immediately.
	// Deciding the approval also resumes Harbor's Coordinator turn in testDriver.
	f.raw("POST", "/api/threads/"+harborCoord.ID+"/approvals/"+approval.ID+"/decision",
		jsonBody(t, response{"decision": "denied"}), originHeaders, http.StatusOK)
	select {
	case resumed := <-f.run.started:
		eq(t, resumed.ThreadID, harborCoord.ID)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Harbor Coordinator to resume after approval decision")
	}
	f.raw("POST", "/api/threads/"+askWorker.ID+"/requests/"+askThread.PendingRequest.ID+"/dismiss",
		jsonBody(t, response{}), originHeaders, http.StatusOK)

	// Finish both the live worker turn and the resumed Coordinator turn so running drops to 0
	// and liveWorker moves from running -> recent_done.
	f.run.finish <- "Completed index audit."
	f.run.finish <- "Acknowledged denial."
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		body, _ = f.raw("GET", "/api/overview/tasks", nil, headers, http.StatusOK)
		if bytes.Contains(body, []byte("sso:alex")) {
			t.Fatalf("overview response leaked actor subject after decision: %s", body)
		}
		after := decodeResponse[model.TasksOverview](t, body)
		if after.Counts.NeedsYou == 0 && after.Counts.Running == 0 && after.Counts.RecentDone == 2 {
			eq(t, after.RecentDone[0].ThreadID, liveWorker.ID)
			eq(t, after.RecentDone[0].Status, "done")
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("overview did not settle after decisions and turn finish; last payload: %s", body)
}

func jsonBody(t *testing.T, v any) *bytes.Reader {
	t.Helper()
	data, err := json.Marshal(v)
	must(t, err)
	return bytes.NewReader(data)
}
