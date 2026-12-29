package db

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func channelFixture(t *testing.T) (*Database, *model.ChannelBinding, model.ChannelEvent) {
	t.Helper()
	d := openTestDB(t)
	p, c := createProject(t, d)
	b, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, AdapterID: "mock", ConversationID: "chat", ConversationKind: "group", ThreadID: c.ID, TopicMode: "per_topic"}, false)
	if err != nil {
		t.Fatal(err)
	}
	e := model.ChannelEvent{EventID: "batch", MessageIDs: []string{"m1", "m2"}, ReplyToID: "m2", Conversation: model.ChannelConversation{ID: "chat", Kind: "group"}, Topic: model.ChannelTopic{RootID: "root"}, Sender: model.ChannelSender{ID: "alice", Tenant: "internal"}, Text: "hello"}
	return d, b, e
}

// These upgrade fixtures start with a current database. Rewind both the schema
// and its ledger entry before exercising the production migration path.
func removeDeadNoticeMigration(t *testing.T, d *Database) {
	t.Helper()
	removeCoordinatorHandleMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE channel_bindings DROP COLUMN last_seen;
DELETE FROM schema_migrations WHERE version=32;
DROP INDEX idx_channel_dead_notices;
ALTER TABLE channel_outbox DROP COLUMN dead_notice_claimed;
DELETE FROM schema_migrations WHERE version=31`)
	check(t, err)
}

func TestChannelBindingTitleAfterUpgradeFrom29(t *testing.T) {
	d, b, e := channelFixture(t)
	removeDeadNoticeMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE channel_bindings DROP COLUMN conversation_title;
 DELETE FROM schema_migrations WHERE version=30`)
	check(t, err)
	check(t, d.migrate())
	assertTitle := func(want string) {
		t.Helper()
		bindings, err := d.ListChannelBindings(b.ProjectID, "")
		check(t, err)
		equal(t, len(bindings), 1)
		equal(t, bindings[0].ID, b.ID)
		equal(t, bindings[0].ConversationTitle, want)
	}
	assertTitle("")
	e.Sender = model.ChannelSender{StableID: "stable-member", StableIDType: "union_id", Tenant: "internal"}
	for i, tc := range []struct{ title, want string }{
		{"", ""}, {"Build\n[room]", "Build room"}, {"  ", "Build room"}, {"Release room", "Release room"},
	} {
		e.EventID = fmt.Sprint(i)
		e.MessageIDs = []string{e.EventID}
		e.ReplyToID = e.EventID
		e.Conversation.Title = tc.title
		result, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
		check(t, err)
		equal(t, result.Status, "accepted")
		q, err := d.GetQueuedTurn(result.ThreadID, result.QueueID)
		check(t, err)
		equal(t, q.ChannelOrigin.Source.Sender.Name, e.Sender.StableID)
		equal(t, q.ChannelOrigin.Source.Sender.Role, "member")
		assertTitle(tc.want)
	}
}

func TestReplayMentionAcrossCoreUpgrade(t *testing.T) {
	d, b, e := channelFixture(t)
	// The old core decoded the event without the optional field.
	r, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	// Digest stored by v1.2.1 for channelFixture.
	_, err = d.conn.Exec("UPDATE channel_events SET batch_hash=? WHERE binding_id=? AND event_id=?", "4b921d5713848128f51d7e943a94e300bd2f4dcc9442358c7c36667af562f763", b.ID, e.EventID)
	check(t, err)
	e.MentionedBot = new(true)
	e.PlatformRootID = new("root")
	retry, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	equal(t, retry.Status, "duplicate")
	q, err := d.GetQueuedTurn(r.ThreadID, r.QueueID)
	check(t, err)
	if q.ChannelOrigin.Source.MentionedBot != nil {
		t.Fatal("replay overwrote original mention metadata")
	}
	e.Text = "different body"
	retry, err = d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	equal(t, retry.Status, "overlap")
	e.MentionedBot = nil
	e.EventID, e.MessageIDs, e.ReplyToID = "next", []string{"next"}, "next"
	_, err = d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	e.MentionedBot = new(false)
	retry, err = d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	equal(t, retry.Status, "overlap")
}

