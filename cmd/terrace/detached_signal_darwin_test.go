package main

import (
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func requirePinnedProcessSignals(t *testing.T) {
	t.Helper()
	t.Skip("fault injection into a server child requires a pinned pidfd")
}

func (f *detachedFixture) killSupervisor(model.DetachedTurn) {
	f.t.Fatal("supervisor fault injection requires a pinned pidfd")
}

// The ordinary Stop assertion runs portably. The additional suspended-guardian
// fault is injected on Linux, where it can be signaled through a pinned handle.
func (f *detachedFixture) suspendGroupGuardian(model.DetachedTurn, model.DetachedAgentGroup) {}

func (f *detachedFixture) killGroupGuardian(model.DetachedTurn, model.DetachedAgentGroup) {
	f.t.Fatal("guardian fault injection requires a pinned pidfd")
}

func (f *detachedFixture) killFixtureDescendant(int) {}
