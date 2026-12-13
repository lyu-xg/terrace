package db

import (
	"encoding/json"
	"errors"
	"github.com/lyu-xg/terrace/internal/model"
	"path/filepath"
	"sync"
	"testing"
)

func removeCoordinatorMessagingMigration(t *testing.T, d *Database) {
	t.Helper()
	removeAutoBindMigration(t, d)
	_, err := d.conn.Exec(`DROP INDEX idx_peer_user_cause; DROP TABLE deferred_worker_reports; DROP TABLE peer_sender_budgets; DROP TABLE peer_root_budgets;
		ALTER TABLE messages DROP COLUMN cause_json;
		ALTER TABLE queued_turns DROP COLUMN cause_json; ALTER TABLE queued_turns DROP COLUMN dependency_id;
		ALTER TABLE thread_requests DROP COLUMN cause_json;
		ALTER TABLE thread_requests DROP COLUMN channel_origin_json;
		ALTER TABLE peer_exchanges DROP COLUMN cause_json;
		ALTER TABLE peer_exchanges DROP COLUMN notify;
		ALTER TABLE peer_exchanges DROP COLUMN generation;
		ALTER TABLE peer_exchanges DROP COLUMN hop;
		ALTER TABLE peer_exchanges DROP COLUMN leg_state;
		DELETE FROM schema_migrations WHERE version=34`)
	check(t, err)
}

func TestPeerBudgetsSurviveCompletionDeletionAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "root.db")
	d, err := Open(path, "")
	check(t, err)
	p, target := createProject(t, d)
	cause := model.NewRoutingCause()
	var senders []*model.Thread
	for range 6 {
		c, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "coordinator", Title: "Sender"})
		check(t, err)
		senders = append(senders, c)
	}
	send := func(sender *model.Thread, c *model.RoutingCause) (model.Message, error) {
		rows, err := d.SendPeerMessage(*sender, model.PeerSend{To: p.ID + "/" + target.Handle, TargetID: target.ID, Notify: true, Body: "note", Cause: c})
		if err != nil {
			return model.Message{}, err
		}
		return rows[0], nil
	}
	expect := func(err error, code string) {
		t.Helper()
		var e *model.AddressError
		if !errors.As(err, &e) || e.Code != code {
			t.Fatalf("want %s: %v", code, err)
		}
	}
	_, err = send(senders[0], nil)
	expect(err, "routing_frozen")
	_, err = send(senders[0], cause.AtSender(target.ID))
	expect(err, "cycle")
	_, err = send(senders[0], &model.RoutingCause{RootID: cause.RootID, Depth: 4})
	expect(err, "depth_limit")
	for i := range 15 {
		c := senders[i/4]
		sent, err := send(c, cause)
		check(t, err)
		n, err := d.PendingPeerCount(c.ID, "")
		check(t, err)
		equal(t, n, 0)
		notice, err := d.FailPeerDelivery(model.PeerDelivery{ID: sent.ID, Sender: c.ID, Receiver: target.ID, RequestID: sent.Peer.MessageID, Notify: true}, "stopped")
		check(t, err)
		equal(t, notice.Peer.State, "failed")
	}
	_, err = send(senders[0], cause)
	expect(err, "send_limit")
	_, err = d.DeleteThread(senders[0].ID)
	check(t, err)
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	t.Cleanup(func() { d.Close() })
	var wg sync.WaitGroup
	out := make(chan error, 2)
	other, err := Open(path, "")
	check(t, err)
	defer other.Close()
	for index, conn := range []*Database{d, other} {
		sender := senders[4+index]
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := conn.SendPeerMessage(*sender, model.PeerSend{To: target.ID, TargetID: target.ID, Notify: true, Body: "racing", Cause: cause})
			out <- e
		}()
	}
	wg.Wait()
	close(out)
	accepted := 0
	for e := range out {
		if e == nil {
			accepted++
		} else {
			expect(e, "send_limit")
		}
	}
	equal(t, accepted, 1)
	rows, err := d.PeerDeliveries(target.ID)
	check(t, err)
	equal(t, len(rows), 1)
	_, err = d.FailPeerDelivery(rows[0], "closed")
	check(t, err)
	_, err = send(senders[3], cause)
	expect(err, "send_limit")
	_, err = send(senders[3], model.NewRoutingCause())
	check(t, err)
}

