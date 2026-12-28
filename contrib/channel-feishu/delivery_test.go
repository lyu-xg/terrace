package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"context"
	bolt "go.etcd.io/bbolt"
	"testing"
	"time"
)

func TestMessageContentShapes(t *testing.T) {
	cases := []struct {
		name, kind, content, want string
		files                     []resource
	}{
		{"locale", "post", `{"en_us":{"content":[[{"tag":"text","text":"English"}]]},"zh_cn":{"title":"中文","content":[[{"tag":"img","image_key":"example-image"}]]}}`, "中文\n[image]", []resource{{"example-image", "image", "image"}}},
		{"other locale", "post", `{"ja_jp":{"title":"題"}}`, "題", nil},
		{"media", "post", `{"content":[[{"tag":"media","file_key":"example-video"}]]}`, "[video]", []resource{{"example-video", "file", "video.bin"}}},
		{"emotion", "post", `{"content":[[{"tag":"emotion","emoji_type":"SMILE"}]]}`, "[SMILE]", nil},
		{"unknown tag", "post", `{"content":[[{"tag":"future"}]]}`, "[post]", nil},
		{"blank text", "text", `{"text":" "}`, "[text]", nil},
		{"standalone image", "image", `{"image_key":"example-key"}`, "[image]", []resource{{"example-key", "image", "image"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, files := messageContent(tc.kind, tc.content, nil)
			if got != tc.want || !slices.Equal(files, tc.files) {
				t.Fatalf("got %q %#v", got, files)
			}
		})
	}
}

func TestTopicSeedFetchedOnce(t *testing.T) {
	var gets atomic.Int32
	a := adapter{p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/im/v1/messages/root" {
			t.Error(r.URL.Path)
		}
		gets.Add(1)
		io.WriteString(w, `{"code":0,"data":{"items":[{"message_id":"root","msg_type":"text","body":{"content":"{\"text\":\"@_user_1 root\"}"},"mentions":[{"key":"@_user_1","name":"Demo"}]}]}}`)
	})}
	m := msg("follow", "chat", "topic", "user")
	m.Root = "root"
	m.Parent = m.Root
	events, err := a.prepare(t.Context(), draft{ID: "batch", Messages: []incoming{m}}, "shared")
	check(t, err)
	if gets.Load() != 1 || events[0].Seed.ID != "root" || events[0].Seed.Text != "@Demo root" || len(events[0].Quoted) != 0 {
		t.Fatal(gets.Load(), events[0])
	}
}

