package db

import (
	"database/sql"
	"errors"
	"fmt"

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

func (d *Database) SendPeerMessage(source, target model.Thread, from, to, body string, caller *model.PeerDelivery, channelReturn *model.ChannelOrigin) ([]model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) ([]model.Message, error) {
		for _, thread := range []model.Thread{source, target} {
			if err := requireActiveCoordinator(tx, thread.ProjectID, thread.ID); err != nil {
				return nil, err
			}
		}
		var used int
		err := tx.QueryRow(`SELECT count(*) FROM messages WHERE thread_id=? AND role='peer_sent'
			AND rowid > COALESCE((SELECT max(rowid) FROM messages WHERE thread_id=? AND role='user' AND hidden_context=''),0)`,
			source.ID, source.ID).Scan(&used)
		if err != nil {
			return nil, err
		}
		if used >= PeerSendLimit {
			return nil, fmt.Errorf("limit of %d project messages reached; wait for a new direct user message", PeerSendLimit)
		}
		var userID string
		parentID := ""
		if caller != nil {
			userID = *caller.UserOrigin()
			parentID = caller.ParentID
			if caller.ReplyID == "" {
				parentID = caller.ID
			}
		} else {
			err := tx.QueryRow(`SELECT COALESCE((SELECT id FROM messages WHERE thread_id=? AND role='user' AND hidden_context='' ORDER BY rowid DESC LIMIT 1),'')`, source.ID).Scan(&userID)
			if err != nil {
				return nil, err
			}
		}
		sentID, requestID := newID("msg"), newID("msg")
		sent, err := createMessage(tx, model.Message{ID: sentID, ThreadID: source.ID, Role: "peer_sent", AuthorLabel: to, Content: body,
			Peer: &model.PeerRef{ProjectID: target.ProjectID, ThreadID: target.ID, MessageID: requestID}}, nil)
		if err != nil {
			return nil, err
		}
		received, err := createMessage(tx, model.Message{ID: requestID, ThreadID: target.ID, Role: "peer_request", AuthorLabel: from, Content: body,
			Peer: &model.PeerRef{ProjectID: source.ProjectID, ThreadID: source.ID, MessageID: sentID}}, nil)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec("INSERT INTO peer_exchanges(id,sender,receiver,request_id,origin,parent_id,channel_return_json) VALUES(?,?,?,?,?,?,?)", sent.ID, source.ID, target.ID, received.ID, userID, parentID, encodeOrigin(channelReturn.Inherit()))
		return []model.Message{*sent, *received}, err
	})
}

// A thread may be the destination of a question or of its answer.
func (d *Database) PeerDeliveries(threadID string) ([]model.PeerDelivery, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	query := "SELECT id,sender,receiver,request_id,reply_id,origin,started,parent_id,waiting FROM peer_exchanges"
	var args []any
	if threadID != "" {
		query += " WHERE (receiver=? AND reply_id='' AND waiting=0) OR (sender=? AND reply_id!='')"
		args = []any{threadID, threadID}
	}
	return collect(d.conn, func(s scanner) (model.PeerDelivery, error) {
		var p model.PeerDelivery
		err := s.Scan(&p.ID, &p.Sender, &p.Receiver, &p.RequestID, &p.ReplyID, &p.Origin, &p.Started, &p.ParentID, &p.Waiting)
		return p, err
	}, query+" ORDER BY rowid", args...)
}

func (d *Database) PendingPeerCount(sender, origin string) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var n int
	err := d.conn.QueryRow("SELECT count(*) FROM peer_exchanges WHERE sender=? AND origin=?", sender, origin).Scan(&n)
	return n, err
}

func (d *Database) StartPeerDelivery(p model.PeerDelivery) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed, err := affected(d.conn.Exec("UPDATE peer_exchanges SET started=1 WHERE id=? AND reply_id=? AND started=0", p.ID, p.ReplyID))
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

func finishPeerDelivery(tx *sql.Tx, p model.PeerDelivery, body, answerID string) (*model.Message, error) {
	if p.ReplyID != "" {
		changed, err := affected(tx.Exec("DELETE FROM peer_exchanges WHERE id=? AND reply_id=?", p.ID, p.ReplyID))
		if err != nil || !changed || p.ParentID == "" {
			return nil, err
		}
		// A Coordinator that consulted other projects answers its own caller
		// after the last of those replies has been synthesized.
		var parent model.PeerDelivery
		err = tx.QueryRow(`SELECT id,sender,receiver FROM peer_exchanges WHERE id=? AND waiting=1
			AND reply_id='' AND NOT EXISTS(SELECT 1 FROM peer_exchanges WHERE parent_id=?)`,
			p.ParentID, p.ParentID).Scan(&parent.ID, &parent.Sender, &parent.Receiver)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		p = parent
	} else if answerID != "" {
		waiting, err := affected(tx.Exec(`UPDATE peer_exchanges SET waiting=1,started=0 WHERE id=? AND reply_id=''
			AND EXISTS(SELECT 1 FROM peer_exchanges WHERE parent_id=?)`, p.ID, p.ID))
		if err != nil || waiting {
			return nil, err
		}
	}
	replyID := p.ID + "_reply"
	changed, err := affected(tx.Exec("UPDATE peer_exchanges SET reply_id=?,started=0,waiting=0 WHERE id=? AND reply_id=''", replyID, p.ID))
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
	var raw string
	if err = tx.QueryRow("SELECT channel_return_json FROM peer_exchanges WHERE id=?", p.ID).Scan(&raw); err != nil {
		return nil, err
	}
	if raw != "" {
		var origin *model.ChannelOrigin
		if err := readChannelOrigin(raw, &origin); err != nil {
			return nil, err
		}
		var project string
		if err := tx.QueryRow("SELECT project_id FROM threads WHERE id=?", p.Sender).Scan(&project); err != nil {
			return nil, err
		}
		if err := insertQueuedTurn(tx, model.QueuedTurn{ID: newID("queue"), ProjectID: project, ThreadID: p.Sender, SenderRole: "channel_resume", AuthorLabel: sent.AuthorLabel, Content: body, ReplyTo: receipt.ReplyTo, Mode: "queue", CreatedAt: now(), ChannelOrigin: origin}, "[]"); err != nil {
			return nil, err
		}
		_, err = tx.Exec("DELETE FROM peer_exchanges WHERE id=?", p.ID)
	}
	return receipt, err
}
