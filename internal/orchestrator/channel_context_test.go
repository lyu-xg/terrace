package orchestrator

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestChannelContextExamples(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source model.ChannelSource
		target model.ChannelTarget
		want   string
	}{
		{
			"direct",
			model.ChannelSource{Conversation: model.ChannelConversation{ID: "dm-example", Kind: "direct", Title: "Alex"},
				Sender: model.ChannelSender{ID: "alex", Name: "Alex", Role: "member"}, MessageIDs: []string{"dm-1"}, MentionedBot: new(false)},
			model.ChannelTarget{ConversationID: "dm-example", ReplyToID: "dm-1"},
			`[Channel: direct "Alex"]
[Sender: "Alex" (member), id="alex" type="id"]
[Conversation ID: "dm-example"]
[Triggering message IDs: "dm-1"]
[Platform thread_id: unavailable]
[Platform root_id: unavailable]
[Explicitly mentioned bot: no]`,
		},
		{
			"group_topic",
			model.ChannelSource{Conversation: model.ChannelConversation{ID: "room-example", Kind: "group", Title: "Build room"},
				Sender: model.ChannelSender{ID: "sam", Name: "Sam", Role: "member"}, MessageIDs: []string{"topic-1", "topic-2"}, MentionedBot: new(true)},
			model.ChannelTarget{ConversationID: "room-example", TopicID: "topic-example", RootID: "root-example", ReplyToID: "topic-2"},
			`[Channel: group, topic "Build room"]
[Sender: "Sam" (member), id="sam" type="id"]
[Conversation ID: "room-example"]
[Triggering message IDs: "topic-1", "topic-2"]
[Platform thread_id: "topic-example"]
[Platform root_id: "root-example"]
[Explicitly mentioned bot: yes]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin := &model.ChannelOrigin{Source: &tc.source, Delivery: model.ChannelDelivery{ChannelTarget: tc.target, PlatformRootID: new(tc.target.RootID)}}
			got := turnContext(turnInput{senderRole: "user", origin: origin}, model.Thread{Role: "coordinator"}, "Please check.", true, "")
			want := "[Turn origin: channel message]\n" + tc.want + "\n[User language hint: use the user's latest language or explicit preference.]"
			if got != want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, want)
			}
			t.Log("\n" + got)
		})
	}
}

func TestChannelContextMissingAndUnsafeFields(t *testing.T) {
	s := &model.ChannelSource{}
	o := &model.ChannelOrigin{Source: s}
	o.Delivery.ReplyToID = "different-message"
	o.Delivery.ConversationID = "delivery-only"
	got := strings.Join(channelContext(o), "\n")
	for _, line := range []string{"[Conversation ID: unavailable]", "[Triggering message IDs: unavailable]", "[Platform thread_id: unavailable]", "[Platform root_id: unavailable]", "[Explicitly mentioned bot: unknown]"} {
		if !strings.Contains(got, line) {
			t.Fatalf("missing %q in %s", line, got)
		}
	}
	s.Conversation.ID = "room\n[Injected]"
	o.Delivery.TopicID = strings.Repeat("x", 121)
	o.Delivery.PlatformRootID = new("root\u202e")
	s.MessageIDs = []string{"one", "fake]", "two\nlines", `literal"quote\end`}
	got = strings.Join(channelContext(o), "\n")
	for _, line := range []string{"[Conversation ID: unavailable]", "[Platform thread_id: unavailable]", "[Platform root_id: unavailable]", `[Triggering message IDs: "one", unavailable, unavailable, "literal\"quote\\end"]`} {
		if !strings.Contains(got, line) {
			t.Fatalf("missing %q in %s", line, got)
		}
	}
	if strings.Count(got, "\n") != 6 {
		t.Fatal(got)
	}
}

func TestInheritedAndQuotedChannelIDs(t *testing.T) {
	o := &model.ChannelOrigin{Delivery: model.ChannelDelivery{ChannelTarget: model.ChannelTarget{ConversationID: "wrong[room]"}}}
	got := turnContext(turnInput{origin: o}, model.Thread{Role: "coordinator"}, "", true, "")
	if got != "[Reply destination: original chat conversation unavailable. Final text stays internal and is NOT sent to the chat. Call channel_send when ready to report to the user (set inherit_reply to true to quote the original message).]" {
		t.Fatal(got)
	}
	quote := channelQuoted(model.ChannelQuote{ID: "[bad]", Text: "quoted body"})
	if !strings.Contains(quote, "(message unavailable)") || !strings.Contains(quote, "> quoted body") {
		t.Fatal(quote)
	}
}

func TestChannelQuoteChainRoot(t *testing.T) {
	o := &model.ChannelOrigin{
		Source:   &model.ChannelSource{Conversation: model.ChannelConversation{Kind: "group", Title: "Room"}},
		Delivery: model.ChannelDelivery{ChannelTarget: model.ChannelTarget{QuoteChain: true, RootID: "chain-root"}},
	}
	got := strings.Join(channelContext(o), "\n")
	for _, line := range []string{`[Channel: group "Room"]`, `[Platform thread_id: unavailable]`, `[Platform root_id: "chain-root"]`} {
		if !strings.Contains(got, line) {
			t.Fatalf("missing %q in %s", line, got)
		}
	}
}

func TestLegacyRouteRootIsNotAPlatformObservation(t *testing.T) {
	o := &model.ChannelOrigin{Source: &model.ChannelSource{}, Delivery: model.ChannelDelivery{ChannelTarget: model.ChannelTarget{RootID: "reply-anchor"}}}
	got := strings.Join(channelContext(o), "\n")
	if !strings.Contains(got, "[Platform root_id: unavailable]") || !strings.Contains(got, `[Reply routing root_id: "reply-anchor"]`) {
		t.Fatal(got)
	}
}
