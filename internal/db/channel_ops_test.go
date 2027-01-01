package db

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeOutboundModeMigration(t *testing.T, d *Database) {
	t.Helper()
	_, err := d.conn.Exec(`DROP TABLE channel_delivery_state; DROP TABLE channel_ops_alerts;
 ALTER TABLE channel_bindings DROP COLUMN outbound_mode;
 DELETE FROM schema_migrations WHERE version>=57`)
	check(t, err)
}

func TestOutboundModeUpgradeFrom56(t *testing.T) {
	d, b, _ := channelFixture(t)
	removeOutboundModeMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, 56)
	check(t, d.migrate())
	check(t, d.migrate())
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindPolicyVersion)
	got, err := d.GetChannelBinding(b.ProjectID, b.ID)
	check(t, err)
	equal(t, got.OutboundMode, "")
	for _, mode := range []string{"explicit", "legacy", ""} {
		check(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: &mode}))
		check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, new("steer"), nil, false))
		got, err = d.GetChannelBinding(b.ProjectID, b.ID)
		check(t, err)
		equal(t, got.OutboundMode, mode)
	}
	if _, err := d.conn.Exec("UPDATE channel_bindings SET outbound_mode='invalid'"); err == nil {
		t.Fatal("missing mode constraint")
	}
	equal(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("invalid")}), model.ErrChannelInput)
}

func TestExplicitDecisionAtomicRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path, "")
	check(t, err)
	p, c := createProject(t, d)
	b, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, ConversationKind: "direct", ConversationID: "room", AdapterID: "mock", OutboundMode: "explicit"}, false)
	check(t, err)
	event := model.ChannelEvent{EventID: "event", MessageIDs: []string{"message"}, ReplyToID: "message", Conversation: model.ChannelConversation{ID: "room", Kind: "direct"}, Sender: model.ChannelSender{ID: "sender"}, Text: "question"}
	_, err = d.AcceptChannelEvent("mock", event, nil)
	check(t, err)
	q, err := d.PeekNextQueuedTurn(c.ID)
	check(t, err)
	claimCrashFixture(t, d, c.ID)
	finish := func(db *Database) error {
		return db.UpdateMessage("assistant", model.MessagePatch{Status: new("done"), ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: "private", Decision: &model.QueuedTurn{SenderRole: "channel_decision", Content: "decision", ChannelOrigin: q.ChannelOrigin, Cause: q.Cause}}})
	}
	_, err = d.conn.Exec(`CREATE TEMP TRIGGER reject BEFORE INSERT ON queued_turns BEGIN SELECT RAISE(ABORT,'rollback'); END`)
	check(t, err)
	if finish(d) == nil {
		t.Fatal("queue failure committed")
	}
	_, err = d.conn.Exec("DROP TRIGGER reject")
	check(t, err)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := finish(d); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	check(t, d.Close())
	next, err := Open(path, "")
	check(t, err)
	defer next.Close()
	check(t, next.ResetRunningThreadsOnBoot())
	check(t, finish(next))
	queue, err := next.ListQueuedTurns(c.ID)
	check(t, err)
	if len(queue) != 1 || !queue[0].ChannelOrigin.Nudged || !queue[0].ChannelOrigin.FromChat() || !queue[0].ChannelOrigin.SameRequest(q.ChannelOrigin) || !queue[0].Cause.SameCause(q.Cause) {
		t.Fatal(queue)
	}
	check(t, next.ConfigureChannelBinding(p.ID, b.ID, nil, nil, nil, true))
	check(t, finish(next))
	queue, err = next.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(queue), 0)
	var n int
	check(t, next.conn.QueryRow("SELECT (SELECT count(*) FROM channel_ops_alerts)+(SELECT count(*) FROM channel_outbox)").Scan(&n))
	equal(t, n, 0)
}

func TestExplicitNoReplyRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path, "")
	check(t, err)
	p, c := createProject(t, d)
	b, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "mock", ConversationID: "room", ConversationKind: "direct"}, false)
	check(t, err)
	_, err = d.AcceptChannelEvent(b.AdapterID, model.ChannelEvent{EventID: "event", MessageIDs: []string{"message"}, ReplyToID: "message", Conversation: model.ChannelConversation{ID: "room", Kind: "direct"}, Sender: model.ChannelSender{ID: "sender"}, Text: "question"}, nil)
	check(t, err)
	q, err := d.PeekNextQueuedTurn(c.ID)
	check(t, err)
	claimCrashFixture(t, d, c.ID)
	// The tool ran before cutover. The final write must remember its decision.
	check(t, d.PatchChannelBinding(p.ID, b.ID, model.ChannelBindingPatch{Outbound: new("explicit")}))
	origin := q.ChannelOrigin.Inherit()
	origin.Outbound = &model.ChannelOutbound{Mode: "silent", DeliveryStatus: "suppressed", SilentReason: "channel_no_reply"}
	check(t, d.UpdateMessage("assistant", model.MessagePatch{Status: new("done"), ChannelOrigin: origin, ChannelFinish: &model.ChannelFinish{}}))
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	check(t, d.ResetRunningThreadsOnBoot())
	m, err := d.GetThreadMessage(c.ID, "assistant")
	check(t, err)
	equal(t, m.ChannelOrigin.Outbound.SilentReason, "channel_no_reply")
	// A stale checkpoint can replay a finish for the same delivery without
	// the original message's silence metadata.
	replay, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "streaming", ChannelOrigin: q.ChannelOrigin.Inherit()}, nil)
	check(t, err)
	check(t, d.UpdateMessage(replay.ID, model.MessagePatch{Status: new("done"), ChannelFinish: &model.ChannelFinish{Decision: &model.QueuedTurn{SenderRole: "channel_decision", Content: "decision", ChannelOrigin: q.ChannelOrigin, Cause: q.Cause}}}))
	queue, err := d.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(queue), 0)
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_delivery_state WHERE binding_id=? AND delivery_id=? AND nudge_sent_at='' AND send_called_at=''", b.ID, q.ChannelOrigin.Delivery.CausalID).Scan(&n))
	equal(t, n, 1)
}

func TestExplicitCrashAlert(t *testing.T) {
	d, b, e := channelFixture(t)
	check(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("explicit")}))
	r, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	claimCrashFixture(t, d, r.ThreadID)
	check(t, d.ResetRunningThreadsOnBoot())
	check(t, d.ResetRunningThreadsOnBoot())
	alerts, err := d.ListChannelOpsAlerts(b.ProjectID, true)
	check(t, err)
	equal(t, len(alerts), 1)
	a := alerts[0]
	equal(t, a.Kind, "turn_failed")
	equal(t, a.ThreadID, r.ThreadID)
	equal(t, a.BindingID, b.ID)
	equal(t, a.AckedAt, "")
	ok, err := d.AckChannelOpsAlert("other", a.ID)
	check(t, err)
	equal(t, ok, false)
	for range 2 {
		ok, err = d.AckChannelOpsAlert(b.ProjectID, a.ID)
		check(t, err)
		equal(t, ok, true)
	}
	alerts, err = d.ListChannelOpsAlerts(b.ProjectID, true)
	check(t, err)
	equal(t, len(alerts), 0)
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_outbox").Scan(&n))
	equal(t, n, 0)
}

func automaticReply(t *testing.T, d *Database, b *model.ChannelBinding, e model.ChannelEvent) string {
	t.Helper()
	r, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	claimCrashFixture(t, d, r.ThreadID)
	check(t, d.UpdateMessage("assistant", model.MessagePatch{Status: new("done"), ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: "draft"}}))
	return r.ThreadID
}

func checkRetired(t *testing.T, d *Database, thread, message string) {
	t.Helper()
	m, err := d.GetThreadMessage(thread, message)
	check(t, err)
	meta := m.ChannelOrigin.Outbound
	equal(t, meta.Mode, "silent")
	equal(t, meta.DeliveryStatus, "")
	equal(t, meta.SilentReason, "explicit")
	equal(t, meta.OutboxID, "")
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_outbox WHERE message_id=?", message).Scan(&n))
	equal(t, n, 0)
}

func TestExplicitModeCutover(t *testing.T) {
	d, b, e := channelFixture(t)
	thread := automaticReply(t, d, b, e)
	pending := func() bool {
		t.Helper()
		rows, err := d.StaleTopics(t.Context(), b.ProjectID, time.Now())
		check(t, err)
		equal(t, len(rows), 1)
		equal(t, rows[0].ThreadID, thread)
		return rows[0].PendingOutbox
	}
	equal(t, pending(), true)
	explicit := model.ChannelBindingPatch{Outbound: new("explicit")}
	_, err := d.conn.Exec(`CREATE TEMP TRIGGER reject BEFORE UPDATE ON channel_bindings BEGIN SELECT RAISE(ABORT,'rollback'); END`)
	check(t, err)
	if d.PatchChannelBinding(b.ProjectID, b.ID, explicit) == nil {
		t.Fatal("cutover committed")
	}
	_, err = d.conn.Exec("DROP TRIGGER reject")
	check(t, err)
	equal(t, pending(), true)
	m, err := d.GetThreadMessage(thread, "assistant")
	check(t, err)
	equal(t, m.ChannelOrigin.Outbound.DeliveryStatus, "pending")
	check(t, d.PatchChannelBinding(b.ProjectID, b.ID, explicit))
	checkRetired(t, d, thread, "assistant")
	equal(t, pending(), false)
	check(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("legacy")}))
	check(t, d.UpdateMessage("assistant", model.MessagePatch{Status: new("done"), ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: "draft"}}))
	checkRetired(t, d, thread, "assistant")
	items, _, err := d.ClaimChannelOutbox(b.AdapterID, 10)
	check(t, err)
	equal(t, len(items), 0)
}

