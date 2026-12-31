package orchestrator

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func sendFromCoordinator(t *testing.T, o *Orchestrator, c *model.Thread, args map[string]any) map[string]any {
	t.Helper()
	result, err := peerTool(o, c, "channel_send", args)
	if err != nil {
		t.Fatal(err)
	}
	r := result.(map[string]any)
	if r["ok"] != true || r["binding_id"] == "" || r["message_id"] == "" || r["outbox_id"] == "" {
		t.Fatal(r)
	}
	return r
}

func TestChannelSendWebTurn(t *testing.T) {
	for _, kind := range []string{"direct", "group"} {
		t.Run(kind, func(t *testing.T) {
			o, d, driver, c, _, _ := peerFixture(t)
			b, err := o.BindChannel(model.ChannelBinding{ProjectID: c.ProjectID, ThreadID: c.ID, AdapterID: "mock", ConversationKind: kind, ConversationID: "room", TopicMode: "shared"}, true)
			if err != nil {
				t.Fatal(err)
			}
			userSend(t, o, c.ID, "Post the update", "queue", "started")
			run := receive(t, driver.runs)
			if !run.request.ChannelBound || !strings.Contains(run.request.SystemContext, "channel_send") {
				t.Fatal("missing bound Coordinator tools or guidance")
			}
			args := map[string]any{"text": "**Opening notice**", "idempotency_key": "open"}
			r := sendFromCoordinator(t, o, c, args)
			if r["thread_id"] != c.ID || r["binding_id"] != b.ID || r["status"] != "queued" || r["created_thread"] != false {
				t.Fatal(r)
			}
			dup := sendFromCoordinator(t, o, c, args)
			if dup["status"] != "duplicate" || dup["message_id"] != r["message_id"] || dup["outbox_id"] != r["outbox_id"] {
				t.Fatal(dup)
			}
			run.finish <- "Internal confirmation"
			waitIdle(t, o, c.ID)
			i := outItems(t, d, 1)[0]
			if i.ID != r["outbox_id"] || i.ThreadID != c.ID || i.ContentKind != "markdown" || i.Content != args["text"] || i.Target != (model.ChannelTarget{ConversationID: b.ConversationID}) {
				t.Fatal(i)
			}
			ackItem(t, d, i)
			outItems(t, d, 0)
			checkOutboundNotice(t, o, driver, c.ID, "Opening notice", true)
			checkOutboundNotice(t, o, driver, c.ID, "Opening notice", false)
		})
	}
}

func TestChannelSendExplicitReply(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	bindTestChannel(t, o, c, "queue")
	channelSend(t, o, c, "question")
	run := receive(t, driver.runs)
	for _, threaded := range []bool{false, true} {
		sendFromCoordinator(t, o, c, map[string]any{"text": "Answer", "reply_to_message_id": "question", "in_thread": threaded})
		i := outItems(t, d, 1)[0]
		if i.Target.ReplyToID != "question" || i.Target.ConversationID != c.ID || (i.Target.RootID != "") != threaded || i.Target.QuoteChain {
			t.Fatal(i.Target)
		}
		ackItem(t, d, i)
	}
	quietChannel(t, o, c)
	run.finish <- "Internal notes"
	waitIdle(t, o, c.ID)
	outItems(t, d, 0)
}

func TestChannelSendSuppressesFinal(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	bindTestChannel(t, o, c, "queue")
	args := map[string]any{"text": "Published once", "idempotency_key": "post"}
	for _, status := range []string{"queued", "duplicate", "quiet", "rejected"} {
		channelSend(t, o, c, status)
		run := receive(t, driver.runs)
		id := o.LiveMessage(c.ID).ID
		want := "channel_send"
		switch status {
		case "quiet":
			sendFromCoordinator(t, o, c, args)
			quietChannel(t, o, c)
			want = "channel_no_reply"
		case "rejected":
			if _, err := peerTool(o, c, "channel_send", map[string]any{"text": "Invalid", "reply_to_message_id": "unknown"}); err == nil {
				t.Fatal("unknown reply accepted")
			}
			want = ""
		default:
			if r := sendFromCoordinator(t, o, c, args); r["status"] != status {
				t.Fatal(r)
			}
		}
		run.finish <- "Final answer"
		waitIdle(t, o, c.ID)
		m, err := d.GetThreadMessage(c.ID, id)
		if err != nil || m == nil || m.ChannelOrigin == nil || m.ChannelOrigin.Outbound == nil || m.ChannelOrigin.Outbound.SilentReason != want {
			t.Fatal(status, m, err)
		}
		items := drainOutbox(t, d)
		switch status {
		case "queued":
			if len(items) != 1 || items[0].Content != "Published once" || items[0].Target.ReplyToID != status {
				t.Fatal(items)
			}
		case "rejected":
			if len(items) != 1 || items[0].Content != "Final answer" || items[0].Target.ReplyToID != status {
				t.Fatal(items)
			}
		default:
			if len(items) != 0 {
				t.Fatal(items)
			}
		}
	}
}

