package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

func Supervise(ctx context.Context, path, version string, getDriver func(string) (model.AgentDriver, error)) error {
	// The lease belongs only to this supervisor. In particular, the driver
	// and its children must never inherit it.
	lease := os.NewFile(3, "turn lease")
	if lease == nil {
		return errors.New("run-turn requires an inherited lease")
	}
	defer lease.Close()
	unix.CloseOnExec(3)
	info, err := lease.Stat()
	if err != nil {
		return fmt.Errorf("inspect turn lease: %w", err)
	}
	current, err := os.Lstat(filepath.Join(path, "lease"))
	if err != nil || !os.SameFile(info, current) {
		return errors.New("inherited turn lease does not match the turn directory")
	}

	t := Turn{path}
	var req launch
	decodeErr := json.NewDecoder(os.Stdin).Decode(&req)
	req.Request.TurnIdentityToken = req.TurnIdentityToken
	_ = os.Stdin.Close()
	spool, err := os.OpenFile(t.SpoolPath(), os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer spool.Close()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	writer := &spoolWriter{guard: req.Guard, encoder: json.NewEncoder(spool), cancel: cancel}
	writer.append(Record{Start: &Start{PID: os.Getpid(), Version: version}})
	runErr := decodeErr
	if req.Request.Scheduled == model.ProjectHeartbeat || model.IsHeartbeatThread(req.Request.ThreadID) {
		if !req.Request.ValidHeartbeat() || req.Guard.StartedAt.IsZero() ||
			req.Guard.ThreadID != req.Request.ThreadID || req.Guard.WallMinutes < 1 || req.Guard.WallMinutes > 5 ||
			(req.Driver != "codex" && req.Driver != "claude" && req.Driver != "pi") {
			runErr = model.ErrScheduleInvalid
		}
	}
	if runErr == nil {
		var agent model.AgentDriver
		agent, runErr = getDriver(req.Driver)
		if runErr == nil && req.Request.Scheduled == model.ProjectHeartbeat && (agent == nil || agent.Name() != req.Driver) {
			runErr = model.ErrScheduleInvalid
		}
		if runErr == nil {
			runErr = t.runAgent(ctx, cancel, req, agent, writer)
		}
	}
	exit := &Exit{FinishedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")}
	if runErr != nil {
		exit.Error = req.redactError(runErr)
	}
	writer.append(Record{Exit: exit})
	return errors.Join(writer.err, spool.Sync())
}

func (req *launch) redactError(err error) string {
	msg := err.Error()
	for _, token := range []string{req.Request.TurnIdentityToken, req.Request.MCPToken} {
		if token != "" {
			msg = strings.ReplaceAll(msg, token, "[redacted]")
		}
	}
	return msg
}

func (t Turn) runAgent(ctx context.Context, cancel context.CancelCauseFunc, req launch, agent model.AgentDriver, writer *spoolWriter) error {
	if req.MaxOffline <= 0 {
		return errors.New("invalid detached turn offline timeout")
	}
	if err := t.checkControl(req.MaxOffline); err != nil {
		return err
	}
	req.Request.StartProcessGroup = func() (int, func(), error) {
		group, stop, err := t.startGroup()
		if err != nil {
			return 0, nil, err
		}
		event := model.DriverEvent{Type: "agent_group", Data: map[string]any{"pgid": group.PGID, "identity": group.Identity}}
		if err := writer.append(Record{Event: &event}); err != nil {
			stop()
			return 0, nil, err
		}
		return group.PGID, stop, nil
	}
	agentDone, controlDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(controlDone)
		t.watchControls(ctx, cancel, agentDone, req, agent, writer)
	}()
	err := agent.RunTurn(ctx, req.Request, func(event model.DriverEvent) {
		writer.append(Record{Event: &event})
	})
	close(agentDone)
	<-controlDone
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

func (t Turn) watchControls(ctx context.Context, cancel context.CancelCauseFunc, agentDone <-chan struct{},
	req launch, agent model.AgentDriver, writer *spoolWriter) {
	tick := time.NewTicker(PollInterval)
	defer tick.Stop()
	var pending sync.WaitGroup
	defer pending.Wait()
	handled := map[string]bool{}
	for {
		select {
		case <-agentDone:
			return
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := t.checkControl(req.MaxOffline); err != nil {
			cancel(err)
			return
		}
		writer.check(time.Now().UTC())
		if req.Request.Scheduled == model.ProjectHeartbeat || !agent.SupportsNativeSteer() {
			continue
		}
		entries, err := os.ReadDir(t.path)
		if err != nil {
			cancel(err)
			return
		}
		for _, entry := range entries {
			id, ok := strings.CutPrefix(entry.Name(), "steer-")
			if !ok || !validSteerID(id) || handled[id] {
				continue
			}
			handled[id] = true
			prompt, err := os.ReadFile(filepath.Join(t.path, entry.Name()))
			if err != nil {
				cancel(err)
				return
			}
			pending.Go(func() {
				delivered, err := agent.SteerActiveTurn(ctx, req.Request.ThreadID, string(prompt))
				var errMsg string
				if err != nil {
					errMsg = req.redactError(err)
					slog.Warn("detached turn steer failed", "thread_id", req.Request.ThreadID, "queue_id", id, "error", errMsg)
				}
				writer.append(Record{Steer: &SteerResult{ID: id, Delivered: delivered, Indeterminate: errors.Is(err, model.ErrSteerDeliveryUnknown), Error: errMsg}})
				// The receipt now owns recovery. Clear the prompt to keep
				// completed instructions out of the control directory.
				_ = os.Remove(filepath.Join(t.path, entry.Name()))
			})
		}
	}
}

func (t Turn) checkControl(maxOffline time.Duration) error {
	if _, err := os.Stat(filepath.Join(t.path, "stop")); err == nil {
		return errors.New("detached turn stopped")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := os.Stat(filepath.Join(t.path, "heartbeat"))
	if err != nil {
		return err
	}
	if time.Since(info.ModTime()) >= maxOffline {
		return errors.New("detached turn exceeded its Terrace offline timeout")
	}
	return nil
}
