package mcp

import (
	"slices"
	"testing"
)

func TestForwardRequestToolListing(t *testing.T) {
	for _, role := range []string{"coordinator", "worker"} {
		for _, eligible := range []bool{false, true} {
			env := bridgeEnv{role: role, forwardAsk: eligible}
			out := env.handle(rpcRequest{Method: "tools/list"}).Result.(map[string]any)["tools"].([]toolDefinition)
			listed := slices.ContainsFunc(out, func(def toolDefinition) bool { return def.Name == "forward_request" })
			if listed != (role == "coordinator" && eligible) {
				t.Fatalf("role=%s eligible=%t listed=%t", role, eligible, listed)
			}
		}
	}
}
