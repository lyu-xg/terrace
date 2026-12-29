package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type peerStore interface {
	ResolveCoordinatorAddress(localProject, address string) (*model.CoordinatorEntry, error)
	ForwardPeerRequest(model.Thread, model.PeerDelivery, model.PeerForward) (*model.ForwardResult, error)
	SendPeerMessage(source model.Thread, send model.PeerSend) ([]model.Message, error)
	PeerDeliveries(threadID string) ([]model.PeerDelivery, error)
	PendingPeerCount(sender, origin string) (int, error)
	StartPeerDelivery(model.PeerDelivery) error
	FailPeerDelivery(model.PeerDelivery, string) (*model.Message, error)
}

// PendingPeerCount tells headless callers whether their own question is still
// awaiting a receipt or final synthesis. Concurrent users wait independently.
func (o *Orchestrator) PendingPeerCount(threadID, userMessageID string) (int, error) {
	if userMessageID == "" || o.peers == nil {
		return 0, nil
	}
	return o.peers.PendingPeerCount(threadID, userMessageID)
}

func (o *Orchestrator) dispatchPeerTool(ctx context.Context, id mcp.Identity, tool string, args map[string]any) (any, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.closed {
		return nil, ErrClosed
	}
	source, err := o.requireThreadLocked(id.ThreadID)
	if err != nil {
		return nil, err
	}
	if source.ProjectID != id.ProjectID || source.Role != "coordinator" {
		return nil, errors.New("peer messaging requires this project's Coordinator")
	}
	if o.deletingProjects[source.ProjectID] || source.Status == "resolved" || (o.threads[source.ID] != nil && o.threads[source.ID].settling != nil) {
		return nil, errors.New("sending Coordinator is no longer active")
	}
	if tool == "forward_request" {
		return o.forwardPeerLocked(source, args)
	}
	if tool == "list_coordinators" {
		project := source.ProjectID
		includeResolved := false
		for k, v := range args {
			var ok bool
			switch k {
			case "project":
				project, ok = v.(string)
			case "include_resolved":
				includeResolved, ok = v.(bool)
			}
			if !ok {
				return nil, &model.AddressError{Code: "invalid_argument", Detail: "expected optional project string and include_resolved boolean"}
			}
		}
		directory, err := o.store.ListCoordinatorDirectoryWithOptions(project, includeResolved)
		if err != nil {
			return nil, err
		}
		if o.deletingProjects[directory.Project.ID] {
			return nil, ErrProjectNotFound
		}
		return directory, nil
	}
	if tool == "list_peer_projects" {
		projects, err := o.store.ListPeerProjects(source.ProjectID)
		if err != nil {
			return nil, err
		}
		list := []map[string]string{}
		for _, p := range projects {
			if !o.deletingProjects[p.ID] {
				list = append(list, map[string]string{"id": p.ID, "name": p.Name, "description": p.Description})
			}
		}
		return map[string]any{"projects": list}, nil
	}
	if tool == "set_my_charter" || tool == "update_project_description" {
		text, ok := args["text"].(string)
		if !ok || len(args) != 1 {
			return nil, &model.AddressError{Code: "invalid_argument", Detail: tool + " accepts only a text string"}
		}
		if tool == "set_my_charter" {
			updated, err := o.store.UpdateThread(source.ID, model.ThreadPatch{Charter: &text})
			if err != nil {
				return nil, err
			}
			if updated == nil {
				return nil, ErrThreadNotFound
			}
			o.publishThreadWithRunningStateLocked(updated)
			return map[string]string{"charter": updated.Charter}, nil
		}
		if !source.IsDefault {
			return nil, errors.New("only the default Coordinator may update the project description")
		}
		text = strings.TrimSpace(text)
		if utf8.RuneCountInString(text) > 240 {
			return nil, &model.AddressError{Code: "invalid_argument", Detail: "project description must be at most 240 characters"}
		}
		project, err := o.store.UpdateProject(source.ProjectID, model.ProjectPatch{Description: &text})
		if err != nil {
			return nil, err
		}
		if project == nil {
			return nil, ErrProjectNotFound
		}
		o.bus.Publish("project.updated", map[string]any{"project": *project})
		return map[string]string{"description": project.Description}, nil
	}
	to, ok := args["to"].(string)
	body, bodyOK := args["message"].(string)
	body = strings.TrimSpace(body)
	invalid := func(detail string) error { return &model.AddressError{Code: "invalid_argument", Detail: detail} }
	if !ok || !bodyOK || body == "" || utf8.RuneCountInString(body) > 16000 {
		return nil, invalid("to and message must be strings; message must contain 1 to 16000 characters")
	}
	expect := true
	if v, specified := args["expect_reply"]; specified {
		if expect, ok = v.(bool); !ok {
			return nil, invalid("expect_reply must be a boolean")
		}
	}
	for k := range args {
		if k != "to" && k != "message" && k != "expect_reply" {
			return nil, invalid("message_coordinator accepts only to, message and expect_reply")
		}
	}
	if o.peers == nil {
		return nil, errors.New("peer message storage unavailable")
	}
	entry, err := o.peers.ResolveCoordinatorAddress(source.ProjectID, to)
	if err != nil {
		return nil, err
	}
	dest, err := o.store.GetThread(entry.ThreadID)
	if err != nil {
		return nil, err
	}
	if dest == nil {
		return nil, ErrThreadNotFound
	}
	send := model.PeerSend{To: to, TargetID: dest.ID, Body: body, Notify: !expect, Cause: o.activeCauseLocked(source.ID), ChannelReturn: o.activeDeliveryLocked(source.ID)}
	if state := o.threads[source.ID]; state != nil && state.active != nil {
		send.Caller = state.active.input.peer
	}
	send.Rejection = o.peerRejectionLocked(dest)
	messages, err := o.peers.SendPeerMessage(*source, send)
	if err != nil {
		return nil, err
	}
	sent := messages[0]
	o.publishPeerMessage(source, sent)
	if sent.Peer.State == "rejected" {
		receipt := map[string]any{"status": "rejected", "code": sent.Peer.Reason, "recipient_thread_id": dest.ID, "receipt_id": sent.ID}
		if sent.Peer.Reason == "server_owned" {
			receipt["detail"] = "Use the owning Terrace server with --server."
		}
		return receipt, nil
	}
	o.publishPeerMessage(dest, messages[1])
	if len(messages) > 2 {
		audit := messages[2]
		o.bus.Publish("message.created", map[string]any{"project_id": dest.ProjectID, "thread_id": audit.ThreadID, "message": audit})
	}
	receipt := map[string]any{"status": "queued", "kind": sent.Peer.Kind, "exchange_id": sent.ID, "recipient_thread_id": dest.ID, "message_id": sent.ID}
	if o.standalone && send.Notify {
		receipt["detail"] = "Stored for the serving process. Use --server for immediate scheduling."
		return receipt, nil
	}
	if err := o.wakePeerLocked(dest); err != nil {
		p := model.PeerDelivery{ID: sent.ID, Sender: source.ID, Receiver: dest.ID, RequestID: messages[1].ID, Notify: !expect}
		if failErr := o.failPeerLocked(p, "The receiving turn could not be scheduled."); failErr != nil {
			return nil, errors.Join(err, failErr)
		}
	}
	return receipt, nil
}

