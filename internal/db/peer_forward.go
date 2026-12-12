package db

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/lyu-xg/terrace/internal/model"
)

const peerDeliveryColumns = "id,sender,receiver,request_id,reply_id,origin,started,parent_id,waiting,cause_json,notify,generation,hop"
const peerLegPredicate = "id=? AND receiver=? AND request_id=? AND generation=? AND reply_id=?"
const peerHopLimit = 4

// The caller cause stays at the top level for B1 readers and reply resumption.
// Forwarders belong only to this exchange's receiving path.
type exchangeCause struct {
	*model.RoutingCause
	Forwarders []string `json:"forwarders,omitempty"`
}

func scanPeerDelivery(s scanner) (model.PeerDelivery, error) {
	var p model.PeerDelivery
	var raw string
	var hop int
	err := s.Scan(&p.ID, &p.Sender, &p.Receiver, &p.RequestID, &p.ReplyID, &p.Origin, &p.Started, &p.ParentID, &p.Waiting, &raw, &p.Notify, &p.Generation, &hop)
	if err != nil || raw == "" {
		return p, err
	}
	var c exchangeCause
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return p, err
	}
	p.Cause, p.Forwarders = c.RoutingCause, c.Forwarders
	if len(p.Forwarders) != hop {
		return p, errors.New("peer hop count does not match its forwarding path")
	}
	return p, nil
}

func currentPeerLeg(tx *sql.Tx, p model.PeerDelivery) (bool, error) {
	var current bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM peer_exchanges WHERE "+peerLegPredicate+")", p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID).Scan(&current)
	return current, err
}

func stalePeerLeg() error {
	return addressError("stale_peer_leg", "This turn no longer owns the pending ask.")
}

func peerCard(tx *sql.Tx, id, threadID string) (*model.Message, error) {
	m, err := one(tx.QueryRow("SELECT "+projectMessageColumns(false)+" FROM messages WHERE id=? AND thread_id=?", id, threadID), scanMessage)
	if err == nil && (m == nil || m.Peer == nil) {
		return nil, stalePeerLeg()
	}
	return m, err
}

func (d *Database) ForwardPeerRequest(desk model.Thread, leg model.PeerDelivery, f model.PeerForward) (*model.ForwardResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ForwardResult, error) {
		if !desk.IsDefault || desk.ID != leg.Receiver || leg.ReplyID != "" || leg.Notify {
			return nil, stalePeerLeg()
		}
		if err := requireActiveCoordinator(tx, desk.ProjectID, desk.ID); err != nil {
			return nil, err
		}
		sent, err := peerCard(tx, leg.ID, leg.Sender)
		if err != nil {
			return nil, err
		}
		if receipt := leg.ForwardReceipt(sent.Peer); receipt != nil {
			if receipt.Address != f.To || receipt.Note != f.Note {
				return nil, stalePeerLeg()
			}
			return &model.ForwardResult{Hop: *receipt}, nil
		}
		p, err := scanPeerDelivery(tx.QueryRow("SELECT "+peerDeliveryColumns+" FROM peer_exchanges WHERE "+peerLegPredicate+" AND started=1 AND leg_state='local_running' AND notify=0", leg.ID, desk.ID, leg.RequestID, leg.Generation, ""))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, stalePeerLeg()
		}
		if err != nil {
			return nil, err
		}
		target, err := resolveCoordinatorAddress(tx, desk.ProjectID, f.To)
		if err != nil {
			return nil, err
		}
		if target.ThreadID != f.TargetID {
			return nil, addressError("address_changed", "Recipient changed while forwarding.")
		}
		if target.Status == "resolved" {
			return nil, addressError("target_resolved", "Recipient is resolved.")
		}
		if f.Rejection != "" {
			return nil, addressError(f.Rejection, "Recipient is unavailable for forwarding.")
		}
		if len(p.Forwarders) >= peerHopLimit {
			return nil, addressError("hop_limit", "This ask has already been forwarded four times.")
		}
		var children bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM peer_exchanges WHERE parent_id=?)", p.ID).Scan(&children); err != nil {
			return nil, err
		}
		if children {
			return nil, addressError("pending_children", "Finish the outstanding consultation before forwarding.")
		}
		// A forward replaces this receiver at the same ask depth.
		path := p.Cause
		for _, id := range p.Forwarders {
			path = path.AtSender(id)
		}
		if err := reservePeerLeg(tx, path.AtSender(desk.ID), desk.ID, target.ThreadID, false); err != nil {
			return nil, err
		}
		from, err := coordinatorLabel(tx, desk.ProjectID, desk.Handle, true)
		if err != nil {
			return nil, err
		}
		to, err := coordinatorLabel(tx, target.ProjectID, target.Handle, target.IsDefault)
		if err != nil {
			return nil, err
		}
		req, err := peerCard(tx, p.RequestID, desk.ID)
		if err != nil {
			return nil, err
		}
		hop := model.PeerHop{Generation: p.Generation, RequestID: p.RequestID, FromThreadID: desk.ID, From: from, RecipientThreadID: target.ThreadID, RecipientProjectID: target.ProjectID, RecipientMessageID: newID("msg"), To: to, Address: f.To, Note: f.Note}
		raw, err := json.Marshal(exchangeCause{p.Cause, append(p.Forwarders, desk.ID)})
		if err != nil {
			return nil, err
		}
		changed, err := affected(tx.Exec("UPDATE peer_exchanges SET receiver=?,request_id=?,generation=generation+1,hop=hop+1,started=0,leg_state='local_queued',cause_json=? WHERE "+peerLegPredicate, target.ThreadID, hop.RecipientMessageID, string(raw), p.ID, desk.ID, p.RequestID, p.Generation, ""))
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, stalePeerLeg()
		}

		history := append(sent.Peer.Hops, hop)
		sent.Peer.Hops, sent.Peer.To, sent.AuthorLabel = history, to, to
		sent.Peer.ProjectID, sent.Peer.ThreadID, sent.Peer.MessageID = target.ProjectID, target.ThreadID, hop.RecipientMessageID
		if err := setPeerState(tx, sent, "queued", ""); err != nil {
			return nil, err
		}
		req.Peer.Hops = history
		if err := setPeerState(tx, req, "forwarded", ""); err != nil {
			return nil, err
		}
		ref := *req.Peer
		ref.State, ref.To = "", to
		received, err := createMessage(tx, model.Message{ID: hop.RecipientMessageID, ThreadID: target.ThreadID, Role: "peer_request", Content: sent.Content, AuthorLabel: sent.Peer.From, Peer: &ref}, nil)
		if err != nil {
			return nil, err
		}
		result := &model.ForwardResult{Hop: hop, Sent: sent, Desk: req, Received: received}
		if target.ChannelBound && !target.IsDefault && target.ProjectID != desk.ProjectID {
			result.Audit, err = createPeerAudit(tx, received.ID+"_audit", target.ProjectID, *sent.Peer, p.Sender)
		}
		return result, err
	})
}

func createPeerAudit(tx *sql.Tx, id, project string, ref model.PeerRef, sender string) (*model.Message, error) {
	var desk string
	if err := tx.QueryRow("SELECT id FROM threads WHERE project_id=? AND is_default=1", project).Scan(&desk); err != nil {
		return nil, err
	}
	ref.State, ref.SenderThreadID, ref.Hops = "", sender, nil
	return createMessage(tx, model.Message{ID: id, ThreadID: desk, Role: "peer_audit", AuthorLabel: ref.From, Peer: &ref}, nil)
}
