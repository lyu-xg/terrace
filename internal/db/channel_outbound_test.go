package db

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeChannelOutboundMigration(t *testing.T, d *Database) {
	t.Helper()
	removeAutoBindRunningModeMigration(t, d)
	_, err := d.conn.Exec(`DROP TABLE channel_outbound_keys; DROP INDEX idx_messages_thread_outbound;
 ALTER TABLE threads DROP COLUMN outbound_seen_seq;
 DELETE FROM schema_migrations WHERE version=44`)
	check(t, err)
}

func TestChannelOutboundUpgrade(t *testing.T) {
	d, b, _ := channelFixture(t)
	removeChannelOutboundMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, 43)
	for _, v := range []struct{ id, status, raw string }{{"one", "sent", `["a","b",null,"",42,"a"]`}, {"bad", "sent", "invalid"}, {"lost", "sent", `["c"]`}, {"no", "pending", `["d"]`}} {
		if v.id != "lost" {
			_, err := d.CreateMessage(model.Message{ID: v.id, ThreadID: b.ThreadID, Role: "assistant"}, nil)
			check(t, err)
		}
		_, err := d.conn.Exec(`INSERT INTO channel_outbox(id,binding_id,thread_id,message_id,kind,origin_json,target_key,status,platform_message_id,available_at,created_at,updated_at)
 VALUES (?,?,?,?,'reply','{}','main',?,?,'','','')`, v.id, b.ID, b.ThreadID, v.id, v.status, v.raw)
		check(t, err)
	}
	check(t, d.migrate())
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, autoBindPolicyVersion)
	var initial int64
	check(t, d.conn.QueryRow("SELECT outbound_seen_seq FROM threads WHERE id=?", b.ThreadID).Scan(&initial))
	equal(t, initial, int64(0))
	var indexColumns string
	check(t, d.conn.QueryRow(`SELECT group_concat(coalesce(name,'rowid'),',') FROM pragma_index_xinfo('idx_messages_thread_outbound')`).Scan(&indexColumns))
	equal(t, indexColumns, "thread_id,rowid")
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_outbound_keys").Scan(&n))
	equal(t, n, 2)
	r, err := d.CreateChannelOutbound(model.ChannelOutboundInput{Mode: "mirrored", BindingID: b.ID, PlatformMessageID: "b", Content: "mirror"}, nil)
	check(t, err)
	equal(t, r.Status, "duplicate")
	equal(t, r.MessageID, "one")
}

