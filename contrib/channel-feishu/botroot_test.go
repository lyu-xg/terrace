package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	im "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

// rootPlatform serves GET im/v1/messages/<root> with the given sender, or a
// platform error when sender is empty.
func rootPlatform(t *testing.T, root, senderID, senderType string, calls *atomic.Int32) *feishu {
	return testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/open-apis/im/v1/messages/"+root {
			t.Error(r.Method, r.URL.Path)
			return
		}
		calls.Add(1)
		if senderID == "" {
			w.WriteHeader(500)
			io.WriteString(w, `{"code":99991400}`)
			return
		}
		jsonReply(w, map[string]any{"code": 0, "data": map[string]any{"items": []any{map[string]any{
			"message_id": root, "msg_type": "text", "body": map[string]any{"content": `{"text":"proactive"}`},
			"sender": map[string]any{"id": senderID, "id_type": "app_id", "sender_type": senderType},
		}}}})
	})
}

func topicReply(id, thread, root string) *im.P2MessageReceiveV1Data {
	e := received(id, "group", thread)
	e.Message.RootId = &root
	e.Message.ParentId = &root
	return e
}

func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func drafts(t *testing.T, s *spool) []incoming {
	t.Helper()
	ds, err := s.entries("drafts")
	check(t, err)
	var out []incoming
	for _, e := range ds {
		var d draft
		check(t, json.Unmarshal(e.value, &d))
		out = append(out, d.Messages...)
	}
	return out
}

func TestUnmentionedReplyUnderBotRoot(t *testing.T) {
	for _, tc := range []struct {
		name, senderID, senderType string
		want                       bool
	}{
		{"app id", "fake-app", "app", true},
		{"bot open id", "fake-bot", "app", true},
		{"other app", "other-app", "app", false},
		{"person", "someone", "user", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := storeFor(t, filepath.Join(t.TempDir(), "state"))
			p := rootPlatform(t, "bot-root", tc.senderID, tc.senderType, &calls)
			check(t, p.receive(t.Context(), s, 0, topicReply("first", "omt-topic", "bot-root")))
			check(t, p.receive(t.Context(), s, 0, topicReply("second", "omt-topic", "bot-root")))
			got := drafts(t, s)
			if tc.want != (len(got) == 2) || (!tc.want && len(got) != 0) {
				t.Fatalf("drafts %v, want delivered=%t", got, tc.want)
			}
			// The second reply hits the joined topic or the cached negative answer.
			if calls.Load() != 1 {
				t.Fatalf("root lookups %d, want 1", calls.Load())
			}
			if tc.want {
				a := adapter{s: s, p: p}
				events, err := a.prepare(t.Context(), draft{ID: "batch", Messages: got}, "per_topic")
				check(t, err)
				ev := events[0]
				if len(events) != 1 || ev.Topic == nil || ev.Topic.ID != "omt-topic" || ev.Topic.Root != "bot-root" || ev.Topic.QuoteChain || ev.Seed == nil || ev.Seed.Text != "proactive" {
					t.Fatal(events)
				}
			}
		})
	}
}

func TestUnmentionedQuoteReplyUnderBotRoot(t *testing.T) {
	var calls atomic.Int32
	s := storeFor(t, filepath.Join(t.TempDir(), "state"))
	p := rootPlatform(t, "bot-root", "fake-app", "app", &calls)
	check(t, p.receive(t.Context(), s, 0, topicReply("quote", "", "bot-root")))
	got := drafts(t, s)
	if len(got) != 1 || got[0].Thread != "" || got[0].Root != "bot-root" {
		t.Fatal(got)
	}
	a := adapter{s: s, p: p}
	events, err := a.prepare(t.Context(), draft{ID: "batch", Messages: got}, "shared")
	check(t, err)
	if events[0].Topic == nil || !events[0].Topic.QuoteChain || events[0].Topic.Root != "bot-root" {
		t.Fatal(events[0].Topic)
	}
}

func TestBotRootLookupFailureDropsAndLogs(t *testing.T) {
	buf := captureLog(t)
	var calls atomic.Int32
	s := storeFor(t, filepath.Join(t.TempDir(), "state"))
	p := rootPlatform(t, "bot-root", "", "", &calls)
	check(t, p.receive(t.Context(), s, 0, topicReply("first", "omt-topic", "bot-root")))
	if got := drafts(t, s); len(got) != 0 {
		t.Fatal(got)
	}
	if !strings.Contains(buf.String(), "dropping unmentioned reply first: root bot-root sender lookup failed") {
		t.Fatalf("missing log line: %q", buf.String())
	}
	// Failures are not cached, so a later reply asks again.
	check(t, p.receive(t.Context(), s, 0, topicReply("second", "omt-topic", "bot-root")))
	if calls.Load() != 2 {
		t.Fatalf("root lookups %d, want 2", calls.Load())
	}
}

func TestJoinedTopicSkipsRootLookup(t *testing.T) {
	var calls atomic.Int32
	s := storeFor(t, filepath.Join(t.TempDir(), "state"))
	check(t, s.receive(msg("join", "room", "omt-topic", "first"), time.Now(), 0)) // @mention joins the topic
	p := rootPlatform(t, "root-omt-topic", "someone", "user", &calls)
	check(t, p.receive(t.Context(), s, 0, topicReply("follow", "omt-topic", "root-omt-topic")))
	if calls.Load() != 0 || len(drafts(t, s)) != 2 {
		t.Fatal(calls.Load(), drafts(t, s))
	}
}

func TestRootCacheBoundAndTTL(t *testing.T) {
	var c rootCache
	now := time.Now()
	c.put("old", true, now)
	if bot, ok := c.get("old", now.Add(rootCacheTTL-time.Second)); !ok || !bot {
		t.Fatal("fresh entry missing")
	}
	if _, ok := c.get("old", now.Add(rootCacheTTL)); ok {
		t.Fatal("expired entry served")
	}
	for i := range rootCacheSize + 1 {
		c.put(string(rune('a'+i%26))+strings.Repeat("x", i/26), false, now)
	}
	if c.order.Len() != rootCacheSize || len(c.items) != rootCacheSize {
		t.Fatal(c.order.Len(), len(c.items))
	}
	if _, ok := c.get("a", now); ok {
		t.Fatal("least recently used entry kept")
	}
}
