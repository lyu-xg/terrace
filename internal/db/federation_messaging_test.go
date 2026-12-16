package db

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestFederationDraftIntegrity(t *testing.T) {
	d := openTestDB(t)
	peer, link := federationFixture(t, d, "bob")
	actor := model.ApprovalActor{Name: "Alice", Subject: "owner"}
	m, err := d.CreateMessage(model.Message{ThreadID: link.ThreadID, Role: "assistant"}, nil)
	check(t, err)
	draft, err := d.DraftFederationMessage(fedExchange(link, ""), m.ID, nil)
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

func TestFederationRuleTransaction(t *testing.T) {
	d := openTestDB(t)
	_, l := federationFixture(t, d, "bob")
	actor := model.ApprovalActor{Name: "Alice", Subject: "owner"}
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
	draft, err := d.DraftFederationMessage(fedExchange(l, ""), source.ID, nil)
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
