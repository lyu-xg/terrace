package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	im "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func received(id, chatType, thread string) *im.P2MessageReceiveV1Data {
	return &im.P2MessageReceiveV1Data{
		Sender:  &im.EventSender{SenderType: new("user"), TenantKey: new("example-tenant"), SenderId: &im.UserId{OpenId: new("example-person")}},
		Message: &im.EventMessage{MessageId: &id, ChatId: new("room"), ChatType: &chatType, ThreadId: &thread, MessageType: new("text"), Content: new(`{"text":"hello"}`)},
	}
}

func TestFeishuSenderIdentity(t *testing.T) {
	for _, tc := range []struct{ open, union, user, kind, want string }{
		{"open", "union", "user", "union_id", "union"},
		{"open", "", "user", "user_id", "user"},
		{"open", "", "", "open_id", "open"},
		{"", "union", "", "union_id", "union"},
	} {
		t.Run(tc.kind+tc.open, func(t *testing.T) {
			s := storeFor(t, filepath.Join(t.TempDir(), "state"))
			p := testPlatform(t, nil)
			e := received("m", "p2p", "")
			e.Sender.SenderId = &im.UserId{OpenId: &tc.open, UnionId: &tc.union, UserId: &tc.user}
			check(t, p.receive(t.Context(), s, 0, e))
			ds, err := s.entries("drafts")
			check(t, err)
			if len(ds) != 1 {
				t.Fatal(ds)
			}
			var d draft
			check(t, json.Unmarshal(ds[0].value, &d))
			a := adapter{s: s, p: p}
			ev, err := a.prepare(t.Context(), d, "shared")
			check(t, err)
			if ev[0].MentionedBot == nil || *ev[0].MentionedBot {
				t.Fatal("unmentioned direct message", ev[0])
			}
			got := ev[0].Sender
			if got.Name != "Example sender" || got.ID != tc.open || got.StableID != tc.want || got.StableIDType != tc.kind || got.TenantKey != "example-tenant" {
				t.Fatal(got)
			}
		})
	}
}

func TestGroupMentionEtiquette(t *testing.T) {
	self := &im.MentionEvent{Id: &im.UserId{OpenId: new("fake-bot")}, MentionedType: new("bot")}
	user := &im.MentionEvent{Id: &im.UserId{OpenId: new("colleague")}, MentionedType: new("user")}
	bot := &im.MentionEvent{Id: &im.UserId{OpenId: new("other-bot")}, MentionedType: new("bot")}
	all := &im.MentionEvent{Key: new("@_all")}
	for _, tc := range []struct {
		name, chatType, kind, content string
		mentions                      []*im.MentionEvent
		want                          bool
	}{
		{"other person", "group", "text", "", []*im.MentionEvent{user}, false},
		{"other bot", "group", "text", "", []*im.MentionEvent{bot}, false},
		{"both bots", "group", "text", "", []*im.MentionEvent{self, bot}, false},
		{"self and user", "group", "text", "", []*im.MentionEvent{user, self}, true},
		{"all mention", "group", "text", "", []*im.MentionEvent{all, self}, false},
		{"broadcast text", "group", "text", `{"text":"@_all update"}`, nil, false},
		{"variable resembling a mention", "group", "text", `{"text":"explain @_user_12_backup"}`, nil, true},
		{"broadcast in another locale", "group", "post", `{"zh_cn":{"content":[[{"tag":"text","text":"hello"}]]},"en_us":{"content":[[{"tag":"at","user_id":"all"}]]}}`, nil, false},
		{"unresolved post mention", "group", "post", `{"content":[[{"tag":"at","user_id":"@_user_1"}]]}`, nil, false},
		{"unresolved text mention", "group", "text", `{"text":"@_user_1 hello"}`, nil, false},
		{"ordinary word", "group", "text", `{"text":"discuss @_allergy"}`, nil, true},
		{"broadcast rich text", "group", "post", `{"en_us":{"content":[[{"tag":"at","user_id":"all"}]]}}`, []*im.MentionEvent{self}, false},
		{"unmentioned follow-up", "group", "text", "", nil, true},
		{"direct mention", "p2p", "text", "", []*im.MentionEvent{bot}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := storeFor(t, filepath.Join(t.TempDir(), "state"))
			check(t, s.receive(msg("join", "room", "topic", "first"), time.Now(), 0))
			p := testPlatform(t, nil)
			e := received("follow", tc.chatType, "topic")
			e.Message.MessageType = &tc.kind
			if tc.content != "" {
				e.Message.Content = &tc.content
			}
			e.Message.Mentions = tc.mentions
			check(t, p.receive(t.Context(), s, 0, e))
			ds, err := s.entries("drafts")
			check(t, err)
			if (len(ds) == 2) != tc.want {
				t.Fatalf("draft count %d, want accepted=%t", len(ds), tc.want)
			}
		})
	}
}

