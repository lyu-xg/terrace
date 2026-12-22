package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestProactiveFollowUpWaitsForReceipt(t *testing.T) {
	for _, kind := range []string{"group", "direct"} {
		for _, mode := range []string{"per_topic", "on_reply"} {
			for _, thread := range []string{"topic", ""} {
				t.Run(kind+"-"+mode+"-"+thread, func(t *testing.T) { testFollowUpWaitsForReceipt(t, kind, mode, thread) })
			}
		}
	}
}

func testFollowUpWaitsForReceipt(t *testing.T, kind, mode, thread string) {
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var delivered atomic.Int32
	socket := testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/outbox/out-example/ack":
			close(started)
			<-release
			fmt.Fprint(w, `{"ok":true}`)
		case "/channel/v1/bindings":
			fmt.Fprintf(w, `{"bindings":[{"conversation_id":"room","topic_mode":%q}]}`, mode)
		case "/channel/v1/events":
			delivered.Add(1)
			fmt.Fprint(w, `{"status":"accepted"}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "opening"}})
			return
		}
		fmt.Fprint(w, `{"code":0,"data":{"items":[]}}`)
	})
	a := adapter{p: p, s: storeFor(t, filepath.Join(t.TempDir(), "state")), c: channelClient(socket, "fake-token")}
	it := exampleReply()
	it.ConversationKind, it.TopicMode = kind, mode
	done := make(chan error, 1)
	defer unblock()
	go func() { done <- a.deliver(t.Context(), it) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal("no acknowledgement", err)
	case <-time.After(10 * time.Second):
		t.Fatal("acknowledgement did not start")
	}
	now := time.Now()
	m := msg("early", "room", thread, "member")
	m.Kind, m.Mention, m.Root = kind, false, "opening"
	check(t, a.s.receive(m, now, 0))
	check(t, a.inbox(t.Context(), now))
	if delivered.Load() != 0 {
		t.Fatal("follow-up overtook its opening receipt")
	}
	if wait, err := a.s.awaitingReceipt(draft{Messages: []incoming{m}}, it.Until, mode); wait || err != nil {
		t.Fatal("lost receipt blocked past lease expiry", err)
	}
	unblock()
	check(t, <-done)
	check(t, a.inbox(t.Context(), now))
	if delivered.Load() != 1 {
		t.Fatal("follow-up not delivered after acknowledgement")
	}
}

func TestProactiveGroupFollowUps(t *testing.T) {
	for _, tc := range []struct {
		name, kind, format string
		size               int
		ids                []string
	}{
		{"single", "markdown", "post", 12, []string{"post-out-1"}},
		{"split", "text", "text", segmentBytes + 1, []string{"post-out-1", "post-out-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				body := readOutgoing(t, r)
				if body.Kind != tc.format || body.Receive != "room" || r.URL.Path != "/open-apis/im/v1/messages" {
					t.Error(body.Kind, r.URL.Path)
				}
				jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "post-" + body.UUID}})
			})
			a, receipts := replyAdapter(t, p)
			dir := filepath.Dir(a.s.Path())
			it := item{ID: "out", Kind: "reply", Content: strings.Repeat("a", tc.size), ContentKind: tc.kind, Lease: "lease", Until: time.Now().Add(time.Minute), ConversationKind: "group", Target: target{Chat: "room"}}
			check(t, a.deliver(t.Context(), it))
			got := <-receipts
			if got.Status != "sent" || !slices.Equal(got.IDs, tc.ids) || got.Root != tc.ids[0] || got.PlatformRootID != tc.ids[0] {
				t.Fatal(got)
			}
			check(t, a.s.Close())
			s := storeFor(t, dir)
			for i, root := range tc.ids {
				check(t, s.View(func(tx *bolt.Tx) error {
					for _, key := range []string{"joinedRoot", "repliedChain"} {
						if tx.Bucket([]byte("topics")).Get(tuple("room", key, root)) == nil {
							return fmt.Errorf("missing %s for %s", key, root)
						}
					}
					return nil
				}))
				for _, topic := range []string{fmt.Sprintf("topic-%d", i), ""} {
					m := msg("follow-"+root+topic, "room", topic, "member")
					m.Root, m.Parent, m.Mention = root, root, false
					check(t, s.receive(m, time.Now(), 0))
					check(t, s.View(func(tx *bolt.Tx) error {
						if tx.Bucket([]byte("pendingIDs")).Get([]byte(m.ID)) == nil {
							return fmt.Errorf("follow-up %s was ignored", m.ID)
						}
						return nil
					}))
				}
			}
		})
	}
}

func TestDirectOpeningReceipt(t *testing.T) {
	for _, mode := range []string{"shared", "per_topic"} {
		t.Run(mode, func(t *testing.T) {
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				jsonReply(w, map[string]any{"code": 0, "data": sent{ID: "post"}})
			})
			a, receipts := replyAdapter(t, p)
			it := exampleReply()
			it.ConversationKind, it.TopicMode = "direct", mode
			check(t, a.deliver(t.Context(), it))
			got := <-receipts
			want := ""
			if mode == "per_topic" {
				want = "post"
			}
			if got.Status != "sent" || got.PlatformRootID != want || got.Root != want {
				t.Fatal(got)
			}
		})
	}
}
