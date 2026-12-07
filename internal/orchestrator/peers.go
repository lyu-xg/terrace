package orchestrator

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type peerStore interface {
	SendPeerMessage(source, target model.Thread, from, to, body string, caller *model.PeerDelivery, channelReturn *model.ChannelOrigin) ([]model.Message, error)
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
	if source.Status == "resolved" || (o.threads[source.ID] != nil && o.threads[source.ID].settling != nil) {
		return nil, errors.New("sending Coordinator is no longer active")
	}
	if tool == "list_coordinators" {
		project := source.ProjectID
		for k, v := range args {
			value, ok := v.(string)
			if k != "project" || !ok {
				return nil, &model.AddressError{Code: "invalid_argument", Detail: "list_coordinators accepts only an optional project string"}
			}
			project = value
		}
		directory, err := o.store.ListCoordinatorDirectory(project)
		if err != nil {
			return nil, err
		}
		if o.deletingProjects[directory.Project.ID] {
			return nil, ErrProjectNotFound
		}
		return directory, nil
	}
	if tool == "list_peer_projects" {
		projects, err := o.store.ListProjects()
		if err != nil {
			return nil, err
		}
		list := []map[string]string{}
		for _, p := range projects {
			if p.ID != source.ProjectID && !o.deletingProjects[p.ID] {
				list = append(list, map[string]string{"id": p.ID, "name": p.Name, "description": truncate(p.Description, 240)})
			}
		}
		return map[string]any{"projects": list}, nil
	}
	targetID := toolString(args, "project_id", "")
	body := strings.TrimSpace(toolString(args, "message", ""))
	if body == "" || utf8.RuneCountInString(body) > 16000 {
		return nil, errors.New("message must contain 1 to 16000 characters")
	}
	if targetID == source.ProjectID {
		return nil, errors.New("choose another project")
	}
	target, err := o.availableProjectLocked(targetID)
	if err != nil {
		return nil, err
	}
	dest, err := o.store.GetCoordinatorThread(target.ID)
	if err != nil {
		return nil, err
	}
	if dest != nil && o.serverOwned[dest.ID] {
		return nil, errors.New("receiving Coordinator has a detached turn; resume its server and use --server")
	}
	if dest == nil {
		return nil, ErrThreadNotFound
	}
	from, err := o.availableProjectLocked(source.ProjectID)
	if err != nil {
		return nil, err
	}
	if o.peers == nil {
		return nil, errors.New("peer message storage unavailable")
	}
	var caller *model.PeerDelivery
	if s := o.threads[source.ID]; s != nil && s.active != nil {
		caller = s.active.input.peer
	}
	messages, err := o.peers.SendPeerMessage(*source, *dest, from.Name, target.Name, body, caller, o.activeDeliveryLocked(source.ID))
	if err != nil {
		return nil, err
	}
	o.publishPeerMessage(source, messages[0])
	o.publishPeerMessage(dest, messages[1])
	if err := o.wakePeerLocked(dest); err != nil {
		p := model.PeerDelivery{ID: messages[0].ID, Sender: source.ID, Receiver: dest.ID}
		if failErr := o.failPeerLocked(p, "The receiving turn could not be scheduled."); failErr != nil {
			return nil, errors.Join(err, failErr)
		}
	}
	return map[string]any{"status": "accepted", "message_id": messages[0].ID}, nil
}

func (o *Orchestrator) publishPeerMessage(t *model.Thread, m model.Message) {
	o.bus.Publish("message.created", map[string]any{"project_id": t.ProjectID, "thread_id": t.ID, "message": m})
	if fresh, err := o.store.GetThread(t.ID); err == nil && fresh != nil {
		s := o.threads[t.ID]
		fresh.IsRunning = s != nil && s.active != nil
		o.publishThread(fresh)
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
	_, err := o.startNextLocked(thread, state, "")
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
		return false, err
	}
	input := turnInput{peer: &p, senderRole: msg.Role, authorLabel: msg.AuthorLabel, prompt: msg.Content, replyTo: msg.ReplyTo, preRecorded: true}
	if err = o.startLocked(thread, state, input); err != nil {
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
			if s != nil && s.active != nil && s.active.input.peer != nil && s.active.input.peer.ID == p.ID {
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
		if err := o.wakePeerLocked(t); err != nil {
			return err
		}
	}
	return nil
}
