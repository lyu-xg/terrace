package model

import "testing"

func TestScheduledHeartbeatAuthority(t *testing.T) {
	root := NewRoutingCause().WithApprovalFloor(ApprovalFloorScheduled)
	req := TurnRequest{Scheduled: ProjectHeartbeat, ScheduledCause: root, ThreadID: "thr_heartbeat_example", ProjectID: "example", Role: "worker", ReadOnly: true, PinRuntime: true}
	if !req.ValidHeartbeat() || !root.SuppressesAutoApproval() || !root.RestrictsUnrestricted() {
		t.Fatal("unsafe floor")
	}
	for _, bad := range []*RoutingCause{nil, NewRoutingCause(), root.AtSender("peer"), root.ToReceiver("peer"), NewRoutingCause().WithApprovalFloor(ApprovalFloorChannelNonOwner), {RootID: "cause_forged", ApprovalFloor: ApprovalFloorScheduled}} {
		req.ScheduledCause = bad
		if req.ValidHeartbeat() {
			t.Fatal("invalid scheduled root accepted")
		}
	}
	req.ScheduledCause = root
	req.SVP = true
	if req.ValidHeartbeat() {
		t.Fatal("SVP scope accepted")
	}
	req.SVP = false
	req.MCPToken = "untrusted"
	if req.ValidHeartbeat() {
		t.Fatal("tool capability accepted")
	}
}
