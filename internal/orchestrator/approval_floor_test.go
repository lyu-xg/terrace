package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestApprovalGitTarget(t *testing.T) {
	worker := model.Thread{ID: "worker", BranchName: "feature/release", CheckoutPath: "/workspace/checkout", Workdir: "/workspace/checkout/docs/"}
	for _, target := range []string{"worker", "/workspace/checkout/", "/workspace/checkout/docs", "/workspace/checkout/docs/",
		"feature/release", "refs/heads/feature/release", "origin/feature/release", "upstream feature/release",
		"mirror +refs/heads/feature/release:refs/heads/stable", "feature/release:stable", "upstream HEAD:refs/heads/feature/release"} {
		if !approvalTargetsCheckout(target, &worker) {
			t.Errorf("missed %q", target)
		}
	}
	for _, target := range []string{"", "upstream", "/workspace/checkout/other", "origin other:feature/release", "feature/release-old"} {
		if approvalTargetsCheckout(target, &worker) {
			t.Errorf("unexpected match for %q", target)
		}
	}
}

func TestApprovalAfterNativeSteer(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	driver.steer = func(context.Context, string, string) (bool, error) { return true, nil }
	userSend(t, o, coord.ID, "Prepare release", "auto", "started")
	run := receive(t, driver.runs)
	live := o.LiveMessage(coord.ID)
	userSend(t, o, coord.ID, "Use the revised notes", "steer", "steered")
	r := toolCall(t, o, coord.ID, coord.Role, "request_approval", map[string]any{
		"category": "external_message", "action": "Send revised notes", "target": "notes@example.test", "risk": "low",
	})
	a := r["approval"].(*model.Approval)
	if a.SourceMessageID != live.ID || a.Decision != "" {
		t.Fatal(a)
	}
	run.finish <- "Awaiting review."
	waitIdle(t, o, coord.ID)
	_, err = o.DecideApproval(t.Context(), coord.ID, a.ID, "approved", false, model.ApprovalActor{Name: "Reviewer", Subject: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	receive(t, driver.runs).finish <- "Done."
	waitIdle(t, o, coord.ID)
}

func TestChannelApprovalFloor(t *testing.T) {
	for _, tc := range []struct {
		role, tenant string
		cards        bool
	}{
		{"member", "internal", true},
		{"external", "external", false},
		{"owner", "internal", false},
	} {
		t.Run(tc.role, func(t *testing.T) {
			o, store, driver, coord, _, _ := peerFixture(t)
			o.unrestrictedAgents, o.approvalCards = true, tc.cards
			mode := model.ApprovalModeAutoAll
			if _, err := o.UpdateProjectSettings(coord.ProjectID, model.ProjectPatch{ApprovalMode: &mode}); err != nil {
				t.Fatal(err)
			}
			bindTestChannel(t, o, coord, "queue")
			e := chatEvent(coord, "publish")
			e.Sender.ID, e.Sender.Tenant = tc.role, tc.tenant
			result, err := o.ReceiveChannelEvent(t.Context(), "mock", e)
			if err != nil || result.Status != "accepted" {
				t.Fatal(result, err)
			}
			parent := receive(t, driver.runs)
			owner := tc.role == "owner"
			member := tc.role == "member"
			unrestricted := owner || member
			o.mu.Lock()
			cause := o.activeCauseLocked(coord.ID)
			o.mu.Unlock()
			if cause == nil || cause.SuppressesAutoApproval() == owner || cause.InternalChannelMember != member || cause.RestrictsUnrestricted() == unrestricted || parent.request.UnrestrictedMode != unrestricted {
				t.Fatalf("unexpected Coordinator permissions: cause=%+v unrestricted=%v", cause, parent.request.UnrestrictedMode)
			}
			args := map[string]any{"category": "git_push", "target": "origin release", "action": "Push release", "risk": "high"}
			if owner {
				if cause.ApprovalFloor != "" {
					t.Fatal(cause)
				}
				r := toolCall(t, o, coord.ID, coord.Role, "request_approval", args)
				if r["decision"] != "approved" {
					t.Fatal(r)
				}
				parent.finish <- "Policy approved."
				waitIdle(t, o, coord.ID)
				return
			}
			if cause.ApprovalFloor != "channel_non_owner" || cause.IsExternal() {
				t.Fatal(cause)
			}
			toolCall(t, o, coord.ID, coord.Role, "spawn_worker_thread", map[string]any{
				"title": "Release", "brief": "Prepare the release", "workspace_mode": "shared",
			})
			work := receive(t, driver.runs)
			wid := work.request.ThreadID
			o.mu.Lock()
			input := o.threads[wid].active.input
			o.mu.Unlock()
			if !cause.SameCause(input.cause) || input.origin == nil || input.origin.FromChat() || work.request.UnrestrictedMode != unrestricted {
				t.Fatalf("lost floor in spawned worker: %+v", input.cause)
			}
			r := toolCall(t, o, wid, "worker", "request_approval", args)
			req, _ := r["pending_request"].(*model.ThreadRequest)
			if r["status"] != "blocked" || req == nil || !req.PendingCoordinatorHandoff() || !cause.SameCause(req.Cause) {
				t.Fatalf("unexpected worker authorization: %+v", r)
			}
			rows, err := store.ListCoordinatorUpdates(coord.ID)
			var update model.WorkerUpdatePayload
			if err != nil || len(rows) != 1 || json.Unmarshal([]byte(rows[0].PayloadJSON), &update) != nil || !cause.SameCause(update.Cause) {
				t.Fatalf("handoff lost cause: %+v %v", rows, err)
			}
			work.finish <- "Awaiting authorization."
			waitIdle(t, o, wid)
			quietChannel(t, o, coord)
			parent.finish <- "Delegated."
			report := receive(t, driver.runs)
			if report.request.ThreadID != coord.ID || report.request.UnrestrictedMode != unrestricted {
				t.Fatal("report changed runtime permissions")
			}
			response, err := peerTool(o, coord, "request_approval", args)
			if tc.cards {
				if err != nil || response.(map[string]any)["status"] != "pending" {
					t.Fatal(response, err)
				}
			} else if !errors.Is(err, model.ErrApprovalCardsDisabled) {
				t.Fatal(response, err)
			}
			report.finish <- "Awaiting review."
			waitIdle(t, o, coord.ID)
		})
	}
}

func TestChannelApprovalFloorQueuedWorkerAndEarlierHandoff(t *testing.T) {
	o, store, driver, coord, _, _ := peerFixture(t)
	o.unrestrictedAgents = true
	bindTestChannel(t, o, coord, "queue")
	userSend(t, o, testWorker, "Prepare a draft", "queue", "started")
	initial := receive(t, driver.runs)
	e := chatEvent(coord, "follow-up")
	e.Sender.ID = "guest"
	if _, err := o.ReceiveChannelEvent(t.Context(), "mock", e); err != nil {
		t.Fatal(err)
	}
	parent := receive(t, driver.runs)
	askHandoff(t, o)
	worker, err := store.GetThread(testWorker)
	if err != nil || worker.PendingRequest == nil {
		t.Fatal(worker, err)
	}
	_, err = peerTool(o, coord, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "request_id": worker.PendingRequest.ID, "user_message": "Continue",
	})
	if !errors.Is(err, model.ErrRequestUnavailable) {
		t.Fatalf("non-owner could claim privileged handoff: %v", err)
	}
	toolCall(t, o, coord.ID, coord.Role, "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Check status", "mode": "queue",
	})
	items, err := store.ListQueuedTurns(testWorker)
	if err != nil || len(items) != 1 || !items[0].Cause.SuppressesAutoApproval() || items[0].ChannelOrigin.FromChat() {
		t.Fatal(items, err)
	}
	initial.finish <- "Waiting."
	next := receive(t, driver.runs)
	if next.request.ThreadID != testWorker || next.request.UnrestrictedMode {
		t.Fatal("queued assignment regained unrestricted access")
	}
	next.finish <- "Checked."
	parent.finish <- "Received."
}