func TestDeferredAndQueuedCausesRecoverOnBoot(t *testing.T) {
	for _, deliverSteer := range []bool{false, true} {
		t.Run(map[bool]string{false: "unclaimed", true: "claimed"}[deliverSteer], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "deferred.db")
			d, err := Open(path, "")
			check(t, err)
			p, c := createProject(t, d)
			w, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID})
			check(t, err)
			cause := &model.RoutingCause{RootID: "root", Ancestry: []string{"A", "B"}, Depth: 1}
			origin := &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: "binding", CausalID: "chat"}}
			report, _ := json.Marshal(model.WorkerUpdatePayload{Cause: cause, Origin: origin, Body: "result", WorkerTitle: w.Title})
			msg, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: "streaming", Cause: cause}, nil)
			check(t, err)
			q, err := d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: w.ID, ProjectID: p.ID, Cause: cause, ChannelOrigin: origin, SenderRole: "coordinator", Content: "followup", Mode: "steer"})
			check(t, err)
			check(t, d.UpdateMessage(msg.ID, model.MessagePatch{Status: pointer("done"), DeferredQueueID: q.ID, DeferredNotify: true, CoordinatorUpdate: &model.PendingCoordinatorUpdate{ProjectID: p.ID, WorkerThreadID: w.ID, PayloadJSON: string(report)}}))
			if deliverSteer {
				_, err = d.CreateMessage(model.Message{ThreadID: w.ID, Role: "coordinator"}, []string{q.ID})
				check(t, err)
			}
			check(t, d.Close())
			d, err = Open(path, "")
			check(t, err)
			defer d.Close()
			check(t, d.ResetRunningThreadsOnBoot())
			check(t, d.ResetRunningThreadsOnBoot())
			updates, err := d.ListCoordinatorUpdates(c.ID)
			check(t, err)
			if deliverSteer {
				equal(t, len(updates), 0)
				return
			}
			equal(t, len(updates), 1)
			var payload model.WorkerUpdatePayload
			check(t, json.Unmarshal([]byte(updates[0].PayloadJSON), &payload))
			equal(t, payload.Cause.SameCause(cause), true)
			equal(t, payload.Origin.SameRequest(origin), true)
			queued, err := d.GetQueuedTurn(w.ID, q.ID)
			check(t, err)
			equal(t, queued.Cause.SameCause(cause), true)
		})
	}
}

func TestUpgradeLivePeerFrom33(t *testing.T) {
	d := openTestDB(t)
	p, s := createProject(t, d)
	r, err := d.CreateThread(model.Thread{Role: "coordinator", ProjectID: p.ID})
	check(t, err)
	removeCoordinatorMessagingMigration(t, d)
	for _, m := range []struct{ id, thread, role, peer string }{{"sent", s.ID, "peer_sent", r.ID}, {"recv", r.ID, "peer_request", s.ID}} {
		ref, _ := json.Marshal(model.PeerRef{ProjectID: p.ID, ThreadID: m.peer})
		_, err := d.conn.Exec("INSERT INTO messages(id,thread_id,role,author_label,content,created_at,peer_json) VALUES(?,?,?,'test','old question',?,?)", m.id, m.thread, m.role, now(), string(ref))
		check(t, err)
	}
	_, err = d.conn.Exec("INSERT INTO peer_exchanges(id,sender,receiver,request_id,origin,parent_id) VALUES('sent',?,?,'recv','legacy-user','')", s.ID, r.ID)
	check(t, err)
	check(t, d.migrate())
	check(t, d.migrate())
	rows, err := d.PeerDeliveries(r.ID)
	check(t, err)
	equal(t, len(rows), 1)
	equal(t, rows[0].Notify, false)
	equal(t, rows[0].Origin, "legacy-user")
	if rows[0].TurnCause() != nil {
		t.Fatal("unprovable pre-upgrade cause was minted")
	}
	check(t, d.StartPeerDelivery(rows[0]))
	receipt, err := d.FailPeerDelivery(rows[0], "interrupted")
	check(t, err)
	equal(t, receipt.ThreadID, s.ID)
	rows, err = d.PeerDeliveries(s.ID)
	check(t, err)
	equal(t, len(rows), 1)
	equal(t, rows[0].ReplyID, receipt.ID)
}

