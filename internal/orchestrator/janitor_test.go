package orchestrator

import (
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestJanitorEligibility(t *testing.T) {
	cutoff := time.Now()
	base := model.Thread{Status: "done", Role: "worker", WorkspaceMode: "worktree", BaseBranch: "main", BranchName: "topic", UpdatedAt: cutoff.Add(-time.Hour).Format(time.RFC3339Nano)}
	if janitorReason(&base, cutoff) != "" {
		t.Fatal("done rejected")
	}
	for name, change := range map[string]func(*model.Thread){
		"waiting":        func(v *model.Thread) { v.Status = "waiting_user" },
		"running_status": func(v *model.Thread) { v.Status = "running" },
		"running":        func(v *model.Thread) { v.IsRunning = true },
		"status":         func(v *model.Thread) { v.Status = "idle" },
		"fresh":          func(v *model.Thread) { v.UpdatedAt = cutoff.Add(time.Hour).Format(time.RFC3339Nano) },
		"unknown":        func(v *model.Thread) { v.UpdatedAt = "" },
		"shared":         func(v *model.Thread) { v.WorkspaceMode = "shared" },
		"pending":        func(v *model.Thread) { v.PendingRequest = &model.ThreadRequest{} },
		"cleaned":        func(v *model.Thread) { v.WorktreeCleaned = true },
		"landing":        func(v *model.Thread) { v.LandingHead = "pending" },
	} {
		v := base
		change(&v)
		if janitorReason(&v, cutoff) == "" {
			t.Error(name)
		}
	}
}