func TestChannelOutboundDedupeRoutingAndAck(t *testing.T) {
	d, b, e := channelFixture(t)
	in := model.ChannelOutboundInput{Mode: "proactive", ThreadID: b.ThreadID, Content: "first", IdempotencyKey: "request", SourceLabel: "[Bot]\n Desk"}
	sent, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, sent.Message.Role, model.RoleChannelOutbound)
	equal(t, sent.Message.AuthorLabel, "Bot Desk")
	equal(t, sent.Thread.UnreadCount, 1)
	equal(t, sent.Message.ChannelOrigin.Outbound.OutboxID, sent.OutboxID)
	equal(t, sent.Message.ChannelOrigin.Outbound.SentAt, "")
	again, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, again.OutboxID, sent.OutboxID)
	items, _, err := d.ClaimChannelOutbox(b.AdapterID, 1)
	check(t, err)
	equal(t, len(items), 1)
	_, m, err := d.AckChannelOutbox(b.AdapterID, items[0].ID, model.ChannelAck{LeaseID: items[0].LeaseID, Status: "sent", PlatformMessageIDs: []string{"p1", "p2"}})
	check(t, err)
	equal(t, m.ChannelOrigin.Outbound.DeliveryStatus, "sent")
	equal(t, len(m.ChannelOrigin.Outbound.PlatformMessageIDs), 2)
	in = model.ChannelOutboundInput{Mode: "mirrored", AdapterID: b.AdapterID, ConversationID: b.ConversationID, PlatformMessageIDs: []string{"p2", "p3"}, Content: "echo", TopicID: "ignored"}
	dup, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, dup.MessageID, sent.MessageID)
	equal(t, dup.Status, "duplicate")
	in.SentAt = "2001-01-01T00:00:00Z"
	in.PlatformMessageIDs = []string{"p4", "p5"}
	in.TopicID = "topic"
	in.RootID = e.Topic.RootID
	rec, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	if rec.Message.CreatedAt <= in.SentAt || rec.Message.ChannelOrigin.Outbound.SentAt != in.SentAt {
		t.Fatal(rec)
	}
	if !rec.Created || rec.ThreadID == b.ThreadID || rec.Thread.Role != "coordinator" {
		t.Fatal(rec)
	}
	// A topic in this binding can quote the original proactive delivery.
	quotes, err := d.QuotedChannelOutbound(rec.ThreadID, b.ID, []string{"request", "p1", "p2", "p4"}, 10)
	check(t, err)
	equal(t, len(quotes), 2)
	equal(t, quotes[0].ID, sent.MessageID)
	equal(t, quotes[0].Content, "first")
	equal(t, quotes[1].ID, rec.MessageID)
	_, unrelated := createProject(t, d)
	quotes, err = d.QuotedChannelOutbound(unrelated.ID, b.ID, []string{"p1"}, 10)
	check(t, err)
	equal(t, len(quotes), 0)
	quotes, err = d.QuotedChannelOutbound(b.ThreadID, b.ID, []string{"request"}, 10)
	check(t, err)
	equal(t, len(quotes), 0)
	in.IdempotencyKey = "request"
	_, err = d.CreateChannelOutbound(in, nil)
	equal(t, err, model.ErrChannelConflict)
	in = model.ChannelOutboundInput{Mode: "proactive", BindingID: b.ID, TopicID: "topic", Content: "follow-up"}
	follow, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, follow.ThreadID, rec.ThreadID)
	equal(t, follow.Message.ChannelOrigin.Delivery.RootID, e.Topic.RootID)
	items, _, err = d.ClaimChannelOutbox(b.AdapterID, 2)
	check(t, err)
	equal(t, len(items), 1)
	_, m, err = d.AckChannelOutbox(b.AdapterID, items[0].ID, model.ChannelAck{LeaseID: items[0].LeaseID, Status: "failed", PlatformMessageIDs: []string{"partial"}})
	check(t, err)
	equal(t, m.ChannelOrigin.Outbound.DeliveryStatus, "dead")
	if !slices.Equal(m.ChannelOrigin.Outbound.PlatformMessageIDs, []string{"partial"}) {
		t.Fatal("lost the confirmed part of the follow-up")
	}
	in.TopicID = "missing"
	_, err = d.CreateChannelOutbound(in, nil)
	if !errors.Is(err, model.ErrChannelInput) {
		t.Fatal(err)
	}
}

