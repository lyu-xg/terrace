package db

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestMigrateCoordinatorOwnersFrom24(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	d, err := Open(path, "")
	check(t, err)
	p, first := createProject(t, d)
	p2, second := createProject(t, d)
	orphan, missing := createProject(t, d)
	_, err = d.CreateThread(model.Thread{ProjectID: orphan.ID, Role: "worker"})
	check(t, err)
	peer, err := d.CreateThread(model.Thread{Role: "coordinator", ProjectID: p.ID})
	check(t, err)
	claimed, err := d.CreateMessage(model.Message{ThreadID: peer.ID, Role: "worker_report"}, nil)
	check(t, err)
	// Rewind the fixture's schema along with its migration ledger.
	removeCoordinatorHandleMigration(t, d)
	_, err = d.conn.Exec(`DROP TABLE channel_discoveries;
	DROP VIEW channel_threads;
	DROP TABLE channel_attachments;
	DROP TABLE channel_targets;
	DROP TABLE channel_outbox;
	DROP TABLE channel_events;
	DROP TABLE channel_keys;
	DROP TABLE channel_bindings;
	ALTER TABLE messages DROP COLUMN channel_origin_json;
	ALTER TABLE messages DROP COLUMN channel_report_ids;
	ALTER TABLE messages DROP COLUMN channel_interrupted;
	ALTER TABLE queued_turns DROP COLUMN channel_origin_json;
	DROP INDEX idx_messages_assistant_usage;
	DROP INDEX idx_messages_assistant_scoped_usage;
	DROP INDEX idx_threads_usage;
	DROP INDEX idx_threads_default_coordinator;
	DROP INDEX idx_coordinator_updates_target;
	ALTER TABLE pending_coordinator_updates DROP COLUMN target_thread_id;
	ALTER TABLE threads DROP COLUMN is_default;
	DROP TABLE peer_exchanges;
	ALTER TABLE messages DROP COLUMN peer_origin;
	ALTER TABLE messages DROP COLUMN peer_json;
	DELETE FROM schema_migrations WHERE version>24;`)
	check(t, err)
	// The old thread-settings endpoint could also resolve the primary thread.
	_, err = d.conn.Exec("UPDATE threads SET status='resolved' WHERE id=?", first.ID)
	check(t, err)
	_, err = d.conn.Exec("DELETE FROM threads WHERE id=?", missing.ID)
	check(t, err)
	_, err = d.conn.Exec(`INSERT INTO pending_coordinator_updates(id,project_id,worker_thread_id,payload_json,created_at)
	VALUES ('claimed',?,'fixture',json_object('DeliveryMessageID',?),''),('open',?,'fixture','{}','')`, p.ID, claimed.ID, p.ID)
	check(t, err)
	check(t, d.Close())
	for range 2 {
		upgraded, err := Open(path, "")
		check(t, err)
		for _, project := range []struct{ id, want string }{{p.ID, first.ID}, {p2.ID, second.ID}} {
			cs, err := upgraded.ListCoordinatorThreads(project.id)
			check(t, err)
			equal(t, cs[0].ID, project.want)
			equal(t, cs[0].Status, "idle")
			count := 0
			for _, c := range cs {
				if c.IsDefault {
					count++
				}
			}
			equal(t, count, 1)
		}
		rows, err := upgraded.ListCoordinatorUpdates(peer.ID)
		check(t, err)
		equal(t, len(rows), 1)
		equal(t, rows[0].ID, "claimed")
		equal(t, rows[0].DeliveryMessageID, claimed.ID)
		rows, err = upgraded.ListCoordinatorUpdates(first.ID)
		check(t, err)
		equal(t, len(rows), 1)
		equal(t, rows[0].ID, "open")
		repaired, err := upgraded.ListCoordinatorThreads(orphan.ID)
		check(t, err)
		equal(t, len(repaired), 1)
		equal(t, repaired[0].IsDefault, true)
		equal(t, repaired[0].Workdir, orphan.WorkspacePath)
		check(t, upgraded.Close())
	}
	raw, err := sql.Open("sqlite", path)
	check(t, err)
	_, err = raw.Exec("INSERT INTO schema_migrations(version,applied_at) VALUES(1000,'future')")
	check(t, err)
	check(t, raw.Close())
	if d, err := Open(path, ""); err == nil || !strings.Contains(err.Error(), "newer than supported") {
		if d != nil {
			d.Close()
		}
		t.Fatalf("future schema open error = %v", err)
	}
}

