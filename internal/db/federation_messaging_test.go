package db

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestFederationDraftIntegrity(t *testing.T) {
	d := openTestDB(t)
	peer, link := federationFixture(t, d, "bob")
	actor := model.ApprovalActor{Name: "Alice", Subject: "owner", FederationEnabled: true}
	m, err := d.CreateMessage(model.Message{ThreadID: link.ThreadID, Role: "assistant"}, nil)
	check(t, err)
	draft, err := d.DraftFederationMessage(fedExchange(link, ""), m.ID, nil, true)
	check(t, err)
	_, err = d.conn.Exec("UPDATE federation_exchanges SET payload_body='changed' WHERE id=?", draft.Exchange.ID)
	check(t, err)
	_, _, _, err = d.DecideApproval(link.ThreadID, draft.Approval.ID, "approved", true, actor)
	equal(t, err, model.ErrApprovalConflict)
	rules, err := d.ListApprovalRules(link.ProjectID)
	check(t, err)
	equal(t, len(rules), 0)
	check(t, d.UpdateFederationPeerState(peer.ID, "paused"))
	_, _, _, err = d.DecideApproval(link.ThreadID, draft.Approval.ID, "denied", false, actor)
	check(t, err)
	locked, err := d.GetFederationExchange(peer.ID, draft.Exchange.ID)
	check(t, err)
	equal(t, locked.State, "denied")
	check(t, d.UpdateFederationPeerState(peer.ID, "active"))
	for _, state := range []string{"expired", "failed", "denied"} {
		e, err := d.CreateFederationExchange(fedExchange(link, "queued_outbound"))
		check(t, err)
		check(t, d.UpdateFederationPeerState(peer.ID, "paused"))
		equal(t, d.UpdateFederationExchange(*e, "sent_awaiting_reply", 1, time.Time{}, ""), model.ErrFederationConflict)
		check(t, d.UpdateFederationExchange(*e, state, 0, time.Time{}, ""))
		check(t, d.UpdateFederationPeerState(peer.ID, "active"))
	}
}

func TestFederationReplyApprovalFloor(t *testing.T) {
	for _, tc := range []struct{ policy, floor, want string }{
		{"auto_allow_all", "", "reply_queued_outbound"},
		{"auto_allow_all", model.ApprovalFloorScheduled, "awaiting_reply_approval"},
		{"auto_allow_replies", "", "reply_queued_outbound"},
		{"auto_allow_replies", model.ApprovalFloorScheduled, "awaiting_reply_approval"},
		{"require_approval", "", "awaiting_reply_approval"},
	} {
		t.Run(tc.policy+"/"+tc.floor, func(t *testing.T) {
			d := openTestDB(t)
			_, l := federationFixture(t, d, "bob")
			l.ReplyPolicy = tc.policy
			allow := true
			actor := model.ApprovalActor{Name: "Reviewer", Subject: "sso:fixture", FederationEnabled: true}
			check(t, d.UpdateFederationLinkWithPolicy(*l, &allow, actor))
			input := queueFederationInput(t, d, l, "inbound", "ask")
			received, err := d.CreateMessage(*input, []string{input.ID})
			check(t, err)
			if !received.Cause.IsExternal() {
				t.Fatal("missing external cause")
			}
			msg, err := d.CreateMessage(model.Message{ThreadID: l.ThreadID, Role: "assistant", Cause: received.Cause.WithApprovalFloor(tc.floor)}, nil)
			check(t, err)
			draft, err := d.DraftFederationMessage(model.FederationExchange{ID: "inbound", LinkID: l.ID, LocalThreadID: l.ThreadID, Kind: "reply", PayloadBody: "Reply"}, msg.ID, nil, true)
			check(t, err)
			equal(t, draft.Exchange.State, tc.want)
			equal(t, draft.Approval == nil, tc.want == "reply_queued_outbound")
		})
	}
}

func TestFederationRuleTransaction(t *testing.T) {
	d := openTestDB(t)
	_, l := federationFixture(t, d, "bob")
	actor := model.ApprovalActor{Name: "Alice", Subject: "owner", FederationEnabled: true}
	yes := true
	other := *l
	other.ID, other.LocalAlias, other.RemoteAlias = "", "alice-other", "bob-other"
	_, err := d.CreateFederationLinkWithPolicy(other, &yes, model.ApprovalActor{})
	equal(t, err, model.ErrApprovalUnavailable)
	linked, err := d.CreateFederationLinkWithPolicy(other, &yes, actor)
	check(t, err)
	equal(t, linked.AllowOrdinaryText, true)
	check(t, d.RevokeFederationLink(linked.ID, actor.Subject))
	recreated, err := d.CreateFederationLink(other)
	check(t, err)
	equal(t, recreated.AllowOrdinaryText, false)
	l.State = "paused"
	equal(t, d.UpdateFederationLinkWithPolicy(*l, &yes, model.ApprovalActor{}), model.ErrApprovalUnavailable)
	saved, err := d.GetFederationLink(l.ID)
	check(t, err)
	equal(t, saved.State, "active")
}

