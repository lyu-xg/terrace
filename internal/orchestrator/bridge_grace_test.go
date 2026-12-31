package orchestrator

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func TestBridgeDisconnectedTurnOutlivesLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &Orchestrator{}
		turn := &activeTurn{ctx: context.Background(), done: make(chan struct{}), detached: &detachedTurn{}}
		defer close(turn.done)
		bt := &bridgeTurn{id: "accepted", turn: turn}
		o.mu.Lock()
		o.trackBridgeLocked(bt)
		initial := time.Until(bt.deadline)
		bt.setDeadlineLocked(bridge.Lease)
		o.mu.Unlock()
		if initial != bridge.TurnGrace {
			t.Fatalf("restored turn started with %v grace", initial)
		}
		// Force the timer to observe a short deadline, then renew before
		// disconnect. The old timer firing must not kill the renewed turn.
		synctest.Wait()
		o.mu.Lock()
		bt.renewLocked()
		o.mu.Unlock()
		time.Sleep(2 * bridge.Lease)
		o.mu.Lock()
		defer o.mu.Unlock()
		if bt.ending || time.Until(bt.deadline) != bridge.TurnGrace-2*bridge.Lease {
			t.Fatal("accepted turn expired with the connection lease")
		}
	})
}

func TestBridgeTurnGraceAndActivity(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	c, welcome := f.connect("test", 0)
	if welcome["lease_ttl_ms"] != float64(bridge.Lease.Milliseconds()) || welcome["heartbeat_ms"] != float64(bridge.Heartbeat.Milliseconds()) {
		t.Fatal("changed wire v1 connection lease")
	}
	offer, done := f.offer(c)
	id := offer["turn_id"].(string)
	o := f.o
	session := o.bridges.Session(f.id)
	checkDeadline := func(kind string, ttl time.Duration) {
		t.Helper()
		o.mu.Lock()
		defer o.mu.Unlock()
		bt := o.bridgeTurns[id]
		if bt == nil {
			t.Fatalf("%s lost turn", kind)
		}
		if left := time.Until(bt.deadline); left <= ttl-5*time.Second || left > ttl {
			t.Fatalf("%s left %v, want %v", kind, left, ttl)
		}
		// Model a 110s outage before the next frame. Each event must
		// independently extend the deadline back to a full grace period.
		if ttl == bridge.TurnGrace {
			bt.setDeadlineLocked(ttl - 110*time.Second)
		}
	}
	checkDeadline("turn.offer", offerTTL)
	f.check(o.BridgeFrame(session, bridge.Frame{Type: "bridge.pong"}))
	checkDeadline("unaccepted pong", offerTTL)
	for _, frame := range []bridge.Frame{
		{Type: "turn.accept"},
		{Type: "bridge.pong"},
		{Type: "turn.preparing"},
		{Type: "turn.started"},
		{Type: "turn.events", Records: []runner.Record{{Seq: 1, Event: &model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "result"}}}}},
		{Type: "mcp.call", Token: offer["mcp_token"].(string), CallID: "c1", Tool: "update_plan", SpoolSeq: 1, Args: []byte(`{"steps":[{"id":"a","title":"Check","status":"done"}]}`)},
	} {
		frame.TurnID = id
		f.check(o.BridgeFrame(session, frame))
		checkDeadline(frame.Type, bridge.TurnGrace)
	}
	f.read(c, "turn.ack")
	f.read(c, "mcp.result")
	f.check(c.CloseNow())
	o.BridgeDisconnected(session)
	select {
	case <-done:
		t.Fatal("turn ended on disconnect")
	default:
	}
	c, _ = f.connect("test", 0, wire{"turn_id": id, "last_seq": 1, "lease_held": true})
	checkDeadline("bridge.inventory", bridge.TurnGrace)
	f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{{"seq": 2, "event": wire{"type": "done"}}}})
	f.read(c, "turn.ack")
	f.send(c, wire{"type": "turn.finished", "turn_id": id})
	f.wait(done)
	msgs, err := f.d.ListMessages(f.w.ID, 10)
	f.check(err)
	if len(msgs) != 2 || msgs[1].Status != "done" || msgs[1].Content != "result" {
		t.Fatal("reconnected runner failed to complete its original turn")
	}
}

