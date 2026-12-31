package driver

import (
	"os"

	"github.com/lyu-xg/terrace/internal/model"
)

// Check the policy again at the process boundary, including direct callers.
func applyExecutionPolicy(req *model.TurnRequest) error {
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
	return req.ExecPolicy.Environment(os.Environ(), extra...)
}
