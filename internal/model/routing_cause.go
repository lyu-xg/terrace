package model

import (
	"crypto/rand"
	"slices"
)

// RoutingCause is server-owned assignment metadata. An absent cause on a
// historical continuation freezes further peer sends while local work settles.
type RoutingCause struct {
	RootID             string   `json:"root_cause_id"`
	Ancestry           []string `json:"ancestry,omitempty"`
	Depth              int      `json:"depth"`
	ExternalReadOnly   bool     `json:"external_read_only,omitempty"`
	ExternalLinkID     string   `json:"external_link_id,omitempty"`
	ExternalExchangeID string   `json:"external_exchange_id,omitempty"`
	ExternalOrigin     string   `json:"external_origin,omitempty"`
}

func NewRoutingCause() *RoutingCause { return &RoutingCause{RootID: "cause_" + rand.Text()} }

func (c *RoutingCause) SameCause(other *RoutingCause) bool {
	return c != nil && other != nil && c.RootID != "" && c.RootID == other.RootID &&
		c.Depth == other.Depth && c.ExternalOrigin == other.ExternalOrigin && c.ExternalReadOnly == other.ExternalReadOnly &&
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
