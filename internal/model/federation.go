package model

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

var (
	federationSlug   = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")
	federationPeerID = regexp.MustCompile("^peer_[a-z0-9]+$")
)

func ValidFederationSlug(s string) bool   { return federationSlug.MatchString(s) }
func ValidFederationPeerID(s string) bool { return federationPeerID.MatchString(s) }

// Keep the exact target grammar available to approval rules without importing
// the network client into the model.
func ValidFederationApprovalTarget(s string) bool {
	rest, ok := strings.CutPrefix(s, "federation:")
	peerID, alias, found := strings.Cut(rest, "/")
	return ok && found && ValidFederationPeerID(peerID) && ValidFederationSlug(alias)
}

const (
	RoleRemotePeerSent    = "remote_peer_sent"
	RoleRemotePeerRequest = "remote_peer_request"
	RoleRemotePeerReply   = "remote_peer_reply"
	RoleRemotePeerNotify  = "remote_peer_notify"
)

var (
	ErrFederationInviteInvalid    = errors.New("invalid or unavailable federation invite")
	ErrFederationPeerNotFound     = errors.New("federation peer not found")
	ErrFederationLinkNotFound     = errors.New("federation link not found")
	ErrFederationExchangeNotFound = errors.New("federation exchange not found")
	ErrFederationRateLimited      = errors.New("rate_limited")
	ErrFederationTurnDiscarded    = errors.New("stale remote turn discarded")
	ErrFederationReplay           = errors.New("replayed federation request")
	ErrFederationInactive         = errors.New("inactive federation peer or link")
	ErrFederationConflict         = errors.New("federation state conflict")
	ErrFederationInvalid          = errors.New("invalid federation data")
)

// RemotePeerRef is transcript provenance only. Remote aliases cannot resolve
// to local project IDs, threads, or attachments.
type RemotePeerRef struct {
	InboundMode string `json:"inbound_mode,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	PeerID      string `json:"peer_id"`
	PeerSlug    string `json:"peer_slug"`
	InstanceID  string `json:"instance_id"`
	RemoteAlias string `json:"remote_alias"`
	LocalAlias  string `json:"local_alias"`
	AccentColor string `json:"accent_color"`
	ExchangeID  string `json:"exchange_id"`
	Kind        string `json:"kind"`
	State       string `json:"state"`
	Hop         int    `json:"hop"`
	MaxHops     int    `json:"max_hops"`
}

type FederationInvite struct {
	ID                   string `json:"id"`
	SlugHint             string `json:"slug_hint"`
	SecretHash           string `json:"-"`
	CreatedBy            string `json:"created_by"`
	CreatedBySubject     string `json:"-"`
	CreatedAt            string `json:"created_at"`
	ExpiresAt            string `json:"expires_at"`
	RedeemedAt           string `json:"redeemed_at"`
	RedeemedByInstanceID string `json:"redeemed_by_instance_id"`
}

type FederationPeer struct {
	ID                   string `json:"id"`
	Slug                 string `json:"slug"`
	InstanceID           string `json:"instance_id"`
	DisplayName          string `json:"display_name"`
	EndpointURL          string `json:"endpoint_url"`
	PublicKeyB64         string `json:"public_key_b64"`
	ProtocolVersion      int    `json:"protocol_version"`
	State                string `json:"state"`
	AllowPrivateEndpoint bool   `json:"allow_private_endpoint"`
	AccentColor          string `json:"accent_color"`
	RateLimitPerHour     int    `json:"rate_limit_per_hour"`
	LastSeenAt           string `json:"last_seen_at"`
	LastPingMS           int    `json:"last_ping_ms"`
	LastError            string `json:"last_error"`
	CreatedBy            string `json:"created_by"`
	CreatedBySubject     string `json:"-"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`
	RevokedAt            string `json:"revoked_at"`
}

type FederationLink struct {
	AllowOrdinaryText bool   `json:"allow_ordinary_text"`
	ID                string `json:"id"`
	PeerID            string `json:"peer_id"`
	ProjectID         string `json:"project_id"`
	ThreadID          string `json:"thread_id"`
	LocalAlias        string `json:"local_alias"`
	RemoteAlias       string `json:"remote_alias"`
	Direction         string `json:"direction"`
	ReplyPolicy       string `json:"reply_policy"`
	InboundMode       string `json:"inbound_mode"`
	MaxHops           int    `json:"max_hops"`
	RateLimitPerHour  int    `json:"rate_limit_per_hour"`
	State             string `json:"state"`
	CreatedBy         string `json:"created_by"`
	CreatedBySubject  string `json:"-"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
	RevokedAt         string `json:"revoked_at"`
}

type FederationExchange struct {
	ID                string   `json:"id"`
	LinkID            string   `json:"link_id"`
	PeerID            string   `json:"peer_id"`
	Direction         string   `json:"direction"`
	Kind              string   `json:"kind"`
	RootCorrelationID string   `json:"root_correlation_id"`
	Hop               int      `json:"hop"`
	MaxHops           int      `json:"max_hops"`
	VisitedInstances  []string `json:"visited_instances"`
	LocalThreadID     string   `json:"local_thread_id"`
	RequestMessageID  string   `json:"request_message_id"`
	ReplyMessageID    string   `json:"reply_message_id"`
	ApprovalRequestID string   `json:"approval_request_id"`
	PayloadBody       string   `json:"payload_body"`
	PayloadSHA256     string   `json:"payload_sha256"`
	State             string   `json:"state"`
	Attempts          int      `json:"attempts"`
	NextAttemptAt     string   `json:"next_attempt_at"`
	LastError         string   `json:"last_error"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
	ExpiresAt         string   `json:"expires_at"`
}

// FederationDraft ties a locked exchange to its optional owner decision.
type FederationDraft struct {
	Exchange FederationExchange
	Approval *Approval
	Thread   *Thread
}

func ExternalReadTools() []string {
	return []string{"project_memory_list", "project_memory_search", "project_library_search", "project_library_read", "list_notes", "read_note", "read_board"}
}

func ExternalReadTool(name string) bool { return slices.Contains(ExternalReadTools(), name) }
