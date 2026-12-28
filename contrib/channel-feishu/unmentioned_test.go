package main

import (
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	im "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestUnmentionedGroupsFlag(t *testing.T) {
	for _, tc := range []struct {
		raw                           string
		first, second, other, invalid bool
	}{
		{"", false, false, false, false},
		{" , , ", false, false, false, false},
		{"*", true, true, true, false},
		{" * ", true, true, true, false},
		{" oc_first, ,oc_second, ", true, true, false, false},
		{"oc_first, *", false, false, false, true},
		{"*,oc_first", false, false, false, true},
		{"oc_*", false, false, false, true},
		{"oc_first oc_second", false, false, false, true},
	} {
		var cfg config
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		cfg.registerFlags(fs)
		err := fs.Parse([]string{"-unmentioned-groups", tc.raw})
		g := cfg.unmentionedGroups
		if (err != nil) != tc.invalid || g.allows("oc_first") != tc.first || g.allows("oc_second") != tc.second || g.allows("oc_other") != tc.other {
			t.Errorf("%q: filter=%v err=%v", tc.raw, g, err)
		}
	}
}

func TestUnmentionedGroupDelivery(t *testing.T) {
	self := &im.MentionEvent{Id: &im.UserId{OpenId: new("fake-bot")}, MentionedType: new("bot")}
	human := &im.MentionEvent{Key: new("@_user_1"), Id: &im.UserId{OpenId: new("fake-person")}, MentionedType: new("user")}
	bot := &im.MentionEvent{Id: &im.UserId{OpenId: new("other-bot")}, MentionedType: new("bot")}
	all := &im.MentionEvent{Key: new("@_all")}
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/im/v1/messages/root" {
			t.Error(r.URL.Path)
		}
		io.WriteString(w, `{"code":0,"data":{"items":[{"message_id":"root","msg_type":"text","body":{"content":"{\"text\":\"seed\"}"}}]}}`)
	})
	for _, filter := range []string{"room", "*", "other-room"} {
		for _, tc := range []struct {
			name, thread, root, text string
			mentions                 []*im.MentionEvent
			want                     string
		}{
			{"plain", "", "", "", nil, "false"},
			{"quote", "", "root", "", nil, "false"},
			{"topic", "thread", "root", "", nil, "false"},
			{"human", "", "", "@_user_1 hello", []*im.MentionEvent{human}, "false"},
			{"broadcast", "", "", "@_all hello", []*im.MentionEvent{all}, "false"},
			{"broadcast text", "", "", "@_all hello", nil, "false"},
			{"unresolved", "", "", "@_user_1 hello", nil, "null"},
			{"self and human", "", "", "@_user_1 hello", []*im.MentionEvent{self, human}, "true"},
			{"other bot", "", "", "", []*im.MentionEvent{bot}, "drop"},
			{"both bots", "", "", "", []*im.MentionEvent{self, bot}, "drop"},
			{"app", "", "", "", []*im.MentionEvent{self}, "drop"},
		} {
			t.Run(filter+"/"+tc.name, func(t *testing.T) {
				s := storeFor(t, filepath.Join(t.TempDir(), "state"))
				check(t, s.unmentionedGroups.set(filter))
				e := received("message", "group", tc.thread)
				if tc.root != "" {
					e.Message.RootId, e.Message.ParentId = &tc.root, &tc.root
				}
				if tc.text != "" {
					e.Message.Content = new(`{"text":"` + tc.text + `"}`)
				}
				if tc.name == "app" {
					e.Sender.SenderType = new("app")
				}
				e.Message.Mentions = tc.mentions
				check(t, p.receive(s, 0, e))
				rows, err := s.entries("drafts")
				check(t, err)
				if tc.want == "drop" || filter == "other-room" && tc.want != "true" {
					if len(rows) != 0 {
						t.Fatal("unexpected draft")
					}
					return
				}
				if len(rows) != 1 {
					t.Fatal("draft count", len(rows))
				}
				var d draft
				check(t, json.Unmarshal(rows[0].value, &d))
				if len(d.Messages) != 1 || d.Messages[0].RequiresPerTopic {
					t.Fatal(d)
				}
				a := adapter{s: s, p: p}
				for _, mode := range []string{"shared", "on_reply", "per_topic"} {
					events, err := a.prepare(t.Context(), d, mode)
					check(t, err)
					if len(events) != 1 {
						t.Fatal(mode, events)
					}
					ev := events[0]
					got, err := json.Marshal(ev.MentionedBot)
					check(t, err)
					if string(got) != tc.want {
						t.Errorf("%s: mentioned_bot=%s, want %s", mode, got, tc.want)
					}
					if tc.root == "" && (ev.Topic != nil) != (mode == "per_topic") {
						t.Error(mode, ev.Topic)
					}
					if tc.root != "" && (ev.Topic == nil || ev.Topic.Root != tc.root || ev.Topic.ID != tc.thread || ev.Topic.QuoteChain != (tc.thread == "")) {
						t.Error(mode, ev.Topic)
					}
				}
			})
		}
	}
}

func TestUnmentionedGroupDebounceAndCleanup(t *testing.T) {
	for _, state := range []string{"bound", "unbound", "unbound at delivery"} {
		t.Run(state, func(t *testing.T) {
			c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/channel/v1/bindings":
					if state == "unbound" {
						io.WriteString(w, `{"bindings":[]}`)
						return
					}
					io.WriteString(w, `{"bindings":[{"conversation_id":"room","topic_mode":"shared"}]}`)
				case "/channel/v1/discoveries":
					body, err := io.ReadAll(r.Body)
					if err != nil || state != "unbound" || string(body) != `{"id":"room","kind":"group"}` {
						t.Error(string(body), err)
					}
				case "/channel/v1/events":
					var ev event
					if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
						t.Error(err)
					}
					if state == "unbound" || len(ev.Messages) != 2 || ev.Messages[0] != "first" || ev.Messages[1] != "second" || ev.MentionedBot == nil || *ev.MentionedBot {
						t.Error(ev)
					}
					if state == "unbound at delivery" {
						io.WriteString(w, `{"status":"ignored","reason":"unbound"}`)
						return
					}
					io.WriteString(w, `{"status":"accepted"}`)
				default:
					t.Error(r.URL.Path)
				}
			}), "fake-token")
			s := storeFor(t, filepath.Join(t.TempDir(), "state"))
			check(t, s.unmentionedGroups.set("*"))
			a := adapter{s: s, p: testPlatform(t, nil), c: c}
			count := func(bucket string, want int) {
				t.Helper()
				rows, err := s.entries(bucket)
				check(t, err)
				if len(rows) != want {
					t.Errorf("%s: got %d, want %d", bucket, len(rows), want)
				}
			}
			for _, id := range []string{"first", "first", "second"} {
				check(t, a.p.receive(s, time.Minute, received(id, "group", "")))
			}
			count("open", 1)
			count("drafts", 1)
			count("pendingIDs", 2)
			check(t, a.inbox(t.Context(), time.Now().Add(2*time.Minute)))
			check(t, a.p.receive(s, 0, received("first", "group", "")))
			for _, bucket := range []string{"open", "drafts", "pendingIDs", "frozen", "held", "topics", "discoveries", "uploads"} {
				count(bucket, 0)
			}
			if state == "unbound" {
				count("ignoredIDs", 2)
			} else {
				count("recentIDs", 2)
			}
		})
	}
}