func (o *Orchestrator) publishPeerMessage(t *model.Thread, m model.Message) {
	o.bus.Publish("message.created", map[string]any{"project_id": t.ProjectID, "thread_id": t.ID, "message": m})
	if fresh, err := o.store.GetThread(t.ID); err == nil && fresh != nil {
		o.publishThreadWithRunningStateLocked(fresh)
	}
}

func (o *Orchestrator) wakePeerLocked(thread *model.Thread) error {
	if o.closed || o.deletingProjects[thread.ProjectID] {
		return nil
	}
	state := o.stateLocked(thread.ID)
	defer o.pruneLocked(thread.ID, state)
	if state.paused {
		return o.failPausedPeerRequestsLocked(thread.ID)
	}
	if state.active != nil || state.settling != nil || thread.PendingRequest != nil {
		return nil
	}
	_, err := o.startNextLocked(thread, state, nil)
	return err
}

func (o *Orchestrator) failPausedPeerRequestsLocked(threadID string) error {
	if o.peers == nil {
		return nil
	}
	rows, err := o.peers.PeerDeliveries(threadID)
	if err != nil {
		return err
	}
	for _, p := range rows {
		if !p.Started && p.ReplyID == "" {
			if err := o.failPeerLocked(p, "The receiving Coordinator was paused before it could answer."); err != nil {
				return err
			}
		}
	}
	return nil
}

