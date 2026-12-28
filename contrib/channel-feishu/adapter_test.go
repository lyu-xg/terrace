package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func jsonReply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func testSocket(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fake-channel-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "channel.sock")
	ln, err := net.Listen("unix", socket)
	check(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/channel/v1/") || r.Header.Get("Authorization") != "Bearer fake-token" {
			t.Errorf("unexpected channel request %s", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		h(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket
}

func testPlatform(t *testing.T, h http.HandlerFunc) *feishu {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			jsonReply(w, map[string]any{"code": 0, "tenant_access_token": "fake-platform-token", "expire": 7200})
			return
		}
		if r.Header.Get("Authorization") != "Bearer fake-platform-token" {
			t.Error("wrong platform token")
			w.WriteHeader(403)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/chats/") {
			io.WriteString(w, `{"code":0,"data":{"name":"Example chat"}}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/open-apis/contact/v3/users/") {
			io.WriteString(w, `{"code":0,"data":{"user":{"name":"Example sender"}}}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return &feishu{domain: srv.URL, app: "fake-app", secret: "fake-secret", tenant: "fake-tenant", bot: "fake-bot", http: srv.Client()}
}

func (s *spool) entries(name string) ([]entry, error) {
	var rows []entry
	err := s.walk(name, func(e entry) error { rows = append(rows, e); return nil })
	return rows, err
}

func storeFor(t *testing.T, dir string) *spool {
	t.Helper()
	s, err := openSpool(dir)
	check(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

func msg(id, chat, thread, from string) incoming {
	root := ""
	if thread != "" {
		root = "root-" + thread
	}
	return incoming{ID: id, Chat: chat, Kind: "group", Thread: thread, Root: root, Sender: sender{ID: from, Tenant: "internal"}, Type: "text", Content: `{"text":"` + id + `"}`, Mention: true, MentionKnown: true}
}

func TestDebounceIdentityAndParticipation(t *testing.T) {
	s := storeFor(t, filepath.Join(t.TempDir(), "state"))
	now := time.Now()
	for _, m := range []incoming{msg("one", "chat", "A", "u"), msg("two", "chat", "A", "u"), msg("three", "chat", "A", "v"), msg("four", "chat", "B", "u"), msg("five", "other", "A", "u"), msg("one", "chat", "A", "u")} {
		check(t, s.receive(m, now, time.Second))
	}
	follow := msg("follow", "chat", "A", "v")
	follow.Mention = false
	check(t, s.receive(follow, now, time.Second))
	unrelated := msg("unrelated", "chat", "X", "u")
	unrelated.Mention = false
	check(t, s.receive(unrelated, now, time.Second))
	later := msg("six", "chat", "A", "u")
	check(t, s.receive(later, now.Add(2*time.Second), time.Second))
	ds, err := s.entries("drafts")
	check(t, err)
	var groups []string
	for _, r := range ds {
		var d draft
		check(t, json.Unmarshal(r.value, &d))
		var ids []string
		for _, m := range d.Messages {
			ids = append(ids, m.ID)
		}
		groups = append(groups, strings.Join(ids, ","))
	}
	if !slices.Equal(groups, []string{"one,two", "three,follow", "four", "five", "six"}) {
		t.Fatal(groups)
	}
}

func TestGroupPerTopicQuoteInsideDebounce(t *testing.T) {
	h := newDMInbox(t)
	first := msg("M1", "chat", "", "sender")
	follow := msg("M2", "chat", "", "sender")
	follow.Root, follow.Parent = first.ID, first.ID

	ev := h.send(t, first, follow)
	if ev.Chat.Kind != "group" || ev.Topic == nil || ev.Topic.QuoteChain || ev.Topic.Root != first.ID ||
		ev.Reply != first.ID || !slices.Equal(ev.Messages, []string{first.ID, follow.ID}) {
		t.Fatalf("topic %+v, reply %q, messages %v", ev.Topic, ev.Reply, ev.Messages)
	}
}

// Each direct-message topic or quote reply is its own event, so the core can
// reply in its place, even when one sender writes in several within a window.
func TestDirectTopicsNeverShareAnEvent(t *testing.T) {
	platform := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		id, ok := strings.CutPrefix(r.URL.Path, "/open-apis/im/v1/messages/")
		if !ok {
			t.Error(r.URL.Path)
			w.WriteHeader(404)
			return
		}
		jsonReply(w, map[string]any{"code": 0, "data": map[string]any{"items": []any{map[string]any{
			"message_id": id, "msg_type": "text", "sender": map[string]any{"id": "u", "sender_type": "user"}, "body": map[string]any{"content": `{"text":"earlier"}`},
		}}}})
	})
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), p: platform}
	dm := func(id, thread, root string) incoming {
		m := msg(id, "dm", thread, "u")
		m.Kind, m.Root, m.Parent, m.Mention = "direct", root, root, false
		return m
	}
	now := time.Now()
	for _, m := range []incoming{dm("a1", "topic-a", "root-a"), dm("b1", "topic-b", "root-b"), dm("a2", "topic-a", "root-a"), dm("q1", "", "quote-a"), dm("q2", "", "quote-b")} {
		check(t, a.s.receive(m, now, time.Minute))
	}
	rows, err := a.s.entries("drafts")
	check(t, err)
	var got []string
	for _, row := range rows {
		var d draft
		check(t, json.Unmarshal(row.value, &d))
		events, err := a.prepare(t.Context(), d, "shared")
		check(t, err)
		for _, e := range events {
			place := "main"
			if e.Topic != nil {
				place = "topic=" + e.Topic.ID
			}
			got = append(got, fmt.Sprintf("%s %s root=%s reply=%s", strings.Join(e.Messages, ","), place, *e.PlatformRootID, e.Reply))
		}
	}
	want := []string{
		"a1,a2 topic=topic-a root=root-a reply=a2",
		"b1 topic=topic-b root=root-b reply=b1",
		"q1 main root=quote-a reply=q1",
		"q2 main root=quote-b reply=q2",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events:\n%s", strings.Join(got, "\n"))
	}
}

func TestReplayFrozenBatchAndHoldOverlap(t *testing.T) {
	var mu sync.Mutex
	var posts [][]byte
	var calls int
	socket := testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/bindings":
			io.WriteString(w, `{"bindings":[{"conversation_id":"chat","topic_mode":"shared"}]}`)
		case "/channel/v1/events":
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			posts = append(posts, b)
			calls++
			switch calls {
			case 1:
				w.WriteHeader(503)
			case 2:
				io.WriteString(w, `{"status":"duplicate"}`)
			case 3:
				w.WriteHeader(409)
			default:
				t.Error("unexpected delivery")
			}
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	})
	dir := filepath.Join(t.TempDir(), "state")
	a := adapter{s: storeFor(t, dir), c: channelClient(socket, "fake-token"), p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) { t.Error(r.URL.Path) })}
	now := time.Now()
	m := msg("a", "chat", "", "who")
	check(t, a.s.receive(m, now, time.Second))
	m.ID = "b"
	m.Content = `{"text":"b"}`
	check(t, a.s.receive(m, now, time.Second))
	ctx := t.Context()
	check(t, a.inbox(ctx, now))
	if err := a.inbox(ctx, now.Add(time.Second)); !errors.Is(err, httpFailure(503)) {
		t.Fatal(err)
	}
	check(t, a.s.Close())
	a.s = storeFor(t, dir)
	check(t, a.s.receive(m, now.Add(time.Minute), time.Second)) // platform redelivery of b
	m.ID = "new"
	check(t, a.s.receive(m, now.Add(time.Minute), time.Second))
	check(t, a.inbox(ctx, now.Add(2*time.Minute)))
	check(t, a.inbox(ctx, now.Add(3*time.Minute)))
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 3 || !bytes.Equal(posts[0], posts[1]) {
		t.Fatalf("unexpected replay: %s", posts)
	}
	var ev event
	check(t, json.Unmarshal(posts[0], &ev))
	if !slices.Equal(ev.Messages, []string{"a", "b"}) || ev.Reply != "b" || ev.Text != "a\nb" || ev.Topic != nil || ev.Sender.Name != "Example sender" || bytes.Contains(posts[0], []byte(`"role"`)) {
		t.Fatalf("%s", posts[0])
	}
	held, err := a.s.entries("held")
	check(t, err)
	if len(held) != 1 || !bytes.Equal(held[0].value, posts[2]) {
		t.Fatal("overlap not retained intact")
	}
}