func TestFederationConcurrentAdmission(t *testing.T) {
	d := openTestDB(t)
	_, l := federationFixture(t, d, "bob")
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			e := fedExchange(l, "")
			e.ID, e.Hop, e.MaxHops = fmt.Sprintf("fex_%d", i), 1, 3
			msg, err := d.ReceiveFederationMessage(e)
			if err == model.ErrFederationRateLimited {
				return
			}
			if err != nil || msg == nil {
				t.Errorf("admission failed: %v", err)
				return
			}
			accepted.Add(1)
			if repeated, err := d.ReceiveFederationMessage(e); err != nil || repeated != nil {
				t.Errorf("repeat: %v, %v", repeated, err)
			}
		})
	}
	wg.Wait()
	equal(t, accepted.Load(), int32(4))
	th, err := d.GetThread(l.ThreadID)
	check(t, err)
	equal(t, th.UnreadCount, 4)
	q, err := d.ListQueuedTurns(l.ThreadID)
	check(t, err)
	equal(t, len(q), 4)
}

func TestFederationExpiryAndStaleDelivery(t *testing.T) {
	d := openTestDB(t)
	p, l := federationFixture(t, d, "bob")
	due, err := d.CreateFederationExchange(fedExchange(l, "queued_outbound"))
	check(t, err)
	_, _, err = d.FederationDelivery(*due)
	check(t, err)
	l.State = "paused"
	check(t, d.UpdateFederationLink(*l))
	_, _, err = d.FederationDelivery(*due)
	equal(t, err, model.ErrFederationInactive)
	l.State = "active"
	check(t, d.UpdateFederationLink(*l))
	check(t, d.UpdateFederationExchange(*due, due.State, 1, time.Now().Add(time.Minute), "no ack"))
	_, _, err = d.FederationDelivery(*due)
	equal(t, err, model.ErrFederationConflict)
	source, err := d.CreateMessage(model.Message{ThreadID: l.ThreadID, Role: "assistant"}, nil)
	check(t, err)
	draft, err := d.DraftFederationMessage(fedExchange(l, ""), source.ID, nil, true)
	check(t, err)
	_, err = d.conn.Exec("UPDATE federation_exchanges SET expires_at=? WHERE link_id=?", time.Now().Add(-time.Minute).UTC().Format(timestampLayout), l.ID)
	check(t, err)
	check(t, d.ExpireFederationExchanges())
	for _, id := range []string{due.ID, draft.Exchange.ID} {
		e, err := d.GetFederationExchange(p.ID, id)
		check(t, err)
		equal(t, e.State, "expired")
	}
	thread, err := d.GetThread(l.ThreadID)
	check(t, err)
	equal(t, thread.PendingRequest, nil)
}

func queueFederationInput(t *testing.T, d *Database, l *model.FederationLink, id, kind string) *model.Message {
	t.Helper()
	e := fedExchange(l, "")
	e.ID, e.Hop, e.MaxHops = id, 1, 3
	if kind == "reply" {
		e.State = "sent_awaiting_reply"
		_, err := d.CreateFederationExchange(e)
		check(t, err)
	}
	e.Kind = kind
	m, err := d.ReceiveFederationMessage(e)
	check(t, err)
	if m == nil {
		t.Fatal("missing remote input")
	}
	return m
}

