package db

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func onlyDelivery(t *testing.T, d *Database, tid string) model.PeerDelivery {
	t.Helper()
	rows, err := d.PeerDeliveries(tid)
	check(t, err)
	equal(t, len(rows), 1)
	return rows[0]
}

func peerCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *model.AddressError
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func TestForwardReplyCauseAuditAndDeletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "forward.db")
	d, err := Open(path, "")
	check(t, err)
	defer func() { d.Close() }()
	_, a := createProject(t, d)
	bp, b := createProject(t, d)
	cp, desk := createProject(t, d)
	c, err := d.CreateThread(model.Thread{ProjectID: cp.ID, Role: "coordinator", Title: "Notes"})
	check(t, err)
	_, err = d.CreateChannelBinding(model.ChannelBinding{ProjectID: cp.ID, ThreadID: c.ID, AdapterID: "mock", ConversationID: "C-room", ConversationKind: "group"}, false)
	check(t, err)
	c, err = d.GetThread(c.ID)
	check(t, err)
	cause := model.NewRoutingCause().AtSender(a.ID)
	origin := &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: "A-room", CausalID: "original-message"}}
	msgs, err := d.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "Original question", Cause: cause, ChannelReturn: origin})
	check(t, err)
	bLeg := onlyDelivery(t, d, b.ID)
	check(t, d.StartPeerDelivery(bLeg))
	f := model.PeerForward{To: cp.ID + "/" + c.Handle, TargetID: c.ID, Note: "Check the date"}
	result, err := d.ForwardPeerRequest(*b, bLeg, f)
	check(t, err)
	equal(t, result.Received.Content, "Original question")
	equal(t, result.Audit.ThreadID, desk.ID)
	equal(t, result.Audit.Content, "")
	equal(t, len(result.Audit.Peer.Hops), 0)
	equal(t, result.Desk.Peer.State, "forwarded")
	equal(t, result.Sent.Peer.ThreadID, c.ID)
	_, err = d.UpdateThread(c.ID, model.ThreadPatch{Handle: pointer("renamed")})
	check(t, err)
	retry, err := d.ForwardPeerRequest(*b, bLeg, f)
	check(t, err)
	equal(t, retry.Hop, result.Hop)
	equal(t, retry.Received, nil)
	conflict := f
	conflict.Note = "changed"
	_, err = d.ForwardPeerRequest(*b, bLeg, conflict)
	peerCode(t, err, "stale_peer_leg")
	_, err = d.SendPeerMessage(*b, model.PeerSend{Caller: &bLeg, To: c.ID, TargetID: c.ID, Cause: bLeg.TurnCause()})
	peerCode(t, err, "stale_peer_leg")
	_, err = d.SendPeerMessage(*c, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "back to forwarder", Cause: onlyDelivery(t, d, c.ID).TurnCause()})
	peerCode(t, err, "cycle")
	_, err = d.DeleteProject(bp.ID)
	check(t, err)
	check(t, d.Close())
	d, err = Open(path, "")
	check(t, err)
	cLeg := onlyDelivery(t, d, c.ID)
	if !slices.Equal(cLeg.TurnCause().Ancestry, []string{a.ID, b.ID, c.ID}) || cLeg.TurnCause().Depth != 1 {
		t.Fatal(cLeg)
	}
	equal(t, cLeg.Generation, 1)
	check(t, d.StartPeerDelivery(cLeg))
	for _, id := range []string{a.ID, c.ID} {
		_, err = d.SendPeerMessage(*c, model.PeerSend{Caller: &cLeg, To: id, TargetID: id, Cause: cLeg.TurnCause()})
		peerCode(t, err, "cycle")
	}
	answer, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Content: "Friday"}, nil)
	check(t, err)
	completion := &model.PeerCompletion{Delivery: cLeg, Body: answer.Content, LinkAnswer: true}
	check(t, d.UpdateMessage(answer.ID, model.MessagePatch{PeerCompletion: completion}))
	equal(t, completion.Receipt.ThreadID, a.ID)
	equal(t, completion.Receipt.Peer.ThreadID, c.ID)
	equal(t, completion.Receipt.Peer.MessageID, answer.ID)
	equal(t, completion.Receipt.AuthorLabel, result.Hop.To)
	equal(t, completion.AnswerPeer.From, result.Hop.To)
	equal(t, completion.AnswerPeer.To, msgs[0].Peer.From)
	equal(t, completion.Receipt.ReplyTo.MessageID, msgs[0].ID)
	queue, err := d.ListQueuedTurns(a.ID)
	check(t, err)
	equal(t, len(queue), 1)
	if queue[0].SenderRole != "channel_resume" || !cause.SameCause(queue[0].Cause) || queue[0].ChannelOrigin.Delivery.BindingID != "A-room" {
		t.Fatalf("resume %+v", queue[0])
	}
}