func TestTopicRootsQuotesAndAttachments(t *testing.T) {
	var uploads, quoteReads atomic.Int32
	platform := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/im/v1/messages/file-msg/resources/fake-key":
			if r.URL.Query().Get("type") != "file" {
				t.Error(r.URL.RawQuery)
			}
			io.WriteString(w, "fake document")
		case "/open-apis/im/v1/messages/quote":
			if quoteReads.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `{"code":0,"data":{"items":[{"message_id":"quote","msg_type":"text","sender":{"id":"other","sender_type":"user"},"body":{"content":"{\"text\":\"earlier\"}"}}]}}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	})
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/channel/v1/attachments" || r.URL.Query().Get("conversation_id") != "chat" || r.Header.Get("X-Filename") != "example.txt" {
			t.Error(r.URL)
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != "fake document" {
			t.Error("wrong upload")
		}
		uploads.Add(1)
		io.WriteString(w, `{"attachment":{"id":"upload-demo"}}`)
	}), "fake-token")
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), p: platform, c: c}
	m := msg("file-msg", "chat", "", "u")
	m.Type = "file"
	m.Content = `{"file_key":"fake-key","file_name":"example.txt"}`
	m.Parent = "quote"
	m.Root = "quote"
	d := draft{ID: "test-batch", Messages: []incoming{m, msg("second", "chat", "", "u")}}
	if _, err := a.prepare(t.Context(), d, "per_topic"); err == nil {
		t.Fatal("expected temporary quote lookup error")
	}
	events, err := a.prepare(t.Context(), d, "per_topic")
	check(t, err)
	if len(events) != 2 || !events[0].Topic.QuoteChain || events[0].Topic.Root != m.Root || events[1].Topic.Root != "second" || events[0].Seed != nil || events[0].Quoted[0].Text != "earlier" || !slices.Equal(events[0].Attachments, []string{"upload-demo"}) || uploads.Load() != 1 {
		t.Fatal(events)
	}
}

func TestLeasedSegmentsAndAliasAck(t *testing.T) {
	// Lose segment 2's response after accepting it. The next attempt must use the same uuid.
	var mu sync.Mutex
	var keys []string
	var acks []ack
	sentIDs := map[string]string{}
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			UUID, Content string
			Thread        bool `json:"reply_in_thread"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if !body.Thread || r.URL.Path != "/open-apis/im/v1/messages/question/reply" {
			t.Error(r.URL.Path, body.Thread)
		}
		var text struct{ Text string }
		if json.Unmarshal([]byte(body.Content), &text) != nil || !utf8.ValidString(text.Text) {
			t.Error("bad segment")
		}
		mu.Lock()
		defer mu.Unlock()
		keys = append(keys, body.UUID)
		id, ok := sentIDs[body.UUID]
		if !ok {
			id = "platform-" + body.UUID
			sentIDs[body.UUID] = id
		}
		if body.UUID == "out-demo-2" && !ok {
			w.WriteHeader(503)
			return
		}
		jsonReply(w, map[string]any{"code": 0, "data": sent{ID: id, Root: "question", Topic: "topic-new"}})
	})
	it := item{ID: "out-demo", Kind: "reply", Content: strings.Repeat("🌿", 4100), Target: target{Chat: "chat", Root: "question", Reply: "question"}}
	var claims atomic.Int32
	socket := testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/outbox":
			if r.URL.Query().Get("wait") != "30" || r.URL.Query().Get("limit") != "1" {
				t.Error("expected a single long-polled lease")
			}
			n := claims.Add(1)
			i := it
			i.Lease = fmt.Sprintf("lease-%d", n)
			i.Until = time.Now().Add(time.Minute)
			if n == 1 {
				i.Until = time.Now().Add(-time.Second)
			}
			jsonReply(w, map[string]any{"items": []item{i}})
		case "/channel/v1/outbox/out-demo/ack":
			var v ack
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			acks = append(acks, v)
			if v.Lease == "lease-3" {
				w.WriteHeader(409)
				return
			}
			w.WriteHeader(200)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	})
	dir := filepath.Join(t.TempDir(), "state")
	a := adapter{s: storeFor(t, dir), c: channelClient(socket, "fake-token"), p: p}
	for i := 0; i < 4; i++ {
		check(t, a.outbox(t.Context()))
		if i == 1 {
			check(t, a.s.Close())
			a.s = storeFor(t, dir)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(keys, []string{"out-demo-1", "out-demo-2", "out-demo-2", "out-demo-3"}) || len(sentIDs) != 3 {
		t.Fatal(keys)
	}
	if len(acks) != 3 || acks[0].Status != "failed" || !acks[0].Retryable || acks[0].Lease != "lease-2" {
		t.Fatal(acks)
	}
	for _, a := range acks[1:] {
		if a.Status != "sent" || a.Topic != "topic-new" || a.Root != "question" || !slices.Equal(a.IDs, []string{"platform-out-demo-1", "platform-out-demo-2", "platform-out-demo-3"}) {
			t.Fatal(a)
		}
	}
}

func TestTokenModeAndRendering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	check(t, os.WriteFile(path, []byte("fake-token\n"), 0600))
	v, err := readSecret(path)
	check(t, err)
	if v != "fake-token" {
		t.Fatal("wrong token")
	}
	check(t, os.Chmod(path, 0644))
	if _, err = readSecret(path); err == nil {
		t.Fatal("accepted shared token")
	}
	s := (&adapter{}).render("see [worker](thread://fake), ![preview](file:///tmp/example.png), /tmp/private and https://example.invalid/a")
	if strings.Contains(s, "thread://") || strings.Contains(s, "file://") || strings.Contains(s, "/tmp/") || !strings.Contains(s, "https://example.invalid/a") {
		t.Fatal(s)
	}
}