func TestFederationDiscardPausedAndRevokedInput(t *testing.T) {
	d := openTestDB(t)
	for i, action := range []string{"pause link", "pause peer", "revoke link", "revoke peer", "remote revoke"} {
		t.Run(action, func(t *testing.T) {
			p, l := federationFixture(t, d, fmt.Sprintf("bob-%d", i))
			request := queueFederationInput(t, d, l, "ask", "ask")
			queueFederationInput(t, d, l, "notify", "notify")
			queueFederationInput(t, d, l, "reply", "reply")
			local, err := d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: l.ThreadID, ProjectID: l.ProjectID, Content: "local"})
			check(t, err)
			switch action {
			case "pause link":
				l.State = "paused"
				check(t, d.UpdateFederationLink(*l))
				l.State = "active"
				check(t, d.UpdateFederationLink(*l))
			case "pause peer":
				check(t, d.UpdateFederationPeerState(p.ID, "paused"))
				check(t, d.UpdateFederationPeerState(p.ID, "active"))
			case "revoke link":
				check(t, d.RevokeFederationLink(l.ID, "owner"))
			default:
				check(t, d.RevokeFederationPeer(p.ID, "owner", action == "remote revoke"))
			}
			// Model a reservation that has already peeked the now-deleted input.
			_, err = d.CreateMessage(*request, []string{request.ID})
			equal(t, err, model.ErrFederationTurnDiscarded)
			q, err := d.ListQueuedTurns(l.ThreadID)
			check(t, err)
			equal(t, len(q), 1)
			equal(t, q[0].ID, local.ID)
			for _, id := range []string{"ask", "notify", "reply"} {
				e, err := d.GetFederationExchange(p.ID, id)
				check(t, err)
				if id == "reply" {
					equal(t, e.State, "completed")
				} else {
					equal(t, e.State, "cancelled")
				}
			}
		})
	}
}

func TestFederationExpireAndReclaimCapacity(t *testing.T) {
	d := openTestDB(t)
	p, l := federationFixture(t, d, "bob")
	queueFederationInput(t, d, l, "reply", "reply")
	for i := range 4 {
		queueFederationInput(t, d, l, fmt.Sprintf("ask%d", i), "ask")
	}
	count, err := d.CountOpenFederationExchanges(l.ID)
	check(t, err)
	equal(t, count, 4)
	_, err = d.conn.Exec("UPDATE federation_exchanges SET expires_at=? WHERE link_id=?", time.Now().Add(-24*time.Hour).UTC().Format(timestampLayout), l.ID)
	check(t, err)
	check(t, d.ExpireFederationExchanges())
	q, err := d.ListQueuedTurns(l.ThreadID)
	check(t, err)
	equal(t, len(q), 0)
	count, err = d.CountOpenFederationExchanges(l.ID)
	check(t, err)
	equal(t, count, 0)
	for i := range 4 {
		e, err := d.GetFederationExchange(p.ID, fmt.Sprintf("ask%d", i))
		check(t, err)
		equal(t, e.State, "expired")
	}
	notify := queueFederationInput(t, d, l, "new", "notify")
	_, err = d.CreateMessage(*notify, []string{notify.ID})
	check(t, err)
	for i := range 4 {
		queueFederationInput(t, d, l, fmt.Sprintf("next%d", i), "ask")
	}
	count, err = d.CountOpenFederationExchanges(l.ID)
	check(t, err)
	equal(t, count, 4)
}

func TestFederationRevalidateClaim(t *testing.T) {
	d := openTestDB(t)
	p, l := federationFixture(t, d, "bob")
	for i, change := range []string{
		"UPDATE federation_exchanges SET expires_at='' WHERE state='inbound_queued' OR state='completed'",
		"UPDATE federation_links SET state='paused'",
		"UPDATE federation_peers SET state='paused'",
	} {
		ask := queueFederationInput(t, d, l, fmt.Sprintf("ask%d", i), "ask")
		reply := queueFederationInput(t, d, l, fmt.Sprintf("reply%d", i), "reply")
		_, err := d.conn.Exec(change)
		check(t, err)
		_, err = d.CreateMessage(*ask, []string{ask.ID})
		equal(t, err, model.ErrFederationTurnDiscarded)
		_, _, err = d.CreateDetachedMessage(model.Message{ThreadID: l.ThreadID, Role: "assistant"}, model.DetachedTurn{}, reply, []string{reply.ID})
		equal(t, err, model.ErrFederationTurnDiscarded)
		q, err := d.ListQueuedTurns(l.ThreadID)
		check(t, err)
		equal(t, len(q), 0)
		e, err := d.GetFederationExchange(p.ID, ask.RemotePeer.ExchangeID)
		check(t, err)
		if i == 0 {
			equal(t, e.State, "expired")
		} else {
			equal(t, e.State, "cancelled")
		}
		_, err = d.conn.Exec("UPDATE federation_links SET state='active'; UPDATE federation_peers SET state='active'")
		check(t, err)
	}
}

