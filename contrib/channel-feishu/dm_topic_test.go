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