func TestInterleavedSendersAndReplayedNonTrigger(t *testing.T) {
	s := storeFor(t, filepath.Join(t.TempDir(), "spool"))
	now := time.Now()
	old := msg("old", "chat", "topic", "u")
	old.Mention = false
	for _, m := range []incoming{old, msg("first", "chat", "topic", "u"), old, msg("second", "chat", "topic", "v"), msg("third", "chat", "topic", "u")} {
		check(t, s.receive(m, now, time.Second))
	}
	rows, err := s.entries("drafts")
	check(t, err)
	var ids []string
	for _, row := range rows {
		var d draft
		check(t, json.Unmarshal(row.value, &d))
		if len(d.Messages) != 1 {
			t.Fatal(d.Messages)
		}
		ids = append(ids, d.Messages[0].ID)
	}
	if !slices.Equal(ids, []string{"first", "second", "third"}) {
		t.Fatal(ids)
	}
}

func TestOrdinarySendAndSilentFailure(t *testing.T) {
	var sends atomic.Int32
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID      string `json:"receive_id"`
			Key     string `json:"uuid"`
			Content string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/open-apis/im/v1/messages" || r.URL.Query().Get("receive_id_type") != "chat_id" || body.ID != "chat" || body.Key != "out-plain-1" || body.Content != `{"text":"[Local reference omitted]"}` {
			t.Error(r.URL, body)
		}
		sends.Add(1)
		jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "sent"}})
	})
	received := make(chan ack, 3)
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		var a ack
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			t.Error(err)
		}
		received <- a
		w.WriteHeader(200)
	}), "fake-token")
	a := adapter{replyFormat: "text", s: storeFor(t, filepath.Join(t.TempDir(), "state")), p: p, c: c}
	it := item{ID: "out-plain", Kind: "reply", Lease: "lease", Until: time.Now().Add(time.Minute), Target: target{Chat: "chat"}, Content: "thread://fictional"}
	check(t, a.deliver(t.Context(), it))
	if reply := <-received; reply.Status != "sent" || !slices.Equal(reply.IDs, []string{"sent"}) {
		t.Fatal(reply)
	}
	it.ID = "out-silent"
	it.Kind = "turn_failed"
	check(t, a.deliver(t.Context(), it))
	if reply := <-received; reply.Status != "sent" || len(reply.IDs) != 0 {
		t.Fatal(reply)
	}
	it.ID = "out-missing-anchor"
	it.Kind = "reply"
	it.Target.Topic = "example-topic"
	it.Content = "example"
	check(t, a.deliver(t.Context(), it))
	if reply := <-received; reply.Status != "failed" || reply.Retryable {
		t.Fatal(reply)
	}
	if sends.Load() != 1 {
		t.Fatal(sends.Load())
	}
}