func TestChannelOutboundWatermark(t *testing.T) {
	d, b, _ := channelFixture(t)
	assistant := func(status string) string {
		m, err := d.CreateMessage(model.Message{Role: "assistant", ThreadID: b.ThreadID, Status: status}, nil)
		check(t, err)
		return m.ID
	}
	record := func(key, src string) string {
		r, err := d.CreateChannelOutbound(model.ChannelOutboundInput{Mode: "mirrored", ThreadID: b.ThreadID, Content: key, PlatformMessageID: key, SourceMessageID: src}, nil)
		check(t, err)
		return r.MessageID
	}
	record("old", "")
	done := assistant("done")
	record("echo", done)
	id := record("first", "")
	interrupted := assistant("interrupted")
	completing := assistant("streaming")
	record("second", interrupted)
	before := assistant("streaming")
	record("future", "")
	query := func(after string, limit int) string {
		window, err := d.ListUnseenChannelOutbound(b.ThreadID, before, after, limit)
		check(t, err)
		var s []string
		for _, m := range window.Rows {
			s = append(s, m.Content)
		}
		return strings.Join(s, ",")
	}
	equal(t, query("", 10), "second,first,old")
	equal(t, query("", 1), "second")
	window, err := d.ListUnseenChannelOutbound(b.ThreadID, before, "", 1)
	check(t, err)
	equal(t, window.Total, 3)
	seq, err := d.GetThreadMessageSequence(b.ThreadID, id)
	check(t, err)
	check(t, d.UpdateMessage(interrupted, model.MessagePatch{OutboundSeenSeq: seq}))
	equal(t, query("", 10), "second,first,old")
	check(t, d.UpdateMessage(completing, model.MessagePatch{Status: new("done"), OutboundSeenSeq: seq}))
	check(t, d.UpdateMessage(completing, model.MessagePatch{OutboundSeenSeq: seq - 1}))
	equal(t, query("", 10), "second")
	equal(t, query(id, 10), "second")
	equal(t, query("", 1), "second")
	equal(t, query(before, 10), "")
}

func TestChannelSendOpeningAndAliases(t *testing.T) {
	d, b, event := channelFixture(t)
	in := model.ChannelOutboundInput{Mode: "proactive", ThreadID: b.ThreadID, Content: "Opening", IdempotencyKey: "open", Send: &model.ChannelSendOptions{}}
	_, err := d.CreateChannelOutbound(in, func(_, _ string, _ bool) error { return model.ErrChannelUnavailable })
	equal(t, err, model.ErrChannelUnavailable)
	r, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	if !r.Created || r.ThreadID == b.ThreadID || r.Thread.ProjectID != b.ProjectID || r.Thread.Role != "coordinator" || r.Message.ThreadID != r.ThreadID {
		t.Fatal(r)
	}
	again, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, again.Status, "duplicate")
	equal(t, again.ThreadID, r.ThreadID)
	threads, err := d.ListCoordinatorThreads(b.ProjectID)
	check(t, err)
	equal(t, len(threads), 2)
	other := *b
	other.ThreadID, other.ConversationID = r.ThreadID, "another-room"
	_, err = d.CreateChannelBinding(other, true)
	equal(t, err, model.ErrChannelConflict)
	items, _, err := d.ClaimChannelOutbox(b.AdapterID, 10)
	check(t, err)
	equal(t, len(items), 1)
	item := items[0]
	equal(t, item.ThreadID, r.ThreadID)
	equal(t, item.Target, model.ChannelTarget{ConversationID: b.ConversationID})
	ack := model.ChannelAck{LeaseID: item.LeaseID, Status: "sent", PlatformMessageIDs: []string{"first", "second"}, PlatformRootID: "first", TopicID: "new-topic"}
	_, _, err = d.AckChannelOutbox(b.AdapterID, item.ID, ack)
	check(t, err)
	for _, topic := range []model.ChannelTopic{{RootID: "first"}, {RootID: "second", QuoteChain: true}, {ID: "new-topic"}} {
		event.Topic = topic
		event.EventID += "x"
		event.MessageIDs, event.ReplyToID = []string{event.EventID}, event.EventID
		follow, err := d.AcceptChannelEvent(b.AdapterID, event, nil)
		check(t, err)
		equal(t, follow.ThreadID, r.ThreadID)
		equal(t, follow.Created, false)
	}
	target := func(root string) model.ChannelTarget { return model.ChannelTarget{RootID: root} }
	same, err := d.SameChannelTarget(b.ID, target("first"), target("second"))
	check(t, err)
	equal(t, same, true)
	same, err = d.SameChannelTarget(b.ID, target("first"), target(""))
	check(t, err)
	equal(t, same, false)

	in.ThreadID, in.IdempotencyKey = r.ThreadID, ""
	child, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, child.Message.ChannelOrigin.Delivery.ChannelTarget, model.ChannelTarget{ConversationID: b.ConversationID, RootID: "first", TopicID: "new-topic", ReplyToID: "first"})
	in.Send.ReplyToID, in.Send.InThread = "second", new(false)
	quote, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, quote.Message.ChannelOrigin.Delivery.ReplyToID, "second")
	equal(t, quote.Message.ChannelOrigin.Delivery.QuoteChain, true)
}

