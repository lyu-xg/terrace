package orchestrator

import (
	"time"

	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/model"
)

// Derive a principal from the current input only. Delivery, an approval
// floor, a display name and a binding owner list cannot identify a sender.
func (in turnInput) principal() identity.Principal {
	var p identity.Principal
	if in.origin != nil {
		p.BindingID = in.origin.Delivery.BindingID
	}
	if in.senderRole == "channel_decision" || in.peer != nil || in.cause.IsExternal() || in.scheduledKind() != "" || in.approvalReply ||
		in.cause != nil && (in.cause.ExternalReadOnly || in.cause.ApprovalFloor == model.ApprovalFloorScheduled) {
		return p
	}
	if in.origin.FromChat() {
		src := in.origin.Source
		p.ConversationID, p.ConversationKind = src.Conversation.ID, src.Conversation.Kind
		s := src.Sender
		p.SenderID, p.StableID, p.StableIDType, p.SenderRole = s.ID, s.StableID, s.StableIDType, s.Role
	} else if in.cause != nil && in.cause.Principal != nil {
		// Reports and other continuations can share the routing cause, but
		// only assignments and authenticated web submissions carry a sender.
		if in.senderRole == "coordinator" || in.senderRole == "user" && in.cause.Principal.BindingID == "" && in.origin == nil {
			return *in.cause.Principal
		}
	}
	return p
}

// Snapshot only the identity fields, never quoted messages or a signed
// credential. The existing cause JSON travels through tasks and queues.
func (o *Orchestrator) assignmentCauseLocked(thread string) *model.RoutingCause {
	cause := o.activeCauseLocked(thread)
	if cause == nil {
		return nil
	}
	next := *cause
	p := o.threads[thread].active.input.principal()
	next.Principal = nil
	if p.HasSender() || p.BindingID != "" {
		next.Principal = &p
	}
	return &next
}

func (o *Orchestrator) signTurn(req *model.TurnRequest, id string, in turnInput) error {
	if !req.ExecPolicy.NeedsTurnIdentity() {
		return nil
	}
	c := identity.Claims{Audience: req.ExecPolicy.TurnIdentityAudience, ProjectID: req.ProjectID, ThreadID: req.ThreadID, TurnID: id, Role: req.Role, ActorKind: "service", Principal: in.principal()}
	if c.HasSender() {
		c.ActorKind = "user"
	}
	token, err := o.turnSigner.Sign(c, time.Now())
	req.TurnIdentityToken = token
	return err
}
