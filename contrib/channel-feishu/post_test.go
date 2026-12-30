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

func checkPostMarkdown(t *testing.T, v outgoingRequest, want string) {
	t.Helper()
	var body map[string]messageBody
	if v.Kind != "post" || json.Unmarshal([]byte(v.Content), &body) != nil {
		t.Error(v)
		return
	}
	rows := body["zh_cn"].Content
	if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].Tag != "md" || rows[0][0].Text != want {
		t.Error(v)
	}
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
			it.Content += " **$100**"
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
					checkPostMarkdown(t, v, "**Hello** "+exampleMention+` **\$100**`)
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
	for _, code := range []int{230001, 230025} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			it := exampleReply()
			it.ID = strings.Repeat("a", 47)
			it.Content = "- Item (4 x $25): about **$100**"
			it.Target.Reply = "parent"
			postUUID := it.ID + "-1"
			textUUID := postUUID + "t"
			var count atomic.Int32
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				v := readOutgoing(t, r)
				if r.URL.Path != "/open-apis/im/v1/messages/parent/reply" {
					t.Error(r.URL)
				}
				n := count.Add(1)
				if n == 1 {
					checkPostMarkdown(t, v, `- Item (4 x \$25): about **\$100**`)
					if v.UUID != postUUID {
						t.Error(v)
					}
					w.WriteHeader(400)
					fmt.Fprintf(w, `{"code":%d}`, code)
					return
				}
				var body struct{ Text string }
				if v.Kind != "text" || v.UUID != textUUID || len(v.UUID) != 50 ||
					json.Unmarshal([]byte(v.Content), &body) != nil || body.Text != it.Content {
					t.Error(v)
				}
				if n == 2 {
					// Simulate Feishu receiving the fallback but losing its response.
					panic(http.ErrAbortHandler)
				}
				io.WriteString(w, `{"code":0,"data":{"message_id":"sent"}}`)
			})
			a, acks := replyAdapter(t, p)
			check(t, a.deliver(t.Context(), it))
			if v := <-acks; !v.Retryable || count.Load() != 2 {
				t.Fatal(v)
			}

			dir := filepath.Dir(a.s.Path())
			check(t, a.s.Close())
			restarted := &adapter{s: storeFor(t, dir), c: a.c, p: p}
			it.Lease = "next"
			pending, err := restarted.outgoing(it)
			check(t, err)
			if !pending.Fallback || !slices.Equal(pending.Parts, []string{it.Content}) {
				t.Fatal(pending)
			}
			check(t, restarted.deliver(t.Context(), it))
			if v := <-acks; v.Status != "sent" || count.Load() != 3 || !slices.Equal(v.IDs, []string{"sent"}) {
				t.Fatal(v)
			}
		})
	}
}

func TestPostUUIDLimitReservesFallback(t *testing.T) {
	it := exampleReply()
	it.ID = strings.Repeat("a", 48)
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("sent a post without room for its fallback UUID")
		w.WriteHeader(400)
	})
	a, acks := replyAdapter(t, p)
	check(t, a.deliver(t.Context(), it))
	if v := <-acks; v.Status != "failed" || v.Retryable || v.Error != "segment id exceeds platform uuid limit" {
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

func TestPostDenseCurrency(t *testing.T) {
	// The second input fits the 8 KB target, but exceeds 30 KB on the wire
	// once the added backslashes and ampersands are JSON-encoded twice.
	for _, s := range []string{strings.Repeat("$1 ", 4000), strings.Repeat("$1&", 2500)} {
		parts := checkedParts(t, s)
		if len(parts) < 2 || strings.Join(parts, "") != s {
			t.Fatal("expected a lossless split")
		}
		for i, part := range parts {
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				checkPostMarkdown(t, readOutgoing(t, r), strings.ReplaceAll(part, "$", `\$`))
				io.WriteString(w, `{"code":0,"data":{"message_id":"sent"}}`)
			})
			_, err := p.send(t.Context(), target{Chat: "room"}, fmt.Sprintf("out-%d", i), part, true)
			check(t, err)
		}
	}
}

func TestPostSegmentsBetweenLargeFences(t *testing.T) {
	const open = "```go\n"
	const closeFence = "```"
	for _, lines := range []int{1000, 4500} {
		t.Run(fmt.Sprint(lines), func(t *testing.T) {
			first := strings.Repeat("exampleA\n", lines)
			second := strings.Repeat("exampleB\n", lines)
			if lines == 4500 {
				// A full blank chunk still belongs to the code inside its fence.
				second = strings.Repeat(" ", segmentBytes-1) + "\n" + second
			}
			s := open + first + closeFence + "\n\n \t\n" + open + second + closeFence
			var body strings.Builder
			for _, part := range segments(s) {
				if strings.TrimSpace(part) == "" {
					t.Fatal("standalone whitespace segment")
				}
				content, opened := strings.CutPrefix(part, open)
				content, closed := strings.CutSuffix(strings.TrimSuffix(content, "\n"), closeFence)
				if !opened || !closed || !strings.HasSuffix(content, "\n") {
					t.Fatal("unbalanced fence")
				}
				body.WriteString(content)
			}
			if body.String() != first+second {
				t.Fatal("fenced code changed")
			}
		})
	}
}
