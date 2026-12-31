package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

type echoErrorDriver struct {
	model.AgentDriver
	steered chan struct{}
}

func (echoErrorDriver) SupportsNativeSteer() bool { return true }

func (d echoErrorDriver) SteerActiveTurn(_ context.Context, _, prompt string) (bool, error) {
	close(d.steered)
	return false, errors.New("steer " + prompt)
}

func (d echoErrorDriver) RunTurn(ctx context.Context, req model.TurnRequest, _ func(model.DriverEvent)) error {
	select {
	case <-d.steered:
		return fmt.Errorf("driver %s %s", req.TurnIdentityToken, req.MCPToken)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestSupervisorRedactsTurnSecrets(t *testing.T) {
	// Supervise owns stdin and fd 3, so exercise it in a child process.
	if os.Getenv("TERRACE_TEST_SUPERVISOR") == "1" {
		err := Supervise(t.Context(), ".", "test", func(string) (model.AgentDriver, error) {
			return echoErrorDriver{steered: make(chan struct{})}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	turn := Turn{t.TempDir()}
	lease, err := os.Create(filepath.Join(turn.path, "lease"))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := os.WriteFile(turn.SpoolPath(), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := turn.Touch(); err != nil {
		t.Fatal(err)
	}
	req := launch{TurnIdentityToken: "fixture-identity", Request: model.TurnRequest{MCPToken: "fixture-mcp"}, MaxOffline: time.Minute}
	if err := turn.Steer("queue_1234", req.TurnIdentityToken+" "+req.Request.MCPToken); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSupervisorRedactsTurnSecrets$")
	cmd.Dir, cmd.Stdin = turn.path, bytes.NewReader(input)
	cmd.Env = append(os.Environ(), "TERRACE_TEST_SUPERVISOR=1")
	cmd.ExtraFiles = []*os.File{lease}
	logs, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	spool, err := os.ReadFile(turn.SpoolPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range [][]byte{logs, spool} {
		if bytes.Contains(output, []byte(req.TurnIdentityToken)) || bytes.Contains(output, []byte(req.Request.MCPToken)) {
			t.Fatal("supervisor leaked a turn credential")
		}
		if !bytes.Contains(output, []byte("steer [redacted] [redacted]")) {
			t.Fatal("missing sanitized steer failure")
		}
	}
	if !bytes.Contains(spool, []byte("driver [redacted] [redacted]")) {
		t.Fatal("missing sanitized driver failure")
	}
}
