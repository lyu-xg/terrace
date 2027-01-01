package model

import (
	"errors"
	"strings"
	"unicode"
)

var ErrChannelConflict = errors.New("channel binding or lease conflict")
var ErrAutoBindLimit = errors.New("hourly auto-create limit reached")
var ErrChannelInput = errors.New("invalid channel input")
var ErrChannelSecretBlocked = errors.New("channel delivery blocked: remove detected credentials before sending")
var ErrChannelUnavailable = errors.New("channel delivery is temporarily unavailable")
var ErrChannelMessageImmutable = errors.New("send a separate correction to preserve the channel sender’s original message")
var ErrChannelUnbound = errors.New("conversation is unbound")

type ChannelBindingPatch struct {
	Topic, Running, Outbound *string
	Owners                   *[]string
	ExecPolicy               *ExecutionPolicy
	Disable                  bool
}

type ChannelOpsAlert struct {
	ID         string `json:"id"`
	ProjectID  string `json:"project_id"`
	BindingID  string `json:"binding_id"`
	ThreadID   string `json:"thread_id"`
	DeliveryID string `json:"delivery_id"`
	Kind       string `json:"kind"`
	Summary    string `json:"summary"`
	Detail     string `json:"detail"`
	CreatedAt  string `json:"created_at"`
	AckedAt    string `json:"acked_at"`
}

type ChannelBinding struct {
	OutboundMode      string           `json:"outbound_mode"`
	ExecPolicy        *ExecutionPolicy `json:"exec_policy,omitempty"`
	ID                string           `json:"id"`
	ProjectID         string           `json:"project_id"`
	AdapterID         string           `json:"adapter_id"`
	ConversationID    string           `json:"conversation_id"`
	ConversationKind  string           `json:"conversation_kind"`
	LastSeen          string           `json:"last_seen,omitempty"`
	ConversationTitle string           `json:"conversation_title,omitempty"`
	ThreadID          string           `json:"thread_id,omitempty"`
	TopicMode         string           `json:"topic_mode"`
	RunningMode       string           `json:"running_mode"`
	OwnerIDs          []string         `json:"owner_ids"`
	DisabledAt        string           `json:"disabled_at,omitempty"`
	DeadItems         int              `json:"dead_items,omitempty"`
}

type ChannelConversation struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}
type ChannelDiscovery struct {
	AdapterID string `json:"adapter_id"`
	ChannelConversation
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen"`
	Count     int64  `json:"count"`
}

type ChannelTopic struct {
	QuoteChain bool   `json:"quote_chain,omitempty"`
	ID         string `json:"id"`
	RootID     string `json:"root_id"`
}

// ChannelLabel renders adapter-supplied labels on one bounded line.
func ChannelLabel(s string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r == '[' || r == ']':
			return -1
		case unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return ' '
		default:
			return r
		}
	}, s)
	label := strings.Join(strings.Fields(clean), " ")
	chars := []rune(label)
	return string(chars[:min(len(chars), 120)])
}

