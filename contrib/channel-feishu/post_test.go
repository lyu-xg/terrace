package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const exampleMention = `<at user_id="ou_example123">Example</at>`

type outgoingRequest struct {
	Kind          string `json:"msg_type"`
	Receive       string `json:"receive_id"`
	Thread        *bool  `json:"reply_in_thread"`
	UUID, Content string
}

func readOutgoing(t *testing.T, r *http.Request) outgoingRequest {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	var v outgoingRequest
	if err != nil || json.Unmarshal(raw, &v) != nil || len(raw) > 30000 {
		t.Errorf("invalid request (%d bytes): %v", len(raw), err)
	}
	return v
}

func replyAdapter(t *testing.T, p *feishu) (*adapter, <-chan ack) {
	receipts := make(chan ack, 8)
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		var v ack
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		receipts <- v
	}), "fake-token")
	return &adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), c: c, p: p}, receipts
}

func exampleReply() item {
	return item{ID: "out-example", Kind: "reply", Content: "**Hello** " + exampleMention, Target: target{Chat: "room"}, Lease: "lease", Until: time.Now().Add(time.Minute)}
}

func TestReplyFormatsAndRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, kind, format string
		target             target
		parent             string
		thread             bool
	}{
		{"direct", "direct", "", target{Chat: "room"}, "", false},
		{"group", "group", "post", target{Chat: "room"}, "", false},
		{"quoted", "group", "post", target{Chat: "room", Reply: "parent", Root: "root", QuoteChain: true}, "parent", false},
		{"topic", "group", "post", target{Chat: "room", Reply: "parent", Root: "root", Topic: "topic"}, "parent", true},
		{"start topic", "group", "post", target{Chat: "room", Root: "root"}, "root", true},
		{"plain", "direct", "text", target{Chat: "room", Reply: "parent"}, "parent", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := exampleReply()
			it.Target, it.ConversationKind = tc.target, tc.kind
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				v := readOutgoing(t, r)
				if tc.parent == "" {
					if r.URL.RequestURI() != "/open-apis/im/v1/messages?receive_id_type=chat_id" || v.Receive != "room" || v.Thread != nil {
						t.Error(r.URL, v)
					}
				} else if r.URL.Path != "/open-apis/im/v1/messages/"+tc.parent+"/reply" || v.Receive != "" || v.Thread == nil || *v.Thread != tc.thread {
					t.Error(r.URL, v)
				}
				if tc.format == "text" {
					var body struct{ Text string }
					if v.Kind != "text" || json.Unmarshal([]byte(v.Content), &body) != nil || body.Text != it.Content {
						t.Error(v)
					}
				} else {
					var body map[string]messageBody
					if v.Kind != "post" || json.Unmarshal([]byte(v.Content), &body) != nil {
						t.Error(v)
					}
					rows := body["zh_cn"].Content
					if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].Tag != "md" || rows[0][0].Text != it.Content {
						t.Error(v)
					}
				}
				io.WriteString(w, `{"code":0,"data":{"message_id":"sent"}}`)
			})
			a, acks := replyAdapter(t, p)
			a.replyFormat = tc.format
			check(t, a.deliver(t.Context(), it))
			if v := <-acks; v.Status != "sent" || !slices.Equal(v.IDs, []string{"sent"}) {
				t.Fatal(v)
			}
		})
	}
}

func TestPostRejectionReplay(t *testing.T) {
	it := exampleReply()
	it.Target.Reply = "parent"
	var count atomic.Int32
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		v := readOutgoing(t, r)
		if v.UUID != "out-example-1" || r.URL.Path != "/open-apis/im/v1/messages/parent/reply" {
			t.Error(v, r.URL)
		}
		n := count.Add(1)
		if n == 1 {
			if v.Kind != "post" {
				t.Error(v)
			}
			w.WriteHeader(400)
			io.WriteString(w, `{"code":230001}`)
			return
		}
		var body struct{ Text string }
		if v.Kind != "text" || json.Unmarshal([]byte(v.Content), &body) != nil || body.Text != it.Content {
			t.Error(v)
		}
		if n == 2 {
			w.WriteHeader(503)
			return
		}
		io.WriteString(w, `{"code":0,"data":{"message_id":"sent"}}`)
	})
	a, acks := replyAdapter(t, p)
	check(t, a.deliver(t.Context(), it))
	if v := <-acks; !v.Retryable || count.Load() != 2 {
		t.Fatal(v)
	}
	it.Lease = "next"
	check(t, a.deliver(t.Context(), it))
	if v := <-acks; v.Status != "sent" || count.Load() != 3 || len(v.IDs) != 1 {
		t.Fatal(v)
	}
}

type timeoutTransport struct{ calls atomic.Int32 }

func (tr *timeoutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	tr.calls.Add(1)
	r.Body.Close()
	return nil, context.DeadlineExceeded
}

func TestPostTimeout(t *testing.T) {
	tr := new(timeoutTransport)
	p := &feishu{domain: "https://example.invalid", token: "example", expires: time.Now().Add(time.Minute), http: &http.Client{Transport: tr}}
	a, acks := replyAdapter(t, p)
	check(t, a.deliver(t.Context(), exampleReply()))
	if v := <-acks; !v.Retryable || tr.calls.Load() != 1 {
		t.Fatal(v, tr.calls.Load())
	}
	for _, err := range []error{platformError{500, 230001}, platformError{429, 230025}, platformError{400, 230022}, tokenFailure{platformError{400, 230001}}, io.ErrUnexpectedEOF} {
		if rejectedPost(err) {
			t.Error(err)
		}
	}
	if !rejectedPost(platformError{200, 230025}) {
		t.Error("expected length rejection")
	}
}

func TestPostSegments(t *testing.T) {
	block := "```go\n" + strings.Repeat("example\n", 1500) + "```\n"
	for _, s := range []string{strings.Repeat("a", segmentBytes-1) + exampleMention + exampleMention, strings.Repeat("🌿", 1999) + "\n" + block + "last", strings.Repeat("<&\"\\\x00\n", 3000)} {
		parts := segments(s)
		if len(parts) < 2 || strings.Join(parts, "") != s {
			t.Fatal("lost content")
		}
		for _, part := range parts {
			if !utf8.ValidString(part) || strings.Contains(part, "<at") && !strings.Contains(part, exampleMention) || strings.Contains(part, "```") && !strings.Contains(part, block) {
				t.Fatal("split atomic span")
			}
		}
	}
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		readOutgoing(t, r)
		fmt.Fprint(w, `{"code":0,"data":{"message_id":"sent"}}`)
	})
	for _, s := range []string{"~~~go\n" + strings.Repeat("世界\n", 7000) + "~~~", "~~~go\n" + strings.Repeat("<&\"\\\x00", 4000) + "\n~~~"} {
		parts := segments(s)
		if len(parts) < 2 {
			t.Fatal("oversized post")
		}
		for i, part := range parts {
			if !strings.HasPrefix(part, "~~~go\n") || !strings.HasSuffix(part, "\n~~~") {
				t.Fatal("unbalanced continuation")
			}
			_, err := p.send(t.Context(), target{Chat: "room"}, fmt.Sprintf("out-%d", i), part, true)
			check(t, err)
		}
	}
}