func TestPendingRequestRestoresOriginalContextAfterReopen(t *testing.T) {
	for _, approval := range []bool{false, true} {
		t.Run(map[bool]string{true: "approval", false: "question"}[approval], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "requests.db")
			d, err := Open(path, "")
			check(t, err)
			p, c := createProject(t, d)
			w, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID})
			check(t, err)
			if approval {
				w = c
			}
			cause := &model.RoutingCause{RootID: "original", Ancestry: []string{"A", "B"}, Depth: 1}
			origin := &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: "bound", CausalID: "chat-original"}}
			source, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Cause: cause, ChannelOrigin: origin}, nil)
			check(t, err)
			if approval {
				_, _, err = d.RequestApproval(model.Approval{ThreadID: w.ID, ProjectID: p.ID, SourceMessageID: source.ID, ApprovalIntent: model.ApprovalIntent{Category: "git_push", Action: "Push", Target: "origin fixture", Scope: "once", Risk: "high"}}, model.PendingCoordinatorUpdate{}, nil, true)
			} else {
				_, err = d.UpsertThreadRequest(model.ThreadRequest{ThreadID: w.ID, ProjectID: p.ID, Kind: "clarification", Owner: "user", Question: "Proceed?", SourceMessageID: source.ID}, model.PendingCoordinatorUpdate{})
			}
			check(t, err)
			check(t, d.Close())
			d, err = Open(path, "")
			check(t, err)
			defer d.Close()
			w, err = d.GetThread(w.ID)
			check(t, err)
			req := w.PendingRequest
			if req == nil || !req.Cause.SameCause(cause) || !req.ChannelOrigin.SameRequest(origin) {
				t.Fatal(req)
			}
			if approval {
				_, _, _, err = d.DecideApproval(w.ID, req.ID, "approved", false, model.ApprovalActor{Name: "User", Subject: "fixture"})
			} else {
				_, err = d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: w.ID, ProjectID: p.ID, SenderRole: "user", Content: "yes", RequestID: req.ID, Cause: model.NewRoutingCause()})
			}
			check(t, err)
			rows, err := d.ListQueuedTurns(w.ID)
			check(t, err)
			equal(t, len(rows), 1)
			equal(t, rows[0].Cause.SameCause(cause), true)
			equal(t, rows[0].ChannelOrigin.SameRequest(origin), true)
		})
	}
}

func TestUpgradeDoesNotRefillAnInheritedChannelSteer(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	removeCoordinatorMessagingMigration(t, d)
	origin := model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: "binding", CausalID: "pre-upgrade-root"}}
	// v33 could have already consumed the sender's full allowance under this
	// delivery address. Only a genuine, unconsumed ingress has source metadata.
	for _, row := range []struct {
		id, mode string
		chat     bool
	}{{"inherited-steer", "steer", false}, {"promoted", "queue", false}, {"new-channel", "queue", true}} {
		o := origin
		if row.chat {
			o.Source = &model.ChannelSource{MessageIDs: []string{"fresh"}}
			o.Delivery.CausalID = "fresh-root"
		}
		_, err := d.conn.Exec("INSERT INTO queued_turns(id,thread_id,project_id,sender_role,content,mode,created_at,channel_origin_json) VALUES(?,?,?,'user','text',?,?,?)", row.id, c.ID, p.ID, row.mode, now(), encodeOrigin(&o))
		check(t, err)
	}
	check(t, d.migrate())
	for _, id := range []string{"inherited-steer", "promoted", "new-channel"} {
		q, err := d.GetQueuedTurn(c.ID, id)
		check(t, err)
		if (id == "new-channel") != (q.Cause != nil) {
			t.Fatalf("%s: %+v", id, q)
		}
	}
}

func TestStoppedDeferredReportIsNotRecovered(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	worker, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID})
	check(t, err)
	msg, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant"}, nil)
	check(t, err)
	check(t, d.UpdateMessage(msg.ID, model.MessagePatch{DeferredQueueID: "outstanding-steer", DeferredNotify: true, CoordinatorUpdate: &model.PendingCoordinatorUpdate{ProjectID: p.ID, WorkerThreadID: worker.ID, PayloadJSON: "{}"}}))
	check(t, d.SettleDeferredWorkerReport(msg.ID, false))
	check(t, d.ResetRunningThreadsOnBoot())
	rows, err := d.ListCoordinatorUpdates(c.ID)
	check(t, err)
	equal(t, len(rows), 0)
}
