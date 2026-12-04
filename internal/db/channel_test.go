package db

import (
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
func TestChannelConcurrentBatch(t *testing.T) {
	d, b, e := channelFixture(t)
	var wg sync.WaitGroup
	results := make(chan model.ChannelResult, 16)
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			r, err := d.AcceptChannelEvent("mock", e)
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
	if r, err := d.AcceptChannelEvent("mock", e); err != nil || r.Status != "overlap" || len(r.Seen) != 1 {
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
			r, err := d.AcceptChannelEvent("mock", event)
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
	r, err := d.AcceptChannelEvent("mock", e)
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
	if _, _, err = d.CreateChannelTurn(assistant, &input, []string{q.ID}); err == nil {
		t.Fatal("expected rollback")
	}
	if rows, err := d.ListMessages(q.ThreadID, 30); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	exec("DROP TRIGGER crash")
	if _, _, err = d.CreateChannelTurn(assistant, &input, []string{q.ID}); err != nil {
		t.Fatal(err)
	}
	done := "done"
	patch := model.MessagePatch{Status: &done, ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: "answer"}}
	exec("CREATE TRIGGER crash BEFORE INSERT ON channel_outbox BEGIN SELECT RAISE(ABORT,'crash'); END")
	if err = d.UpdateMessage("answer", patch); err == nil {
		t.Fatal("expected rollback")
	}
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
	if _, _, err = d.CreateChannelTurn(assistant, nil, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.ResetRunningThreadsOnBoot(); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(n int) []model.ChannelItem {
		t.Helper()
		items, err := d.ClaimChannelOutbox("mock", 20)
		if err != nil || len(items) != n {
			t.Fatal(items, err)
		}
		return items
	}
	first := claim(1)[0]
	if first.Kind != "reply" || first.Content != "answer" {
		t.Fatal(first)
	}
	exec("UPDATE channel_outbox SET available_at='' WHERE status='leased'")
	again := claim(1)[0]
	ack := model.ChannelAck{LeaseID: first.LeaseID, Status: "sent"}
	if err := d.AckChannelOutbox("mock", first.ID, ack); !errors.Is(err, model.ErrChannelConflict) {
		t.Fatal(err)
	}
	ack.LeaseID = again.LeaseID
	if err := d.AckChannelOutbox("other", first.ID, ack); !errors.Is(err, model.ErrChannelConflict) {
		t.Fatal(err)
	}
	ack.Status = "failed"
	ack.Retryable = true
	if err := d.AckChannelOutbox("mock", first.ID, ack); err != nil {
		t.Fatal(err)
	}
	claim(0)
	exec("UPDATE channel_outbox SET available_at='' WHERE kind='reply'")
	again = claim(1)[0]
	ack.LeaseID = again.LeaseID
	ack.Status = "sent"
	if err := d.AckChannelOutbox("mock", first.ID, ack); err != nil {
		t.Fatal(err)
	}
	if m := claim(1)[0]; m.Kind != "turn_failed" || m.Content != "" {
		t.Fatal(m)
	}
	if err := d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	claim(0)
	if r, err := d.AcceptChannelEvent("mock", e); err != nil || r.Status != "ignored" {
		t.Fatal(r, err)
	}
	if ok, err := d.DeleteProject(b.ProjectID); err != nil || !ok {
		t.Fatal(ok, err)
	}
}