func claimProactive(t *testing.T, d *Database, b *model.ChannelBinding, in model.ChannelOutboundInput) model.ChannelItem {
	t.Helper()
	in.ThreadID, in.Mode = b.ThreadID, "proactive"
	r, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	items, _, err := d.ClaimChannelOutbox(b.AdapterID, 10)
	check(t, err)
	equal(t, len(items), 1)
	equal(t, items[0].ID, r.OutboxID)
	return items[0]
}

func TestChannelSendSharedReceiptFIFO(t *testing.T) {
	d, b, _ := channelFixture(t)
	in := model.ChannelOutboundInput{Content: "Update", Send: &model.ChannelSendOptions{}}
	// The first opening is already leased when the room switches to shared.
	item := claimProactive(t, d, b, in)
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, new("shared"), nil, nil, false))
	targets := []model.ChannelTarget{{RootID: "transition"}, {RootID: "first"}, {RootID: "second"}, {TopicID: "topic-only"}}
	seen := []model.ChannelTarget{{}}
	for i, target := range targets {
		if i > 0 {
			item = claimProactive(t, d, b, in)
			equal(t, item.ThreadID, b.ThreadID)
		}
		ack := model.ChannelAck{LeaseID: item.LeaseID, Status: "sent", PlatformRootID: target.RootID, TopicID: target.TopicID}
		if target.RootID != "" {
			ack.PlatformMessageIDs = []string{target.RootID}
		}
		_, _, err := d.AckChannelOutbox(b.AdapterID, item.ID, ack)
		check(t, err)
		for _, previous := range seen {
			same, err := d.SameChannelTarget(b.ID, target, previous)
			check(t, err)
			if same {
				t.Errorf("%+v shares a FIFO with %+v", target, previous)
			}
		}
		seen = append(seen, target)
	}
}

func TestChannelOutboundBaseReceiptDoesNotClaimTopic(t *testing.T) {
	d, b, event := channelFixture(t)
	// CLI and HTTP sends use proactive mode without MCP send options.
	item := claimProactive(t, d, b, model.ChannelOutboundInput{Content: "Announcement"})
	equal(t, item.ThreadID, b.ThreadID)
	ack := model.ChannelAck{LeaseID: item.LeaseID, Status: "sent", TopicID: "topic", RootID: "first", PlatformMessageIDs: []string{"first", "second"}}
	_, _, err := d.AckChannelOutbox(b.AdapterID, item.ID, ack)
	check(t, err)
	var aliases int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_keys WHERE binding_id=? AND thread_id=?", b.ID, b.ThreadID).Scan(&aliases))
	equal(t, aliases, 0)
	same, err := d.SameChannelTarget(b.ID, model.ChannelTarget{RootID: "first"}, model.ChannelTarget{})
	check(t, err)
	equal(t, same, false)
	event.Topic = model.ChannelTopic{RootID: "first"}
	follow, err := d.AcceptChannelEvent(b.AdapterID, event, nil)
	check(t, err)
	equal(t, follow.Created, true)
	if follow.ThreadID == b.ThreadID {
		t.Fatal("reply routed to the room Coordinator")
	}
}