func TestForwardFencesEveryClosingPath(t *testing.T) {
	d := openTestDB(t)
	_, a := createProject(t, d)
	_, b := createProject(t, d)
	_, c := createProject(t, d)
	_, err := d.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "question", Cause: model.NewRoutingCause()})
	check(t, err)
	old := onlyDelivery(t, d, b.ID)
	check(t, d.StartPeerDelivery(old))
	_, err = d.ForwardPeerRequest(*b, old, model.PeerForward{To: c.ID, TargetID: c.ID})
	check(t, err)
	current := onlyDelivery(t, d, c.ID)
	for _, field := range []string{"receiver", "request", "generation", "old"} {
		bad := current
		switch field {
		case "receiver":
			bad.Receiver = old.Receiver
		case "request":
			bad.RequestID = old.RequestID
		case "generation":
			bad.Generation = old.Generation
		case "old":
			bad = old
		}
		if d.StartPeerDelivery(bad) == nil {
			t.Fatal("stale start", field)
		}
		receipt, err := d.FailPeerDelivery(bad, "stale failure")
		check(t, err)
		equal(t, receipt, nil)
		receipt, err = transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
			return finishPeerDelivery(tx, bad, "late answer", "old-assistant")
		})
		check(t, err)
		equal(t, receipt, nil)
	}
	still := onlyDelivery(t, d, c.ID)
	if !still.SameLeg(current) || still.Started {
		t.Fatal(still)
	}
	_, err = d.DeleteProject(c.ProjectID)
	check(t, err)
	r, err := d.FailPeerDelivery(still, "missing recipient")
	check(t, err)
	equal(t, r.ThreadID, a.ID)
	extra, err := d.FailPeerDelivery(still, "duplicate")
	check(t, err)
	equal(t, extra, nil)
	_, err = d.DeleteProject(a.ProjectID)
	check(t, err)
	rows, err := d.PeerDeliveries("")
	check(t, err)
	equal(t, len(rows), 0)
}

func TestForwardGuardRollback(t *testing.T) {
	for _, code := range []string{"svp_private", "retired_handle", "address_changed", "target_deleted", "target_resolved", "target_paused", "server_owned", "cycle", "pending_children", "hop_limit", "depth_limit", "root_budget", "sender_budget"} {
		t.Run(code, func(t *testing.T) {
			d := openTestDB(t)
			_, a := createProject(t, d)
			_, b := createProject(t, d)
			_, c := createProject(t, d)
			root := model.NewRoutingCause()
			_, err := d.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "ask", Cause: root})
			check(t, err)
			p := onlyDelivery(t, d, b.ID)
			check(t, d.StartPeerDelivery(p))
			f := model.PeerForward{To: c.ID, TargetID: c.ID}
			want := code
			switch code {
			case "svp_private":
				t.Setenv("TERRACE_SVP_THREAD", c.ID)
			case "retired_handle":
				f.To = c.ProjectID + "/" + c.Handle
				_, err = d.UpdateThread(c.ID, model.ThreadPatch{Handle: pointer("changed")})
			case "target_resolved":
				_, err = d.conn.Exec("UPDATE threads SET status='resolved' WHERE id=?", c.ID)
			case "address_changed":
				f.TargetID = b.ID
			case "target_deleted", "target_paused", "server_owned":
				f.Rejection = code
			case "cycle":
				f.To, f.TargetID = a.ID, a.ID
			case "pending_children":
				_, err = d.SendPeerMessage(*b, model.PeerSend{Caller: &p, To: c.ID, TargetID: c.ID, Body: "child", Cause: p.TurnCause()})
			case "hop_limit":
				_, err = d.conn.Exec("UPDATE peer_exchanges SET hop=4,cause_json=json_set(cause_json,'$.forwarders',json_array('b1','b2','b3','b4')) WHERE id=?", p.ID)
			case "depth_limit":
				_, err = d.conn.Exec("UPDATE peer_exchanges SET cause_json=json_set(cause_json,'$.depth',4) WHERE id=?", p.ID)
			case "root_budget":
				want = "send_limit"
				_, err = d.conn.Exec("UPDATE peer_root_budgets SET used=16")
			case "sender_budget":
				want = "send_limit"
				_, err = d.conn.Exec("INSERT INTO peer_sender_budgets(root_id,sender,used) VALUES(?,?,4)", root.RootID, b.ID)
			}
			check(t, err)
			count := func() int {
				var n int
				check(t, d.conn.QueryRow("SELECT used FROM peer_root_budgets WHERE root_id=?", root.RootID).Scan(&n))
				return n
			}
			before := count()
			_, err = d.ForwardPeerRequest(*b, p, f)
			peerCode(t, err, want)
			equal(t, count(), before)
			equal(t, onlyDelivery(t, d, b.ID).Generation, 0)
		})
	}
}

func TestCompetingForwardsHaveOneWinner(t *testing.T) {
	d := openTestDB(t)
	_, a := createProject(t, d)
	_, b := createProject(t, d)
	_, c := createProject(t, d)
	_, other := createProject(t, d)
	root := model.NewRoutingCause()
	_, err := d.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "choose one", Cause: root})
	check(t, err)
	p := onlyDelivery(t, d, b.ID)
	check(t, d.StartPeerDelivery(p))
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, target := range []*model.Thread{c, other} {
		go func() {
			<-start
			_, err := d.ForwardPeerRequest(*b, p, model.PeerForward{To: target.ID, TargetID: target.ID})
			results <- err
		}()
	}
	close(start)
	success := 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else {
			peerCode(t, err, "stale_peer_leg")
		}
	}
	equal(t, success, 1)
	var used int
	check(t, d.conn.QueryRow("SELECT used FROM peer_root_budgets WHERE root_id=?", root.RootID).Scan(&used))
	equal(t, used, 2)
	legs, err := d.PeerDeliveries("")
	check(t, err)
	equal(t, len(legs), 1)
	equal(t, legs[0].Generation, 1)
}