func TestFederationRecoverOnlyOrphans(t *testing.T) {
	d := openTestDB(t)
	p, l := federationFixture(t, d, "bob")
	var active *model.RoutingCause
	for _, id := range []string{"orphan", "detached", "approval"} {
		m := queueFederationInput(t, d, l, id, "ask")
		_, err := d.CreateMessage(*m, []string{m.ID})
		check(t, err)
		if id == "detached" {
			active = m.Cause
		}
		if id == "approval" {
			source, err := d.CreateMessage(model.Message{Role: "assistant", ThreadID: l.ThreadID, Cause: m.Cause}, nil)
			check(t, err)
			_, _, err = d.RequestApproval(model.Approval{ProjectID: l.ProjectID, ThreadID: l.ThreadID, SourceMessageID: source.ID,
				ApprovalIntent: model.ApprovalIntent{Category: "other", Action: "Publish", Target: "example", Risk: "high", Scope: "once"}}, model.PendingCoordinatorUpdate{}, nil, true)
			check(t, err)
		}
	}
	check(t, d.RecoverFederationTurns(map[string]*model.RoutingCause{l.ThreadID: active}))
	for _, id := range []string{"orphan", "detached", "approval"} {
		e, err := d.GetFederationExchange(p.ID, id)
		check(t, err)
		if id == "orphan" {
			equal(t, e.State, "failed")
		} else {
			equal(t, e.State, "inbound_running")
		}
	}
}

func TestFederationApprovalBoundaries(t *testing.T) {
	d := openTestDB(t)
	p, l := federationFixture(t, d, "bob")
	m, err := d.CreateMessage(model.Message{ThreadID: l.ThreadID, Role: "assistant"}, nil)
	check(t, err)
	intent := federationIntent(*l)
	intent.Target = "federation:malformed"
	_, _, err = d.RequestApproval(model.Approval{ApprovalIntent: intent, ProjectID: l.ProjectID, ThreadID: l.ThreadID, SourceMessageID: m.ID}, model.PendingCoordinatorUpdate{}, nil, true)
	equal(t, err, model.ErrApprovalUnavailable)
	other, err := d.CreateThread(model.Thread{ProjectID: l.ProjectID, Role: "coordinator"})
	check(t, err)
	actor := model.ApprovalActor{Name: "Alice", Subject: "owner", FederationEnabled: true}
	yes := true
	second, err := d.CreateFederationLinkWithPolicy(model.FederationLink{PeerID: p.ID, ThreadID: other.ID, ProjectID: l.ProjectID, LocalAlias: "second", RemoteAlias: "second"}, &yes, actor)
	check(t, err)
	equal(t, d.CheckCoordinatorLifecycle(other.ID), model.ErrCoordinatorInUse)
	check(t, d.RevokeFederationLink(second.ID, actor.Subject))
	check(t, d.CheckCoordinatorLifecycle(other.ID))
	e := fedExchange(l, "")
	for _, allow := range []bool{true, false} {
		check(t, d.UpdateFederationLinkWithPolicy(*l, &allow, actor))
		for _, bad := range []string{"\x00", "\r", "\u202e", "\u2066"} {
			e.PayloadBody = strings.Repeat("a", 4001) + bad
			_, err := d.DraftFederationMessage(e, m.ID, nil, true)
			equal(t, err, model.ErrFederationInvalid)
		}
	}
	e.PayloadBody = strings.Repeat("a", 3999) + "\r\nb"
	draft, err := d.DraftFederationMessage(e, m.ID, nil, true)
	check(t, err)
	equal(t, draft.Approval.Preview.Body, strings.Repeat("a", 3999)+"\n")
	equal(t, draft.Exchange.PayloadBody, e.PayloadBody)
}

func TestFederatedApprovalWakeup(t *testing.T) {
	for _, decision := range []string{"approved", "denied"} {
		t.Run(decision, func(t *testing.T) {
			d := openTestDB(t)
			_, link := federationFixture(t, d, "peer")
			actor := model.ApprovalActor{Name: "Owner", Subject: "owner", FederationEnabled: true}
			m, err := d.CreateMessage(model.Message{ThreadID: link.ThreadID, Role: "assistant"}, nil)
			check(t, err)
			draft, err := d.DraftFederationMessage(fedExchange(link, ""), m.ID, nil, true)
			check(t, err)
			_, _, _, err = d.DecideApproval(link.ThreadID, draft.Approval.ID, decision, false, actor)
			check(t, err)
			queue, err := d.ListQueuedTurns(link.ThreadID)
			check(t, err)
			equal(t, len(queue), 1)
			legacy := "The authenticated owner " + decision + " the federated draft. Terrace handles dispatch automatically only on approval. Do not resend it."
			equal(t, queue[0].HiddenContext, "Approval "+draft.Approval.ID+" was "+decision+". "+legacy)

			// A manually typed copy must survive alongside both wakeup formats.
			for _, hidden := range []string{"", legacy, queue[0].HiddenContext} {
				_, err := d.CreateMessage(model.Message{ThreadID: link.ThreadID, Role: "user", Content: queue[0].Content, HiddenContext: hidden}, nil)
				check(t, err)
			}
			answer, err := d.CreateMessage(model.Message{ThreadID: link.ThreadID, Role: "assistant", Content: "answer"}, nil)
			check(t, err)
			context, err := d.ExplainMessages(link.ThreadID, answer.ID, 10)
			check(t, err)
			equal(t, len(context), 2)
			equal(t, context[1].Content, queue[0].Content)
		})
	}
}

