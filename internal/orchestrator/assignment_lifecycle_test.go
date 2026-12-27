package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestUnavailableWorkerRejectsAdoptionBeforeEnqueue(t *testing.T) {
	for _, reason := range []string{"detached", "resolving"} {
		t.Run(reason, func(t *testing.T) {
			o, store, driver, _ := handoffFixture(t)
			a, b := coordinatorPair(t, store)
			worker, err := store.CreateThread(model.Thread{ProjectID: testProject, Title: "Audit", ParentThreadID: &a.ID})
			if err != nil {
				t.Fatal(err)
			}
			if reason == "detached" {
				_, id, files := detachedFixtureFiles(t)
				_, _, err := store.CreateDetachedMessage(model.Message{ID: id, ThreadID: worker.ID, Role: "assistant", Status: "streaming"},
					model.DetachedTurn{MessageID: id, ThreadID: worker.ID, SpoolPath: files.SpoolPath(), ControlPath: files.ControlPath(), State: "{}"}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				o.standalone = true
				if err := o.StartHubServer(); err != nil {
					t.Fatal(err)
				}
			} else {
				_, release, err := o.beginLifecycle(t.Context(), worker.ID, "resolve")
				if err != nil {
					t.Fatal(err)
				}
				defer release(false)
			}

			source, err := store.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Content: "Prior result"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			report, err := o.workerUpdateLocked(worker, "done", source.Content)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateMessage(source.ID, model.MessagePatch{CoordinatorUpdate: &report}); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"queue", "steer"} {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				_, err := o.DispatchMCPTool(ctx, mcp.Identity{ProjectID: testProject, ThreadID: b.ID, Role: b.Role},
					"message_worker_thread", map[string]any{"thread_id": worker.ID, "message": "Check next", "mode": mode, "adopt": true})
				cancel()
				if err == nil || errors.Is(err, context.DeadlineExceeded) || (reason == "detached" && !strings.Contains(err.Error(), "--server")) {
					t.Fatalf("%s assignment to %s worker: %v", mode, reason, err)
				}
			}
			fresh, err := store.GetThread(worker.ID)
			if err != nil || fresh.ParentThreadID == nil || *fresh.ParentThreadID != a.ID {
				t.Fatalf("rejected assignment changed owner: %+v, %v", fresh, err)
			}
			queue, err := store.ListQueuedTurns(worker.ID)
			if err != nil || len(queue) != 0 {
				t.Fatalf("rejected assignment became durable: %+v, %v", queue, err)
			}
			updates, err := store.ListCoordinatorUpdates(a.ID)
			if err != nil || len(updates) != 1 || updates[0].WorkerThreadID != worker.ID || updates[0].DeliveryMessageID != "" {
				t.Fatalf("rejected assignment moved or claimed the worker report: %+v, %v", updates, err)
			}
			assertNoRun(t, driver)
		})
	}
}

func TestAdoptionBroadcastPreservesRunningWorker(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	a, b := coordinatorPair(t, store)
	workerID := spawnScopedWorker(t, o, a)
	receive(t, driver.runs)
	events, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	toolCall(t, o, b.ID, b.Role, "message_worker_thread", map[string]any{
		"thread_id": workerID, "message": "Follow up", "mode": "queue", "adopt": true,
	})
	for {
		select {
		case event := <-events:
			thread, ok := event.Data["thread"].(model.Thread)
			if event.Type == "thread.updated" && ok && thread.ID == workerID && thread.ParentThreadID != nil && *thread.ParentThreadID == b.ID {
				if !thread.IsRunning {
					t.Fatal("ownership change broadcast an active worker as idle")
				}
				return
			}
		default:
			t.Fatal("ownership change was not broadcast")
		}
	}
}

// Recovery of a committed assignment uses its original queue item. Returning
// the failure as a rejected tool call would invite a duplicate submission.
func TestAssignmentStartFailureRetainsReceipt(t *testing.T) {
	for _, mode := range []string{"queue", "steer"} {
		t.Run(mode, func(t *testing.T) {
			o, store, driver, _ := handoffFixture(t)
			a, b := coordinatorPair(t, store)
			w, err := store.CreateThread(model.Thread{ProjectID: a.ProjectID, ParentThreadID: &a.ID, Title: "Build"})
			if err != nil {
				t.Fatal(err)
			}
			o.launchDetached = true // No runner configured for this fixture.
			receipt := forwardHandoff(t, o, b.ID, "message_worker_thread", map[string]any{"thread_id": w.ID, "message": "Check build", "adopt": true, "mode": mode})
			if receipt["action"] != "queued" || receipt["start_error"] == nil {
				t.Fatal(receipt)
			}
			items, err := store.ListQueuedTurns(w.ID)
			if err != nil || len(items) != 1 || items[0].ID != receipt["queue_id"] {
				t.Fatalf("queue %+v, receipt %+v, error %v", items, receipt, err)
			}
			o.launchDetached = false
			if _, err := o.RunNextQueuedItem(t.Context(), w.ID); err != nil {
				t.Fatal(err)
			}
			run := receive(t, driver.runs)
			if run.request.ThreadID != w.ID || !strings.Contains(run.request.Prompt, "Check build") {
				t.Fatal(run.request)
			}
			run.finish <- "Done"
			report := receive(t, driver.runs)
			if report.request.ThreadID != b.ID {
				t.Fatal(report.request)
			}
			report.finish <- "Received"
			waitIdle(t, o, b.ID)
		})
	}
}
