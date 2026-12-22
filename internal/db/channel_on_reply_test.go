package db

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestChannelOnReplyUpgradeFrom51(t *testing.T) {
	d, b, e := channelFixture(t)
	// Restore the two original CHECK constraints before seeding dependent rows.
	for _, table := range []string{"channel_bindings", "channel_autobind_policies"} {
		_, err := d.conn.Exec("ALTER TABLE " + table + " DROP COLUMN topic_mode; ALTER TABLE " + table + " ADD COLUMN topic_mode TEXT NOT NULL DEFAULT 'shared' CHECK (topic_mode IN ('shared','per_topic'))")
		check(t, err)
	}
	_, err := d.conn.Exec("DELETE FROM schema_migrations WHERE version=52; UPDATE channel_bindings SET topic_mode='per_topic'")
	check(t, err)
	policy := model.AutoBindPolicy{TemplateProject: b.ProjectID, Name: "dm:{conversation_id}", OwnerIDs: []string{"owner"}, TenantKeys: []string{"tenant"}, HourlyLimit: 1, RunningMode: "steer", TopicMode: "per_topic"}
	check(t, d.SetAutoBindPolicy(b.AdapterID, &policy))
	second := policy
	second.TopicMode = "shared"
	check(t, d.SetAutoBindPolicy("second", &second))
	resolved, err := d.ResolveChannelConversation("second", model.ChannelConversation{ID: "another", Kind: "direct"}, model.ChannelSender{ID: "user", Tenant: "internal", TenantKey: "tenant"}, nil)
	check(t, err)
	other := resolved.Binding
	check(t, d.ConfigureChannelBinding(other.ProjectID, other.ID, nil, nil, nil, true))
	accepted, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	item := claimProactive(t, d, b, model.ChannelOutboundInput{Content: "Pending", IdempotencyKey: "pending"})
	for _, table := range []string{"channel_bindings", "channel_autobind_policies"} {
		if _, err := d.conn.Exec("UPDATE " + table + " SET topic_mode='on_reply'"); err == nil {
			t.Fatal("missing old constraint", table)
		}
	}
	snapshot := func() []model.ChannelBinding {
		var all []model.ChannelBinding
		for _, project := range []string{b.ProjectID, other.ProjectID} {
			rows, err := d.ListChannelBindings(project, "")
			check(t, err)
			all = append(all, rows...)
		}
		return all
	}
	before := snapshot()
	equal(t, len(before), 2)
	check(t, d.migrate())
	check(t, d.migrate())
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("bindings changed")
	}
	for adapter, want := range map[string]model.AutoBindPolicy{b.AdapterID: policy, "second": second} {
		got, err := d.AutoBindPolicy(adapter)
		check(t, err)
		if !reflect.DeepEqual(*got, want) {
			t.Fatal(got, want)
		}
	}
	var n int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n))
	equal(t, n, 52)
	check(t, d.conn.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&n))
	equal(t, n, 0)
	check(t, d.conn.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='index' AND name IN ('idx_channel_bindings_thread','idx_channel_bindings_conversation')").Scan(&n))
	equal(t, n, 2)
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_keys WHERE thread_id=?", accepted.ThreadID).Scan(&n))
	equal(t, n, 1)
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_outbox WHERE id=? AND lease_id=?", item.ID, item.LeaseID).Scan(&n))
	equal(t, n, 1)
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_events WHERE thread_id=?", accepted.ThreadID).Scan(&n))
	equal(t, n, len(e.MessageIDs))
	policy.TopicMode = "on_reply"
	check(t, d.SetAutoBindPolicy(b.AdapterID, &policy))
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, &policy.TopicMode, nil, nil, false))
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true))
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_autobind_disabled WHERE adapter_id=? AND conversation_id=?", b.AdapterID, b.ConversationID).Scan(&n))
	equal(t, n, 1)
}

func TestChannelOutboundOpenTopicContext(t *testing.T) {
	d, b, e := channelFixture(t)
	in := model.ChannelOutboundInput{Mode: "proactive", BindingID: b.ID, Content: "Announcement", OpenTopic: true, ThreadContext: "internal note"}
	for _, invalid := range []model.ChannelOutboundInput{
		{ThreadContext: "\xff"},
		{ThreadContext: strings.Repeat("x", 32769)},
		{OpenTopic: true, Send: &model.ChannelSendOptions{}},
		{ThreadContext: "internal", Send: &model.ChannelSendOptions{}},
	} {
		invalid.ThreadID, invalid.Mode, invalid.Content = b.ThreadID, in.Mode, in.Content
		_, err := d.CreateChannelOutbound(invalid, nil)
		if !errors.Is(err, model.ErrChannelInput) {
			t.Fatal(err)
		}
	}
	item := claimProactive(t, d, b, in)
	if item.ThreadID == b.ThreadID {
		t.Fatal("no topic")
	}
	var raw, content string
	check(t, d.conn.QueryRow("SELECT content,origin_json FROM channel_outbox WHERE id=?", item.ID).Scan(&content, &raw))
	equal(t, content, in.Content)
	if strings.Contains(raw, in.ThreadContext) || strings.Contains(raw, "thread_context") {
		t.Fatal("internal note in outbox")
	}
	_, m, err := d.AckChannelOutbox(b.AdapterID, item.ID, model.ChannelAck{Status: "sent", LeaseID: item.LeaseID, PlatformMessageIDs: []string{"first", "second"}})
	check(t, err)
	equal(t, m.ChannelOrigin.Outbound.ThreadContext, in.ThreadContext)
	e.Topic = model.ChannelTopic{RootID: "second", ID: "topic"}
	follow, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	equal(t, follow.ThreadID, item.ThreadID)
	e.EventID, e.MessageIDs, e.ReplyToID = "quote", []string{"quote"}, "quote"
	e.Topic = model.ChannelTopic{RootID: "second", QuoteChain: true}
	quote, err := d.AcceptChannelEvent(b.AdapterID, e, nil)
	check(t, err)
	equal(t, quote.ThreadID, item.ThreadID)
	in.ThreadID = item.ThreadID
	_, err = d.CreateChannelOutbound(in, nil)
	if !errors.Is(err, model.ErrChannelInput) {
		t.Fatal(err)
	}
}