func TestChannelConcurrentBatch(t *testing.T) {
	d, b, e := channelFixture(t)
	var wg sync.WaitGroup
	results := make(chan model.ChannelResult, 16)
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			r, err := d.AcceptChannelEvent("mock", e, nil)
			if err != nil {
				t.Error(err)
			}
			results <- r
		})
	}
	wg.Wait()
	close(results)
	n := 0
	var id string
	for r := range results {
		if r.Status == "accepted" {
			n++
		} else if r.Status != "duplicate" {
			t.Fatal(r)
		}
		if id != "" && id != r.ThreadID {
			t.Fatal(r)
		}
		id = r.ThreadID
	}
	if n != 1 {
		t.Fatalf("%d accepted", n)
	}
	e.EventID = "overlap"
	e.MessageIDs = []string{"m2", "m3"}
	if r, err := d.AcceptChannelEvent("mock", e, nil); err != nil || r.Status != "overlap" || len(r.Seen) != 1 {
		t.Fatal(r, err)
	}
	if q, err := d.ListQueuedTurns(id); err != nil || len(q) != 1 || q[0].ChannelOrigin.Source.Sender.Role != "member" {
		t.Fatal(q, err)
	}
	for i := range 8 {
		wg.Go(func() {
			event := e
			event.EventID = fmt.Sprint(i)
			event.MessageIDs = []string{event.EventID}
			if i%2 == 0 {
				event.Topic.ID = "topic"
			}
			r, err := d.AcceptChannelEvent("mock", event, nil)
			if err != nil || r.ThreadID != id {
				t.Error(r, err)
			}
		})
	}
	wg.Wait()
	b.ConversationID = "other"
	b.ThreadID = id
	if _, err := d.CreateChannelBinding(*b, true); !errors.Is(err, model.ErrChannelConflict) {
		t.Fatal(err)
	}
	p, _ := createProject(t, d)
	b.ProjectID = p.ID
	if _, err := d.CreateChannelBinding(*b, true); !errors.Is(err, model.ErrChannelInput) {
		t.Fatal(err)
	}
}
func TestChannelTransactions(t *testing.T) {
	d, b, e := channelFixture(t)
	r, err := d.AcceptChannelEvent("mock", e, nil)
	if err != nil {
		t.Fatal(err)
	}
	q, err := d.GetQueuedTurn(r.ThreadID, r.QueueID)
	if err != nil {
		t.Fatal(err)
	}
	input := model.Message{Role: "user", ThreadID: q.ThreadID, ChannelOrigin: q.ChannelOrigin}
	assistant := model.Message{ID: "answer", Role: "assistant", Status: "streaming", ThreadID: q.ThreadID, ChannelOrigin: q.ChannelOrigin.Inherit()}
	exec := func(query string) {
		t.Helper()
		if _, err := d.conn.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER crash BEFORE INSERT ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(ABORT,'crash'); END")
	if _, _, err = d.CreateChannelTurn(assistant, &input, []string{q.ID}, nil); err == nil {
		t.Fatal("expected rollback")
	}
	if rows, err := d.ListMessages(q.ThreadID, 30); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	exec("DROP TRIGGER crash")
	if _, _, err = d.CreateChannelTurn(assistant, &input, []string{q.ID}, nil); err != nil {
		t.Fatal(err)
	}
	done := "done"
	patch := model.MessagePatch{Status: &done, ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: "answer"}, OutboundSeenSeq: 1}
	exec("CREATE TRIGGER crash BEFORE INSERT ON channel_outbox BEGIN SELECT RAISE(ABORT,'crash'); END")
	if err = d.UpdateMessage("answer", patch); err == nil {
		t.Fatal("expected rollback")
	}
	var seen int64
	check(t, d.conn.QueryRow("SELECT outbound_seen_seq FROM threads WHERE id=?", q.ThreadID).Scan(&seen))
	equal(t, seen, int64(0))
	equal(t, patch.ChannelFinish.Origin, nil)
	if m, err := d.GetThreadMessage(q.ThreadID, "answer"); err != nil || m.Status != "streaming" {
		t.Fatal(m, err)
	}
	exec("DROP TRIGGER crash")
	for range 2 {
		if err := d.UpdateMessage("answer", patch); err != nil {
			t.Fatal(err)
		}
	}
	assistant.ID = "crashed"
	if _, _, err = d.CreateChannelTurn(assistant, &input, nil, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.ResetRunningThreadsOnBoot(); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(n int) []model.ChannelItem {
		t.Helper()
		items, _, err := d.ClaimChannelOutbox("mock", 20)
		if err != nil || len(items) != n {
			t.Fatal(items, err)
		}
		return items
	}
	first := claim(1)[0]
	equal(t, patch.ChannelFinish.Origin.Outbound.OutboxID, first.ID)
	check(t, d.conn.QueryRow("SELECT outbound_seen_seq FROM threads WHERE id=?", q.ThreadID).Scan(&seen))
	equal(t, seen, int64(1))
	if first.Kind != "reply" || first.Content != "answer" {
		t.Fatal(first)
	}
	exec("UPDATE channel_outbox SET available_at='' WHERE status='leased'")
	again := claim(1)[0]
	ack := model.ChannelAck{LeaseID: first.LeaseID, Status: "sent"}
	if _, _, err := d.AckChannelOutbox("mock", first.ID, ack); !errors.Is(err, model.ErrChannelConflict) {
		t.Fatal(err)
	}
	ack.LeaseID = again.LeaseID
	if _, _, err := d.AckChannelOutbox("other", first.ID, ack); !errors.Is(err, model.ErrChannelConflict) {
		t.Fatal(err)
	}
	ack.Status = "failed"
	ack.Retryable = true
	if _, _, err := d.AckChannelOutbox("mock", first.ID, ack); err != nil {
		t.Fatal(err)
	}
	claim(0)
	exec("UPDATE channel_outbox SET available_at='' WHERE kind='reply'")
	again = claim(1)[0]
	ack.LeaseID = again.LeaseID
	ack.Status = "sent"
	if _, _, err := d.AckChannelOutbox("mock", first.ID, ack); err != nil {
		t.Fatal(err)
	}
	if m := claim(1)[0]; m.Kind != "turn_failed" || m.Content != "" {
		t.Fatal(m)
	}
	if err := d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	claim(0)
	if r, err := d.AcceptChannelEvent("mock", e, nil); err != nil || r.Status != "ignored" {
		t.Fatal(r, err)
	}
	if ok, err := d.DeleteProject(b.ProjectID); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

func TestChannelBindingLifecycle(t *testing.T) {
	d, b, e := channelFixture(t)
	peer, err := d.CreateThread(model.Thread{ProjectID: b.ProjectID, Role: "coordinator", Title: "Peer"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateMessage(model.Message{ThreadID: peer.ID, Role: "user", Content: "Past work"}, nil); err != nil {
		t.Fatal(err)
	}
	newBinding := model.ChannelBinding{ProjectID: b.ProjectID, ThreadID: peer.ID, AdapterID: "mock", ConversationID: "room2", ConversationKind: "group"}
	if _, err := d.CreateChannelBinding(newBinding, false); !errors.Is(err, model.ErrChannelConflict) {
		t.Fatal(err)
	}
	bound, err := d.CreateChannelBinding(newBinding, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DeleteThread(peer.ID); !errors.Is(err, model.ErrCoordinatorInUse) {
		t.Fatal(err)
	}
	if err := d.ConfigureChannelBinding(b.ProjectID, bound.ID, nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.DeleteThread(peer.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	e.Conversation.ID = "room2"
	e.Text = "unbound fixture body"
	r, err := d.AcceptChannelEvent("mock", e, nil)
	if err != nil || r.Status != "ignored" {
		t.Fatal(r, err)
	}
	var n int
	for _, query := range []string{"SELECT count(*) FROM messages", "SELECT count(*) FROM queued_turns", "SELECT count(*) FROM channel_events"} {
		if err := d.conn.QueryRow(query).Scan(&n); err != nil || n != 0 {
			t.Fatal(query, n, err)
		}
	}
	e.Conversation.ID = b.ConversationID
	r, err = d.AcceptChannelEvent("mock", e, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := d.DeleteThread(r.ThreadID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := d.DeleteProject(b.ProjectID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, table := range []string{"projects WHERE kind='workspace'", "threads", "channel_keys", "channel_bindings", "channel_events"} {
		if err := d.conn.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal(table, n, err)
		}
	}
}
func TestChannelConcurrentNewTopic(t *testing.T) {
	d, _, first := channelFixture(t)
	var wg sync.WaitGroup
	ids := make(chan string, 16)
	for i := range 16 {
		wg.Go(func() {
			e := first
			e.EventID = fmt.Sprint(i)
			e.MessageIDs = []string{e.EventID}
			if i%2 == 1 {
				e.Topic.ID = "topic"
			}
			r, err := d.AcceptChannelEvent("mock", e, nil)
			if err != nil {
				t.Error(err)
			}
			ids <- r.ThreadID
		})
	}
	wg.Wait()
	close(ids)
	var id string
	for v := range ids {
		if id != "" && v != id {
			t.Fatalf("split topic: %s / %s", id, v)
		}
		id = v
	}
}

func TestChannelAckAliasesAndFIFO(t *testing.T) {
	d, b, e := channelFixture(t)
	finish := func(e model.ChannelEvent) string {
		t.Helper()
		r, err := d.AcceptChannelEvent("mock", e, nil)
		if err != nil || r.Status != "accepted" {
			t.Fatal(r, err)
		}
		q, err := d.GetQueuedTurn(r.ThreadID, r.QueueID)
		if err != nil {
			t.Fatal(err)
		}
		assistant, _, err := d.CreateChannelTurn(model.Message{ThreadID: r.ThreadID, Role: "assistant", Status: "streaming", ChannelOrigin: q.ChannelOrigin.Inherit()}, &model.Message{ThreadID: r.ThreadID, Role: "user"}, []string{q.ID}, nil)
		if err != nil {
			t.Fatal(err)
		}
		done := "done"
		if err = d.UpdateMessage(assistant.ID, model.MessagePatch{Status: &done, ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: e.EventID}}); err != nil {
			t.Fatal(err)
		}
		return r.ThreadID
	}
	claim := func() model.ChannelItem {
		t.Helper()
		items, _, err := d.ClaimChannelOutbox("mock", 20)
		if err != nil || len(items) != 1 {
			t.Fatal(items, err)
		}
		return items[0]
	}
	first := finish(e)
	e.EventID = "two"
	e.MessageIDs = []string{"two"}
	finish(e)
	i := claim()
	ack := model.ChannelAck{LeaseID: i.LeaseID, Status: "sent", TopicID: "late-topic", RootID: e.Topic.RootID}
	if _, _, err := d.AckChannelOutbox("mock", i.ID, ack); err != nil {
		t.Fatal(err)
	}
	e.EventID = "three"
	e.MessageIDs = []string{"three"}
	e.Topic = model.ChannelTopic{ID: "late-topic"}
	if id := finish(e); id != first {
		t.Fatal(id, first)
	}
	i = claim()
	if i.Content != "two" {
		t.Fatal(i)
	}
	dead, _, err := d.AckChannelOutbox("mock", i.ID, model.ChannelAck{Status: "failed", LeaseID: i.LeaseID})
	if err != nil || dead == nil || dead.ChannelDead != 1 {
		t.Fatal(dead, err)
	}
	i = claim()
	if i.Content != "three" {
		t.Fatal(i)
	}
	if err := d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
}

func TestDeadNoticesFromSchema30AndFinalRetry(t *testing.T) {
	d, b, _ := channelFixture(t)
	removeDeadNoticeMigration(t, d)
	_, err := d.conn.Exec("UPDATE channel_bindings SET conversation_title='Build room' WHERE id=?", b.ID)
	check(t, err)
	for _, row := range []struct{ id, status string }{{"old", "dead"}, {"final", "leased"}} {
		_, err = d.conn.Exec(`INSERT INTO channel_outbox(id,binding_id,thread_id,message_id,kind,origin_json,target_key,
status,attempts,lease_id,last_error,available_at,created_at,updated_at)
VALUES (?,?,?,?, 'reply','{"delivery":{"conversation_id":"chat"}}','main', ?,8,'lease','old error','','','')`,
			row.id, b.ID, b.ThreadID, row.id, row.status)
		check(t, err)
	}
	check(t, d.migrate())
	bindings, err := d.ListChannelBindings(b.ProjectID, b.AdapterID)
	check(t, err)
	equal(t, len(bindings), 1)
	equal(t, bindings[0].ConversationTitle, "Build room")
	notice, err := d.ClaimChannelDeadNotice("mock")
	check(t, err)
	if notice == nil || notice.OutboxID != "old" || notice.LastError != "old error" {
		t.Fatal(notice)
	}
	_, _, err = d.AckChannelOutbox("mock", "final", model.ChannelAck{LeaseID: "lease", Status: "failed", Retryable: true, Error: "platform send failed"})
	check(t, err)
	var wg sync.WaitGroup
	got := make(chan *model.ChannelDeadNotice, 2)
	for range 2 {
		wg.Go(func() {
			n, err := d.ClaimChannelDeadNotice("mock")
			if err != nil {
				t.Error(err)
			}
			got <- n
		})
	}
	wg.Wait()
	close(got)
	var notices []model.ChannelDeadNotice
	for n := range got {
		if n != nil {
			notices = append(notices, *n)
		}
	}
	want := model.ChannelDeadNotice{OutboxID: "final", ConversationID: "chat", Kind: "reply", Attempts: 8, LastError: "platform send failed"}
	if len(notices) != 1 || notices[0] != want {
		t.Fatal(notices)
	}
}

func TestChannelStableIdentityDoesNotGrantOwnerRole(t *testing.T) {
	d, b, e := channelFixture(t)
	owners := []string{"owner-open"}
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, &owners, false))
	for i, tc := range []struct{ open, stable, role string }{
		{"owner-open", "owner-union", "owner"},
		{"different-open", "owner-open", "member"},
		{"", "owner-open", "member"},
	} {
		e.EventID = fmt.Sprint(i)
		e.MessageIDs = []string{e.EventID}
		e.ReplyToID = e.EventID
		e.Sender = model.ChannelSender{ID: tc.open, StableID: tc.stable, StableIDType: "union_id", Name: "Same name", Tenant: "internal"}
		r, err := d.AcceptChannelEvent("mock", e, nil)
		check(t, err)
		q, err := d.GetQueuedTurn(r.ThreadID, r.QueueID)
		check(t, err)
		got := q.ChannelOrigin.Source.Sender
		if got.Role != tc.role || got.StableID != tc.stable || got.ID != tc.open {
			t.Fatal(got)
		}
	}
}

func TestSameChannelTargetFollowsAliases(t *testing.T) {
	d, b, e := channelFixture(t)
	if _, err := d.AcceptChannelEvent("mock", e, nil); err != nil {
		t.Fatal(err)
	}
	// An acknowledgement can attach the platform topic to a root-only target.
	if _, err := transaction(d.conn, func(tx *sql.Tx) (string, error) { return channelTargetKey(tx, b.ID, "late-topic", "root", "") }); err != nil {
		t.Fatal(err)
	}
	target := func(topic, root string) model.ChannelTarget { return model.ChannelTarget{TopicID: topic, RootID: root} }
	for _, tc := range []struct {
		a, b model.ChannelTarget
		want bool
	}{
		{target("", ""), target("", ""), true},
		{target("", "root"), target("", "root"), true},
		{target("", "root"), target("late-topic", ""), true},
		{target("", "root"), target("", ""), false},
		{target("", "root"), target("", "other-root"), false},
		{target("unrecorded", ""), target("unrecorded", ""), true},
		{target("unrecorded", ""), target("late-topic", ""), false},
	} {
		got, err := d.SameChannelTarget(b.ID, tc.a, tc.b)
		if err != nil || got != tc.want {
			t.Errorf("SameChannelTarget(%+v, %+v) = %v, %v; want %v", tc.a, tc.b, got, err, tc.want)
		}
	}
}