func TestChannelSendPartialDelivery(t *testing.T) {
	d, b, event := channelFixture(t)
	item := claimProactive(t, d, b, model.ChannelOutboundInput{Content: "Split opening", Send: &model.ChannelSendOptions{}})
	ids := []string{"first", "second"}
	dead, m, err := d.AckChannelOutbox(b.AdapterID, item.ID, model.ChannelAck{
		LeaseID: item.LeaseID, Status: "failed", PlatformMessageIDs: ids, Error: "third segment rejected",
	})
	check(t, err)
	if dead == nil || m == nil {
		t.Fatal("missing terminal receipt or message")
	}
	equal(t, dead.ID, item.ThreadID)
	stored, err := d.GetThreadMessageSummary(item.ThreadID, m.ID)
	check(t, err)
	meta := stored.ChannelOrigin.Outbound
	equal(t, meta.DeliveryStatus, "dead")
	if !slices.Equal(meta.PlatformMessageIDs, ids) {
		t.Fatalf("lost delivered segments: %v", meta.PlatformMessageIDs)
	}
	for _, id := range ids {
		dup, err := d.CreateChannelOutbound(model.ChannelOutboundInput{Mode: "mirrored", BindingID: b.ID, Content: "Echo", PlatformMessageID: id}, nil)
		check(t, err)
		equal(t, dup.Status, "duplicate")
		equal(t, dup.MessageID, m.ID)
		event.Topic = model.ChannelTopic{RootID: id}
		event.EventID, event.ReplyToID = "event-"+id, "reply-"+id
		event.MessageIDs, event.MentionedBot = []string{event.ReplyToID}, new(false)
		follow, err := d.AcceptChannelEvent(b.AdapterID, event, nil)
		check(t, err)
		equal(t, follow.ThreadID, item.ThreadID)
		equal(t, follow.Created, false)
	}
}

func TestChannelSendMirroredTopicAnchor(t *testing.T) {
	d, b, _ := channelFixture(t)
	record := model.ChannelOutboundInput{Mode: "mirrored", BindingID: b.ID, TopicID: "other", Content: "Other topic", PlatformMessageID: "other-post"}
	_, err := d.CreateChannelOutbound(record, nil)
	check(t, err)
	record.TopicID, record.PlatformMessageID, record.IdempotencyKey = "topic", "", "record-only"
	record.Content = "Mirrored update"
	r, err := d.CreateChannelOutbound(record, nil)
	check(t, err)
	in := model.ChannelOutboundInput{ThreadID: r.ThreadID, Mode: "proactive", Content: "Follow-up", IdempotencyKey: "retry", Send: &model.ChannelSendOptions{}}
	_, err = d.CreateChannelOutbound(in, nil)
	if !errors.Is(err, model.ErrChannelInput) {
		t.Fatalf("topic without a platform message: %v", err)
	}
	items, _, err := d.ClaimChannelOutbox(b.AdapterID, 1)
	check(t, err)
	equal(t, len(items), 0)
	record.PlatformMessageID, record.IdempotencyKey = "known-post", ""
	_, err = d.CreateChannelOutbound(record, nil)
	check(t, err)
	sent, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, sent.Status, "queued")
	items, _, err = d.ClaimChannelOutbox(b.AdapterID, 1)
	check(t, err)
	equal(t, len(items), 1)
	equal(t, items[0].Target, model.ChannelTarget{ConversationID: b.ConversationID, TopicID: "topic", ReplyToID: "known-post"})
}