func TestInvalidBindingsAndPoisonBatch(t *testing.T) {
	var valid atomic.Bool
	var posts atomic.Int32
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/bindings":
			if valid.Load() {
				io.WriteString(w, `{"bindings":[{"conversation_id":"chat","topic_mode":"shared"}]}`)
			} else {
				io.WriteString(w, `{"bindings":[{}]}`)
			}
		case "/channel/v1/discoveries":
			w.WriteHeader(http.StatusNotFound) // pre-discovery core
		case "/channel/v1/events":
			if posts.Add(1) == 1 {
				w.WriteHeader(413)
			} else {
				io.WriteString(w, `{"status":"ignored","reason":"unbound"}`)
			}
		default:
			t.Error(r.URL.Path)
		}
	}), "fake-token")
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), c: c, p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) { t.Error(r.URL) })}
	now := time.Now()
	for _, m := range []incoming{msg("a", "chat", "", "u"), msg("b", "chat", "", "v"), msg("c", "unbound", "thread", "w")} {
		check(t, a.s.receive(m, now, 0))
	}
	if err := a.inbox(t.Context(), now); err == nil {
		t.Fatal("expected malformed binding error")
	}
	drafts, err := a.s.entries("drafts")
	check(t, err)
	if len(drafts) != 3 {
		t.Fatal("lost draft")
	}
	valid.Store(true)
	check(t, a.inbox(t.Context(), now))
	held, err := a.s.entries("held")
	check(t, err)
	if len(held) != 1 || posts.Load() != 2 {
		t.Fatal("poisoned event blocked next delivery")
	}
	follow := msg("late", "unbound", "thread", "w")
	follow.Mention = false
	check(t, a.s.receive(follow, now, 0))
	drafts, err = a.s.entries("drafts")
	check(t, err)
	if len(drafts) != 0 {
		t.Fatal("retained participation in unbound chat")
	}
}

