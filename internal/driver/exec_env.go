package driver

import (
	"errors"
	"os"

	"github.com/lyu-xg/terrace/internal/model"
)

// Check the policy again at the process boundary, including direct callers.
func applyExecutionPolicy(req *model.TurnRequest) error {
	if req.ExecPolicy.RequiresBridge() && !req.BridgeRunner {
		return errors.New("runner_bridge required")
	}
	if req.ExecPolicy != nil && req.ExecPolicy.SandboxMode != "" && req.Sandbox == nil {
		return errors.New("bwrap sandbox required")
	}
	if req.ExecPolicy.RestrictsExecution() {
		req.UnrestrictedMode = false
	}
	return req.ExecPolicy.Validate()
}

// extra is trusted driver wiring and always wins over project settings.
func driverExecEnv(req model.TurnRequest, extra ...string) []string {
	if req.Role == "chat" {
		return chatEnv(req, "")
	}
	if req.Sandbox != nil {
		// Start from the policy allowlist even on otherwise unconfigured projects.
		policy := model.ExecutionPolicy{EnvMode: "allowlist"}
		if req.ExecPolicy != nil {
			policy.EnvSet = req.ExecPolicy.EnvSet
			if req.ExecPolicy.EnvMode == "allowlist" {
				policy.EnvAllowlist = req.ExecPolicy.EnvAllowlist
			}
		}
		return policy.Environment(os.Environ(), extra...)
	}
	return req.ExecPolicy.Environment(os.Environ(), extra...)
}
