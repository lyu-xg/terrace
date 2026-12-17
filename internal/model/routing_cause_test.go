package model

import (
	"encoding/json"
	"testing"
)

func TestApprovalFloorContinuations(t *testing.T) {
	var absent *RoutingCause
	if absent.WithApprovalFloor(ApprovalFloorScheduled) != nil || absent.SuppressesAutoApproval() || absent.RestrictsUnrestricted() {
		t.Fatal("unexpected policy on absent cause")
	}
	root := NewRoutingCause().AtSender("sender")
	floor := root.WithApprovalFloor(ApprovalFloorChannelNonOwner)
	if root.SameCause(floor) || root.ApprovalFloor != "" || root.WithApprovalFloor("") != root || floor.IsExternal() {
		t.Fatal("local floor changed the original assignment or external status")
	}
	next := floor.ToReceiver("worker").WithApprovalFloor(ApprovalFloorScheduled).WithExternalOrigin("remote")
	data, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	var restored RoutingCause
	if err := json.Unmarshal(data, &restored); err != nil || !next.SameCause(&restored) || restored.ApprovalFloor != "channel_non_owner" {
		t.Fatalf("lost restriction: %s %v", data, err)
	}
	for _, c := range []*RoutingCause{floor, &restored, root.WithExternalOrigin("remote"), root.WithApprovalFloor(ApprovalFloorScheduled)} {
		if !c.SuppressesAutoApproval() || !c.RestrictsUnrestricted() {
			t.Fatalf("missing restriction on %+v", c)
		}
	}
}
