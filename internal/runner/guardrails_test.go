package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/lyu-xg/terrace/internal/model"
	"testing"
	"time"
)

type silentDriver struct{ model.AgentDriver }

func (silentDriver) SupportsNativeSteer() bool { return false }
func (silentDriver) RunTurn(ctx context.Context, _ model.TurnRequest, _ func(model.DriverEvent)) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestGuardOfflineSupervisor(t *testing.T) {
	turn := Turn{t.TempDir()}
	if err := turn.Touch(); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var spool bytes.Buffer
	g := model.StartGuard(model.Timing{WallMinutes: 1}, "execution", "thread", time.Now().Add(-time.Minute))
	writer := &spoolWriter{guard: g, cancel: cancel, encoder: json.NewEncoder(&spool)}
	err := turn.runAgent(ctx, cancel, launch{MaxOffline: time.Hour, Guard: g}, silentDriver{}, writer)
	if err == nil || writer.guard.Trip == nil || writer.guard.Trip.Kind != "wall_timeout" {
		t.Fatal(err, writer.guard)
	}
	var r Record
	if err := json.Unmarshal(spool.Bytes(), &r); err != nil || r.GuardTrip == nil || r.At == nil {
		t.Fatal(r, err)
	}
	if err := turn.Stop("guardrail"); err != nil || turn.StopReason() != "guardrail" {
		t.Fatal(err)
	}
}
