package orchestrator

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

// Concurrent ordinary tool calls may finish together, but a transfer must not
// overtake a worker dispatch or parent a later send to the replacement leg.
func (o *Orchestrator) admitPeerTool(ctx context.Context, threadID, name string) (func(), error) {
	o.mu.Lock()
	state := o.threads[threadID]
	if state == nil || state.active == nil || state.active.input.peer == nil {
		o.mu.Unlock()
		return nil, nil
	}
	turn := state.active
	o.mu.Unlock()
	var release func()
	if name == "forward_request" {
		turn.peerTools.Lock()
		release = turn.peerTools.Unlock
	} else {
		turn.peerTools.RLock()
		release = turn.peerTools.RUnlock
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	retry := name == "forward_request" && turn.forwarded != nil
	if state.active != turn || turn.finished || (turn.reason != "" || turn.forwarded != nil) && !retry {
		release()
		return nil, &model.AddressError{Code: "stale_peer_leg", Detail: "This turn no longer owns the pending request."}
	}
	return release, nil
}

func (o *Orchestrator) peerRejectionLocked(dest *model.Thread) string {
	switch {
	case o.serverOwned[dest.ID]:
		return "server_owned"
	case o.deletingProjects[dest.ProjectID] || o.threads[dest.ID] != nil && o.threads[dest.ID].deleting:
		return "target_deleted"
	case o.threads[dest.ID] != nil && o.threads[dest.ID].paused:
		return "target_paused"
	}
	return ""
}

func matchesForwardCall(call model.ToolCall, hop *model.PeerHop) bool {
	if hop == nil || (call.Name != "forward_request" && !strings.HasSuffix(call.Name, "__forward_request")) {
		return false
	}
	args, ok := call.Parameters.(map[string]any)
	if !ok {
		args, ok = call.Input.(map[string]any)
	}
	if !ok || args["to"] != hop.Address {
		return false
	}
	note, exists := args["note"]
	if !exists {
		return len(args) == 1 && hop.Note == ""
	}
	return len(args) == 2 && note == hop.Note
}

func forwardReceipt(p model.PeerDelivery, h model.PeerHop) map[string]any {
	return map[string]any{"status": "forwarded", "exchange_id": p.ID, "from_thread_id": h.FromThreadID, "recipient_thread_id": h.RecipientThreadID, "hop": h.Generation + 1}
}

func (o *Orchestrator) forwardPeerLocked(source *model.Thread, args map[string]any) (any, error) {
	state := o.threads[source.ID]
	if !source.IsDefault || state == nil || state.active == nil || o.peers == nil {
		return nil, noForwardableAsk()
	}
	turn := state.active
	p := turn.input.peer
	if p == nil || p.Notify || p.ReplyID != "" || p.Receiver != source.ID {
		return nil, noForwardableAsk()
	}
	to, ok := args["to"].(string)
	note := ""
	if raw, exists := args["note"]; exists {
		var valid bool
		note, valid = raw.(string)
		if !valid {
			return nil, &model.AddressError{Code: "invalid_argument", Detail: "note must be a string"}
		}
	}
	for key := range args {
		if key != "to" && key != "note" {
			return nil, &model.AddressError{Code: "invalid_argument", Detail: "forward_request accepts only to and note."}
		}
	}
	if !ok || strings.TrimSpace(to) == "" || utf8.RuneCountInString(note) > model.MaxForwardNoteRunes {
		return nil, &model.AddressError{Code: "invalid_argument", Detail: "Expected to and an optional note of at most 1024 characters."}
	}
	if h := turn.forwarded; h != nil {
		if h.Address == to && h.Note == note {
			return forwardReceipt(*p, *h), nil
		}
		return nil, &model.AddressError{Code: "stale_peer_leg", Detail: "This request was already forwarded."}
	}
	if turn.reason != "" || turn.finished {
		return nil, noForwardableAsk()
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
		return nil, &model.AddressError{Code: "target_deleted", Detail: "Recipient was deleted."}
	}
	result, err := o.peers.ForwardPeerRequest(*source, *p, model.PeerForward{To: to, Note: note, TargetID: dest.ID, Rejection: o.peerRejectionLocked(dest)})
	if err != nil {
		return nil, err
	}
	turn.forwarded, turn.reason = &result.Hop, "forwarded"
	if d := turn.detached; d != nil {
		logTurnError(source.ID, "checkpoint forwarded turn", o.saveDetachedStateLocked(turn, state.steers))
		if d.started {
			logTurnError(source.ID, "end forwarded turn", d.files.Stop(turn.reason))
		}
	}
	turn.cancel()
	if result.Received != nil {
		o.bus.Publish("message.updated", map[string]any{"project_id": result.Received.Peer.ProjectID, "thread_id": p.Sender, "message": result.Sent})
		o.bus.Publish("message.updated", map[string]any{"project_id": source.ProjectID, "thread_id": source.ID, "message": result.Desk})
		o.publishPeerMessage(dest, *result.Received)
		if audit := result.Audit; audit != nil {
			o.bus.Publish("message.created", map[string]any{"project_id": dest.ProjectID, "thread_id": audit.ThreadID, "message": audit})
		}
		if err := o.wakePeerLocked(dest); err != nil {
			next := *p
			next.Receiver, next.RequestID, next.Generation = dest.ID, result.Received.ID, p.Generation+1
			logTurnError(dest.ID, "settle unschedulable forwarded ask", o.failPeerLocked(next, "The receiving turn could not be scheduled."))
		}
	}
	return forwardReceipt(*p, result.Hop), nil
}

func noForwardableAsk() error {
	return &model.AddressError{Code: "no_forwardable_request", Detail: "Only the default Coordinator handling a pending inbound ask can forward it."}
}
