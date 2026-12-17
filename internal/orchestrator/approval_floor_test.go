package orchestrator

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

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
			o.mu.Lock()
			cause := o.activeCauseLocked(coord.ID)
			o.mu.Unlock()
			if cause == nil || cause.SuppressesAutoApproval() == owner || parent.request.UnrestrictedMode != owner {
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
			if !cause.SameCause(input.cause) || input.origin == nil || input.origin.FromChat() || work.request.UnrestrictedMode {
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
			if report.request.ThreadID != coord.ID || report.request.UnrestrictedMode {
				t.Fatal("report regained unrestricted access")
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
