package model

// PeerRef points to the other side of a Coordinator exchange.
type PeerRef struct {
	Kind           string `json:"kind,omitempty"`
	State          string `json:"state,omitempty"`
	Reason         string `json:"reason,omitempty"`
	From           string `json:"from,omitempty"`
	SenderThreadID string `json:"sender_thread_id,omitempty"`
	To             string `json:"to,omitempty"`
	ProjectID      string `json:"project_id"`
	ThreadID       string `json:"thread_id"`
	MessageID      string `json:"message_id"`
}

// PeerDelivery tracks a transcript entry until its Coordinator finishes processing it.
type PeerDelivery struct {
	Notify bool
	Cause  *RoutingCause // sender's path before this leg

	ID, Sender, Receiver, RequestID, ReplyID, Origin, ParentID string
	Started, Waiting                                           bool
}

func (p PeerDelivery) Destination() (threadID, messageID string) {
	if p.ReplyID != "" {
		return p.Sender, p.ReplyID
	}
	return p.Receiver, p.RequestID
}

// UserOrigin binds a synthesis to the asking user's CLI invocation. An
// answer addressed to a different project has no local user as its audience.
func (p *PeerDelivery) UserOrigin() *string {
	if p == nil {
		return nil
	}
	if p.ReplyID != "" {
		return &p.Origin
	}
	empty := ""
	return &empty
}

func (p PeerDelivery) TurnCause() *RoutingCause {
	if p.ReplyID != "" {
		return p.Cause
	}
	return p.Cause.ToReceiver(p.Receiver)
}

type PeerSend struct {
	To, TargetID, Body, Rejection string
	Notify                        bool
	Cause                         *RoutingCause
	Caller                        *PeerDelivery
	ChannelReturn                 *ChannelOrigin
}

// PeerCompletion commits a receipt with the assistant's final transcript.
type PeerCompletion struct {
	Delivery   PeerDelivery
	Body       string
	LinkAnswer bool
	Receipt    *Message // set by the store only after the result commits
}
