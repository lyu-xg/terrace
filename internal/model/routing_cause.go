package model

import (
	"crypto/rand"
	"slices"
)

// RoutingCause is server-owned assignment metadata. An absent cause on a
// historical continuation freezes further peer sends while local work settles.
type RoutingCause struct {
	RootID   string   `json:"root_cause_id"`
	Ancestry []string `json:"ancestry,omitempty"`
	Depth    int      `json:"depth"`
}

func NewRoutingCause() *RoutingCause { return &RoutingCause{RootID: "cause_" + rand.Text()} }

func (c *RoutingCause) SameCause(other *RoutingCause) bool {
	return c != nil && other != nil && c.RootID != "" && c.RootID == other.RootID && c.Depth == other.Depth && slices.Equal(c.Ancestry, other.Ancestry)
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
	return &RoutingCause{RootID: c.RootID, Ancestry: append(slices.Clone(c.Ancestry), id), Depth: c.Depth + 1}
}