func TestChannelSendInheritedDestination(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		topic      model.ChannelTopic
	}{
		{"shared", "shared", model.ChannelTopic{}},
		{"per_topic", "per_topic", model.ChannelTopic{ID: "topic", RootID: "root"}},
		{"on_reply/topic", "on_reply", model.ChannelTopic{ID: "topic", RootID: "root"}},
		{"on_reply/quote", "on_reply", model.ChannelTopic{RootID: "root", QuoteChain: true}},
		{"on_reply/base", "on_reply", model.ChannelTopic{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, d, driver, base, _, _ := peerFixture(t)
			_, err := o.BindChannel(model.ChannelBinding{ProjectID: base.ProjectID, ThreadID: base.ID, AdapterID: "mock", ConversationKind: "group", ConversationID: base.ID, TopicMode: tc.mode, OwnerIDs: []string{"owner"}}, true)
			if err != nil {
				t.Fatal(err)
			}
			e := chatEvent(base, "question")
			e.Topic = tc.topic
			r, err := o.ReceiveChannelEvent(t.Context(), "mock", e)
			if err != nil {
				t.Fatal(err)
			}
			c, err := d.GetThread(r.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			report := channelWorkerReport(t, o, driver, c)
			result := sendFromCoordinator(t, o, c, map[string]any{"text": "Update", "inherit_reply": true})
			if result["thread_id"] != c.ID || result["created_thread"] != false {
				t.Fatal(result)
			}
			report.finish <- "Private notes"
			waitIdle(t, o, c.ID)
			items := drainOutbox(t, d)
			want := model.ChannelTarget{ConversationID: base.ID, TopicID: tc.topic.ID, RootID: tc.topic.RootID, QuoteChain: tc.topic.QuoteChain, ReplyToID: "question"}
			if len(items) != 1 || items[0].Target != want || items[0].Content != "Update" {
				t.Fatal(items)
			}
		})
	}
}

func TestChannelSendPeerWake(t *testing.T) {
	o, d, driver, a, b, _ := peerFixture(t)
	bindTestChannel(t, o, b, "queue")
	if _, err := sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	if run.request.ThreadID != b.ID || !run.request.ChannelBound {
		t.Fatal("peer wake lost the binding")
	}
	if _, err := peerTool(o, b, "channel_no_reply", nil); err == nil {
		t.Fatal("peer request acquired a channel origin")
	}
	sendFromCoordinator(t, o, b, map[string]any{"text": "Version 2 is available", "content_kind": "text"})
	run.finish <- "Internal answer"
	reply := receive(t, driver.runs)
	reply.finish <- "Done"
	waitIdle(t, o, a.ID)
	waitIdle(t, o, b.ID)
	items := drainOutbox(t, d)
	if len(items) != 1 || items[0].Target.ConversationID != b.ID || items[0].ContentKind != "text" || items[0].Content != "Version 2 is available" {
		t.Fatal(items)
	}
}

func TestChannelSendTopicLifecycle(t *testing.T) {
	for _, kind := range []string{"group", "direct"} {
		for _, mode := range []string{"per_topic", "on_reply"} {
			t.Run(kind+"-"+mode, func(t *testing.T) { testChannelSendTopicLifecycle(t, kind, mode) })
		}
	}
}