func TestFederationQueuedTrustChange(t *testing.T) {
	d := openTestDB(t)
	_, link := federationFixture(t, d, "remote")
	link.InboundMode = "standard"
	check(t, d.UpdateFederationLink(*link))
	first := queueFederationInput(t, d, link, "standard", "notify")
	link.InboundMode = "trusted"
	check(t, d.UpdateFederationLink(*link))
	claimed, err := d.CreateMessage(*first, []string{first.ID})
	check(t, err)
	equal(t, claimed.Cause.RestrictsUnrestricted(), true)
	second := queueFederationInput(t, d, link, "trusted", "notify")
	link.InboundMode = "standard"
	check(t, d.UpdateFederationLink(*link))
	_, err = d.CreateMessage(*second, []string{second.ID})
	equal(t, err, model.ErrFederationTurnDiscarded)
}

func TestFederationOutboundApprovalFloor(t *testing.T) {
	for _, kind := range []string{"ask", "notify"} {
		for _, tc := range []struct{ policy, floor, want string }{
			{"auto_allow_all", "", "queued_outbound"},
			{"auto_allow_all", model.ApprovalFloorScheduled, "awaiting_approval"},
			{"auto_allow_replies", "", "awaiting_approval"},
			{"require_approval", "", "awaiting_approval"},
		} {
			t.Run(kind+"/"+tc.policy+"/"+tc.floor, func(t *testing.T) {
				d := openTestDB(t)
				_, l := federationFixture(t, d, "remote")
				l.ReplyPolicy = tc.policy
				check(t, d.UpdateFederationLink(*l))
				msg, err := d.CreateMessage(model.Message{ThreadID: l.ThreadID, Role: "assistant", Cause: model.NewRoutingCause().WithApprovalFloor(tc.floor)}, nil)
				check(t, err)
				e := fedExchange(l, "")
				e.Kind = kind
				draft, err := d.DraftFederationMessage(e, msg.ID, nil, true)
				check(t, err)
				equal(t, draft.Exchange.State, tc.want)
				equal(t, draft.Approval == nil, tc.want == "queued_outbound")
			})
		}
	}
}

func TestFederationAutoAll(t *testing.T) {
	for _, kind := range []string{"ask", "notify", "reply"} {
		for _, source := range []string{"clean", "scheduled", "untrusted", "read_only"} {
			t.Run(kind+"/"+source, func(t *testing.T) {
				d := openTestDB(t)
				_, l := federationFixture(t, d, "remote")
				_, err := d.UpdateProject(l.ProjectID, model.ProjectPatch{ApprovalMode: new(model.ApprovalModeAutoAll)})
				check(t, err)
				e := fedExchange(l, "")
				e.Kind = kind
				queued, pending := "queued_outbound", "awaiting_approval"
				cause := model.NewRoutingCause()
				if kind == "reply" {
					l.InboundMode = "trusted"
					check(t, d.UpdateFederationLink(*l))
					input := queueFederationInput(t, d, l, "inbound", "ask")
					received, err := d.CreateMessage(*input, []string{input.ID})
					check(t, err)
					cause = received.Cause
					e.ID = "inbound"
					queued, pending = "reply_queued_outbound", "awaiting_reply_approval"
				}
				switch source {
				case "scheduled":
					cause = cause.WithApprovalFloor(model.ApprovalFloorScheduled)
				case "untrusted", "read_only":
					cause = cause.WithExternalOrigin("remote")
					cause.ExternalReadOnly = source == "read_only"
					cause.ExternalTrusted = cause.ExternalReadOnly
				}
				msg, err := d.CreateMessage(model.Message{ThreadID: l.ThreadID, Role: "assistant", Cause: cause}, nil)
				check(t, err)
				draft, err := d.DraftFederationMessage(e, msg.ID, nil, true)
				check(t, err)
				if source == "clean" {
					equal(t, draft.Exchange.State, queued)
				} else {
					equal(t, draft.Exchange.State, pending)
				}
				equal(t, draft.Approval == nil, source == "clean")
			})
		}
	}
}
