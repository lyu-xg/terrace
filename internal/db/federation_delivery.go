package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

func remoteRef(l *model.FederationLink, p *model.FederationPeer, e model.FederationExchange) *model.RemotePeerRef {
	return &model.RemotePeerRef{PeerID: p.ID, PeerSlug: p.Slug, InstanceID: p.InstanceID, RemoteAlias: l.RemoteAlias, LocalAlias: l.LocalAlias, AccentColor: p.AccentColor, ExchangeID: e.ID, Kind: e.Kind, State: e.State, Hop: e.Hop, MaxHops: e.MaxHops}
}

// ReceiveFederationMessage atomically claims the exchange, records provenance
// and enqueues a single wakeup. A nil message is a successful duplicate.
func (d *Database) ReceiveFederationMessage(e model.FederationExchange) (*model.Message, error) {
	if !federation.ValidExchangeIDs(e.ID, e.RootCorrelationID) {
		return nil, model.ErrFederationInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
		l, p, err := liveFederationLink(tx, e.LinkID, e.LocalThreadID)
		if err != nil {
			return nil, err
		}
		reply := e.Kind == "reply"
		if p.ID != e.PeerID || reply && l.Direction == "inbound_only" || !reply && l.Direction == "outbound_only" {
			return nil, model.ErrFederationInactive
		}
		e.MaxHops = min(e.MaxHops, l.MaxHops)
		if e.Hop < 1 || e.Hop > e.MaxHops {
			return nil, model.ErrFederationInvalid
		}
		existing, err := getFederationExchange(tx, p.ID, e.ID)
		if err != nil && !errors.Is(err, model.ErrFederationExchangeNotFound) {
			return nil, err
		}
		if existing != nil && (existing.LinkID != l.ID || existing.RootCorrelationID != e.RootCorrelationID) {
			return nil, model.ErrFederationConflict
		}
		msgID := newID("msg")
		role := model.RoleRemotePeerRequest
		if reply {
			if existing == nil || existing.Direction != "outbound" || existing.Kind != "ask" {
				return nil, model.ErrFederationConflict
			}
			if existing.State == "completed" {
				return nil, nil
			}
			if existing.State != "sent_awaiting_reply" || existing.ExpiresAt <= now() {
				return nil, model.ErrFederationConflict
			}
			role, e.State = model.RoleRemotePeerReply, "completed"
			if _, err = tx.Exec(`UPDATE federation_exchanges SET state='completed',reply_message_id=?,updated_at=? WHERE peer_id=? AND id=?`, msgID, now(), p.ID, e.ID); err != nil {
				return nil, err
			}
		} else {
			if existing != nil {
				if existing.Direction != "inbound" || existing.Kind != e.Kind {
					return nil, model.ErrFederationConflict
				}
				var identical bool
				if err := tx.QueryRow("SELECT content=? FROM messages WHERE id=?", e.PayloadBody, existing.RequestMessageID).Scan(&identical); err != nil || !identical {
					return nil, model.ErrFederationConflict
				}
				return nil, nil
			}
			if err := checkFederationQuota(tx, l, p); err != nil {
				return nil, err
			}
			if e.Kind == "notify" {
				role = model.RoleRemotePeerNotify
			}
			e.RequestMessageID, e.State = msgID, "inbound_queued"
			e.ExpiresAt = time.Now().Add(24 * time.Hour).UTC().Format(timestampLayout)
			var created bool
			if _, err = claimInboundFederationExchange(tx, e, &created); err != nil || !created {
				return nil, err
			}
		}
		cause := model.NewRoutingCause().WithExternalOrigin(federationIntent(*l).Target)
		cause.ExternalLinkID, cause.ExternalExchangeID, cause.ExternalReadOnly = l.ID, e.ID, l.InboundMode == "read_only"
		msg, err := createMessage(tx, model.Message{ID: msgID, ThreadID: l.ThreadID, Role: role, AuthorLabel: p.Slug + "/" + l.RemoteAlias,
			Content: e.PayloadBody, Cause: cause, RemotePeer: remoteRef(l, p, e)}, nil)
		if err != nil {
			return nil, err
		}
		metadata, err := json.Marshal(msg.RemotePeer)
		if err != nil {
			return nil, err
		}
		err = insertQueuedTurn(tx, model.QueuedTurn{ID: msg.ID, ThreadID: l.ThreadID, ProjectID: l.ProjectID, SenderRole: role,
			AuthorLabel: msg.AuthorLabel, Content: msg.Content, HiddenContext: string(metadata), Mode: "queue", CreatedAt: msg.CreatedAt, Cause: cause}, "[]")
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec("UPDATE federation_peers SET last_seen_at=? WHERE id=?", now(), p.ID)
		return msg, err
	})
}

func isInboundRemoteRole(role string) bool {
	return role == model.RoleRemotePeerRequest || role == model.RoleRemotePeerNotify || role == model.RoleRemotePeerReply
}