func testChannelSendTopicLifecycle(t *testing.T, kind, mode string) {
	o, d, driver, c, _, _ := peerFixture(t)
	b, err := o.BindChannel(model.ChannelBinding{ProjectID: c.ProjectID, ThreadID: c.ID, AdapterID: "mock", ConversationKind: kind, ConversationID: c.ID, TopicMode: mode}, true)
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, c.ID, "Publish", "queue", "started")
	base := receive(t, driver.runs)
	events, stop := o.bus.Subscribe()
	defer stop()
	args := map[string]any{"text": "Topic opening", "idempotency_key": "notice"}
	r := sendFromCoordinator(t, o, c, args)
	childID := r["thread_id"].(string)
	if childID == c.ID || r["created_thread"] != true || r["binding_id"] != b.ID {
		t.Fatal(r)
	}
	for _, kind := range []string{"thread.created", "message.created", "thread.updated"} {
		ev := receive(t, events)
		if ev.Type != kind || ev.Data["project_id"] != c.ProjectID {
			t.Fatal(ev.Type)
		}
		if kind == "message.created" {
			m := ev.Data["message"].(model.Message)
			if m.ThreadID != childID || m.ID != r["message_id"] || m.Role != model.RoleChannelOutbound || m.ChannelOrigin.Outbound.SourceMessageID == "" {
				t.Fatal(m)
			}
		} else if ev.Data["thread"].(model.Thread).ID != childID {
			t.Fatal(ev.Data)
		}
	}
	dup := sendFromCoordinator(t, o, c, args)
	if dup["status"] != "duplicate" || dup["thread_id"] != childID || dup["created_thread"] != false {
		t.Fatal(dup)
	}
	base.finish <- "Sent"
	waitIdle(t, o, c.ID)
	i := outItems(t, d, 1)[0]
	if i.ConversationKind != kind || i.TopicMode != mode || i.ID != r["outbox_id"] || i.ThreadID != childID || i.Target != (model.ChannelTarget{ConversationID: c.ID}) {
		t.Fatal(i)
	}
	err = o.AckChannelOutbox("mock", i.ID, model.ChannelAck{Status: "sent", LeaseID: i.LeaseID, PlatformRootID: "segment-one", PlatformMessageIDs: []string{"segment-one", "segment-two"}})
	if err != nil {
		t.Fatal(err)
	}
	child, err := d.GetThread(childID)
	if err != nil || child == nil || child.ChannelMode == "" {
		t.Fatal(child, err)
	}
	e := chatEvent(c, "follow")
	e.Conversation.Kind = kind
	e.Topic = model.ChannelTopic{ID: "topic", RootID: "segment-two"}
	e.MentionedBot = new(false)
	follow, err := o.ReceiveChannelEvent(t.Context(), "mock", e)
	if err != nil || follow.ThreadID != child.ID || follow.Created {
		t.Fatal(follow, err)
	}
	run := receive(t, driver.runs)
	if !run.request.ChannelBound || run.request.ThreadID != child.ID || !strings.Contains(run.request.TurnContext, "Topic opening") {
		t.Fatal(run.request.TurnContext)
	}
	sendFromCoordinator(t, o, child, map[string]any{"text": "Follow-up only"})
	quietChannel(t, o, child)
	run.finish <- "Do not duplicate"
	waitIdle(t, o, child.ID)
	items := drainOutbox(t, d)
	if len(items) != 1 || items[0].Content != "Follow-up only" || items[0].ThreadID != child.ID || items[0].Target.TopicID != "topic" || items[0].Target.RootID != "segment-two" || items[0].Target.ReplyToID != "follow" {
		t.Fatal(items)
	}
}