func TestWorkerReportsSplitAtApprovalFloor(t *testing.T) {
	o, store, driver, coord, _, _ := peerFixture(t)
	o.unrestrictedAgents = true
	root := model.NewRoutingCause().AtSender(coord.ID)
	restricted := root.WithApprovalFloor(model.ApprovalFloorChannelNonOwner)
	if root.SameCause(restricted) || restricted.WithApprovalFloor(model.ApprovalFloorScheduled).ApprovalFloor != "channel_non_owner" {
		t.Fatal("floor replaced or ignored")
	}
	for _, row := range []struct {
		body  string
		cause *model.RoutingCause
	}{{"Owner report", root}, {"Member report", restricted}} {
		m, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", Content: row.body, Status: "done", Cause: row.cause}, nil)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(model.WorkerUpdatePayload{Body: row.body, WorkerTitle: "Worker", Cause: row.cause})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateMessage(m.ID, model.MessagePatch{CoordinatorUpdate: &model.PendingCoordinatorUpdate{
			ProjectID: coord.ProjectID, WorkerThreadID: testWorker, PayloadJSON: string(payload),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	first := receive(t, driver.runs)
	if !first.request.UnrestrictedMode || !strings.Contains(first.request.Prompt, "Owner report") || strings.Contains(first.request.Prompt, "Member report") {
		t.Fatal(first.request.Prompt)
	}
	first.finish <- "Handled first report."
	second := receive(t, driver.runs)
	if second.request.UnrestrictedMode || !strings.Contains(second.request.Prompt, "Member report") {
		t.Fatal(second.request.Prompt)
	}
	second.finish <- "Handled second report."
	waitIdle(t, o, coord.ID)
}

// Probe the parent context when the Git command attaches its timeout.
type approvalGitContext struct {
	context.Context
	probe func()
}

func (c approvalGitContext) Deadline() (time.Time, bool) {
	c.probe()
	return c.Context.Deadline()
}

func TestApprovalGitLock(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, coord.ID, "Prepare release", "auto", "started")
	run := receive(t, driver.runs)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe := approvalGitContext{Context: ctx, probe: func() {
		if !o.mu.TryLock() {
			t.Error("Git started with the scheduler locked")
		} else {
			o.mu.Unlock()
		}
		cancel()
	}}
	_, _, err = o.RequestApproval(probe, mcp.Identity{ThreadID: coord.ID, ProjectID: coord.ProjectID, Role: coord.Role},
		mcpApprovalSource{"category": "git_push", "action": "Push release", "target": "origin release", "risk": "high"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled git request: %v", err)
	}
	cards, err := store.ListThreadApprovals(coord.ID)
	if err != nil || len(cards) != 0 {
		t.Fatal(cards, err)
	}
	run.finish <- "Cancelled."
	waitIdle(t, o, coord.ID)
}
