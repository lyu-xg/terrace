package mcp

import "testing"

func TestChannelToolListing(t *testing.T) {
	for _, role := range []string{"coordinator", "worker"} {
		for _, bound := range []bool{false, true} {
			env := bridgeEnv{role: role, channel: bound}
			result := env.handle(rpcRequest{Method: "tools/list"})
			schemas := result.Result.(map[string]any)["tools"].([]toolDefinition)
			found := false
			for _, schema := range schemas {
				if schema.Name == "channel_no_reply" {
					found = true
				}
			}
			if found != (role == "coordinator" && bound) {
				t.Fatalf("role=%s bound=%v listed=%v", role, bound, found)
			}
		}
	}
}
