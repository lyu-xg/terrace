package driver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// ForkSession uses a separate app-server connection. Never resume the source,
// register a steer target, attach a project bridge or start a turn.
func (d codexDriver) ForkSession(ctx context.Context, sessionID, workdir string, policy *model.ExecutionPolicy) (string, error) {
	if err := policy.ValidateLocalExecution(); err != nil {
		return "", err
	}
	if strings.TrimSpace(sessionID) == "" {
		return "", errors.New("missing Codex session id")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	runCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	input, stdin, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer input.Close()
	defer stdin.Close()
	rpc := newCodexRPC(stdin, runCtx, stop, nil)
	cmd := exec.Command(d.bin, "app-server", "--stdio")
	cmd.Dir = workdir
	cmd.Env = driverExecEnv(model.TurnRequest{ExecPolicy: policy})
	cmd.Stdin = input
	var response any
	var rpcErr error
	var finished chan struct{}
	result, err := runCLI(runCtx, cmd, nil, func(*exec.Cmd) {
		_ = input.Close()
		finished = make(chan struct{})
		go func() {
			defer close(finished)
			defer rpc.closeStdin()
			if rpcErr = rpc.initialize(runCtx, object{"experimentalApi": true}); rpcErr == nil {
				// A copied active goal must wait for explicit input on the peer.
				params := object{"threadId": sessionID, "excludeTurns": true, "deferGoalContinuation": true}
				if workdir != "" {
					params["cwd"] = workdir
				}
				response, rpcErr = rpc.call(runCtx, "thread/fork", params, codexRespNormal)
			}
		}()
	}, nil, nil, func(event object) {
		if event["method"] == nil {
			rpc.dispatchResponse(event, nil, nil, nil)
		}
	})
	close(rpc.done)
	if finished != nil {
		<-finished
	}
	if err != nil {
		return "", err
	}
	if rpcErr != nil {
		return "", rpcErr
	}
	if result.exitErr != nil {
		return "", result.exitErr
	}
	thread := asObject(asObject(response)["thread"])
	if parent := asString(thread["forkedFromId"]); parent != "" && parent != sessionID {
		return "", errors.New("Codex fork has an unexpected source")
	}
	id := strings.TrimSpace(asString(thread["id"]))
	if id == "" || id == sessionID {
		return "", errors.New("Codex did not return a distinct thread id")
	}
	return id, nil
}
