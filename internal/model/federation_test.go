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