type ChannelSender struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Tenant string `json:"tenant,omitempty"`
	Role   string `json:"role,omitempty"`

	// ID remains the binding's owner-list principal. StableID is additional
	// identity metadata supplied by the adapter for the turn context.
	StableID     string `json:"stable_id,omitempty"`
	StableIDType string `json:"stable_id_type,omitempty"`
	TenantKey    string `json:"tenant_key,omitempty"`
}
type ChannelQuote struct {
	ID         string `json:"id"`
	SenderName string `json:"sender_name"`
	Text       string `json:"text"`
}
type ChannelEvent struct {
	PlatformRootID *string             `json:"platform_root_id,omitempty"`
	MentionedBot   *bool               `json:"mentioned_bot,omitempty"`
	EventID        string              `json:"event_id"`
	MessageIDs     []string            `json:"message_ids"`
	ReplyToID      string              `json:"reply_to_id"`
	Conversation   ChannelConversation `json:"conversation"`
	Topic          ChannelTopic        `json:"topic"`
	Sender         ChannelSender       `json:"sender"`
	Text           string              `json:"text"`
	Quoted         []ChannelQuote      `json:"quoted"`
	AttachmentIDs  []string            `json:"attachment_ids"`
	Seed           *ChannelQuote       `json:"seed"`
}
type ChannelTarget struct {
	QuoteChain     bool   `json:"quote_chain,omitempty"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	RootID         string `json:"root_id,omitempty"`
	ReplyToID      string `json:"reply_to_id"`
}
type ChannelDelivery struct {
	// An explicit empty platform root distinguishes a routing anchor from an observed root.
	PlatformRootID *string `json:"platform_root_id,omitempty"`
	BindingID      string  `json:"binding_id"`
	CausalID       string  `json:"causal_id"`
	ChannelTarget
}
type ChannelSource struct {
	MentionedBot *bool               `json:"mentioned_bot,omitempty"`
	Conversation ChannelConversation `json:"conversation"`
	MessageIDs   []string            `json:"message_ids"`
	Sender       ChannelSender       `json:"sender"`
	Quoted       []ChannelQuote      `json:"quoted,omitempty"`
	Seed         *ChannelQuote       `json:"seed,omitempty"`
}

const RoleChannelOutbound = "channel_outbound"
const ChannelThreadContextLimit = 32 << 10

type ChannelOutbound struct {
	Automatic          bool     `json:"automatic,omitempty"`
	ThreadContext      string   `json:"thread_context,omitempty"`
	ViaTool            bool     `json:"via_tool,omitempty"`
	Mode               string   `json:"mode"`
	SourceLabel        string   `json:"source_label,omitempty"`
	ContentKind        string   `json:"content_kind,omitempty"`
	PlatformMessageIDs []string `json:"platform_message_ids,omitempty"`
	OutboxID           string   `json:"outbox_id,omitempty"`
	DeliveryStatus     string   `json:"delivery_status"`
	SilentReason       string   `json:"silent_reason,omitempty"`
	SourceMessageID    string   `json:"source_message_id,omitempty"`
	SentAt             string   `json:"sent_at,omitempty"`
}

// ChannelSendOptions are supplied only by the authenticated MCP handler.
type ChannelSendOptions struct {
	ReplyToID     string
	InThread      *bool
	Current       ChannelTarget
	InheritReply  *bool // nil uses the direct-message default.
	DuplicateOnly bool
}

// Mode and Send are chosen by the authenticated endpoint, never by the request body.
type ChannelOutboundInput struct {
	Automatic     bool                `json:"-"` // Set only by the orchestrator for automatic alerts.
	OpenTopic     bool                `json:"open_topic,omitempty"`
	ThreadContext string              `json:"thread_context,omitempty"`
	Send          *ChannelSendOptions `json:"-"`

	Mode               string   `json:"-"`
	AdapterID          string   `json:"adapter_id,omitempty"`
	ConversationID     string   `json:"conversation_id,omitempty"`
	BindingID          string   `json:"binding_id,omitempty"`
	ThreadID           string   `json:"thread_id,omitempty"`
	TopicID            string   `json:"topic_id,omitempty"`
	RootID             string   `json:"root_id,omitempty"`
	Content            string   `json:"content"`
	ContentKind        string   `json:"content_kind,omitempty"`
	SourceLabel        string   `json:"source_label,omitempty"`
	PlatformMessageID  string   `json:"platform_message_id,omitempty"`
	PlatformMessageIDs []string `json:"platform_message_ids,omitempty"`
	IdempotencyKey     string   `json:"idempotency_key,omitempty"`
	SourceMessageID    string   `json:"source_message_id,omitempty"`
	SentAt             string   `json:"sent_at,omitempty"`
}

type ChannelOutboundResult struct {
	Status    string   `json:"status"`
	BindingID string   `json:"binding_id"`
	ThreadID  string   `json:"thread_id"`
	MessageID string   `json:"message_id"`
	OutboxID  string   `json:"outbox_id,omitempty"`
	Created   bool     `json:"created_thread"`
	Message   *Message `json:"-"`
	Thread    *Thread  `json:"-"`
}

type ChannelOrigin struct {
	Nudged   bool             `json:"nudged,omitempty"`
	Outbound *ChannelOutbound `json:"outbound,omitempty"`
	Delivery ChannelDelivery  `json:"delivery"`
	Source   *ChannelSource   `json:"source,omitempty"`
}

// Inherit retains only the reply destination on derived turns.
func (o *ChannelOrigin) Inherit() *ChannelOrigin {
	if o == nil {
		return nil
	}
	return &ChannelOrigin{Delivery: o.Delivery, Nudged: o.Nudged}
}
func (o *ChannelOrigin) SameRequest(p *ChannelOrigin) bool {
	if o == nil || p == nil {
		return o == p
	}
	return o.Delivery.BindingID == p.Delivery.BindingID && o.Delivery.CausalID == p.Delivery.CausalID
}
func (o *ChannelOrigin) FromChat() bool { return o != nil && o.Source != nil }

type ChannelResult struct {
	DismissedChoice       *ThreadRequest    `json:"-"`
	Resolution            ChannelResolution `json:"-"`
	Status                string            `json:"status"`
	ThreadID              string            `json:"thread_id,omitempty"`
	QueueID               string            `json:"queue_id,omitempty"`
	Reason                string            `json:"reason,omitempty"`
	Seen                  []string          `json:"seen_message_ids,omitempty"`
	Created               bool              `json:"-"`
	BindingHandlesUpdated bool              `json:"-"`
}
type ChannelItem struct {
	ContentKind      string        `json:"content_kind,omitempty"`
	PlatformRootID   *string       `json:"platform_root_id,omitempty"`
	BindingID        string        `json:"binding_id"`
	ThreadID         string        `json:"thread_id"`
	TopicMode        string        `json:"topic_mode,omitempty"`
	ConversationKind string        `json:"conversation_kind,omitempty"`
	ID               string        `json:"id"`
	LeaseID          string        `json:"lease_id"`
	Kind             string        `json:"kind"`
	Content          string        `json:"content"`
	Target           ChannelTarget `json:"target"`
	LeaseUntil       string        `json:"lease_until"`
}

// A polling adapter can exhaust a delivery lease without a final acknowledgement.
type ChannelLeaseExpiry struct {
	Thread   Thread
	Messages []Message
}

type ChannelDeadNotice struct {
	OutboxID       string `json:"outbox_id"`
	ConversationID string `json:"conversation_id"`
	Kind           string `json:"kind"`
	Attempts       int    `json:"attempts"`
	LastError      string `json:"last_error"`
}

type ChannelAck struct {
	PlatformRootID     string   `json:"platform_root_id,omitempty"`
	LeaseID            string   `json:"lease_id"`
	Status             string   `json:"status"`
	PlatformMessageIDs []string `json:"platform_message_ids"`
	TopicID            string   `json:"topic_id"`
	RootID             string   `json:"root_id"`
	Retryable          bool     `json:"retryable"`
	Error              string   `json:"error"`
}
type ChannelFinish struct {
	// A decision turn is eligible only on a normal direct finish, never a split.
	Decision        *QueuedTurn
	InternalFailure bool
	Kind, Content   string
	// Origin is the committed delivery outcome returned by UpdateMessage.
	Origin *ChannelOrigin
}

// ChannelBindEntry contains the writable fields of a desired binding.
type ChannelBindEntry struct {
	ProjectID        string   `json:"project_id"`
	AdapterID        string   `json:"adapter_id"`
	ConversationID   string   `json:"conversation_id"`
	ConversationKind string   `json:"conversation_kind"`
	ThreadID         string   `json:"thread_id,omitempty"`
	TopicMode        string   `json:"topic_mode,omitempty"`
	RunningMode      string   `json:"running_mode,omitempty"`
	OwnerIDs         []string `json:"owner_ids,omitempty"`
	ResetSession     bool     `json:"reset_session,omitempty"`
}

type ChannelPlanResult struct {
	DiscoveredKind string         `json:"discovered_kind,omitempty"`
	ResetSession   bool           `json:"reset_session,omitempty"`
	Binding        ChannelBinding `json:"binding"`
	Status         string         `json:"status"`
	Error          string         `json:"error,omitempty"`
}

type ChannelOutboundWindow struct {
	Rows    []Message
	SeenSeq int64
	Total   int
}

type ChannelOutboundProgress struct {
	BindingID string `json:"binding_id"`
	ThreadID  string `json:"thread_id"`
	SeenSeq   int64  `json:"outbound_seen_seq"`
	Unseen    int    `json:"unseen_outbound_count"`
}

type ChannelInventory struct {
	Outbound          []ChannelOutboundProgress `json:"outbound"`
	CoordinatorTitles map[string]string         `json:"coordinator_titles,omitempty"`
	Bindings          []ChannelBinding          `json:"bindings"`
	Discoveries       []ChannelDiscovery        `json:"discoveries"`
}

type AutoBindPolicy struct {
	OutboundMode    string           `json:"outbound_mode"`
	ExecPolicy      *ExecutionPolicy `json:"exec_policy"`
	TemplateProject string           `json:"template_project"`
	Name            string           `json:"name"`
	OwnerIDs        []string         `json:"owner_ids"`
	TenantKeys      []string         `json:"tenant_keys"`
	HourlyLimit     int              `json:"hourly_limit"`
	ResetSession    bool             `json:"reset_session"`
	TopicMode       string           `json:"topic_mode,omitempty"`
	RunningMode     string           `json:"running_mode,omitempty"`
}

type AdapterDiscovery struct {
	ChannelConversation
	LastSeen string `json:"last_seen"`
}

type AdapterChannelState struct {
	Bindings         []ChannelBinding `json:"bindings"`
	AutoBindRevision string           `json:"autobind_revision,omitempty"`
}

type ChannelResolution struct {
	AwaitingBinding bool
	Binding         *ChannelBinding
	NewProject      *Project
	Bound           bool
}

type ChannelAdmissionCheck func(project, thread string, binding bool) error

// ChannelEventAdmission callbacks run synchronously under the caller's
// scheduling lock and the store transaction. They must not acquire either lock.
type ChannelEventAdmission struct {
	Ready  ChannelAdmissionCheck
	Active func(thread, binding, message string) bool
}

type ChannelStore interface {
	AdapterChannelState(adapter, conversation string) (AdapterChannelState, error)
	AutoBindPolicy(adapter string) (*AutoBindPolicy, error)
	SetAutoBindPolicy(adapter string, policy *AutoBindPolicy) error
	ResolveChannelConversation(adapter string, chat ChannelConversation, sender ChannelSender, ready ChannelAdmissionCheck) (ChannelResolution, error)
	AdapterDiscoveries(adapter string) ([]AdapterDiscovery, error)
	ApplyChannelBindings(entries []ChannelBindEntry, dryRun bool, ready func(project, thread string) error) ([]ChannelPlanResult, error)
	ChannelInventory(project string) (ChannelInventory, error)
	RecordChannelDiscovery(adapter string, conversation ChannelConversation) error
	ListChannelDiscoveries() ([]ChannelDiscovery, error)
	ChannelExecutionPolicy(project, thread, binding string, related ...string) (*ExecutionPolicy, error)
	ListChannelBindings(projectID, adapterID string) ([]ChannelBinding, error)
	CreateChannelBinding(ChannelBinding, bool) (*ChannelBinding, error)
	PatchChannelBinding(project, id string, patch ChannelBindingPatch) error
	MarkChannelDecision(delivery ChannelDelivery, noReply bool) error
	ListChannelOpsAlerts(project string, unacked bool) ([]ChannelOpsAlert, error)
	AckChannelOpsAlert(project, id string) (bool, error)
	AcceptChannelEvent(adapter string, event ChannelEvent, admission *ChannelEventAdmission) (ChannelResult, error)
	SameChannelTarget(binding string, a, b ChannelTarget) (bool, error)
	ClaimChannelDeadNotice(adapter string) (*ChannelDeadNotice, error)
	ClaimChannelOutbox(adapter string, limit int) ([]ChannelItem, []ChannelLeaseExpiry, error)
	CreateChannelOutbound(input ChannelOutboundInput, ready ChannelAdmissionCheck) (ChannelOutboundResult, error)
	ListUnseenChannelOutbound(threadID, beforeMsgID, historyAfterID string, limit int) (ChannelOutboundWindow, error)
	QuotedChannelOutbound(threadID, bindingID string, ids []string, limit int) ([]Message, error)
	AckChannelOutbox(adapter, id string, ack ChannelAck) (*Thread, *Message, error)
	AddChannelAttachment(adapter, conversation, binding string, a Attachment) (*Attachment, error)
	CreateChannelTurn(assistant Message, input *Message, queueIDs, reportIDs []string) (*Message, *Message, error)
	SetQueuedOrigin(threadID, queueID string, origin *ChannelOrigin) error
}
