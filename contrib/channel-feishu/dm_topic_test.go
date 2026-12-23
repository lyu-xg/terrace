package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func directMessage(id string) incoming {
	m := msg(id, "chat", "", "sender")
	m.Kind, m.Mention = "direct", false
	return m
}

type dmInbox struct {
	*adapter
	dir       string
	at        time.Time
	posted    chan event
	failQuote atomic.Bool
	shared    atomic.Bool
	onReply   atomic.Bool
}

func newDMInbox(t *testing.T) *dmInbox {
	t.Helper()
	h := &dmInbox{dir: filepath.Join(t.TempDir(), "state"), at: time.Unix(1000, 0), posted: make(chan event, 16)}
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/resources/") {
			io.WriteString(w, "image data")
			return
		}
		if h.failQuote.Swap(false) {
			w.WriteHeader(503)
			return
		}
		jsonReply(w, map[string]any{"code": 0, "data": map[string]any{"items": []any{map[string]any{
			"message_id": filepath.Base(r.URL.Path), "msg_type": "text", "body": map[string]string{"content": `{"text":"seed"}`},
		}}}})
	})
	socket := testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/bindings":
			mode := "per_topic"
			if h.shared.Load() {
				mode = "shared"
			} else if h.onReply.Load() {
				mode = "on_reply"
			}
			io.WriteString(w, `{"bindings":[{"conversation_id":"chat","topic_mode":"`+mode+`"}]}`)
		case "/channel/v1/attachments":
			io.WriteString(w, `{"attachment":{"id":"upload"}}`)
		case "/channel/v1/events":
			var e event
			if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
				t.Error(err)
			}
			h.posted <- e
			io.WriteString(w, `{"status":"accepted"}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	})
	h.adapter = &adapter{s: storeFor(t, h.dir), p: p, c: channelClient(socket, "fake-token"), dmTopicWindow: time.Minute, now: func() time.Time { return h.at }}
	return h
}

func (h *dmInbox) send(t *testing.T, messages ...incoming) event {
	t.Helper()
	for _, m := range messages {
		check(t, h.s.receive(m, h.at, time.Millisecond))
	}
	check(t, h.inbox(t.Context(), h.at.Add(time.Millisecond)))
	if len(h.posted) != 1 {
		t.Fatalf("got %d events", len(h.posted))
	}
	return <-h.posted
}

func assertDM(t *testing.T, e event, root string, ids ...string) {
	t.Helper()
	if e.Topic == nil || e.Topic.Root != root || e.Reply != root || e.Seed == nil || e.Seed.ID != root || !slices.Equal(e.Messages, ids) || e.PlatformRootID == nil || *e.PlatformRootID != "" {
		t.Fatalf("unexpected event %+v, topic %+v", e, e.Topic)
	}
}

func TestDMDebounce(t *testing.T) {
	h := newDMInbox(t)
	h.dmTopicWindow = 0
	image := directMessage("image")
	image.Type, image.Content = "image", `{"image_key":"key"}`
	e := h.send(t, image, directMessage("caption"))
	assertDM(t, e, "image", "image", "caption")
	if e.Text != "[image]\ncaption" || !slices.Equal(e.Attachments, []string{"upload"}) {
		t.Fatal(e)
	}
	assertDM(t, h.send(t, directMessage("next")), "next", "next")
}

func TestDMWindowRestartAndExpiry(t *testing.T) {
	h := newDMInbox(t)
	assertDM(t, h.send(t, directMessage("a")), "a", "a")
	check(t, h.s.Close())
	h.s = storeFor(t, h.dir)
	for _, step := range []struct {
		gap      time.Duration
		id, root string
	}{
		{15 * time.Second, "b", "a"},
		{40 * time.Second, "c", "a"},
		{60 * time.Second, "d", "a"},
		{60*time.Second + time.Nanosecond, "e", "e"},
	} {
		h.at = h.at.Add(step.gap)
		e := h.send(t, directMessage(step.id))
		assertDM(t, e, step.root, step.id)
		if step.root != step.id && e.Seed.Text != "seed" {
			t.Fatal(e.Seed)
		}
	}
}

func TestDMTopicSwitch(t *testing.T) {
	for _, thread := range []string{"", "thread"} {
		t.Run("reply-"+thread, func(t *testing.T) {
			h := newDMInbox(t)
			assertDM(t, h.send(t, directMessage("a")), "a", "a")
			reply := directMessage("reply")
			reply.Thread, reply.Root, reply.Parent = thread, "a", "a"
			h.send(t, reply)
			assertDM(t, h.send(t, directMessage("b")), "a", "b")
			reply.ID, reply.Root, reply.Parent = "switch", "other", "other"
			e := h.send(t, reply)
			if e.Topic == nil || e.Topic.Root != "other" || e.Topic.ID != thread || e.Topic.QuoteChain != (thread == "") {
				t.Fatal(e)
			}
			assertDM(t, h.send(t, directMessage("c")), "c", "c")
		})
	}
}

func TestDMThreadInterruptsDebounce(t *testing.T) {
	h := newDMInbox(t)
	m := directMessage("switch")
	m.Thread, m.Root = "thread", "other"
	before := m
	before.ID = "before"
	for _, msg := range []incoming{before, directMessage("a"), m, directMessage("b")} {
		check(t, h.s.receive(msg, h.at, time.Second))
	}
	check(t, h.inbox(t.Context(), h.at.Add(time.Second)))
	if len(h.posted) != 4 {
		t.Fatal(len(h.posted))
	}
	if e := <-h.posted; !slices.Equal(e.Messages, []string{"before"}) {
		t.Fatal(e)
	}
	assertDM(t, <-h.posted, "a", "a")
	if e := <-h.posted; e.Topic == nil || e.Topic.Root != "other" {
		t.Fatal(e)
	}
	assertDM(t, <-h.posted, "b", "b")
}

func TestDMFailedPrepareDoesNotSlide(t *testing.T) {
	h := newDMInbox(t)
	h.send(t, directMessage("a"))
	h.at = h.at.Add(50 * time.Second)
	h.failQuote.Store(true)
	check(t, h.s.receive(directMessage("b"), h.at, 0))
	if err := h.inbox(t.Context(), h.at); err == nil || len(h.posted) != 0 {
		t.Fatal(err)
	}
	h.at = h.at.Add(11 * time.Second)
	check(t, h.inbox(t.Context(), h.at))
	if len(h.posted) != 1 {
		t.Fatal(len(h.posted))
	}
	assertDM(t, <-h.posted, "b", "b")
}

func TestDMSharedClearsAnchor(t *testing.T) {
	h := newDMInbox(t)
	h.send(t, directMessage("a"))
	h.shared.Store(true)
	if e := h.send(t, directMessage("b")); e.Topic != nil {
		t.Fatal(e)
	}
	h.shared.Store(false)
	assertDM(t, h.send(t, directMessage("c")), "c", "c")
}

func TestNegativeDMTopicWindow(t *testing.T) {
	if err := run(t.Context(), config{dmTopicWindow: -time.Second}, feishuDomain); err == nil || !strings.Contains(err.Error(), "dm-topic-window") {
		t.Fatal(err)
	}
}

func TestDMAnchorDoesNotWaitForItsOwnReceipt(t *testing.T) {
	h := newDMInbox(t)
	h.send(t, directMessage("a"))
	check(t, h.s.Update(func(tx *bolt.Tx) error {
		return setPendingReceipt(tx, "chat", []sent{{Root: "a", ID: "out"}}, h.at.Add(time.Minute))
	}))
	assertDM(t, h.send(t, directMessage("b")), "a", "b")
}

func TestDMOnReply(t *testing.T) {
	h := newDMInbox(t)
	assertDM(t, h.send(t, directMessage("previous")), "previous", "previous")
	h.onReply.Store(true)
	for _, tc := range []struct {
		id, thread, root, parent string
		want                     *topic
	}{
		{"flat", "", "", "", nil},
		{"explicit", "topic", "opening", "opening", &topic{ID: "topic", Root: "opening"}},
		{"quote", "", "opening", "opening", &topic{Root: "opening", QuoteChain: true}},
		{"nested", "", "opening", "quote", &topic{Root: "opening", QuoteChain: true}},
		{"parent-only", "", "", "opening", &topic{Root: "opening", QuoteChain: true}},
		{"next", "", "", "", nil},
	} {
		t.Run(tc.id, func(t *testing.T) {
			m := directMessage(tc.id)
			m.Thread, m.Root, m.Parent = tc.thread, tc.root, tc.parent
			e := h.send(t, m)
			if e.Reply != m.ID || (e.Topic == nil) != (tc.want == nil) || e.Topic != nil && (*e.Topic != *tc.want || e.Seed == nil || e.Seed.ID != tc.want.Root || e.Seed.Text != "seed") {
				t.Fatal(e, e.Topic, e.Seed)
			}
			if tc.id == "nested" {
				if len(e.Quoted) != 1 || e.Quoted[0].ID != "quote" {
					t.Fatal(e.Quoted)
				}
			} else if len(e.Quoted) != 0 {
				t.Fatal(e.Quoted)
			}
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				body := readOutgoing(t, r)
				if body.Thread == nil || *body.Thread != (tc.thread != "") || r.URL.Path != "/open-apis/im/v1/messages/"+m.ID+"/reply" {
					t.Error(body, r.URL.Path)
				}
				io.WriteString(w, `{"code":0,"data":{"message_id":"sent"}}`)
			})
			a, receipts := replyAdapter(t, p)
			it := exampleReply()
			it.TopicMode, it.ConversationKind = "on_reply", "direct"
			it.Target = target{Chat: "chat", Reply: e.Reply}
			if e.Topic != nil {
				it.Target.Root, it.Target.Topic, it.Target.QuoteChain = e.Topic.Root, e.Topic.ID, e.Topic.QuoteChain
			}
			check(t, a.deliver(t.Context(), it))
			if got := <-receipts; got.Status != "sent" {
				t.Fatal(got)
			}
		})
	}
}

func TestDMQuoteInsideDebounce(t *testing.T) {
	for _, mode := range []string{"on_reply", "shared", "per_topic"} {
		t.Run(mode, func(t *testing.T) {
			h := newDMInbox(t)
			h.onReply.Store(mode == "on_reply")
			h.shared.Store(mode == "shared")
			h.failQuote.Store(true)
			card := directMessage("card")
			card.Type, card.Content = "interactive", `{"title":"Subject","elements":[[{"tag":"text","text":"Body"}]]}`
			follow := directMessage("question")
			follow.Root, follow.Parent = card.ID, card.ID
			parentOnly := directMessage("more")
			parentOnly.Parent = follow.ID
			e := h.send(t, card, follow, parentOnly, directMessage("end"))
			ids := []string{"card", "question", "more", "end"}
			if !h.failQuote.Load() || len(e.Quoted) != 0 || !slices.Equal(e.Messages, ids) ||
				e.Text != "Subject\nBody\nquestion\nmore\nend" || e.PlatformRootID == nil || *e.PlatformRootID != "" {
				t.Fatal(e)
			}
			if mode == "per_topic" {
				assertDM(t, e, card.ID, ids...)
				if e.Topic.QuoteChain || e.Seed.Text != "Subject\nBody" {
					t.Fatal(e.Topic, e.Seed)
				}
			} else if e.Topic != nil || e.Seed != nil || e.Reply != "end" {
				t.Fatal(e)
			}
		})
	}
}

func TestDMQuoteOutsideDebounceBatch(t *testing.T) {
	h := newDMInbox(t)
	h.onReply.Store(true)
	q := directMessage("quote")
	q.Parent, q.Root = "earlier", "earlier"
	for _, m := range []incoming{directMessage("current"), q} {
		check(t, h.s.receive(m, h.at, time.Millisecond))
	}
	check(t, h.inbox(t.Context(), h.at.Add(time.Millisecond)))
	if len(h.posted) != 2 {
		t.Fatal(len(h.posted))
	}
	first, second := <-h.posted, <-h.posted
	if first.Topic != nil || second.Topic == nil || !second.Topic.QuoteChain || second.Topic.Root != "earlier" || second.Seed == nil || second.Seed.Text != "seed" {
		t.Fatal(first, second)
	}
}