func parkBridgeTurn(t *testing.T, stop bool) (*bridgeFixture, model.DetachedTurn) {
	t.Helper()
	f := newBridgeFixture(t, "runner")
	c, _ := f.connect("test", 0)
	offer, done := f.offer(c)
	f.accept(c, offer)
	id := offer["turn_id"].(string)
	f.check(c.CloseNow())
	o := f.o
	if stop {
		stopped, err := o.CancelThread(f.ctx, f.w.ID)
		f.check(err)
		if !stopped {
			t.Fatal("failed to stop turn before shutdown")
		}
	}
	o.mu.Lock()
	o.endBridgeLocked(o.bridgeTurns[id], errDetachedShutdown)
	o.mu.Unlock()
	f.wait(done)
	records, err := f.d.ListDetachedTurns()
	f.check(err)
	if len(records) != 1 {
		t.Fatalf("parked turns = %d", len(records))
	}
	return f, records[0]
}

func TestBridgeCanceledTurnDeadline(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stopped       bool
		offline, want time.Duration
	}{
		{"during grace", false, time.Minute, bridge.Lease},
		{"near expiry", false, bridge.TurnGrace - 10*time.Second, 10 * time.Second},
		{"stopped before restart", true, 0, bridge.Lease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, record := parkBridgeTurn(t, tc.stopped)
			// Drain the disconnect hook before the synctest bubble borrows
			// the same database connection pool.
			f.o.bridges.Close()
			manager, err := runner.New(t.TempDir(), "", "test", bridge.Lease)
			f.check(err)
			// Start a fresh tracker on the fake clock with an accepted turn
			// and no connected runner to acknowledge the stop.
			synctest.Test(t, func(t *testing.T) {
				o := New(Options{Store: f.d, TurnRunner: manager})
				defer o.cancelShutdown()
				o.SetBridgeServer(f.o.bridges)
				o.mu.Lock()
				err := o.reattachTurnLocked(record)
				bt := o.bridgeTurns[record.MessageID]
				o.mu.Unlock()
				if err != nil || bt == nil || bt.session != nil {
					t.Fatalf("restore offline turn: %v", err)
				}
				time.Sleep(tc.offline)
				if !tc.stopped {
					if stopped, err := o.CancelThread(t.Context(), f.w.ID); err != nil || !stopped {
						t.Fatalf("cancel offline turn: stopped=%v err=%v", stopped, err)
					}
				}
				synctest.Wait()
				o.mu.Lock()
				bt.renewLocked() // Late activity must not undo the stop.
				left := time.Until(bt.deadline)
				o.mu.Unlock()
				if left != tc.want {
					t.Fatalf("remaining after stop = %v, want %v", left, tc.want)
				}
				start := time.Now()
				<-bt.turn.done
				if elapsed := time.Since(start); elapsed != tc.want {
					t.Fatalf("settled after %v, want %v", elapsed, tc.want)
				}
			})
			msgs, err := f.d.ListMessages(f.w.ID, 10)
			f.check(err)
			if len(msgs) != 2 || msgs[1].Status != "error" || !strings.Contains(msgs[1].Content, errMissingExit.Error()) {
				t.Fatal("unacknowledged stop did not settle with a missing exit")
			}
		})
	}
}

func TestBridgeRestoredTurnGraceExpires(t *testing.T) {
	f, record := parkBridgeTurn(t, false)
	o := f.o
	var done <-chan struct{}
	manager, err := runner.New(t.TempDir(), "", "test", bridge.Lease)
	f.check(err)
	func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.runner = manager
		f.check(o.reattachTurnLocked(record))
		bt := o.bridgeTurns[record.MessageID]
		if bt == nil || bt.session != nil || time.Until(bt.deadline) < bridge.TurnGrace-time.Second {
			t.Fatal("restored turn lacks reconnect grace")
		}
		done = bt.turn.done
		// Multiple earlier deadlines under the lock must coalesce, even
		// when the tracker has not consumed the first wake yet.
		bt.setDeadlineLocked(time.Second)
		bt.setDeadlineLocked(100 * time.Millisecond)
		bt.setDeadlineLocked(10 * time.Millisecond)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("grace timer did not expire")
	}
	msgs, err := f.d.ListMessages(f.w.ID, 10)
	f.check(err)
	if len(msgs) != 2 || msgs[1].Status != "error" || !strings.Contains(msgs[1].Content, errMissingExit.Error()) {
		t.Fatal("grace expiry did not report a missing supervisor exit")
	}
}