func TestQuoteChainParticipationAfterSend(t *testing.T) {
	for _, mode := range []string{"shared", "per_topic"} {
		t.Run(mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s := storeFor(t, dir)
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/im/v1/messages/parent":
					io.WriteString(w, `{"code":0,"data":{"items":[]}}`)
				case "/open-apis/im/v1/messages/invite/reply":
					var body struct {
						Thread bool `json:"reply_in_thread"`
					}
					check(t, json.NewDecoder(r.Body).Decode(&body))
					if body.Thread {
						t.Error("quote was converted to a topic")
					}
					jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "sent-id"}}) // No root echoed.
				default:
					t.Error(r.URL.Path)
				}
			})
			c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/channel/v1/outbox/out/ack" {
					t.Error(r.URL.Path)
				}
				io.WriteString(w, `{"ok":true}`)
			}), "fake-token")
			a := adapter{s: s, c: c, p: p}
			now := time.Now()
			m := msg("invite", "room", "", "person")
			m.Root, m.Parent = "chain-root", "parent"
			check(t, s.receive(m, now, 0))
			ds, err := s.entries("drafts")
			check(t, err)
			var d draft
			check(t, json.Unmarshal(ds[0].value, &d))
			ev, err := a.prepare(t.Context(), d, mode)
			check(t, err)
			if len(ev) != 1 || ev[0].Topic == nil || !ev[0].Topic.QuoteChain || ev[0].Topic.Root != "chain-root" || ev[0].Reply != "invite" {
				t.Fatal(ev)
			}
			check(t, s.freeze(ds[0], d, ev, mode))
			m.Mention = false
			m.ID = "early"
			check(t, s.receive(m, now, 0))
			ds, err = s.entries("drafts")
			check(t, err)
			if len(ds) != 0 {
				t.Fatal("inbound mention admitted a follow-up before the bot replied")
			}
			it := item{ID: "out", Lease: "lease", Until: now.Add(time.Minute), Kind: "reply", Content: "answer", ConversationKind: "group", Target: target{Chat: "room", Root: ev[0].Topic.Root, QuoteChain: true, Reply: ev[0].Reply}}
			check(t, a.deliver(t.Context(), it))
			check(t, s.Close())
			s = storeFor(t, dir)
			check(t, s.receive(m, now, 0)) // Replayed early message remains ignored.
			m.ID = "follow"
			check(t, s.receive(m, now, 0))
			m.ID, m.Root = "other-chain", "different"
			check(t, s.receive(m, now, 0))
			m.ID, m.Root, m.Chat = "other-chat", "chain-root", "elsewhere"
			check(t, s.receive(m, now, 0))
			ds, err = s.entries("drafts")
			check(t, err)
			if len(ds) != 1 {
				t.Fatal(len(ds))
			}
			check(t, json.Unmarshal(ds[0].value, &d))
			if len(d.Messages) != 1 || d.Messages[0].ID != "follow" {
				t.Fatal(d)
			}
		})
	}
}

func TestQuoteOfTopLevelGroupReply(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	a := adapter{
		s: storeFor(t, filepath.Join(t.TempDir(), "state")),
		c: channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"ok":true}`)
		}), "fake-token"),
		p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "bot-message"}})
		}),
	}
	it := item{ID: "out", Lease: "lease", Until: time.Now().Add(time.Minute), Kind: "reply", Content: "reply", ConversationKind: "group", Target: target{Chat: "room", Reply: "top-level"}}
	done := make(chan error, 1)
	go func() { done <- a.deliver(t.Context(), it) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("send did not start")
	}
	m := msg("follow", "room", "", "person")
	m.Root, m.Parent, m.Mention = "top-level", "bot-message", false
	if err := a.s.receive(m, time.Now(), 0); err == nil {
		t.Fatal("callback acknowledged a quote while its parent reply was unconfirmed")
	}
	unblock()
	check(t, <-done)
	check(t, a.s.receive(m, time.Now(), 0))
	ds, err := a.s.entries("drafts")
	check(t, err)
	if len(ds) != 1 {
		t.Fatal("did not follow a quote of the bot's ordinary group reply")
	}
}

func TestUnscopedUserID(t *testing.T) {
	s := storeFor(t, filepath.Join(t.TempDir(), "state"))
	p := testPlatform(t, nil)
	e := received("missing", "p2p", "")
	e.Sender.SenderId = &im.UserId{UserId: new("42")}
	e.Sender.TenantKey = nil
	if err := p.receive(t.Context(), s, 0, e); err == nil {
		t.Fatal("accepted tenant-local ID without a tenant")
	}
	e.Sender.SenderId.OpenId = new("open")
	check(t, p.receive(t.Context(), s, 0, e))
	ds, err := s.entries("drafts")
	check(t, err)
	var d draft
	check(t, json.Unmarshal(ds[0].value, &d))
	if got := d.Messages[0].Sender.StableIDType; got != "open_id" {
		t.Fatal(got)
	}
}

func TestTopicReplyDoesNotJoinOrdinaryQuotes(t *testing.T) {
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), c: channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ok":true}`) }), "fake-token"),
		p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
			jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "reply", Topic: "topic", Root: "root"}})
		})}
	it := item{ID: "out", Lease: "lease", Until: time.Now().Add(time.Minute), Kind: "reply", Content: "answer", ConversationKind: "group", Target: target{Chat: "room", Root: "root", Reply: "root"}}
	check(t, a.deliver(t.Context(), it))
	m := msg("ordinary", "room", "", "person")
	m.Parent, m.Root, m.Mention = "root", "root", false
	check(t, a.s.receive(m, time.Now(), 0))
	ds, err := a.s.entries("drafts")
	check(t, err)
	if len(ds) != 0 {
		t.Fatal("topic-only reply joined an ordinary quote chain")
	}
	m.ID, m.Thread = "in-topic", "topic"
	check(t, a.s.receive(m, time.Now(), 0))
	ds, err = a.s.entries("drafts")
	check(t, err)
	if len(ds) != 1 {
		t.Fatal("lost topic participation")
	}
}