func TestUnboundDiscoveryWithoutContentFetch(t *testing.T) {
	var bound atomic.Bool
	var posts atomic.Int32
	core := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/bindings":
			if bound.Load() {
				io.WriteString(w, `{"bindings":[{"conversation_id":"room","topic_mode":"shared"}]}`)
			} else {
				io.WriteString(w, `{"bindings":[]}`)
			}
		case "/channel/v1/discoveries":
			body, err := io.ReadAll(r.Body)
			check(t, err)
			if r.Method != "POST" || string(body) != `{"id":"room","kind":"group"}` {
				t.Errorf("unexpected discovery %s %s", r.Method, body)
			}
			if posts.Add(1) == 1 {
				w.WriteHeader(503)
			}
		default:
			t.Errorf("unexpected core request %s", r.URL.Path)
		}
	}), "fake-token")
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected platform fetch: %s", r.URL.Path)
		w.WriteHeader(500)
	}))
	defer platform.Close()
	dir := filepath.Join(t.TempDir(), "spool")
	a := adapter{s: storeFor(t, dir), c: core, p: &feishu{domain: platform.URL, http: platform.Client()}}
	m := msg("private-message", "room", "private-topic", "private-sender")
	m.Type, m.Content, m.Parent = "image", `{"image_key":"private-image"}`, "private-parent"
	now := time.Now()
	check(t, a.s.receive(m, now, 0))
	if err := a.inbox(t.Context(), now); !errors.Is(err, httpFailure(503)) {
		t.Fatal(err)
	}
	drafts, err := a.s.entries("drafts")
	check(t, err)
	if len(drafts) != 0 {
		t.Fatal("unbound content retained for discovery retry")
	}
	check(t, a.s.Close())
	a.s = storeFor(t, dir)
	bound.Store(true)
	check(t, a.inbox(t.Context(), now))
	check(t, a.s.receive(m, now, 0)) // platform redelivery after binding
	check(t, a.inbox(t.Context(), now))
	if posts.Load() != 2 {
		t.Fatal(posts.Load())
	}
	entries, err := a.s.entries("discoveries")
	check(t, err)
	if len(entries) != 0 {
		t.Fatal("acknowledged discovery remained queued")
	}
}

