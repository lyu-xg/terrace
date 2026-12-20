package db

import (
	"fmt"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestTasksOverviewEmptyAndSchemaVersion(t *testing.T) {
	d := openTestDB(t)

	var schemaVersion int
	check(t, d.conn.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&schemaVersion))
	equal(t, schemaVersion, autoBindRunningModeVersion)

	overview, err := d.TasksOverview(15, nil)
	check(t, err)
	if overview.NeedsYou == nil || overview.Running == nil || overview.RecentDone == nil {
		t.Fatalf("expected non-nil empty slices, got %+v", overview)
	}
	equal(t, len(overview.NeedsYou), 0)
	equal(t, len(overview.Running), 0)
	equal(t, len(overview.RecentDone), 0)
	equal(t, overview.Counts.NeedsYou, 0)
	equal(t, overview.Counts.Running, 0)
	equal(t, overview.Counts.RecentDone, 0)
}

func TestTasksOverviewAggregationOrderingAndLifecycle(t *testing.T) {
	d := openTestDB(t)
	actor := model.ApprovalActor{Name: "Direct user", Subject: "sso:user-1"}

	harbor, harborCoord, err := d.CreateProject(model.Project{
		Name: "Harbor", WorkspacePath: "/harbor", ThemeColor: "blue", ApprovalMode: model.ApprovalModeStandard,
	})
	check(t, err)
	lantern, lanternCoord, err := d.CreateProject(model.Project{
		Name: "Lantern", WorkspacePath: "/lantern", ThemeColor: "amber", ApprovalMode: model.ApprovalModeStandard,
	})
	check(t, err)

	// 1. Pending user requests:
	//    - Medium-risk approval on Harbor Coordinator
	//    - High-risk approval on Lantern Coordinator (should sort ahead of medium-risk)
	//    - User clarification on Harbor worker
	//    - Coordinator-owned request on Lantern worker (must NOT appear in needs_you)
	medApproval := recordApproval(t, d, harborCoord, model.ApprovalIntent{
		Category:    "external_message",
		Action:      "Send external message",
		Target:      "release-notes@example.test",
		Scope:       "once",
		Risk:        "medium",
		Alternative: "Keep draft local",
	})
	highApproval := recordApproval(t, d, lanternCoord, model.ApprovalIntent{
		Category: "git_push",
		Action:   "Push release branch",
		Target:   "origin/main",
		Scope:    "once",
		Risk:     "high",
	})

	questionWorker, err := d.CreateThread(model.Thread{
		ProjectID: harbor.ID, Role: "worker", Title: "Clarify API contract", Driver: "codex", Model: "gpt-5",
	})
	check(t, err)
	_, err = d.UpsertThreadRequest(model.ThreadRequest{
		ProjectID: harbor.ID,
		ThreadID:  questionWorker.ID,
		Kind:      "clarification",
		Owner:     "user",
		Question:  "Should pagination use cursor tokens or page offsets?",
	}, model.PendingCoordinatorUpdate{})
	check(t, err)

	coordOwnedWorker, err := d.CreateThread(model.Thread{
		ProjectID: lantern.ID, Role: "worker", Title: "Coordinator-owned check",
	})
	check(t, err)
	_, err = d.UpsertThreadRequest(model.ThreadRequest{
		ProjectID: lantern.ID,
		ThreadID:  coordOwnedWorker.ID,
		Kind:      "review",
		Owner:     "coordinator",
		Question:  "Internal check for coordinator only",
	}, model.PendingCoordinatorUpdate{})
	check(t, err)

	// 2. Running threads across both projects:
	//    - Running worker with a multi-step plan
	//    - Running peer coordinator
	//    - Idle worker passed via extraRunningIDs (e.g. active in-memory turn)
	runningWorker, err := d.CreateThread(model.Thread{
		ProjectID: harbor.ID, Role: "worker", Title: "Build overview API", Status: "running",
		Driver: "codex", Model: "gpt-5",
	})
	check(t, err)
	plan := &model.ThreadPlan{
		Steps: []model.PlanStep{
			{ID: "s1", Title: "Inspect schema", Status: "done"},
			{ID: "s2", Title: "Write query", Status: "in_progress"},
			{ID: "s3", Title: "Run race tests", Status: "pending"},
		},
		UpdatedAt: "2026-12-16T08:00:00Z",
	}
	_, err = d.UpdateThread(runningWorker.ID, model.ThreadPatch{Plan: plan})
	check(t, err)

	runningPeerCoord, err := d.CreateThread(model.Thread{
		ProjectID: lantern.ID, Role: "coordinator", Title: "Release Coordinator", Status: "running",
		Driver: "claude", Model: "sonnet",
	})
	check(t, err)

	extraRunningWorker, err := d.CreateThread(model.Thread{
		ProjectID: lantern.ID, Role: "worker", Title: "Live turn worker", Status: "idle",
		Driver: "codex", Model: "gpt-5",
	})
	check(t, err)

	// 3. Recent done / error / interrupted workers (and a resolved worker that must be excluded)
	doneWorker, err := d.CreateThread(model.Thread{
		ProjectID: harbor.ID, Role: "worker", Title: "Add unit tests", Status: "done",
		LastSummary: "All 14 assertions passed.",
	})
	check(t, err)
	errWorker, err := d.CreateThread(model.Thread{
		ProjectID: lantern.ID, Role: "worker", Title: "Compile bundle", Status: "error",
		LastSummary: "Bundler exited with status 2.",
	})
	check(t, err)
	interruptedWorker, err := d.CreateThread(model.Thread{
		ProjectID: harbor.ID, Role: "worker", Title: "Stopped migration", Status: "idle",
		LastSummary: "Canceled by user.",
	})
	check(t, err)
	_, err = d.CreateMessage(model.Message{
		ThreadID: interruptedWorker.ID, Role: "assistant", Status: "interrupted", Content: "Partial run",
	}, nil)
	check(t, err)
	resolvedWorker, err := d.CreateThread(model.Thread{
		ProjectID: harbor.ID, Role: "worker", Title: "Already archived work", Status: "resolved",
		LastSummary: "Should never appear",
	})
	check(t, err)

	// Deterministic timestamps so ordering assertions are stable.
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T10:03:00Z", runningWorker.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T10:02:00Z", runningPeerCoord.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T10:01:00Z", extraRunningWorker.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T10:00:00Z", coordOwnedWorker.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T09:03:00Z", doneWorker.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T09:02:00Z", errWorker.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T09:01:00Z", interruptedWorker.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-12-16T09:59:00Z", resolvedWorker.ID)
	check(t, err)

	overview, err := d.TasksOverview(15, []string{extraRunningWorker.ID})
	check(t, err)

	// Verify counts (coordOwnedWorker stays in running, not needs_you)
	equal(t, overview.Counts.NeedsYou, 3)
	equal(t, overview.Counts.Running, 4)
	equal(t, overview.Counts.RecentDone, 3)

	// Verify NeedsYou ordering: high-risk approval -> medium-risk approval -> clarification
	equal(t, overview.NeedsYou[0].RequestID, highApproval.ID)
	equal(t, overview.NeedsYou[0].ProjectName, "Lantern")
	equal(t, overview.NeedsYou[0].ProjectThemeColor, "amber")
	equal(t, overview.NeedsYou[0].ThreadRole, "coordinator")
	equal(t, overview.NeedsYou[0].ThreadIsDefault, true)
	equal(t, overview.NeedsYou[0].Kind, "authorization")
	if overview.NeedsYou[0].Approval == nil {
		t.Fatal("expected high-risk approval to be hydrated")
	}
	equal(t, overview.NeedsYou[0].Approval.Risk, "high")
	equal(t, overview.NeedsYou[0].Approval.Target, "origin/main")
	equal(t, overview.NeedsYou[0].Approval.CanSaveRule, false)
	equal(t, len(overview.NeedsYou[0].Approval.Options), 2)

	equal(t, overview.NeedsYou[1].RequestID, medApproval.ID)
	equal(t, overview.NeedsYou[1].ProjectName, "Harbor")
	if overview.NeedsYou[1].Approval == nil {
		t.Fatal("expected medium-risk approval to be hydrated")
	}
	equal(t, overview.NeedsYou[1].Approval.Action, "Send external message")
	equal(t, overview.NeedsYou[1].Approval.Alternative, "Keep draft local")
	equal(t, overview.NeedsYou[1].Approval.CanSaveRule, true)

	equal(t, overview.NeedsYou[2].ThreadID, questionWorker.ID)
	equal(t, overview.NeedsYou[2].Kind, "clarification")
	equal(t, overview.NeedsYou[2].Question, "Should pagination use cursor tokens or page offsets?")
	if overview.NeedsYou[2].Approval != nil {
		t.Fatalf("clarification should not hydrate approval, got %+v", overview.NeedsYou[2].Approval)
	}

	// Verify Running list + plan_progress
	equal(t, overview.Running[0].ThreadID, runningWorker.ID)
	equal(t, overview.Running[0].Driver, "codex")
	equal(t, overview.Running[0].Model, "gpt-5")
	if overview.Running[0].PlanProgress == nil {
		t.Fatal("expected plan_progress for running worker")
	}
	equal(t, overview.Running[0].PlanProgress.Done, 1)
	equal(t, overview.Running[0].PlanProgress.Total, 3)
	equal(t, overview.Running[0].PlanProgress.CurrentStep, "Write query")
	equal(t, overview.Running[1].ThreadID, runningPeerCoord.ID)
	equal(t, overview.Running[1].ThreadRole, "coordinator")
	equal(t, overview.Running[2].ThreadID, extraRunningWorker.ID)
	equal(t, overview.Running[3].ThreadID, coordOwnedWorker.ID)

	// Verify RecentDone list (newest first, normalized interrupted, resolved excluded)
	equal(t, overview.RecentDone[0].ThreadID, doneWorker.ID)
	equal(t, overview.RecentDone[0].Status, "done")
	equal(t, overview.RecentDone[0].LastSummary, "All 14 assertions passed.")
	equal(t, overview.RecentDone[1].ThreadID, errWorker.ID)
	equal(t, overview.RecentDone[1].Status, "error")
	equal(t, overview.RecentDone[2].ThreadID, interruptedWorker.ID)
	equal(t, overview.RecentDone[2].Status, "interrupted")

	// Deciding an approval & dismissing a question removes them from needs_you.
	_, _, _, err = d.DecideApproval(lanternCoord.ID, highApproval.ID, "approved", false, actor)
	check(t, err)
	_, err = d.FinishPendingRequest(questionWorker.ID, overview.NeedsYou[2].RequestID, "dismissed", "idle", "Dismissed in test")
	check(t, err)
	// Resolving a done worker removes it from recent_done.
	resolved := "resolved"
	_, err = d.UpdateThread(doneWorker.ID, model.ThreadPatch{Status: &resolved})
	check(t, err)

	after, err := d.TasksOverview(15, nil)
	check(t, err)
	equal(t, after.Counts.NeedsYou, 1)
	equal(t, after.NeedsYou[0].RequestID, medApproval.ID)
	equal(t, after.Counts.RecentDone, 2)
	equal(t, after.RecentDone[0].ThreadID, errWorker.ID)
}

func TestTasksOverviewRecentDoneLimit(t *testing.T) {
	d := openTestDB(t)
	project, _, err := d.CreateProject(model.Project{Name: "Orchard", WorkspacePath: "/orchard"})
	check(t, err)

	for i := 0; i < 18; i++ {
		w, err := d.CreateThread(model.Thread{
			ProjectID: project.ID, Role: "worker", Title: fmt.Sprintf("Worker %02d", i),
			Status: "done", LastSummary: fmt.Sprintf("Summary %02d", i),
		})
		check(t, err)
		_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?",
			fmt.Sprintf("2026-12-16T10:%02d:00Z", i), w.ID)
		check(t, err)
	}

	overview, err := d.TasksOverview(15, nil)
	check(t, err)
	equal(t, overview.Counts.RecentDone, 15)
	equal(t, len(overview.RecentDone), 15)
	equal(t, overview.RecentDone[0].ThreadTitle, "Worker 17")
	equal(t, overview.RecentDone[14].ThreadTitle, "Worker 03")
}
