// Package runner manages the filesystem protocol between Terrace and its
// detached, one-turn supervisors. The supervisor never opens the database.
package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

const (
	PollInterval = 40 * time.Millisecond
	Retention    = time.Hour
)

type Manager struct {
	root, executable, version string
	maxOffline                time.Duration
}

func New(dataDir, executable, version string, maxOffline time.Duration) (*Manager, error) {
	if maxOffline <= 0 {
		return nil, errors.New("detached turn offline timeout must be positive")
	}
	root := filepath.Join(dataDir, "turns")
	if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("detached turns directory must be a private directory: %s", root)
	}
	return &Manager{root, executable, version, maxOffline}, nil
}

type Turn struct {
	path string
}

func (m *Manager) Allocate() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return "msg_" + hex.EncodeToString(random[:]), nil
}

func validID(id, prefix string) bool {
	hexID, ok := strings.CutPrefix(id, prefix)
	if !ok || len(hexID) == 0 {
		return false
	}
	_, err := hex.DecodeString(hexID)
	return err == nil
}

func (m *Manager) Turn(id string) (Turn, error) {
	if !validID(id, "msg_") || len(id) != len("msg_")+32 {
		return Turn{}, errors.New("invalid detached turn ID")
	}
	return Turn{filepath.Join(m.root, id)}, nil
}

func (t Turn) SpoolPath() string   { return filepath.Join(t.path, "events.ndjson") }
func (t Turn) ControlPath() string { return t.path }
func (m *Manager) Version() string { return m.version }

type launch struct {
	TurnIdentityToken string `json:",omitempty"`
	Guard             model.GuardState
	Driver            string
	Request           model.TurnRequest
	MaxOffline        time.Duration
}

// Start transfers the locked lease file descriptor to the child. Checking the
// lease later identifies this exact turn even if the recorded PID was recycled.
func (m *Manager) Start(t Turn, driver string, req model.TurnRequest) (int, error) {
	return m.StartGuarded(t, driver, req, model.GuardState{})
}

