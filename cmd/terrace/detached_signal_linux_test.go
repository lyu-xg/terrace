package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

func requirePinnedProcessSignals(t *testing.T) {
	t.Helper()
	// Check kernel support before starting any fixture workers.
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Skipf("fault injection requires pidfd support: %v", err)
	}
	_ = unix.Close(fd)
}

func (f *detachedFixture) killSupervisor(record model.DetachedTurn) {
	f.t.Helper()
	f.signalFixtureProcess(record.PID, filepath.Join(record.ControlPath, "lease"), unix.SIGKILL)
}

func (f *detachedFixture) suspendGroupGuardian(record model.DetachedTurn, group model.DetachedAgentGroup) {
	f.t.Helper()
	lease := filepath.Join(record.ControlPath, fmt.Sprintf("agent-%d-%s.lease", group.PGID, group.Identity))
	f.signalFixtureProcess(group.PGID, lease, unix.SIGSTOP)
	f.await(func() bool { return strings.HasPrefix(processStatus(group.PGID), "T") })
}

func (f *detachedFixture) killGroupGuardian(record model.DetachedTurn, group model.DetachedAgentGroup) {
	f.t.Helper()
	lease := filepath.Join(record.ControlPath, fmt.Sprintf("agent-%d-%s.lease", group.PGID, group.Identity))
	f.signalFixtureProcess(group.PGID, lease, unix.SIGKILL)
}

func (f *detachedFixture) killFixtureDescendant(pid int) {
	// In a failed fixture, only reap its synthetic sleep process.
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	path, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	if err == nil && path == f.workspace {
		_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	}
}

func (f *detachedFixture) signalFixtureProcess(pid int, lease string, sig unix.Signal) {
	f.t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	f.check(err)
	defer unix.Close(fd)

	// Check ownership after pinning the PID. The private fixture lease remains
	// FD 3 in the owning supervisor or guardian.
	actual, err := os.Stat(fmt.Sprintf("/proc/%d/fd/3", pid))
	f.check(err)
	expected, err := os.Stat(lease)
	f.check(err)
	if !os.SameFile(actual, expected) {
		f.t.Fatal("refusing to signal a process without the matching fixture lease")
	}
	f.check(unix.PidfdSendSignal(fd, sig, nil, 0))
}
