package model

import (
	"encoding/json"
	"testing"
)

func TestExternalRoutingCause(t *testing.T) {
	const old = `{"root_cause_id":"cause_test","ancestry":["thread"],"depth":1}`
	var c RoutingCause
	if err := json.Unmarshal([]byte(old), &c); err != nil || c.IsExternal() {
		t.Fatalf("legacy cause: %v", err)
	}
	if got, err := json.Marshal(c); err != nil || string(got) != old {
		t.Fatalf("legacy encoding changed: %s, %v", got, err)
	}
	const origin = "federation:peer_bob/research-collab"
	external := c.WithExternalOrigin(origin)
	if c.SameCause(external) || c.IsExternal() || !external.IsExternal() {
		t.Fatal("external and local causes must remain distinct")
	}
	next := external.AtSender("sender").ToReceiver("receiver").WithExternalOrigin("")
	data, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	var restored RoutingCause
	if err := json.Unmarshal(data, &restored); err != nil || restored.ExternalOrigin != origin || !next.SameCause(&restored) {
		t.Fatalf("lost provenance: %s %v", data, err)
	}
	var absent *RoutingCause
	if absent.IsExternal() || absent.WithExternalOrigin(origin) != nil {
		t.Fatal("missing historical cause must stay frozen")
	}
}

func TestTrustedExternalRoutingCause(t *testing.T) {
	root := NewRoutingCause()
	root.ExternalTrusted = true
	root.ExternalLinkID, root.ExternalExchangeID = "link", "exchange"
	c := root.WithExternalOrigin("remote").AtSender("sender").ToReceiver("receiver")
	if !c.ExternalTrusted || !c.IsExternal() || c.ExternalLinkID != "link" || c.ExternalExchangeID != "exchange" ||
		c.RestrictsUnrestricted() || c.SuppressesAutoApproval() {
		t.Fatal(c)
	}
	standard := *c
	standard.ExternalTrusted = false
	if standard.SameCause(c) {
		t.Fatal("trust change lost in cause comparison")
	}
	readOnly := *c
	readOnly.ExternalReadOnly = true
	floor := c.WithApprovalFloor(ApprovalFloorScheduled)
	if !floor.ExternalTrusted || floor.ExternalOrigin != "remote" {
		t.Fatal(floor)
	}
	for _, restricted := range []*RoutingCause{&standard, &readOnly, floor} {
		if !restricted.RestrictsUnrestricted() || !restricted.SuppressesAutoApproval() {
			t.Fatal(restricted)
		}
	}
}