func TestAutoBindBeforeFirstDMAttachment(t *testing.T) {
	var resolves, uploads, events atomic.Int32
	core := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/bindings":
			if r.URL.Query().Get("conversation_id") != "chat" {
				t.Error("unscoped binding request")
			}
			io.WriteString(w, `{"bindings":[],"autobind_revision":"policy"}`)
		case "/channel/v1/resolve":
			body, _ := io.ReadAll(r.Body)
			if !bytes.Contains(body, []byte(`"tenant_key":"tenant"`)) || bytes.Contains(body, []byte("file_key")) {
				t.Errorf("resolve metadata: %s", body)
			}
			if resolves.Add(1) == 1 {
				w.WriteHeader(429)
				return
			}
			io.WriteString(w, `{"topic_mode":"shared"}`)
		case "/channel/v1/attachments":
			if resolves.Load() != 2 {
				t.Error("uploaded before binding")
			}
			uploads.Add(1)
			io.WriteString(w, `{"attachment":{"id":"first-file"}}`)
		case "/channel/v1/events":
			var ev event
			check(t, json.NewDecoder(r.Body).Decode(&ev))
			if !slices.Equal(ev.Messages, []string{"first"}) || !slices.Equal(ev.Attachments, []string{"first-file"}) {
				t.Error(ev)
			}
			events.Add(1)
			io.WriteString(w, `{"status":"accepted"}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}), "fake-token")
	platform := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/im/v1/messages/first/resources/key" {
			t.Error(r.URL)
		}
		io.WriteString(w, "content")
	})
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), p: platform, c: core}
	m := msg("first", "chat", "", "member")
	m.Kind = "direct"
	m.Sender.Tenant = "internal"
	m.Sender.TenantKey = "tenant"
	m.Type = "file"
	m.Content = `{"file_key":"key","file_name":"example.txt"}`
	now := time.Now()
	check(t, a.s.receive(m, now, 0))
	if err := a.inbox(t.Context(), now); !errors.Is(err, httpFailure(429)) {
		t.Fatal(err)
	}
	check(t, a.inbox(t.Context(), now))
	if uploads.Load() != 1 || events.Load() != 1 {
		t.Fatal(uploads.Load(), events.Load())
	}
}

func TestFirstDMWaitsForBindingOrPolicyEdit(t *testing.T) {
	for _, repair := range []string{"bind", "edit"} {
		t.Run(repair, func(t *testing.T) {
			var fixed atomic.Bool
			var resolves, events atomic.Int32
			c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/channel/v1/bindings":
					switch {
					case !fixed.Load():
						io.WriteString(w, `{"bindings":[],"autobind_revision":"old"}`)
					case repair == "bind":
						io.WriteString(w, `{"bindings":[{"conversation_id":"chat","topic_mode":"shared"}]}`)
					default:
						io.WriteString(w, `{"bindings":[],"autobind_revision":"new"}`)
					}
				case "/channel/v1/resolve":
					resolves.Add(1)
					if fixed.Load() {
						io.WriteString(w, `{"topic_mode":"shared"}`)
					} else {
						io.WriteString(w, `{"topic_mode":"","awaiting_binding":true}`)
					}
				case "/channel/v1/events":
					var ev event
					check(t, json.NewDecoder(r.Body).Decode(&ev))
					if ev.Text != "original" || !slices.Equal(ev.Messages, []string{"original"}) {
						t.Error(ev)
					}
					events.Add(1)
					io.WriteString(w, `{"status":"accepted"}`)
				default:
					t.Error(r.URL)
				}
			}), "fake-token")
			dir := filepath.Join(t.TempDir(), "spool")
			a := adapter{s: storeFor(t, dir), c: c, p: testPlatform(t, nil)}
			m := msg("original", "chat", "", "member")
			m.Kind = "direct"
			m.Sender.TenantKey = "tenant"
			now := time.Now()
			check(t, a.s.receive(m, now, 0))
			check(t, a.inbox(t.Context(), now))
			check(t, a.s.Close())
			a.s = storeFor(t, dir)
			check(t, a.inbox(t.Context(), now))
			if resolves.Load() != 1 || events.Load() != 0 {
				t.Fatal(resolves.Load(), events.Load())
			}
			fixed.Store(true)
			check(t, a.inbox(t.Context(), now))
			if events.Load() != 1 {
				t.Fatal(events.Load())
			}
		})
	}
}

func TestDirectTopLevelRouting(t *testing.T) {
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		body := readOutgoing(t, r)
		if body.Thread == nil || !*body.Thread || r.URL.Path != "/open-apis/im/v1/messages/a/reply" {
			t.Error(body, r.URL.Path)
		}
		jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "response", Root: "a", Topic: "thread"}})
	})
	a, receipts := replyAdapter(t, p)
	dm := func(id, root string) incoming {
		m := msg(id, "room", "", "member")
		m.Kind, m.Root, m.Mention = "direct", root, false
		return m
	}
	d := draft{ID: "batch", Messages: []incoming{dm("a", ""), dm("b", "")}}
	shared, err := a.prepare(t.Context(), d, "shared")
	check(t, err)
	if len(shared) != 1 || shared[0].Topic != nil || !slices.Equal(shared[0].Messages, []string{"a", "b"}) {
		t.Fatal(shared)
	}
	d.Messages = append(d.Messages, dm("c", "a"))
	events, err := a.prepare(t.Context(), d, "per_topic")
	check(t, err)
	if len(events) != 1 || !slices.Equal(events[0].Messages, []string{"a", "b", "c"}) || events[0].Reply != "a" {
		t.Fatal(events)
	}
	e := events[0]
	if e.Topic == nil || e.Topic.Root != "a" || e.Topic.QuoteChain || e.Seed == nil {
		t.Fatal(e)
	}
	it := exampleReply()
	it.ConversationKind, it.TopicMode = "direct", "per_topic"
	it.Target.Root, it.Target.Reply = events[0].Topic.Root, events[0].Reply
	check(t, a.deliver(t.Context(), it))
	if got := <-receipts; got.Topic != "thread" || got.Root != "a" {
		t.Fatal(got)
	}
}
