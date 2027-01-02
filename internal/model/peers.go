package model

// Four notes plus a full peer question must fit CLI transports that take a single argv element.
const MaxForwardNoteRunes = 1024

// PeerHop is the public receipt for one accepted transfer of an ask.
type PeerHop struct {
	Generation         int    `json:"generation"`
	RequestID          string `json:"request_id"`
	FromThreadID       string `json:"from_thread_id"`
	From               string `json:"from"`
	RecipientThreadID  string `json:"recipient_thread_id"`
	RecipientProjectID string `json:"recipient_project_id"`
	RecipientMessageID string `json:"recipient_message_id"`
	To                 string `json:"to"`
	Address            string `json:"address"`
	Note               string `json:"note,omitempty"`
}

// PeerRef points to the other side of a Coordinator exchange.
type PeerRef struct {
	Hops           []PeerHop `json:"hops,omitempty"`
	Kind           string    `json:"kind,omitempty"`
	State          string    `json:"state,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	From           string    `json:"from,omitempty"`
	SenderThreadID string    `json:"sender_thread_id,omitempty"`
	To             string    `json:"to,omitempty"`
	ProjectID      string    `json:"project_id"`
	ThreadID       string    `json:"thread_id"`
	MessageID      string    `json:"message_id"`
}

// PeerDelivery tracks a transcript entry until its Coordinator finishes processing it.
type PeerDelivery struct {
	Generation int
	Forwarders []string
	Notify     bool
	Cause      *RoutingCause // sender's path before this leg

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
	cause := p.Cause
	for _, desk := range p.Forwarders {
		cause = cause.AtSender(desk)
	}
	return cause.ToReceiver(p.Receiver)
}

func (p PeerDelivery) SameLeg(other PeerDelivery) bool {
	return p.ID == other.ID && p.Receiver == other.Receiver && p.RequestID == other.RequestID && p.Generation == other.Generation && p.ReplyID == other.ReplyID
}

func (p PeerDelivery) ForwardReceipt(ref *PeerRef) *PeerHop {
	if ref != nil {
		for i := range ref.Hops {
			h := &ref.Hops[i]
			if h.Generation == p.Generation && h.FromThreadID == p.Receiver && h.RequestID == p.RequestID {
				return h
			}
		}
	}
	return nil
}

type PeerForward struct {
	To, Note, TargetID, Rejection string
}

type ForwardResult struct {
	Hop                         PeerHop
	Sent, Desk, Received, Audit *Message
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
	Requeue    bool     // retry a steered leg, falling back to Body at the retry limit
	Receipt    *Message // set by the store only after the result commits
	AnswerPeer *PeerRef // local assistant link, set only after commit
}
