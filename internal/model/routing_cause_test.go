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

func TestInternalChannelMemberPermissions(t *testing.T) {
	root := NewRoutingCause()
	root.InternalChannelMember = true
	member := root.WithApprovalFloor(ApprovalFloorChannelNonOwner).AtSender("coordinator").ToReceiver("worker")
	data, err := json.Marshal(member)
	if err != nil {
		t.Fatal(err)
	}
	var restored RoutingCause
	if err := json.Unmarshal(data, &restored); err != nil || !member.SameCause(&restored) || !restored.InternalChannelMember || !restored.SuppressesAutoApproval() || restored.RestrictsUnrestricted() {
		t.Fatalf("member permissions: %s %v", data, err)
	}
	restored.InternalChannelMember = false
	if member.SameCause(&restored) || !restored.RestrictsUnrestricted() {
		t.Fatal("legacy and external channel turns must stay restricted")
	}
	external := member.WithExternalOrigin("remote")
	external.ExternalTrusted = true
	if !external.InternalChannelMember || !external.RestrictsUnrestricted() || !external.SuppressesAutoApproval() {
		t.Fatal(external)
	}
	if !root.WithApprovalFloor(ApprovalFloorScheduled).RestrictsUnrestricted() {
		t.Fatal("scheduled turn elevated")
	}
	readOnly := root.WithExternalOrigin("remote")
	readOnly.ExternalTrusted, readOnly.ExternalReadOnly = true, true
	if !readOnly.RestrictsUnrestricted() || !readOnly.SuppressesAutoApproval() {
		t.Fatal(readOnly)
	}
}
