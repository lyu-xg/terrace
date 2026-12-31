package driver

import (
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const turnIdentityEnv = "TERRACE_TURN_IDENTITY_TOKEN="

// Check the policy again at the process boundary, including direct callers.
func applyExecutionPolicy(req *model.TurnRequest) error {
	if req.ExecPolicy.NeedsTurnIdentity() != (req.TurnIdentityToken != "") {
		return errors.New("turn identity policy mismatch")
	}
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
	inherited := slices.DeleteFunc(os.Environ(), func(pair string) bool { return strings.HasPrefix(pair, turnIdentityEnv) })
	if req.ExecPolicy.NeedsTurnIdentity() && req.TurnIdentityToken != "" {
		extra = append(extra, turnIdentityEnv+req.TurnIdentityToken)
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
		return policy.Environment(inherited, extra...)
	}
	return req.ExecPolicy.Environment(inherited, extra...)
}