func TestChannelSendSharedReply(t *testing.T) {
	d, b, event := channelFixture(t)
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, new("shared"), nil, nil, false))
	r, err := d.AcceptChannelEvent(b.AdapterID, event, nil)
	check(t, err)
	q, err := d.GetQueuedTurn(b.ThreadID, r.QueueID)
	check(t, err)
	origin := q.ChannelOrigin.Inherit()
	equal(t, origin.FromChat(), false)
	equal(t, origin.Delivery.ReplyToID, "m2")
	p, c := createProject(t, d)
	other, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: b.AdapterID, ConversationID: "elsewhere", ConversationKind: "group"}, false)
	check(t, err)
	_, err = d.CreateChannelOutbound(model.ChannelOutboundInput{BindingID: other.ID, Mode: "mirrored", PlatformMessageID: "foreign", Content: "Other room"}, nil)
	check(t, err)
	for _, tc := range []struct {
		name, current, explicit, want string
		inherit                       bool
	}{
		{"direct", "m2", "", "", false},
		{"inherited", "m2", "", "m2", true},
		{"override", "m2", "m1", "m1", true},
		{"expired", "unknown", "", "", true},
		{"other binding", "foreign", "", "", true},
		{"missing", "", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send := &model.ChannelSendOptions{InheritReply: &tc.inherit, Current: origin.Delivery.ChannelTarget, ReplyToID: tc.explicit}
			send.Current.ReplyToID = tc.current
			sent, err := d.CreateChannelOutbound(model.ChannelOutboundInput{Mode: "proactive", ThreadID: b.ThreadID, Content: "Update", Send: send}, nil)
			check(t, err)
			equal(t, sent.ThreadID, b.ThreadID)
			equal(t, sent.Message.ChannelOrigin.Delivery.ChannelTarget, model.ChannelTarget{ConversationID: b.ConversationID, ReplyToID: tc.want})
		})
	}
	send := &model.ChannelSendOptions{InheritReply: new(true), Current: origin.Delivery.ChannelTarget, ReplyToID: "unknown"}
	_, err = d.CreateChannelOutbound(model.ChannelOutboundInput{Mode: "proactive", ThreadID: b.ThreadID, Content: "Update", Send: send}, nil)
	if !errors.Is(err, model.ErrChannelInput) {
		t.Fatalf("explicit unknown parent: %v", err)
	}
}

func TestChannelSendReplyScope(t *testing.T) {
	d, b, event := channelFixture(t)
	first, err := d.AcceptChannelEvent(b.AdapterID, event, nil)
	check(t, err)
	event.EventID, event.MessageIDs, event.ReplyToID, event.Topic = "other", []string{"other"}, "other", model.ChannelTopic{ID: "topic-only"}
	second, err := d.AcceptChannelEvent(b.AdapterID, event, nil)
	check(t, err)
	in := model.ChannelOutboundInput{Mode: "proactive", ThreadID: first.ThreadID, Content: "Reply", Send: &model.ChannelSendOptions{ReplyToID: "other"}}
	_, err = d.CreateChannelOutbound(in, nil)
	equal(t, err, model.ErrChannelConflict)
	in.Send.ReplyToID = "unknown"
	_, err = d.CreateChannelOutbound(in, nil)
	if !errors.Is(err, model.ErrChannelInput) {
		t.Fatal(err)
	}
	in.ThreadID, in.Send.ReplyToID = b.ThreadID, "m2"
	r, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, r.ThreadID, first.ThreadID)
	equal(t, r.Created, false)
	equal(t, r.Message.ChannelOrigin.Delivery.ReplyToID, "m2")
	in.ThreadID, in.Send.ReplyToID = second.ThreadID, ""
	r, err = d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, r.Message.ChannelOrigin.Delivery.TopicID, "topic-only")
	equal(t, r.Message.ChannelOrigin.Delivery.ReplyToID, "other")
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true))
	_, err = d.CreateChannelOutbound(in, nil)
	equal(t, err, model.ErrChannelUnbound)
}