func (o *Orchestrator) startNextPeerLocked(thread *model.Thread, state *threadState) (bool, error) {
	if o.peers == nil {
		return false, nil
	}
	rows, err := o.peers.PeerDeliveries(thread.ID)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	// One-shot exec must not launch background notifications it would cancel on exit.
	if o.standalone {
		rows = slices.DeleteFunc(rows, func(p model.PeerDelivery) bool { return p.Notify })
		if len(rows) == 0 {
			return false, nil
		}
	}
	p := rows[0]
	if p.Started {
		return false, nil
	}
	_, mid := p.Destination()
	msg, err := o.store.GetThreadMessage(thread.ID, mid)
	if err != nil {
		return false, err
	}
	if msg == nil {
		return false, o.failPeerLocked(p, "The requested message is no longer available.")
	}
	if err = o.peers.StartPeerDelivery(p); err != nil {
		if errors.Is(err, model.ErrSVPPeer) {
			return false, o.failPeerLocked(p, err.Error())
		}
		return false, err
	}
	role := msg.Role
	if msg.Peer != nil && msg.Peer.ProjectID == thread.ProjectID {
		switch role {
		case "peer_request":
			role = "peer_local_request"
		case "peer_reply":
			role = "peer_local_reply"
		}
	}
	input := turnInput{peer: &p, cause: p.TurnCause(), senderRole: role, authorLabel: msg.AuthorLabel, prompt: msg.Content, replyTo: msg.ReplyTo, preRecorded: true}
	if p.ReplyID == "" && msg.Peer != nil {
		for _, h := range msg.Peer.Hops {
			if h.Note != "" {
				input.prompt += "\n\n[Forwarding note from " + h.From + "]\n" + h.Note
			}
		}
	}
	if err = o.startLocked(thread, state, input); err != nil {
		if errors.Is(err, ErrGuardPaused) {
			return false, nil
		}
		return false, errors.Join(err, o.failPeerLocked(p, "The receiving turn could not start."))
	}
	return true, nil
}

func (o *Orchestrator) notifyPeerReplyLocked(msg *model.Message) error {
	if msg == nil {
		return nil
	}
	thread, err := o.store.GetThread(msg.ThreadID)
	if thread == nil || err != nil {
		return err
	}
	if msg.Role == "peer_sent" && msg.Peer != nil && msg.Peer.Kind == "notify" {
		o.bus.Publish("message.updated", map[string]any{"project_id": thread.ProjectID, "thread_id": thread.ID, "message": *msg})
		return nil
	}
	if msg.ReplyTo != nil {
		sent, err := o.store.GetThreadMessage(thread.ID, msg.ReplyTo.MessageID)
		if err != nil {
			return err
		}
		if sent != nil {
			o.bus.Publish("message.updated", map[string]any{"project_id": thread.ProjectID, "thread_id": thread.ID, "message": *sent})
		}
	}
	o.publishPeerMessage(thread, *msg)
	return o.wakePeerLocked(thread)
}

func (o *Orchestrator) failPeerLocked(p model.PeerDelivery, reason string) error {
	msg, err := o.peers.FailPeerDelivery(p, reason)
	if err != nil || msg == nil {
		return err
	}
	return o.notifyPeerReplyLocked(msg)
}

// Never replay a request whose driver might already have performed work. A
// detached owner can finish its claimed exchange after reattachment.
func (o *Orchestrator) recoverPeerDeliveriesLocked() error {
	if o.peers == nil {
		return nil
	}
	rows, err := o.peers.PeerDeliveries("")
	if err != nil {
		return err
	}
	for _, p := range rows {
		tid, _ := p.Destination()
		if o.serverOwned[tid] {
			continue
		}
		t, err := o.store.GetThread(tid)
		if err != nil {
			return err
		}
		if t == nil {
			if err := o.failPeerLocked(p, "The receiving project was deleted before it could answer."); err != nil {
				return err
			}
			continue
		}
		if p.Waiting {
			continue
		}
		if p.Started {
			s := o.threads[tid]
			if s != nil && s.active != nil && s.active.input.peer != nil && s.active.input.peer.SameLeg(p) {
				continue
			}
			if err := o.failPeerLocked(p, "The server restarted before the receiving turn finished."); err != nil {
				return err
			}
			continue
		}
		if o.standalone {
			continue
		} // leave unrelated queued work for its owner
		if err := o.wakePeerLocked(t); err != nil && !errors.Is(err, ErrDriverUnavailable) {
			return err
		}
	}
	return nil
}
