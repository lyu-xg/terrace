package bridge

import (
	"context"
	"errors"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	sandboxWork        = "/workspace"
	sandboxRoot        = "/run/terrace-turn"
	sandboxAttachments = sandboxRoot + "/attachments"
	sandboxHome        = sandboxRoot + "/home"
)

func (o *RunOptions) initSandbox(ctx context.Context) error {
	switch o.Sandbox {
	case "":
		if len(o.SandboxRO)+len(o.SandboxRW) > 0 {
			return errors.New("sandbox mounts require --sandbox=bwrap")
		}
		return nil
	case "bwrap":
		return o.probeBwrap(ctx)
	default:
		return errors.New("unknown bridge sandbox")
	}
}

func (s *connection) configureSandbox(t *localTurn, req *model.TurnRequest) error {
	if s.Sandbox == "bwrap" {
		return s.bwrapTurn(t, req)
	}
	if req.ExecPolicy != nil && req.ExecPolicy.SandboxMode != "" {
		return errors.New("required bridge sandbox unavailable")
	}
	return nil
}