func TestChannelOutboundAtomicityAndHistory(t *testing.T) {
	d, b, _ := channelFixture(t)
	in := model.ChannelOutboundInput{BindingID: b.ID, Mode: "proactive", Content: "cargoexample", IdempotencyKey: "atomic"}
	_, err := d.conn.Exec(`CREATE TRIGGER abort_send BEFORE INSERT ON channel_outbox BEGIN SELECT RAISE(ABORT,'rollback'); END`)
	check(t, err)
	if _, err = d.CreateChannelOutbound(in, nil); err == nil {
		t.Fatal("accepted without queue")
	}
	_, err = d.conn.Exec("DROP TRIGGER abort_send")
	check(t, err)
	rows, err := d.ListMessages(b.ThreadID, 10)
	check(t, err)
	equal(t, len(rows), 0)
	r, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, r.Status, "queued")
	results, err := d.SearchMessages(b.ProjectID, in.Content, false, 5)
	check(t, err)
	equal(t, len(results), 1)
	equal(t, results[0].MessageID, r.MessageID)
	answer, err := d.CreateMessage(model.Message{ThreadID: b.ThreadID, Role: "assistant", Content: "done"}, nil)
	check(t, err)
	prev, err := d.ExplainMessages(b.ThreadID, answer.ID, 1)
	check(t, err)
	equal(t, len(prev), 2)
	equal(t, prev[1].Role, model.RoleChannelOutbound)
	fork, n, err := d.ForkCoordinator(*r.Thread, "", r.MessageID, nil)
	check(t, err)
	equal(t, n, 1)
	rows, err = d.ListMessages(fork.ID, 5)
	check(t, err)
	equal(t, rows[0].Content, in.Content)
	equal(t, rows[0].Role, model.RoleChannelOutbound)
	equal(t, rows[0].ChannelOrigin, nil)
	_, err = d.conn.Exec("UPDATE threads SET status='resolved',last_summary='saved',unread_count=0 WHERE id=?", b.ThreadID)
	check(t, err)
	in.Mode = "mirrored"
	in.IdempotencyKey = "after"
	r, err = d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, r.Thread.Status, "resolved")
	equal(t, r.Thread.LastSummary, "saved")
	equal(t, r.Thread.UnreadCount, 0)
}

func TestChannelOutboundBindingAndRollback(t *testing.T) {
	d, b, _ := channelFixture(t)
	in := model.ChannelOutboundInput{Mode: "proactive", AdapterID: b.AdapterID, ConversationID: b.ConversationID, BindingID: b.ID, ThreadID: b.ThreadID,
		Content: "Ready", TopicID: "new-topic", RootID: "new-root", IdempotencyKey: "event"}
	_, err := d.CreateChannelOutbound(in, func(project, thread string, binding bool) error {
		if project != b.ProjectID || binding || thread == b.ThreadID {
			t.Fatal(project, thread, binding)
		}
		return model.ErrChannelUnavailable
	})
	equal(t, err, model.ErrChannelUnavailable)
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_keys").Scan(&n))
	equal(t, n, 0)
	in.ConversationID = "other"
	_, err = d.CreateChannelOutbound(in, nil)
	equal(t, err, model.ErrChannelUnbound)
	in.ConversationID = b.ConversationID
	r, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	if !r.Created {
		t.Fatal("rejected send left a topic behind")
	}
	// Exercise anchor recovery from the routing aliases alone.
	_, err = d.conn.Exec("DELETE FROM channel_targets WHERE binding_id=?", b.ID)
	check(t, err)
	in.ThreadID = r.ThreadID
	in.RootID = ""
	in.IdempotencyKey = "follow"
	follow, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, follow.ThreadID, r.ThreadID)
	equal(t, follow.Message.ChannelOrigin.Delivery.RootID, "new-root")
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true))
	_, err = d.CreateChannelOutbound(in, nil)
	equal(t, err, model.ErrChannelUnbound)
}

func TestChannelOutboundInputBounds(t *testing.T) {
	for _, ids := range [][]string{{}, {""}, {"same", "same"}, make([]string, 21)} {
		in := model.ChannelOutboundInput{Mode: "mirrored", ThreadID: "thread", Content: "record", PlatformMessageIDs: ids}
		_, err := validateOutbound(&in)
		if !errors.Is(err, model.ErrChannelInput) {
			t.Fatal(ids, err)
		}
	}
	in := model.ChannelOutboundInput{Mode: "proactive", ThreadID: "thread", Content: strings.Repeat("a", 16<<10), SourceLabel: "[Bot]\n" + strings.Repeat("界", 200)}
	_, err := validateOutbound(&in)
	check(t, err)
	equal(t, len([]rune(in.SourceLabel)), 120)
	in.Content += "a"
	_, err = validateOutbound(&in)
	if !errors.Is(err, model.ErrChannelInput) {
		t.Fatal("overlong content")
	}
}