func TestMentionInDebouncedBatch(t *testing.T) {
	a := adapter{p: testPlatform(t, nil)}
	for _, mentions := range [][]bool{{false, false}, {true, false}, {false, true}} {
		d := draft{ID: "batch"}
		for i, mention := range mentions {
			m := msg([]string{"first", "second"}[i], "room", "", "person")
			m.Mention = mention
			d.Messages = append(d.Messages, m)
		}
		events, err := a.prepare(t.Context(), d, "shared")
		check(t, err)
		if len(events) != 1 || events[0].MentionedBot == nil || *events[0].MentionedBot != (mentions[0] || mentions[1]) {
			t.Fatal(events)
		}
		events, err = a.prepare(t.Context(), d, "per_topic")
		check(t, err)
		if len(events) != 2 {
			t.Fatal(events)
		}
		for i, e := range events {
			if e.MentionedBot == nil || *e.MentionedBot != mentions[i] {
				t.Fatal(i, e)
			}
		}
	}
}

func TestDirectQuoteWithUnresolvedMention(t *testing.T) {
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), p: testPlatform(t, nil)}
	e := received("direct", "p2p", "")
	e.Message.RootId = new("direct-root")
	e.Message.Content = new(`{"text":"@_user_1 @_user_2 hello"}`)
	e.Message.Mentions = []*im.MentionEvent{{Key: new("@_user_1"), Id: &im.UserId{OpenId: new("other")}}}
	check(t, a.p.receive(t.Context(), a.s, 0, e))
	rows, err := a.s.entries("drafts")
	check(t, err)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	var d draft
	check(t, json.Unmarshal(rows[0].value, &d))
	events, err := a.prepare(t.Context(), d, "shared")
	check(t, err)
	ev := events[0]
	if ev.MentionedBot != nil || ev.PlatformRootID == nil || *ev.PlatformRootID != "direct-root" || ev.Topic != nil {
		t.Fatal(ev)
	}
	// A confirmed mention anywhere in the same batch resolves an earlier unknown.
	d.Messages = append(d.Messages, incoming{ID: "follow", Chat: "room", Kind: "direct", Root: "direct-root", Mention: true})
	events, err = a.prepare(t.Context(), d, "shared")
	check(t, err)
	if len(events) != 1 || events[0].MentionedBot == nil || !*events[0].MentionedBot {
		t.Fatal(events)
	}
}

func TestBatchUsesObservedRoots(t *testing.T) {
	a := adapter{p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"code":0,"data":{"items":[]}}`) })}
	m := msg("one", "room", "topic", "person")
	m.Root, m.Parent = "", "parent"
	second := m
	second.ID, second.Root = "two", "observed"
	d := draft{ID: "batch", Messages: []incoming{m, second}}
	events, err := a.prepare(t.Context(), d, "shared")
	check(t, err)
	if len(events) != 1 || events[0].PlatformRootID == nil || *events[0].PlatformRootID != "observed" || events[0].Topic.Root != "observed" {
		t.Fatal(events)
	}
	m.Thread, m.Parent = "", ""
	d.Messages = []incoming{m}
	events, err = a.prepare(t.Context(), d, "per_topic")
	check(t, err)
	if events[0].PlatformRootID == nil || *events[0].PlatformRootID != "" || events[0].Topic.Root != "one" {
		t.Fatal(events)
	}
}

func TestLegacyProvisionalDraft(t *testing.T) {
	var d draft
	check(t, json.Unmarshal([]byte(`{"ID":"legacy","Messages":[{"ID":"follow","Chat":"room","Kind":"group","Thread":"topic","Root":"route","Type":"text","Content":"hello","RequiresPerTopic":true,"Mention":false}]}`), &d))
	a := adapter{p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"code":0,"data":{"items":[]}}`) })}
	events, err := a.prepare(t.Context(), d, "per_topic")
	check(t, err)
	ev := events[0]
	if ev.Topic.Root != "route" || ev.PlatformRootID == nil || *ev.PlatformRootID != "" || ev.MentionedBot != nil {
		t.Fatal(ev)
	}
}
