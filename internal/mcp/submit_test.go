package mcp

import (
	"slices"
	"testing"
)

func TestSubmitWorktreeListing(t *testing.T) {
	for _, tc := range []struct {
		role, socket, token string
		want                bool
	}{
		{"worker", "/turn/" + RunnerHubSocket, "capability", true},
		{"worker", "/turn/hub.sock", "capability", false},
		{"worker", "/turn/" + RunnerHubSocket, "", false},
		{"coordinator", "/turn/" + RunnerHubSocket, "capability", false},
	} {
		env := bridgeEnv{role: tc.role, socketPath: tc.socket, token: tc.token}
		list := env.handle(rpcRequest{Method: "tools/list"}).Result.(map[string]any)["tools"].([]toolDefinition)
		if slices.ContainsFunc(list, func(tool toolDefinition) bool { return tool.Name == SubmitWorktree }) != tc.want {
			t.Fatalf("unexpected runner submit listing for %s at %s", tc.role, tc.socket)
		}
	}
}
