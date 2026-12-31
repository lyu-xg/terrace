package orchestrator

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestWebSteerQueuedByApprovalRemainsLocal(t *testing.T) {
	for _, status := range []string{"pending", "answering"} {
		t.Run(status, func(t *testing.T) {
			o, store, driver, desk, _, _ := peerFixture(t)
			bindTestChannel(t, o, desk, "steer")
			channelSend(t, o, desk, "original")
			channelTurn := receive(t, driver.runs)
			reply, err := peerTool(o, desk, "request_approval", map[string]any{"category": "git_push", "action": "Push test branch", "target": "fixture", "risk": "low"})
			if err != nil || reply.(map[string]any)["status"] != "pending" {
				t.Fatalf("approval: %v, %v", reply, err)
			}
			quietChannel(t, o, desk)
			decide := func() driverRun {
				t.Helper()
				channelTurn.finish <- "Waiting for approval"
				waitIdle(t, o, desk.ID)
				thread, err := store.GetThread(desk.ID)
				if err != nil || thread.PendingRequest == nil {
					t.Fatalf("pending request: %v %v", thread, err)
				}
				actor := model.ApprovalActor{Name: "Fixture", Subject: "fixture", AcknowledgeStale: status == "pending"}
				_, err = o.DecideApproval(t.Context(), desk.ID, thread.PendingRequest.ID, "approved", false, actor)
				if err != nil {
					t.Fatal(err)
				}
				return receive(t, driver.runs)
			}
			var decision driverRun
			if status == "answering" {
				decision = decide()
			}
			thread, err := store.GetThread(desk.ID)
			if err != nil || thread.PendingRequest == nil || thread.PendingRequest.Status != status {
				t.Fatalf("request before steer: %v %v", thread, err)
			}
			channelCause := steerTestCause(t, o, desk.ID)
			res, err := o.SubmitUserMessage(t.Context(), desk.ID, "Independent Web work", "Web", nil, "", "", "steer")
			if err != nil || res["action"] != "queued" {
				t.Fatalf("Web steer: %v %v", res, err)
			}
			items, err := store.ListQueuedTurns(desk.ID)
			if err != nil || len(items) != 1 || items[0].ChannelOrigin != nil {
				t.Fatalf("Web queue inherited a channel return address: %+v %v", items, err)
			}
			root := items[0].Cause
			if root == nil || root.RootID == "" || root.RootID == channelCause.RootID || root.Depth != 0 || len(root.Ancestry) != 1 || root.Ancestry[0] != desk.ID {
				t.Fatalf("Web queue did not retain its own root: %+v", root)
			}
			if status == "pending" {
				decision = decide()
			}
			quietChannel(t, o, desk)
			decision.finish <- "Approval handled"
			web := receive(t, driver.runs)
			if !strings.Contains(web.request.Prompt, "Independent Web work") {
				t.Fatal(web.request.Prompt)
			}
			if cause := steerTestCause(t, o, desk.ID); !cause.SameCause(root) {
				t.Fatalf("executing fallback cause: %+v", cause)
			}
			web.finish <- "Web-only result"
			waitIdle(t, o, desk.ID)
			outItems(t, store, 0)
		})
	}
}

// Done is observed when submitSteer releases the scheduler lock and waits.
type observedSteerWait struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *observedSteerWait) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestWebSteerUsesActiveTurnAfterWait(t *testing.T) {
	for _, mode := range []string{"steer", "auto"} {
		for _, replacement := range []bool{false, true} {
			name := "idle"
			if replacement {
				name = "replacement"
			}
			t.Run(mode+"/"+name, func(t *testing.T) {
				o, store, driver, desk, _, _ := peerFixture(t)
				bindTestChannel(t, o, desk, "steer")
				channelSend(t, o, desk, "first")
				old := receive(t, driver.runs)
				quietChannel(t, o, desk)
				oldCause := steerTestCause(t, o, desk.ID)
				// Hold the lifecycle barrier while completing the first real turn.
				barrier := make(chan struct{})
				o.mu.Lock()
				state := o.threads[desk.ID]
				state.settling = barrier
				o.mu.Unlock()
				var once sync.Once
				unblock := func() { once.Do(func() { close(barrier) }) }
				defer unblock()
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				probe := &observedSteerWait{Context: ctx, waiting: make(chan struct{})}
				type submitted struct {
					result map[string]any
					err    error
				}
				sent := make(chan submitted, 1)
				go func() {
					result, err := o.SubmitUserMessage(probe, desk.ID, "Web correction", "Web", nil, "", "", mode)
					sent <- submitted{result, err}
				}()
				receive(t, probe.waiting)
				old.finish <- "Finished first turn"
				waitIdle(t, o, desk.ID)
				o.mu.Lock()
				state.settling = nil
				o.mu.Unlock()
				var replacementCause *model.RoutingCause
				if replacement {
					channelSend(t, o, desk, "second")
					receive(t, driver.runs)
					replacementCause = steerTestCause(t, o, desk.ID)
				}
				unblock()
				got := receive(t, sent)
				wantAction := "started"
				if replacement {
					wantAction = "steered"
				}
				if got.err != nil || got.result["action"] != wantAction {
					t.Fatalf("after wait: %v %v", got.result, got.err)
				}
				web := receive(t, driver.runs)
				if !strings.Contains(web.request.Prompt, "Web correction") {
					t.Fatal(web.request.Prompt)
				}
				current := steerTestCause(t, o, desk.ID)
				if current.RootID == oldCause.RootID || (replacement && !current.SameCause(replacementCause)) {
					t.Fatalf("stale cause after wait: %+v", current)
				}
				if replacement {
					sendFromCoordinator(t, o, desk, map[string]any{"text": "Correction handled", "inherit_reply": true})
				}
				web.finish <- "Internal notes"
				waitIdle(t, o, desk.ID)
				if replacement {
					item := outItems(t, store, 1)[0]
					if item.Target.ReplyToID != "second" || item.Content != "Correction handled" {
						t.Fatalf("unexpected channel return: %+v", item)
					}
					ackItem(t, store, item)
				}
				outItems(t, store, 0)
			})
		}
	}
}

func steerTestCause(t *testing.T, o *Orchestrator, id string) *model.RoutingCause {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	cause := o.activeCauseLocked(id)
	if cause == nil || cause.RootID == "" {
		t.Fatal("expected active routing cause")
	}
	return cause
}
