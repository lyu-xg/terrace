package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/lyu-xg/terrace/internal/model"
)

func migratePeerMessages(tx *sql.Tx) error {
	if err := addColumn(tx, "messages", "peer_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumn(tx, "messages", "peer_origin", "TEXT"); err != nil {
		return err
	}
	// Keep the sender's receipt when the receiving project is deleted.
	_, err := tx.Exec(`CREATE TABLE peer_exchanges (
		id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
		sender TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		receiver TEXT NOT NULL, request_id TEXT NOT NULL, reply_id TEXT NOT NULL DEFAULT '',
		parent_id TEXT NOT NULL, waiting INTEGER NOT NULL DEFAULT 0, origin TEXT NOT NULL, started INTEGER NOT NULL DEFAULT 0);
		CREATE INDEX peer_sender ON peer_exchanges(sender);
		CREATE INDEX peer_parent ON peer_exchanges(parent_id);
		CREATE INDEX peer_receiver ON peer_exchanges(receiver);`)
	return err
}

const PeerSendLimit = 4
const peerRootLimit = 16
const peerDepthLimit = 4

func directSVPRoot(q queryer, cause *model.RoutingCause) (bool, error) {
	svp := model.SVPID()
	if svp == "" || cause == nil || len(cause.Ancestry) == 0 || cause.Ancestry[0] != svp {
		return false, nil
	}
	var direct bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages m JOIN threads t ON t.id=m.thread_id
 WHERE t.id=? AND t.role='coordinator' AND NOT EXISTS(SELECT 1 FROM channel_threads WHERE thread_id=t.id)
 AND m.role='user' AND m.hidden_context='' AND json_extract(nullif(m.cause_json,''),'$.root_cause_id')=?)`, svp, cause.RootID).Scan(&direct)
	return direct, err
}

func reservePeerLeg(tx *sql.Tx, cause *model.RoutingCause, source, target string, notify bool) error {
	if cause == nil || cause.RootID == "" {
		return addressError("routing_frozen", "missing routing cause for this continuation")
	}
	direct, err := directSVPRoot(tx, cause)
	if err != nil {
		return err
	}
	svp := model.SVPID()
	if target == svp && (!notify || !direct) {
		return model.ErrSVPPeer
	}
	returning := notify && cause.Depth > 0 && source != target
	if (!returning && slices.Contains(cause.Ancestry, target)) || slices.Contains(cause.Ancestry[:len(cause.Ancestry)-1], source) {
		return addressError("cycle", "recipient already occurs in this routing path")
	}
	if cause.Depth >= peerDepthLimit {
		return addressError("depth_limit", "peer message depth limit reached")
	}
	rootLimit, senderLimit := peerRootLimit, PeerSendLimit
	if direct {
		rootLimit = 64
		if source == svp {
			senderLimit = 32
		}
	}
	changed, err := affected(tx.Exec(`INSERT INTO peer_root_budgets(root_id,used) VALUES(?,1)
		ON CONFLICT(root_id) DO UPDATE SET used=used+1 WHERE used<?`, cause.RootID, rootLimit))
	if err != nil {
		return err
	}
	if !changed {
		if rootLimit == peerRootLimit {
			return addressError("send_limit", "this root has accepted 16 explicit peer legs")
		}
		return addressError("send_limit", "this root has reached its peer message limit")
	}
	changed, err = affected(tx.Exec(`INSERT INTO peer_sender_budgets(root_id,sender,used) VALUES(?,?,1)
		ON CONFLICT(root_id,sender) DO UPDATE SET used=used+1 WHERE used<?`, cause.RootID, source, senderLimit))
	if err != nil {
		return err
	}
	if !changed {
		if senderLimit == PeerSendLimit {
			return addressError("send_limit", "this sender has used its four peer legs for this root")
		}
		return addressError("send_limit", "this sender has reached its peer message limit for this root")
	}
	return nil
}

func coordinatorLabel(q queryer, project, handle string, isDefault bool) (string, error) {
	var name string
	err := q.QueryRow("SELECT name FROM projects WHERE kind='workspace' AND id=?", project).Scan(&name)
	if !isDefault {
		name += "/" + handle
	}
	return name, err
}

func (d *Database) SendPeerMessage(source model.Thread, send model.PeerSend) ([]model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) ([]model.Message, error) {
		if err := requireActiveCoordinator(tx, source.ProjectID, source.ID); err != nil {
			return nil, err
		}
		if p := send.Caller; p != nil && p.ReplyID == "" {
			current, err := currentPeerLeg(tx, *p)
			if err != nil {
				return nil, err
			}
			if !current || p.Receiver != source.ID {
				return nil, stalePeerLeg()
			}
		}
		target, err := resolveCoordinatorAddress(tx, source.ProjectID, send.To)
		if err != nil {
			return nil, err
		}
		if target.ThreadID != send.TargetID {
			return nil, addressError("address_changed", "recipient changed during scheduling; resolve the address again")
		}
		from, err := coordinatorLabel(tx, source.ProjectID, source.Handle, source.IsDefault)
		if err != nil {
			return nil, err
		}
		to, err := coordinatorLabel(tx, target.ProjectID, target.Handle, target.IsDefault)
		if err != nil {
			return nil, err
		}
		kind := "ask"
		if send.Notify {
			kind = "notify"
		}
		sentID, requestID := newID("msg"), newID("msg")
		ref := model.PeerRef{ProjectID: target.ProjectID, ThreadID: target.ThreadID, MessageID: requestID, Kind: kind, From: from, To: to}
		if target.Status == "resolved" {
			send.Rejection = "target_resolved"
		}
		if send.Rejection != "" {
			ref.State, ref.Reason, ref.MessageID = "rejected", send.Rejection, ""
			m, err := createMessage(tx, model.Message{ID: sentID, ThreadID: source.ID, Role: "peer_sent", AuthorLabel: to, Content: send.Body, Peer: &ref}, nil)
			if err != nil {
				return nil, err
			}
			return []model.Message{*m}, nil
		}
		cause := send.Cause.AtSender(source.ID)
		if err := reservePeerLeg(tx, cause, source.ID, target.ThreadID, send.Notify); err != nil {
			return nil, err
		}
		var userID string
		err = tx.QueryRow(`SELECT coalesce((SELECT id FROM messages WHERE thread_id=? AND role='user' AND hidden_context='' AND
			json_extract(nullif(cause_json,''),'$.root_cause_id')=? ORDER BY rowid LIMIT 1),'')`, source.ID, cause.RootID).Scan(&userID)
		if err != nil {
			return nil, err
		}
		parent := ""
		if caller := send.Caller; caller != nil && !caller.Notify && !send.Notify {
			parent = caller.ParentID
			if caller.ReplyID == "" {
				parent = caller.ID
			}
		}
		ref.State = "queued"
		sent, err := createMessage(tx, model.Message{ID: sentID, ThreadID: source.ID, Role: "peer_sent", AuthorLabel: to, Content: send.Body, Peer: &ref}, nil)
		if err != nil {
			return nil, err
		}
		role := "peer_request"
		if send.Notify {
			role = "peer_notify"
			send.ChannelReturn = nil
		}
		received, err := createMessage(tx, model.Message{ID: requestID, ThreadID: target.ThreadID, Role: role, AuthorLabel: from, Content: send.Body,
			Peer: &model.PeerRef{ProjectID: source.ProjectID, ThreadID: source.ID, MessageID: sentID, Kind: kind, From: from, To: to}}, nil)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(`INSERT INTO peer_exchanges(id,sender,receiver,request_id,origin,parent_id,notify,cause_json,channel_return_json) VALUES(?,?,?,?,?,?,?,?,?)`, sentID, source.ID, target.ThreadID, requestID, userID, parent, send.Notify, encodeCause(cause), encodeOrigin(send.ChannelReturn.Inherit()))
		if err != nil {
			return nil, err
		}
		out := []model.Message{*sent, *received}
		if source.ProjectID != target.ProjectID && target.ChannelBound && !target.IsDefault {
			audit, err := createPeerAudit(tx, sentID+"_audit", target.ProjectID, ref, source.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, *audit)
		}
		return out, nil
	})
}

// A thread may be the destination of a question or of its answer.
func (d *Database) PeerDeliveries(threadID string) ([]model.PeerDelivery, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	query := "SELECT " + peerDeliveryColumns + " FROM peer_exchanges"
	var args []any
	if threadID != "" {
		query += " WHERE (receiver=? AND reply_id='' AND waiting=0) OR (sender=? AND reply_id!='')"
		args = []any{threadID, threadID}
	}
	return collect(d.conn, scanPeerDelivery, query+" ORDER BY rowid", args...)
}

func (d *Database) PendingPeerCount(sender, origin string) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var n int
	err := d.conn.QueryRow("SELECT count(*) FROM peer_exchanges WHERE sender=? AND origin=? AND notify=0", sender, origin).Scan(&n)
	return n, err
}

func (d *Database) StartPeerDelivery(p model.PeerDelivery) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	// The designation may have changed since this request was queued.
	if p.ReplyID == "" && p.Receiver == model.SVPID() {
		direct, err := directSVPRoot(d.conn, p.Cause)
		if err != nil {
			return err
		}
		if !p.Notify || !direct {
			return model.ErrSVPPeer
		}
	}
	changed, err := affected(d.conn.Exec("UPDATE peer_exchanges SET started=1,leg_state=CASE WHEN reply_id='' THEN 'local_running' ELSE 'reply_running' END WHERE "+peerLegPredicate+" AND started=0 AND waiting=0", p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID))
	if err == nil && !changed {
		return errors.New("peer delivery already claimed")
	}
	return err
}

func (d *Database) FailPeerDelivery(p model.PeerDelivery, body string) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
		if p.ReplyID != "" {
			var pending bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM peer_exchanges WHERE "+peerLegPredicate+" AND sender=?)", p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID, p.Sender).Scan(&pending); err != nil || !pending {
				return nil, err
			}
			// A crash before an assistant row exists still leaves a terminal
			// result visible to the originating CLI call.
			_, err := createMessage(tx, model.Message{ThreadID: p.Sender, Role: "assistant", Content: body, Status: "error", PeerOrigin: p.UserOrigin()}, nil)
			if err != nil {
				return nil, err
			}
		}
		return finishPeerDelivery(tx, p, body, "")
	})
}

func setPeerState(tx *sql.Tx, m *model.Message, state, reason string) error {
	if m.Peer == nil {
		return errors.New("missing peer message receipt")
	}
	m.Peer.State, m.Peer.Reason = state, reason
	raw, err := json.Marshal(m.Peer)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE messages SET peer_json=?,author_label=? WHERE id=?", string(raw), m.AuthorLabel, m.ID)
	return err
}

// Keep the retry budget in exchange-local metadata alongside forwarders.
// Forwarding replaces that metadata. Reply synthesis gets its own budget.
// The transcript, detached continuation and released claim commit together.
func requeueSteeredPeer(tx *sql.Tx, p model.PeerDelivery, failure string) (*model.Message, error) {
	const maxRequeues = 3
	path, running, queued := "$.steer_requeues", "local_running", "local_queued"
	if p.ReplyID != "" {
		path, running, queued = "$.reply_steer_requeues", "reply_running", "reply_queued"
	}
	const claimed = peerLegPredicate + " AND started=1 AND waiting=0 AND leg_state=?"
	var count int
	err := tx.QueryRow("SELECT coalesce(json_extract(nullif(cause_json,''),?),0) FROM peer_exchanges WHERE "+claimed,
		path, p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID, running).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // already settled or forwarded
	}
	if err != nil {
		return nil, err
	}
	if count >= maxRequeues {
		return finishPeerDelivery(tx, p, failure, "")
	}
	_, err = tx.Exec(`UPDATE peer_exchanges SET started=0, leg_state=?,
		cause_json=json_set(coalesce(nullif(cause_json,''),'{}'),?,?) WHERE `+claimed,
		queued, path, count+1, p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID, running)
	return nil, err
}

func finishPeerDelivery(tx *sql.Tx, p model.PeerDelivery, body, answerID string) (*model.Message, error) {
	if p.Notify {
		changed, err := affected(tx.Exec("DELETE FROM peer_exchanges WHERE "+peerLegPredicate+" AND notify=1", p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID))
		if err != nil || !changed {
			return nil, err
		}
		sent, err := one(tx.QueryRow("SELECT "+projectMessageColumns(false)+" FROM messages WHERE id=?", p.ID), scanMessage)
		if err != nil || sent == nil {
			return nil, err
		}
		if answerID == "" {
			return sent, setPeerState(tx, sent, "failed", body)
		}
		return sent, setPeerState(tx, sent, "delivered", "")
	}
	if p.ReplyID != "" {
		changed, err := affected(tx.Exec("DELETE FROM peer_exchanges WHERE "+peerLegPredicate, p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID))
		if err != nil || !changed || p.ParentID == "" {
			return nil, err
		}
		// A Coordinator that consulted other projects answers its own caller
		// after the last of those replies has been synthesized.
		parent, err := scanPeerDelivery(tx.QueryRow("SELECT "+peerDeliveryColumns+` FROM peer_exchanges WHERE id=? AND waiting=1
			AND reply_id='' AND NOT EXISTS(SELECT 1 FROM peer_exchanges WHERE parent_id=?)`, p.ParentID, p.ParentID))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		p = parent
	} else if answerID != "" {
		waiting, err := affected(tx.Exec(`UPDATE peer_exchanges SET waiting=1,started=0,leg_state='waiting_children' WHERE `+peerLegPredicate+`
			AND EXISTS(SELECT 1 FROM peer_exchanges WHERE parent_id=?)`, p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID, p.ID))
		if err != nil || waiting {
			return nil, err
		}
	}
	replyID := p.ID + "_reply"
	changed, err := affected(tx.Exec("UPDATE peer_exchanges SET reply_id=?,started=0,waiting=0,leg_state='reply_queued' WHERE "+peerLegPredicate, replyID, p.ID, p.Receiver, p.RequestID, p.Generation, p.ReplyID))
	if err != nil || !changed {
		return nil, err
	}
	sent, err := one(tx.QueryRow("SELECT "+projectMessageColumns(false)+" FROM messages WHERE id=?", p.ID), scanMessage)
	if err != nil {
		return nil, err
	}
	if sent == nil || sent.Peer == nil {
		return nil, errors.New("missing peer message receipt")
	}
	if answerID != "" && sent.Peer.ThreadID != p.Receiver {
		return nil, errors.New("peer answer receiver does not match the sent message")
	}
	state := "answered"
	if answerID == "" {
		state = "failed"
	}
	if err := setPeerState(tx, sent, state, ""); err != nil {
		return nil, err
	}
	if answerID != "" {
		sent.Peer.MessageID = answerID
	} else {
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE id=?)", p.Receiver).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			sent.Peer.MessageID = ""
		}
	}
	receipt, err := createMessage(tx, model.Message{ID: replyID, ThreadID: p.Sender, Role: "peer_reply", AuthorLabel: sent.AuthorLabel, Content: body, Peer: sent.Peer,
		ReplyTo: &model.ReplyRef{MessageID: sent.ID, Excerpt: sent.Content, AuthorLabel: "Coordinator"}}, nil)
	if err != nil {
		return nil, err
	}
	// A peer receipt stays internal. Resume the original local request on its own
	// queue, with the return address captured when it asked the other project.
	var raw, rawCause string
	if err = tx.QueryRow("SELECT channel_return_json,cause_json FROM peer_exchanges WHERE id=?", p.ID).Scan(&raw, &rawCause); err != nil {
		return nil, err
	}
	if raw != "" {
		// The saved caller cause excludes the exchange-local forwarders.
		var cause *model.RoutingCause
		if err := readCause(rawCause, &cause); err != nil {
			return nil, err
		}
		var origin *model.ChannelOrigin
		if err := readChannelOrigin(raw, &origin); err != nil {
			return nil, err
		}
		var project string
		if err := tx.QueryRow("SELECT project_id FROM threads WHERE id=?", p.Sender).Scan(&project); err != nil {
			return nil, err
		}
		if err := insertQueuedTurn(tx, model.QueuedTurn{ID: newID("queue"), ProjectID: project, ThreadID: p.Sender, SenderRole: "channel_resume", AuthorLabel: sent.AuthorLabel, Content: body, ReplyTo: receipt.ReplyTo, Mode: "queue", CreatedAt: now(), ChannelOrigin: origin, Cause: cause}, "[]"); err != nil {
			return nil, err
		}
		_, err = tx.Exec("DELETE FROM peer_exchanges WHERE "+peerLegPredicate, p.ID, p.Receiver, p.RequestID, p.Generation, replyID)
	}
	return receipt, err
}

// Link the answer to the actual receipt, which may belong to a waiting parent
// after the last child consultation. The sent labels include any forwarding.
func linkPeerAnswer(tx *sql.Tx, answerID string, receipt *model.Message) (*model.PeerRef, error) {
	if answerID == "" || receipt == nil || receipt.Role != "peer_reply" {
		return nil, nil
	}
	ref := &model.PeerRef{
		Kind: "reply", State: "delivered", From: receipt.Peer.To, To: receipt.Peer.From,
		ThreadID: receipt.ThreadID, MessageID: receipt.ID,
	}
	if err := tx.QueryRow("SELECT project_id FROM threads WHERE id=?", ref.ThreadID).Scan(&ref.ProjectID); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(ref)
	if err != nil {
		return nil, err
	}
	changed, err := affected(tx.Exec(`UPDATE messages SET peer_json=?
		WHERE id=? AND thread_id=? AND role='assistant'
		AND json_extract(nullif(channel_origin_json,''),'$.outbound') IS NULL`,
		string(raw), answerID, receipt.Peer.ThreadID))
	if err != nil || !changed {
		return nil, err
	}
	return ref, nil
}
