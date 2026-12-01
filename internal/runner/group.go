package runner

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

const (
	groupGrace = 500 * time.Millisecond
	// Version 2 requires a separate election descriptor. A guardian from
	// another binary version must fail startup before the agent runs.
	guardianReady byte = 2
)

// GuardGroup runs inside the group it protects. Two guardians share the
// lifeline and lease so either can finish cleanup if the other dies. A live
// member pins the group number through the final signal. The lifeline closes
// when run-turn finishes or dies.
func GuardGroup() error {
	lease := os.NewFile(3, "agent group lease")
	if lease == nil {
		return errors.New("guard-turn requires an inherited group lease")
	}
	defer lease.Close()
	leaseInfo, err := lease.Stat()
	if err != nil || !leaseInfo.Mode().IsRegular() {
		return errors.New("guard-turn requires a regular group lease")
	}
	group, err := syscall.Getpgid(0)
	if err != nil || group <= 1 {
		return errors.New("guard-turn requires a process group")
	}
	if group != os.Getpid() {
		session, err := unix.Getsid(0)
		if err != nil || session != os.Getppid() || group == session {
			return errors.New("a standby guardian requires a detached supervisor session")
		}
	}
	// A stopped member can cause the kernel to send HUP and CONT to
	// the newly orphaned group when the supervisor dies.
	signal.Ignore(syscall.SIGTERM, syscall.SIGHUP)
	ready := os.NewFile(4, "agent group readiness")
	if ready == nil {
		return errors.New("guard-turn requires a readiness pipe")
	}
	election := os.NewFile(5, "agent group election")
	if election == nil {
		return errors.New("guard-turn requires an inherited election file")
	}
	defer election.Close()
	electionInfo, err := election.Stat()
	if err != nil || !electionInfo.Mode().IsRegular() || os.SameFile(leaseInfo, electionInfo) {
		return errors.New("guard-turn requires a separate regular election file")
	}
	flags, err := unix.FcntlInt(election.Fd(), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != unix.O_RDWR {
		return errors.New("guard-turn requires a writable election file")
	}
	_, readyErr := ready.Write([]byte{guardianReady})
	if err := errors.Join(readyErr, ready.Close()); err != nil {
		return err
	}
	_, readErr := io.Copy(io.Discard, os.Stdin)
	// This POSIX lock belongs to one process. The standby takes over if
	// the elected guardian exits during cleanup.
	lock := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	for {
		err := unix.FcntlFlock(election.Fd(), unix.F_SETLKW, &lock)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return errors.Join(readErr, err)
		}
		break
	}
	if err := syscall.Kill(-group, syscall.SIGTERM); err != nil {
		return errors.Join(readErr, err)
	}
	time.Sleep(groupGrace)
	return errors.Join(readErr, syscall.Kill(-group, syscall.SIGKILL))
}

func (t Turn) startGroup() (model.DetachedAgentGroup, func(), error) {
	var group model.DetachedAgentGroup
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return group, nil, err
	}
	group.Identity = hex.EncodeToString(id[:])
	pendingLease := filepath.Join(t.path, "agent-"+group.Identity+".pending")
	lease, err := os.OpenFile(pendingLease, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return group, nil, err
	}
	defer os.Remove(pendingLease)
	defer lease.Close()
	if err := unix.Flock(int(lease.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return group, nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return group, nil, err
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/proc/self/exe"); err == nil {
			// Use this supervisor's image even if the installed path was replaced.
			executable = "/proc/self/exe"
		}
	}
	// Darwin's flock and POSIX locks can conflict on the same inode.
	// Keep the election on a separate file shared only by the guardians.
	election, err := os.CreateTemp(t.path, ".agent-election-")
	if err != nil {
		return group, nil, err
	}
	defer election.Close()
	if err := os.Remove(election.Name()); err != nil {
		return group, nil, err
	}
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		return group, nil, err
	}
	defer readEnd.Close()
	leader, err := startGuardian(executable, lease, election, readEnd, 0)
	if err != nil {
		writeEnd.Close()
		return group, nil, err
	}
	group.PGID = leader.Process.Pid
	standby, err := startGuardian(executable, lease, election, readEnd, group.PGID)
	if err != nil {
		stopGuardians(writeEnd, leader)
		return group, nil, err
	}
	stop := func() { stopGuardians(writeEnd, leader, standby) }
	if err := os.Rename(pendingLease, t.groupLeasePath(group)); err != nil {
		stop()
		return group, nil, err
	}
	data, err := json.Marshal(group)
	if err == nil {
		err = t.writeControl("agent-group", string(data))
	}
	if err != nil {
		stop()
		return group, nil, err
	}
	return group, stop, nil
}

func startGuardian(executable string, lease, election, lifeline *os.File, pgid int) (*exec.Cmd, error) {
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer readyRead.Close()
	defer readyWrite.Close()
	cmd := exec.Command(executable, "guard-turn")
	cmd.Stdin = lifeline
	cmd.ExtraFiles = []*os.File{lease, readyWrite, election}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_ = readyWrite.Close()
	if err := waitGroupReady(readyRead); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return cmd, nil
}

func stopGuardians(lifeline *os.File, guardians ...*exec.Cmd) {
	_ = lifeline.Close()
	// Wake a suspended guardian so it can observe EOF and terminate the group.
	for _, cmd := range guardians {
		_ = cmd.Process.Signal(syscall.SIGCONT)
	}
	for _, cmd := range guardians {
		_ = cmd.Wait() // The group's final SIGKILL also stops the guardians.
	}
}

func waitGroupReady(pipe *os.File) error {
	if err := pipe.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	var ready [1]byte
	_, err := io.ReadFull(pipe, ready[:])
	if err != nil {
		return fmt.Errorf("wait for agent group guardian: %w", err)
	}
	if ready[0] != guardianReady {
		return errors.New("incompatible agent group guardian readiness")
	}
	return nil
}

func (t Turn) groupLeasePath(group model.DetachedAgentGroup) string {
	return filepath.Join(t.path, fmt.Sprintf("agent-%d-%s.lease", group.PGID, group.Identity))
}

// AgentGroupAlive joins recovery to the cleanup already triggered by lifeline
// EOF. The guardians send group signals from inside the group. The persisted
// identity pairs its PGID with a lease unique to this launch, including retries.
func (t Turn) AgentGroupAlive(checkpoint model.DetachedAgentGroup) (bool, error) {
	data, err := os.ReadFile(filepath.Join(t.path, "agent-group"))
	if errors.Is(err, os.ErrNotExist) {
		if checkpoint.Valid() {
			return leaseHeld(t.groupLeasePath(checkpoint))
		}
		return false, nil // The CLI cannot start before this file is published.
	}
	if err != nil {
		return false, err
	}
	var group model.DetachedAgentGroup
	if err := json.Unmarshal(data, &group); err != nil || !group.Valid() {
		return false, fmt.Errorf("invalid detached agent group identity")
	}
	return leaseHeld(t.groupLeasePath(group))
}
