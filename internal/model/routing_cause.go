package model

import (
	"crypto/rand"
	"slices"

	"github.com/lyu-xg/terrace/internal/identity"
)

// RoutingCause is server-owned assignment metadata. An absent cause on a
// historical continuation freezes further peer sends while local work settles.
type RoutingCause struct {
	// Principal belongs to this submission only. It does not grant routing authority.
	Principal             *identity.Principal `json:"principal,omitempty"`
	RootID                string              `json:"root_cause_id"`
	Ancestry              []string            `json:"ancestry,omitempty"`
	Depth                 int                 `json:"depth"`
	ExternalTrusted       bool                `json:"external_trusted,omitempty"`
	ExternalReadOnly      bool                `json:"external_read_only,omitempty"`
	ExternalLinkID        string              `json:"external_link_id,omitempty"`
	ExternalExchangeID    string              `json:"external_exchange_id,omitempty"`
	ExternalOrigin        string              `json:"external_origin,omitempty"`
	InternalChannelMember bool                `json:"internal_channel_member,omitempty"`
	ApprovalFloor         string              `json:"approval_floor,omitempty"`
}

const (
	ApprovalFloorChannelNonOwner = "channel_non_owner"
	ApprovalFloorScheduled       = "scheduled_unattended"
)

func NewRoutingCause() *RoutingCause { return &RoutingCause{RootID: "cause_" + rand.Text()} }

// WithPrincipalFrom keeps routing restrictions on replies without assuming
// the principal that originally opened the request is still the sender.
func (c *RoutingCause) WithPrincipalFrom(input *RoutingCause) *RoutingCause {
	if c == nil {
		return nil
	}
	next := *c
	next.Principal = nil
	if input != nil {
		next.Principal = input.Principal
	}
	return &next
}

func (c *RoutingCause) SameCause(other *RoutingCause) bool {
	return c != nil && other != nil && c.RootID != "" && c.RootID == other.RootID &&
		c.Depth == other.Depth && c.InternalChannelMember == other.InternalChannelMember && c.ApprovalFloor == other.ApprovalFloor &&
		c.ExternalOrigin == other.ExternalOrigin && c.ExternalTrusted == other.ExternalTrusted && c.ExternalReadOnly == other.ExternalReadOnly &&
		c.ExternalLinkID == other.ExternalLinkID && c.ExternalExchangeID == other.ExternalExchangeID && slices.Equal(c.Ancestry, other.Ancestry)
}

// AtSender also covers a direct user root or a worker whose report changed owners.
func (c *RoutingCause) AtSender(id string) *RoutingCause {
	if c == nil {
		return nil
	}
	if len(c.Ancestry) > 0 && c.Ancestry[len(c.Ancestry)-1] == id {
		return c
	}
	next := *c
	next.Ancestry = append(slices.Clone(c.Ancestry), id)
	return &next
}

func (c *RoutingCause) ToReceiver(id string) *RoutingCause {
	if c == nil {
		return nil
	}
	next := *c
	next.Ancestry = append(slices.Clone(c.Ancestry), id)
	next.Depth++
	return &next
}

func (c *RoutingCause) IsExternal() bool { return c != nil && c.ExternalOrigin != "" }

// WithApprovalFloor keeps the first restriction even after a continuation
// drops the original channel sender.
func (c *RoutingCause) WithApprovalFloor(floor string) *RoutingCause {
	if c == nil || c.ApprovalFloor != "" || floor == "" {
		return c
	}
	next := *c
	next.Ancestry = slices.Clone(c.Ancestry)
	next.ApprovalFloor = floor
	return &next
}

func (c *RoutingCause) SuppressesAutoApproval() bool {
	return c != nil && (c.ApprovalFloor != "" || c.IsExternal() && (!c.ExternalTrusted || c.ExternalReadOnly))
}

func (c *RoutingCause) RestrictsUnrestricted() bool {
	// Internal members can use the configured runtime while their approval
	// floor still applies to every delegated action.
	if c != nil && c.ApprovalFloor == ApprovalFloorChannelNonOwner && c.InternalChannelMember && !c.IsExternal() {
		return false
	}
	return c.SuppressesAutoApproval()
}

// WithExternalOrigin preserves the first external boundary across continuations.
func (c *RoutingCause) WithExternalOrigin(origin string) *RoutingCause {
	if c == nil || c.IsExternal() || origin == "" {
		return c
	}
	next := *c
	next.Ancestry = slices.Clone(c.Ancestry)
	next.ExternalOrigin = origin
	return &next
}