func claimRemoteTurn(tx *sql.Tx, threadID, id, role string) (*model.Message, error) {
	m, err := one(tx.QueryRow("SELECT "+projectMessageColumns(true)+" FROM messages WHERE thread_id=? AND id=? AND role=?", threadID, id, role), scanMessage)
	if err != nil {
		return nil, err
	}
	if m == nil || !m.Cause.IsExternal() || m.RemotePeer == nil {
		return nil, ErrQueuedTurnUnavailable
	}
	if role != model.RoleRemotePeerReply {
		ok, err := affected(tx.Exec(`UPDATE federation_exchanges SET state='inbound_running',updated_at=?
            WHERE request_message_id=? AND local_thread_id=? AND state='inbound_queued'`, now(), id, threadID))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrQueuedTurnUnavailable
		}
	}
	return m, nil
}

// FederationDelivery checks the entire destination and the queued snapshot
// under the same lock just before transport. No DB lock spans a network call.
func (d *Database) FederationDelivery(item model.FederationExchange) (*model.FederationLink, *model.FederationPeer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l, p, err := liveFederationLink(d.conn, item.LinkID, item.LocalThreadID)
	if err != nil {
		return nil, nil, err
	}
	if p.ID != item.PeerID ||
		(item.State == "reply_queued_outbound" && l.Direction == "outbound_only") ||
		(item.State == "queued_outbound" && l.Direction == "inbound_only") {
		return nil, nil, model.ErrFederationInactive
	}
	at := now()
	var due bool
	err = d.conn.QueryRow(`SELECT EXISTS(SELECT 1 FROM federation_exchanges
        WHERE peer_id=? AND id=? AND link_id=? AND state=? AND attempts=? AND updated_at=?
        AND payload_sha256=? AND payload_body=? AND next_attempt_at<=? AND expires_at>?
        AND state IN ('queued_outbound','reply_queued_outbound'))`,
		item.PeerID, item.ID, item.LinkID, item.State, item.Attempts, item.UpdatedAt, item.PayloadSHA256, item.PayloadBody, at, at).Scan(&due)
	if err != nil {
		return nil, nil, err
	}
	if !due {
		return nil, nil, model.ErrFederationConflict
	}
	return l, p, nil
}

// Commit the signed ack and transcript together. Retries never publish a
// second sent entry, and a late ack cannot resurrect a cancelled exchange.
func (d *Database) AcknowledgeFederationMessage(previous model.FederationExchange) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
		l, p, err := liveFederationLink(tx, previous.LinkID, previous.LocalThreadID)
		if err != nil {
			return nil, err
		}
		e := previous
		column := "request_message_id"
		e.State = "completed"
		if previous.State == "reply_queued_outbound" {
			column, e.Kind, e.Hop = "reply_message_id", "reply", 1
		} else if previous.State != "queued_outbound" {
			return nil, model.ErrFederationConflict
		} else if e.Kind == "ask" {
			e.State = "sent_awaiting_reply"
		}
		msg, err := createMessage(tx, model.Message{ThreadID: l.ThreadID, Role: model.RoleRemotePeerSent, AuthorLabel: p.Slug + "/" + l.RemoteAlias, Content: e.PayloadBody, RemotePeer: remoteRef(l, p, e)}, nil)
		if err != nil {
			return nil, err
		}
		ok, err := affected(tx.Exec("UPDATE federation_exchanges SET "+column+`=?,state=?,attempts=attempts+1,updated_at=?,last_error='',next_attempt_at=''
            WHERE peer_id=? AND id=? AND state=? AND updated_at=? AND attempts=?`, msg.ID, e.State, now(), e.PeerID, e.ID, previous.State, e.UpdatedAt, e.Attempts))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, model.ErrFederationConflict
		}
		return msg, nil
	})
}

func dismissFederationCards(tx *sql.Tx) error {
	at := now()
	const stale = `SELECT approval_request_id FROM federation_exchanges WHERE state IN ('expired','cancelled') AND approval_request_id!=''`
	if _, err := tx.Exec(`UPDATE threads SET status='idle',updated_at=? WHERE status='waiting_user' AND id IN
        (SELECT thread_id FROM thread_requests WHERE status='pending' AND id IN (`+stale+"))", at); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE thread_requests SET status='dismissed',updated_at=?,resolution_summary='Federation draft no longer available'
        WHERE status='pending' AND id IN (`+stale+")", at)
	return err
}

func (d *Database) ExpireFederationExchanges() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		changed, err := affected(tx.Exec(`UPDATE federation_exchanges SET state='expired',updated_at=?,next_attempt_at=''
            WHERE expires_at<=? AND state IN ('awaiting_approval','awaiting_reply_approval','queued_outbound','reply_queued_outbound','sent_awaiting_reply','inbound_running')`, now(), now()))
		if err != nil || !changed {
			return false, err
		}
		return true, dismissFederationCards(tx)
	})
	return err
}
