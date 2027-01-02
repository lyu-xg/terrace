package db

import (
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestPeerAnswerLink(t *testing.T) {
	for _, mode := range []string{"direct", "same project", "synthesis", "notify", "failed", "other thread", "user", "outbound"} {
		t.Run(mode, func(t *testing.T) {
			d := openTestDB(t)
			_, a := createProject(t, d)
			_, b, err := d.CreateProject(model.Project{Name: "Project B", WorkspacePath: t.TempDir()})
			check(t, err)
			if mode == "same project" {
				a, err = d.CreateThread(model.Thread{ProjectID: b.ProjectID, Role: "coordinator", Title: "Ops"})
				check(t, err)
			}
			sent, err := d.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "When?", Cause: model.NewRoutingCause(), Notify: mode == "notify"})
			check(t, err)
			leg := onlyDelivery(t, d, b.ID)
			check(t, d.StartPeerDelivery(leg))
			finish := func(p model.PeerDelivery, m model.Message) *model.PeerCompletion {
				t.Helper()
				answer, err := d.CreateMessage(m, nil)
				check(t, err)
				result := &model.PeerCompletion{Delivery: p, Body: m.Content, LinkAnswer: mode != "failed"}
				check(t, d.UpdateMessage(answer.ID, model.MessagePatch{PeerCompletion: result}))
				stored, err := d.GetThreadMessage(m.ThreadID, answer.ID)
				check(t, err)
				if result.AnswerPeer == nil {
					equal(t, stored.Peer, nil)
				} else {
					equal(t, stored.Peer.Kind, "reply")
					equal(t, stored.Peer.State, "delivered")
					equal(t, stored.Peer.ProjectID, result.AnswerPeer.ProjectID)
					equal(t, stored.Peer.ThreadID, result.Receipt.ThreadID)
					equal(t, stored.Peer.MessageID, result.Receipt.ID)
					equal(t, result.Receipt.Peer.MessageID, answer.ID)
				}
				return result
			}
			m := model.Message{ThreadID: b.ID, Role: "assistant", Content: "Friday"}
			switch mode {
			case "synthesis":
				_, c := createProject(t, d)
				_, err := d.SendPeerMessage(*b, model.PeerSend{Caller: &leg, Cause: leg.TurnCause(), To: c.ID, TargetID: c.ID, Body: "Check"})
				check(t, err)
				child := onlyDelivery(t, d, c.ID)
				check(t, d.StartPeerDelivery(child))
				interim := finish(leg, model.Message{ThreadID: b.ID, Role: "assistant", Content: "Checking"})
				equal(t, interim.Receipt, nil)
				equal(t, interim.AnswerPeer, nil)
				finish(child, model.Message{ThreadID: c.ID, Role: "assistant", Content: "Confirmed"})
				leg = onlyDelivery(t, d, b.ID)
				check(t, d.StartPeerDelivery(leg))
			case "other thread":
				m.ThreadID = a.ID
			case "user":
				m.Role = "user"
			case "outbound":
				m.ChannelOrigin = &model.ChannelOrigin{Outbound: &model.ChannelOutbound{Mode: "reply"}}
			}
			result := finish(leg, m)
			if mode != "direct" && mode != "same project" && mode != "synthesis" {
				equal(t, result.AnswerPeer, nil)
				return
			}
			ref := result.AnswerPeer
			if ref == nil {
				t.Fatal("missing delivered answer link")
			}
			if mode == "same project" {
				equal(t, ref.To, "Project B/"+a.Handle)
			}
			equal(t, ref.ProjectID, a.ProjectID)
			equal(t, ref.ThreadID, a.ID)
			equal(t, ref.MessageID, sent[0].ID+"_reply")
			equal(t, ref.From, sent[0].Peer.To)
			equal(t, ref.To, sent[0].Peer.From)
		})
	}
}