func TestChannelAckValidationAndSummary(t *testing.T) {
	d, b, _ := channelFixture(t)
	send := func(tools string) (model.ChannelOutboundResult, model.ChannelItem) {
		t.Helper()
		r, err := d.CreateChannelOutbound(model.ChannelOutboundInput{BindingID: b.ID, Mode: "proactive", Content: "Ready"}, nil)
		check(t, err)
		_, err = d.conn.Exec("UPDATE messages SET tool_calls_json=? WHERE id=?", tools, r.MessageID)
		check(t, err)
		items, _, err := d.ClaimChannelOutbox(b.AdapterID, 1)
		check(t, err)
		equal(t, len(items), 1)
		return r, items[0]
	}
	r, item := send(`[{"name":"inspect","output":"long output"}]`)
	tooMany := make([]string, 21)
	for i := range tooMany {
		tooMany[i] = string(rune('a' + i))
	}
	for _, ids := range [][]string{{""}, {"valid", "  \t"}, {"repeat", "repeat"}, tooMany} {
		_, _, err := d.AckChannelOutbox(b.AdapterID, item.ID, model.ChannelAck{LeaseID: item.LeaseID, Status: "sent", PlatformMessageIDs: ids, TopicID: "invalid"})
		equal(t, err, model.ErrChannelInput)
	}
	var n int
	check(t, d.conn.QueryRow("SELECT (SELECT count(*) FROM channel_outbound_keys)+(SELECT count(*) FROM channel_targets WHERE value='invalid')").Scan(&n))
	equal(t, n, 0)
	m, err := d.GetThreadMessageSummary(b.ThreadID, r.MessageID)
	check(t, err)
	equal(t, m.ChannelOrigin.Outbound.DeliveryStatus, "pending")
	_, m, err = d.AckChannelOutbox(b.AdapterID, item.ID, model.ChannelAck{LeaseID: item.LeaseID, Status: "sent", PlatformMessageIDs: []string{"valid"}})
	check(t, err)
	equal(t, len(m.ToolCalls), 0)
	equal(t, m.ToolCallsCount, 1)
	equal(t, m.ToolCallsOmitted, true)
	_, item = send("malformed")
	_, m, err = d.AckChannelOutbox(b.AdapterID, item.ID, model.ChannelAck{LeaseID: item.LeaseID, Status: "failed"})
	check(t, err)
	equal(t, m.ChannelOrigin.Outbound.DeliveryStatus, "dead")
	_, item = send("malformed")
	_, err = d.conn.Exec("UPDATE channel_outbox SET attempts=?,available_at='' WHERE id=?", maxChannelAttempts, item.ID)
	check(t, err)
	_, expired, err := d.ClaimChannelOutbox(b.AdapterID, 1)
	check(t, err)
	equal(t, len(expired), 1)
	equal(t, len(expired[0].Messages), 1)
	equal(t, expired[0].Messages[0].ChannelOrigin.Outbound.DeliveryStatus, "dead")
}

func TestBlockedOutboundRollsBack(t *testing.T) {
	d, b, _ := channelFixture(t)
	t.Setenv("TERRACE_CHANNEL_SECRET_GUARD", "block")
	in := model.ChannelOutboundInput{Mode: "proactive", BindingID: b.ID, IdempotencyKey: "same", Content: "sk-" + strings.Repeat("z", 30)}
	_, err := d.CreateChannelOutbound(in, nil)
	if !errors.Is(err, model.ErrChannelSecretBlocked) {
		t.Fatal("expected rejection", err)
	}
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM messages WHERE role='channel_outbound'").Scan(&n))
	equal(t, n, 0)
	in.Content = "revised"
	r, err := d.CreateChannelOutbound(in, nil)
	check(t, err)
	equal(t, r.Status, "queued")
}