func TestChannelSendConcurrentCap(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	bindTestChannel(t, o, c, "queue")
	userSend(t, o, c.ID, "Post", "queue", "started")
	run := receive(t, driver.runs)
	args := map[string]any{"text": "First", "idempotency_key": "first"}
	sendFromCoordinator(t, o, c, args)
	sendFromCoordinator(t, o, c, args)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Go(func() {
			_, err := peerTool(o, c, "channel_send", map[string]any{"text": fmt.Sprintf("Update %d", i)})
			if err != nil && !strings.Contains(err.Error(), "limit") {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if dup := sendFromCoordinator(t, o, c, args); dup["status"] != "duplicate" {
		t.Fatal(dup)
	}
	if _, err := peerTool(o, c, "channel_send", map[string]any{"text": "One too many", "idempotency_key": "new"}); err == nil {
		t.Fatal("accepted a sixth send")
	}
	run.finish <- "Finished"
	waitIdle(t, o, c.ID)
	if got := len(drainOutbox(t, d)); got != 5 {
		t.Fatal(got)
	}
	userSend(t, o, c.ID, "Another post", "queue", "started")
	next := receive(t, driver.runs)
	sendFromCoordinator(t, o, c, map[string]any{"text": "New turn"})
	next.finish <- "Done"
	waitIdle(t, o, c.ID)
	if len(drainOutbox(t, d)) != 1 {
		t.Fatal("send cap persisted across turns")
	}
}

func TestChannelSendRejectsInvalidCalls(t *testing.T) {
	o, d, driver, c, unbound, _ := peerFixture(t)
	b := bindTestChannel(t, o, c, "queue")
	deny := func(caller *model.Thread, args map[string]any) {
		t.Helper()
		if _, err := peerTool(o, caller, "channel_send", args); err == nil {
			t.Fatal("unexpected send", args)
		}
	}
	args := map[string]any{"text": "Denied"}
	deny(c, args)
	userSend(t, o, unbound.ID, "Check", "queue", "started")
	local := receive(t, driver.runs)
	deny(unbound, args)
	local.finish <- "Done"
	waitIdle(t, o, unbound.ID)
	userSend(t, o, c.ID, "Check", "queue", "started")
	run := receive(t, driver.runs)
	worker := *c
	worker.Role = "worker"
	deny(&worker, args)
	for _, key := range []string{"conversation_id", "binding_id", "adapter_id", "thread_id", "topic_id", "root_id", "source_message_id"} {
		deny(c, map[string]any{"text": "Denied", key: "elsewhere"})
	}
	for _, bad := range []map[string]any{
		nil, {"text": false}, {"text": " "}, {"text": strings.Repeat("é", 8193)}, {"text": string([]byte{0xff})},
		{"text": "x", "content_kind": "card"}, {"text": "x", "in_thread": true}, {"text": "x", "in_thread": "true"}, {"text": "x", "inherit_reply": "false"}, {"text": "x", "outbound_mode": "legacy"},
		{"text": "x", "reply_to_message_id": "unknown"},
	} {
		deny(c, bad)
	}
	if err := o.ConfigureChannel(c.ProjectID, b.ID, nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	deny(c, args)
	run.finish <- "Done"
	waitIdle(t, o, c.ID)
	outItems(t, d, 0)
}

func TestChannelSendStandardFederation(t *testing.T) {
	o, d, driver, e := remoteFixture(t)
	c, err := d.GetThread(e.LocalThreadID)
	if err != nil {
		t.Fatal(err)
	}
	bindTestChannel(t, o, c, "queue")
	standardLink(t, d, e.LinkID)
	e.Kind = "notify"
	if err := o.ReceiveFederation(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	if run.request.ExternalReadOnly || run.request.ChannelBound {
		t.Errorf("standard federation turn: read-only=%v channel=%v", run.request.ExternalReadOnly, run.request.ChannelBound)
	}
	args := map[string]any{"text": "Denied"}
	if _, err := peerTool(o, c, "channel_send", args); !errors.Is(err, errExternalRestricted) {
		t.Errorf("dispatch allowed external send: %v", err)
	}
	// Check the handler's independent guard under the active-turn lock.
	id := mcp.Identity{ProjectID: c.ProjectID, ThreadID: c.ID, Role: c.Role}
	if _, err := o.sendChannelMessage(t.Context(), id, args); !errors.Is(err, errExternalRestricted) {
		t.Errorf("handler allowed external send: %v", err)
	}
	run.finish <- "Done"
	waitIdle(t, o, c.ID)
	outItems(t, d, 0)
}

func TestChannelSendReadOnly(t *testing.T) {
	o, d, driver, e := remoteFixture(t)
	c, err := d.GetThread(e.LocalThreadID)
	if err != nil {
		t.Fatal(err)
	}
	bindTestChannel(t, o, c, "queue")
	e.Kind = "notify"
	if err = o.ReceiveFederation(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	_, err = peerTool(o, c, "channel_send", map[string]any{"text": "Denied"})
	if !run.request.ExternalReadOnly || run.request.ChannelBound || !errors.Is(err, errExternalRestricted) {
		t.Fatal(err)
	}
	run.finish <- "Done"
	waitIdle(t, o, c.ID)
	outItems(t, d, 0)
}