func TestExplicitPendingSources(t *testing.T) {
	d, b, e := channelFixture(t)
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, new("shared"), nil, nil, false))
	thread := automaticReply(t, d, b, e)
	in := model.ChannelOutboundInput{BindingID: b.ID, ThreadID: thread, Mode: "proactive", Content: "alert", Automatic: true}
	alert, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	in.Automatic, in.Content = false, "operator"
	_, err = d.CreateChannelOutbound(in, nil)
	check(t, err)
	in.Send, in.Content = &model.ChannelSendOptions{}, "tool"
	_, err = d.CreateChannelOutbound(in, nil)
	check(t, err)
	check(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("explicit")}))
	checkRetired(t, d, thread, "assistant")
	checkRetired(t, d, thread, alert.MessageID)
	in.Send, in.Automatic = nil, true
	if _, err := d.CreateChannelOutbound(in, nil); err == nil {
		t.Fatal("automatic alert accepted")
	}
	for _, content := range []string{"operator", "tool"} {
		items, _, err := d.ClaimChannelOutbox(b.AdapterID, 10)
		check(t, err)
		equal(t, len(items), 1)
		equal(t, items[0].Content, content)
		_, _, err = d.AckChannelOutbox(b.AdapterID, items[0].ID, model.ChannelAck{LeaseID: items[0].LeaseID, Status: "sent"})
		check(t, err)
	}
}

func TestExplicitLeaseCutover(t *testing.T) {
	for _, action := range []string{"expire", "expire-after-legacy", "retry", "sent"} {
		t.Run(action, func(t *testing.T) {
			d, b, e := channelFixture(t)
			thread := automaticReply(t, d, b, e)
			items, _, err := d.ClaimChannelOutbox(b.AdapterID, 1)
			check(t, err)
			equal(t, len(items), 1)
			item := items[0]
			check(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("explicit")}))
			if action != "expire" {
				check(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("legacy")}))
			}
			switch action {
			case "sent", "retry":
				ack := model.ChannelAck{LeaseID: item.LeaseID, Status: "sent"}
				if action == "retry" {
					ack.Status, ack.Retryable = "failed", true
				}
				_, m, err := d.AckChannelOutbox(b.AdapterID, item.ID, ack)
				check(t, err)
				if action == "sent" {
					equal(t, m.ChannelOrigin.Outbound.DeliveryStatus, "sent")
					return
				}
			default:
				_, err = d.conn.Exec("UPDATE channel_outbox SET available_at='' WHERE id=? AND status='leased' AND attempts=1", item.ID)
				check(t, err)
				items, updates, err := d.ClaimChannelOutbox(b.AdapterID, 1)
				check(t, err)
				equal(t, len(items), 0)
				equal(t, len(updates), 1)
				equal(t, updates[0].Messages[0].ChannelOrigin.Outbound.SilentReason, "explicit")
			}
			checkRetired(t, d, thread, "assistant")
		})
	}
}

func TestExplicitGuardrailUpgrade(t *testing.T) {
	d, b, e := channelFixture(t)
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, new("shared"), nil, nil, false))
	thread := automaticReply(t, d, b, e)
	_, err := d.conn.Exec(`UPDATE messages SET runtime_notice='{"guardrail":{"incident":"test"}}' WHERE id='assistant'`)
	check(t, err)
	alert, err := d.CreateChannelOutbound(model.ChannelOutboundInput{BindingID: b.ID, Mode: "proactive", SourceMessageID: "assistant", Content: "alert", IdempotencyKey: "guardrail:test"}, nil)
	check(t, err)
	removeOutboundModeMigration(t, d)
	check(t, d.migrate())
	check(t, d.PatchChannelBinding(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("explicit")}))
	checkRetired(t, d, thread, alert.MessageID)
}