func (m *Manager) StartGuarded(t Turn, driver string, req model.TurnRequest, guard model.GuardState) (int, error) {
	if err := os.Mkdir(t.path, 0700); err != nil {
		return 0, err
	}
	lease, err := os.OpenFile(filepath.Join(t.path, "lease"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return 0, err
	}
	defer lease.Close()
	if err := unix.Flock(int(lease.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return 0, err
	}
	spool, err := os.OpenFile(t.SpoolPath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	if err := spool.Close(); err != nil {
		return 0, err
	}
	if err := t.Touch(); err != nil {
		return 0, err
	}

	// Pass the prompt and capability on an unlinked file, away from argv and
	// the supervisor's environment. The parent can finish writing before exec.
	input, err := os.CreateTemp(t.path, ".input-")
	if err != nil {
		return 0, err
	}
	defer input.Close()
	if err := os.Remove(input.Name()); err != nil {
		return 0, err
	}
	if err := json.NewEncoder(input).Encode(launch{TurnIdentityToken: req.TurnIdentityToken, Driver: driver, Request: req, MaxOffline: m.maxOffline, Guard: guard}); err != nil {
		return 0, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	cmd := exec.Command(m.executable, "run-turn", t.path)
	cmd.Stdin = input
	cmd.ExtraFiles = []*os.File{lease}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}

func (t Turn) Alive() (bool, error) {
	return leaseHeld(filepath.Join(t.path, "lease"))
}

func leaseHeld(path string) (bool, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

func (t Turn) Touch() error {
	path := filepath.Join(t.path, "heartbeat")
	now := time.Now()
	err := os.Chtimes(path, now, now)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, nil, 0600)
}

func (m *Manager) MaxOffline() time.Duration { return m.maxOffline }

func HeartbeatInterval(maxOffline time.Duration) time.Duration {
	return max(PollInterval, min(maxOffline/4, time.Minute))
}

func (t Turn) Stop(reason string) error {
	return t.writeControl("stop", reason)
}

func (t Turn) StopReason() string {
	reason, _ := os.ReadFile(filepath.Join(t.path, "stop"))
	switch value := string(reason); value {
	case "guardrail", "stop", "steer", "resolve", "reset", "delete", "merge", "forwarded":
		return value
	default:
		return ""
	}
}

// Federation uses the transcript message ID as its durable queue ID.
func validSteerID(id string) bool {
	return validID(id, "queue_") || validID(id, "msg_")
}

func (t Turn) Steer(id, prompt string) error {
	if !validSteerID(id) {
		return errors.New("invalid queued turn ID")
	}
	return t.writeControl("steer-"+id, prompt)
}

func (t Turn) writeControl(name, value string) error {
	file, err := os.CreateTemp(t.path, ".control-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(value)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(t.path, name))
}

func (t Turn) ForgetSteer(id string) error {
	if !validSteerID(id) {
		return errors.New("invalid queued turn ID")
	}
	err := os.Remove(filepath.Join(t.path, "steer-"+id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Sweep only removes old, unreferenced turns whose lease has been released.
// A database reference always wins over age, including after a long outage.
func (m *Manager) Sweep(referenced map[string]bool, before time.Time) error {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return err
	}
	var result error
	for _, entry := range entries {
		id := entry.Name()
		t, err := m.Turn(id)
		if err != nil || !entry.IsDir() || referenced[id] {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(before) {
			continue
		}
		// A finished turn's spool mtime reflects its actual end, even when
		// none of the control files changed during a long run.
		if spool, err := os.Stat(t.SpoolPath()); err == nil && !spool.ModTime().Before(before) {
			continue
		}
		alive, err := t.Alive()
		if err == nil && !alive {
			alive, err = t.AgentGroupAlive(model.DetachedAgentGroup{})
			if err == nil && !alive {
				err = os.RemoveAll(t.path)
			}
		}
		result = errors.Join(result, err)
	}
	return result
}

type Record struct {
	At        *time.Time         `json:"at,omitempty"`
	GuardTrip *model.GuardTrip   `json:"guard_trip,omitempty"`
	Start     *Start             `json:"start,omitempty"`
	Seq       int64              `json:"seq"`
	Event     *model.DriverEvent `json:"event,omitempty"`
	Steer     *SteerResult       `json:"steer,omitempty"`
	Exit      *Exit              `json:"exit,omitempty"`
}

type Start struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

type SteerResult struct {
	ID            string `json:"id"`
	Indeterminate bool   `json:"indeterminate,omitempty"`
	Delivered     bool   `json:"delivered"`
	Error         string `json:"error,omitempty"`
}

type Exit struct {
	GuardTrip  *model.GuardTrip `json:"guard_trip,omitempty"`
	Error      string           `json:"error,omitempty"`
	FinishedAt string           `json:"finished_at,omitempty"`
}

type spoolWriter struct {
	guard   model.GuardState
	mu      sync.Mutex
	encoder *json.Encoder
	seq     int64
	err     error
	cancel  context.CancelCauseFunc
}

func (w *spoolWriter) append(record Record) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now().UTC()
	if !w.guard.StartedAt.IsZero() {
		record.At = &now
		if record.Event != nil {
			w.guard = w.guard.Observe(*record.Event, w.seq+1, now)
		}
		if record.Exit != nil {
			record.Exit.GuardTrip = w.guard.Trip
		}
	}
	if err := w.encode(record); err != nil {
		return err
	}
	if record.Event != nil {
		w.checkLocked(now)
	}
	return w.err
}

func (w *spoolWriter) check(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.checkLocked(now)
}

func (w *spoolWriter) checkLocked(now time.Time) {
	if trip := w.guard.Check(now); trip != nil {
		w.guard.Trip = trip
		_ = w.encode(Record{At: &now, GuardTrip: trip})
		w.cancel(errors.New("guardrail: " + trip.Kind))
	}
}

func (w *spoolWriter) encode(record Record) error {
	if w.err != nil {
		return w.err
	}
	w.seq++
	record.Seq = w.seq
	if w.err = w.encoder.Encode(record); w.err != nil {
		w.cancel(w.err)
	}
	return w.err
}
