package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

func TestFederationSteerIDs(t *testing.T) {
	for _, id := range []string{"msg_1234abcd", "queue_0088"} {
		if !validSteerID(id) {
			t.Errorf("rejected steer %q", id)
		}
	}
	for _, id := range []string{"msg_", "msg_1", "msg_../stop", "msg_dead/00", "queue_xx", "other_00"} {
		if validSteerID(id) {
			t.Errorf("accepted invalid steer %q", id)
		}
	}
}

func TestSweepRetainsReferencedFreshAndLiveTurns(t *testing.T) {
	manager, err := New(t.TempDir(), "", "test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now, old := time.Now(), time.Now().Add(-2*Retention)
	create := func(dirTime, spoolTime time.Time) (string, Turn) {
		t.Helper()
		id, err := manager.Allocate()
		if err != nil {
			t.Fatal(err)
		}
		turn, err := manager.Turn(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, err := range []error{
			os.Mkdir(turn.path, 0700),
			os.WriteFile(turn.SpoolPath(), nil, 0600),
			os.WriteFile(filepath.Join(turn.path, "lease"), nil, 0600),
			os.Chtimes(turn.SpoolPath(), spoolTime, spoolTime),
			os.Chtimes(turn.path, dirTime, dirTime),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		return id, turn
	}
	referencedID, referenced := create(old, old)
	_, live := create(old, old)
	_, fresh := create(old, now)
	_, expired := create(old, old)
	lease, err := os.OpenFile(filepath.Join(live.path, "lease"), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := unix.Flock(int(lease.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := manager.Sweep(map[string]bool{referencedID: true}, now.Add(-Retention)); err != nil {
		t.Fatal(err)
	}
	for _, kept := range []Turn{referenced, live, fresh} {
		if _, err := os.Stat(kept.SpoolPath()); err != nil {
			t.Fatalf("retained spool removed: %v", err)
		}
	}
	if _, err := os.Stat(expired.path); !os.IsNotExist(err) {
		t.Fatalf("expired spool was not cleaned up: %v", err)
	}
}

func TestAgentGroupLeaseBindsGroupNumberAndIdentity(t *testing.T) {
	turn := Turn{t.TempDir()}
	group := model.DetachedAgentGroup{PGID: 123, Identity: strings.Repeat("a", 32)}
	lease, err := os.OpenFile(turn.groupLeasePath(group), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := unix.Flock(int(lease.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		group model.DetachedAgentGroup
		alive bool
	}{
		{group, true},
		{model.DetachedAgentGroup{PGID: group.PGID + 1, Identity: group.Identity}, false},
		{model.DetachedAgentGroup{PGID: group.PGID, Identity: strings.Repeat("b", 32)}, false},
	} {
		data, err := json.Marshal(tc.group)
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.writeControl("agent-group", string(data)); err != nil {
			t.Fatal(err)
		}
		if alive, err := turn.AgentGroupAlive(model.DetachedAgentGroup{}); err != nil || alive != tc.alive {
			t.Fatalf("agent group liveness = %v, %v, want %v", alive, err, tc.alive)
		}
	}
	// Recovery can establish liveness from the committed identity if the
	// control file was removed after launch.
	if err := os.Remove(filepath.Join(turn.path, "agent-group")); err != nil {
		t.Fatal(err)
	}
	if alive, err := turn.AgentGroupAlive(group); err != nil || !alive {
		t.Fatalf("checkpointed group lease = %v, %v", alive, err)
	}
}

func TestGuardianReadinessRejectsPreviousProtocol(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	if _, err := write.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := waitGroupReady(read); err == nil {
		t.Fatal("accepted readiness from a guardian that does not use a separate election file")
	}
}