func TestAssignWorkerTransfersOnlyUnclaimedUpdates(t *testing.T) {
	d := openTestDB(t)
	project, a := createProject(t, d)
	b, err := d.CreateThread(model.Thread{Role: "coordinator", ProjectID: project.ID})
	check(t, err)
	w, err := d.CreateThread(model.Thread{ParentThreadID: &a.ID, ProjectID: project.ID})
	check(t, err)
	for _, id := range []string{"claimed", "open"} {
		check(t, insertCoordinatorUpdate(d.conn, model.PendingCoordinatorUpdate{ID: id, ProjectID: project.ID, WorkerThreadID: w.ID, PayloadJSON: "{}"}))
	}
	claim := model.Message{ThreadID: a.ID, Role: "worker_report", CoordinatorUpdateIDs: []string{"claimed"}}
	_, err = d.CreateMessage(claim, nil)
	check(t, err)
	assignment := model.QueuedTurn{AssignmentCoordinatorID: b.ID, ProjectID: project.ID, ThreadID: w.ID, SenderRole: "coordinator", Adopt: true, AttachmentIDs: []string{"missing"}}
	_, err = d.EnqueueQueuedTurn(assignment)
	if !errors.Is(err, ErrAttachmentUnavailable) {
		t.Fatal(err)
	}
	worker, err := d.GetThread(w.ID)
	check(t, err)
	equal(t, *worker.ParentThreadID, a.ID)
	assignment.AttachmentIDs = nil
	_, err = d.EnqueueQueuedTurn(assignment)
	check(t, err)
	claim.ThreadID = b.ID
	if _, err := d.CreateMessage(claim, nil); err == nil {
		t.Fatal("claimed report moved to new owner")
	}
	claim.CoordinatorUpdateIDs = []string{"open"}
	claim.ThreadID = a.ID
	if _, err := d.CreateMessage(claim, nil); err == nil {
		t.Fatal("previous owner claimed transferred report")
	}
	for _, pair := range []struct{ thread, id, foreign string }{{b.ID, "open", "claimed"}, {a.ID, "claimed", "open"}} {
		message, err := d.CreateMessage(model.Message{Role: "assistant", ThreadID: pair.thread}, nil)
		check(t, err)
		check(t, d.UpdateMessage(message.ID, model.MessagePatch{CoordinatorUpdateAcks: []string{pair.foreign}}))
	}
	for _, pair := range []struct{ thread, id string }{{b.ID, "open"}, {a.ID, "claimed"}} {
		rows, err := d.ListCoordinatorUpdates(pair.thread)
		check(t, err)
		equal(t, len(rows), 1)
		equal(t, rows[0].ID, pair.id)
	}
}

// The public send tool addresses the remote default. Store-level delivery
// fixtures also exercise a peer at the receiving end of an open exchange.
func TestPeerLifecycleRetainsExchangeUntilFinalReceipt(t *testing.T) {
	for _, peerSends := range []bool{true, false} {
		name := "receiver"
		if peerSends {
			name = "sender"
		}
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			project, _ := createProject(t, d)
			_, remote := createProject(t, d)
			peer, err := d.CreateThread(model.Thread{Role: "coordinator", ProjectID: project.ID})
			check(t, err)
			sender, receiver := peer, remote
			if !peerSends {
				sender, receiver = remote, peer
			}
			_, err = d.SendPeerMessage(*sender, model.PeerSend{To: receiver.ID, TargetID: receiver.ID, Body: "Question", Cause: model.NewRoutingCause()})
			check(t, err)
			blocked := func() {
				t.Helper()
				_, err := d.UpdateThread(peer.ID, model.ThreadPatch{Status: pointer("resolved")})
				if !errors.Is(err, model.ErrCoordinatorInUse) {
					t.Fatalf("resolve = %v", err)
				}
				if _, err := d.DeleteThread(peer.ID); !errors.Is(err, model.ErrCoordinatorInUse) {
					t.Fatalf("delete = %v", err)
				}
			}
			blocked()
			rows, err := d.PeerDeliveries(receiver.ID)
			check(t, err)
			equal(t, len(rows), 1)
			check(t, d.StartPeerDelivery(rows[0]))
			receipt, err := d.FailPeerDelivery(rows[0], "Receiver stopped")
			check(t, err)
			equal(t, receipt.ThreadID, sender.ID)
			equal(t, receipt.Role, "peer_reply")
			blocked()
			rows, err = d.PeerDeliveries(sender.ID)
			check(t, err)
			equal(t, len(rows), 1)
			_, err = d.FailPeerDelivery(rows[0], "Synthesis stopped")
			check(t, err)
			_, err = d.UpdateThread(peer.ID, model.ThreadPatch{Status: pointer("resolved")})
			check(t, err)
			deleted, err := d.DeleteThread(peer.ID)
			check(t, err)
			equal(t, deleted, true)
		})
	}
}