func TestTopLevelMentionBeforeAndAfterTopicCreation(t *testing.T) {
	for _, mode := range []string{"per_topic", "shared", "on_reply"} {
		t.Run(mode, func(t *testing.T) {
			var mu sync.Mutex
			var delivered []string
			c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/channel/v1/bindings":
					fmt.Fprintf(w, `{"bindings":[{"conversation_id":"chat","topic_mode":%q}]}`, mode)
				case "/channel/v1/events":
					var ev event
					if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
						t.Error(err)
					}
					mu.Lock()
					delivered = append(delivered, ev.Messages...)
					mu.Unlock()
					io.WriteString(w, `{"status":"accepted"}`)
				default:
					t.Error(r.URL.Path)
				}
			}), "fake-token")
			a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), c: c, p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"code":0,"data":{"items":[]}}`) })}
			root := msg("question", "chat", "", "user")
			root.Root = ""
			follow := msg("early", "chat", "topic", "other")
			follow.Root = root.ID
			follow.Parent = root.ID
			follow.Mention = false
			now := time.Now()
			check(t, a.s.receive(root, now, 0))
			if mode == "on_reply" {
				lateRoot := msg("later-root", "chat", "", "user")
				check(t, a.s.receive(lateRoot, now, 0))
			}
			check(t, a.s.receive(follow, now, 0))
			follow.ID = "early-without-root"
			follow.Root = ""
			check(t, a.s.receive(follow, now, 0))
			follow.Root = root.ID
			check(t, a.inbox(t.Context(), now))
			follow.ID = "late"
			check(t, a.s.receive(follow, now, 0))
			if mode == "on_reply" {
				late := msg("after-freeze", "chat", "later-topic", "other")
				late.Mention, late.Root, late.Parent = false, "later-root", "later-root"
				check(t, a.s.receive(late, now, 0))
			}
			check(t, a.inbox(t.Context(), now))
			// An explicit mention inside the actual topic joins it in either mode.
			follow.ID = "join"
			follow.Mention = true
			check(t, a.s.receive(follow, now, 0))
			follow.ID = "joined"
			follow.Mention = false
			check(t, a.s.receive(follow, now, 0))
			check(t, a.inbox(t.Context(), now))
			want := []string{"question", "join", "joined"}
			if mode == "per_topic" {
				want = []string{"question", "early", "early-without-root", "late", "join", "joined"}
			} else if mode == "on_reply" {
				want = []string{"question", "later-root", "early", "early-without-root", "late", "after-freeze", "join", "joined"}
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(delivered, want) {
				t.Fatal(delivered)
			}
		})
	}
}

func TestTokenErrorsAndRefresh(t *testing.T) {
	var tokens, sends atomic.Int32
	var stage atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			if stage.Load() == 0 {
				w.WriteHeader(400)
				io.WriteString(w, `{"code":99991400}`)
				return
			}
			n := tokens.Add(1)
			fmt.Fprintf(w, `{"code":0,"tenant_access_token":"token-%d","expire":3600}`, n)
		case "/open-apis/im/v1/messages":
			n := sends.Add(1)
			if r.Header.Get("Authorization") != fmt.Sprintf("Bearer token-%d", n) {
				t.Error("stale token")
			}
			if n == 1 {
				w.WriteHeader(400)
				io.WriteString(w, `{"code":99991663}`)
				return
			}
			io.WriteString(w, `{"code":0,"data":{"message_id":"example-sent"}}`)
		}
	}))
	defer srv.Close()
	p := feishu{http: srv.Client(), domain: srv.URL}
	_, err := p.access(t.Context())
	var rate platformError
	if !errors.As(err, &rate) || rate.code != 99991400 || permanent(err) {
		t.Errorf("rate limit: %v", err)
	}
	stage.Store(1)
	_, err = p.send(t.Context(), target{Chat: "chat"}, "out-1", "hello", false)
	if err == nil || permanent(err) {
		t.Fatal(err)
	}
	sent, err := p.send(t.Context(), target{Chat: "chat"}, "out-1", "hello", false)
	check(t, err)
	if sent.ID != "example-sent" || tokens.Load() != 2 {
		t.Fatal(sent, tokens.Load())
	}
}

func TestOutboundUUIDBoundary(t *testing.T) {
	var sends atomic.Int32
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		var b struct{ UUID string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Error(err)
		}
		if len(b.UUID) != 50 || !strings.HasSuffix(b.UUID, "-1") {
			t.Error(b.UUID)
		}
		sends.Add(1)
		io.WriteString(w, `{"code":0,"data":{"message_id":"ok"}}`)
	})
	receipts := make(chan ack, 2)
	a := adapter{replyFormat: "text", s: storeFor(t, filepath.Join(t.TempDir(), "state")), p: p, c: channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		var v ack
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		receipts <- v
	}), "fake-token")}
	it := item{ID: strings.Repeat("x", 48), Lease: "lease", Until: time.Now().Add(time.Minute), Kind: "reply", Content: "hello", Target: target{Chat: "example-chat"}}
	check(t, a.deliver(t.Context(), it))
	if v := <-receipts; v.Status != "sent" {
		t.Fatal(v)
	}
	it.ID += "y"
	check(t, a.deliver(t.Context(), it))
	if v := <-receipts; v.Status != "failed" || v.Retryable {
		t.Fatal(v)
	}
	// The key for part 10 crosses the limit even though part 1 would fit.
	it.ID = strings.Repeat("q", 48)
	it.Content = strings.Repeat("x", segmentBytes*9+1)
	check(t, a.deliver(t.Context(), it))
	if v := <-receipts; v.Status != "failed" || v.Retryable || len(v.IDs) != 0 {
		t.Fatal(v)
	}
	if sends.Load() != 1 {
		t.Fatal(sends.Load())
	}
}

func TestSlashCommandsAndPaths(t *testing.T) {
	in := "Try /help or [docs](/api/foo), GET /api/foo and https://example.invalid/tmp/file. See /home/example/note, [log](/tmp/example) and [artifact](/builds/example/out.log)."
	want := "Try /help or [docs](/api/foo), GET /api/foo and https://example.invalid/tmp/file. See [local path], log and artifact."
	if got := (&adapter{}).render(in); got != want {
		t.Fatal(got)
	}
}

func TestImageUploadAndAttachmentFailures(t *testing.T) {
	for _, tc := range []struct {
		name           string
		platform, core int
		note           string
		retry          bool
	}{
		{"ok", 200, 200, "", false}, {"unsupported", 200, 415, "[attachment unavailable]", false},
		{"core oversized", 200, 413, "[attachment exceeds upload limit]", false},
		{"platform oversized", 413, 0, "[attachment exceeds upload limit]", false},
		{"unauthorized", 200, 401, "", true}, {"forbidden", 200, 403, "", true}, {"busy", 200, 429, "", true}, {"outage", 503, 0, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			png := "\x89PNG\r\n\x1a\nfixture"
			p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/open-apis/im/v1/messages/m/resources/img-example" || r.URL.Query().Get("type") != "image" {
					t.Error(r.URL)
				}
				w.WriteHeader(tc.platform)
				if tc.platform == 200 {
					io.WriteString(w, png)
				}
			})
			c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.core == 0 {
					t.Error("unexpected upload")
					w.WriteHeader(500)
					return
				}
				if r.URL.Query().Get("conversation_id") != "chat" || r.Header.Get("X-Filename") != "image.png" {
					t.Error(r.URL, r.Header.Get("X-Filename"))
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != png {
					t.Error("wrong upload body")
				}
				w.WriteHeader(tc.core)
				if tc.core == 200 {
					io.WriteString(w, `{"attachment":{"id":"example-upload"}}`)
				}
			}), "fake-token")
			a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), c: c, p: p}
			m := incoming{ID: "m", Chat: "chat", Kind: "direct", Sender: sender{ID: "example-person"}, Type: "post", Content: `{"en_us":{"content":[[{"tag":"img","image_key":"img-example"},{"tag":"at","user_id":"@_user_10"}]]}}`, Names: mentionNames{"@_user_10": "Example"}}
			events, err := a.prepare(t.Context(), draft{ID: "b", Messages: []incoming{m}}, "shared")
			if tc.retry {
				if err == nil {
					t.Fatal("transient error discarded")
				}
				return
			}
			check(t, err)
			ev := events[0]
			if tc.note == "" {
				if ev.Text != "[image]@Example" || !slices.Equal(ev.Attachments, []string{"example-upload"}) {
					t.Fatal(ev)
				}
			} else if ev.Text != "[image]@Example "+tc.note || len(ev.Attachments) != 0 {
				t.Fatal(ev)
			}
		})
	}
}

type inspectTransport func(*http.Request) (*http.Response, error)

func (f inspectTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDownloadDeadlineAndCancellation(t *testing.T) {
	var deadline time.Time
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "file") })
	transport := p.http.Transport
	p.http.Timeout = 20 * time.Second
	p.http.Transport = inspectTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/resources/") {
			deadline, _ = r.Context().Deadline()
		}
		return transport.RoundTrip(r)
	})
	_, err := p.resource(t.Context(), "m", resource{"key", "file", "demo.txt"})
	check(t, err)
	if left := time.Until(deadline); left <= 20*time.Second || left > downloadTimeout {
		t.Fatal("download deadline", left)
	}
	if p.http.Timeout != 20*time.Second {
		t.Fatal("regular request timeout changed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	_, err = p.resource(ctx, "m", resource{"key", "file", "demo.txt"})
	check(t, err)
	caller, _ := ctx.Deadline()
	if !deadline.Equal(caller) {
		t.Fatalf("deadline %v, caller %v", deadline, caller)
	}
}

func TestLegacySpoolAndRecentIDLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := storeFor(t, dir)
	check(t, s.Update(func(tx *bolt.Tx) error {
		old, err := tx.CreateBucket([]byte("seen"))
		if err != nil {
			return err
		}
		for _, id := range []string{"draft", "frozen", "held", "done"} {
			if err := old.Put([]byte(id), []byte{1}); err != nil {
				return err
			}
		}
		if err := putJSON(tx.Bucket([]byte("drafts")), []byte("old"), draft{ID: "old", Messages: []incoming{msg("draft", "chat", "", "user")}}); err != nil {
			return err
		}
		for _, bucket := range []string{"frozen", "held"} {
			if err := putJSON(tx.Bucket([]byte(bucket)), []byte("old"), event{Messages: []string{bucket}}); err != nil {
				return err
			}
		}
		return nil
	}))
	check(t, s.Close())
	s = storeFor(t, dir)
	check(t, s.Update(func(tx *bolt.Tx) error {
		if old := tx.Bucket([]byte("seen")); old == nil || old.Get([]byte("done")) == nil || old.Sequence() == 0 {
			t.Fatal("missing legacy grace window")
		}
		for i := 0; i < recentLimit+2; i++ {
			if err := remember(tx, []byte(fmt.Sprintf("%06d", i)), false); err != nil {
				return err
			}
		}
		for i := 0; i < ignoredLimit+1; i++ {
			if err := remember(tx, []byte(fmt.Sprintf("skip-%06d", i)), true); err != nil {
				return err
			}
		}
		return nil
	}))
	check(t, s.View(func(tx *bolt.Tx) error {
		pending := tx.Bucket([]byte("pendingIDs"))
		recent := tx.Bucket([]byte("recentIDs"))
		if recent.Stats().KeyN != recentLimit || tx.Bucket([]byte("recentOrder")).Stats().KeyN != recentLimit || recent.Get([]byte("000001")) != nil || recent.Get([]byte("000002")) == nil {
			t.Fatal("incorrect completed ID retention")
		}
		if tx.Bucket([]byte("ignoredIDs")).Stats().KeyN != ignoredLimit || tx.Bucket([]byte("ignoredOrder")).Stats().KeyN != ignoredLimit {
			t.Fatal("incorrect ignored ID retention")
		}
		for _, id := range []string{"draft", "frozen", "held"} {
			if pending.Get([]byte(id)) == nil {
				t.Fatalf("lost pending pin %q", id)
			}
		}
		return nil
	}))
	check(t, s.receive(msg("done", "chat", "", "user"), time.Now(), 0))
	rows, err := s.entries("drafts")
	check(t, err)
	if len(rows) != 1 {
		t.Fatal("legacy redelivery was queued")
	}
	check(t, s.expireLegacyIDs(time.Now().Add(25*time.Hour)))
	check(t, s.View(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte("seen")) != nil || tx.Bucket([]byte("pendingIDs")).Get([]byte("held")) == nil {
			t.Fatal("incorrect grace expiry")
		}
		return nil
	}))
}

func TestRichTextMentionsPreserveLiteralNodes(t *testing.T) {
	names := mentionNames{"@_user_1": "Name @_user_10", "@_user_10": "Other"}
	content := `{"content":[[{"tag":"at","user_id":"@_user_1"},{"tag":"code_block","text":" @_user_10 "},{"tag":"at","user_name":"Fallback"},{"tag":"text","text":" /help"}]]}`
	got, _ := messageContent("post", content, names)
	if got != "@Name @_user_10 @_user_10 @Fallback /help" {
		t.Fatal(got)
	}
	got, _ = messageContent("text", `{"text":"@_user_1 @_user_10 @_user_100"}`, names)
	if got != "@Name @_user_10 @Other @_user_100" {
		t.Fatal(got)
	}
}

func TestScrubWindowsPathsFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"default", nil, runtime.GOOS == "windows"},
		{"enabled", []string{"-scrub-windows-paths=true"}, true},
		{"disabled", []string{"-scrub-windows-paths=false"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg config
			fs := flag.NewFlagSet("channel-feishu", flag.ContinueOnError)
			cfg.registerFlags(fs)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			if cfg.scrubWindowsPaths != tc.want {
				t.Fatalf("got %v, want %v", cfg.scrubWindowsPaths, tc.want)
			}
		})
	}
}

func TestOutgoingPathScrubbing(t *testing.T) {
	const drive = `D:\share\data\app.db`
	const punctuation = `D:\share\db\、 Z:\share\file， c:/logs/app.log。`
	const links = `[db](D:\share\data\app.db) ![pic](<C:/images/a.png>)`
	const localWant = "[local path] [local path] [local path] [local path] [local path] home log"
	const urlsWant = "db topic https://example.org/tmp/x"
	for _, mode := range []bool{false, true} {
		a := adapter{scrubWindowsPaths: mode, s: storeFor(t, filepath.Join(t.TempDir(), "state"))}
		for _, tc := range []struct{ name, input, keep, scrub string }{
			{"plain", drive, drive, "[local path]"},
			{"code", "`" + drive + "`", "`" + drive + "`", "`[local path]`"},
			{"punctuation", punctuation, punctuation, "[local path] [local path]， [local path]。"},
			{"links", links, links, "db pic"},
			{"local", `/home/a /Users/b /etc/c /tmp/d ~/e [home](~/f) [log](/tmp/g)`, localWant, localWant},
			{"urls", `[db](file:///D:/db) [topic](thread://id) https://example.org/tmp/x file:///C:/foo thread://id`, urlsWant, urlsWant},
		} {
			want := tc.keep
			if mode {
				want = tc.scrub
			}
			p, err := a.outgoing(item{ID: tc.name, Kind: "reply", Content: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(p.Parts, []string{want}) {
				t.Errorf("%s scrub=%v got %q, want %q", tc.name, mode, p.Parts, want)
			}
		}
	}
}
