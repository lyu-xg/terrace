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

func TestSVPToolListing(t *testing.T) {
	env := bridgeEnv{role: "coordinator", svp: true, scheduled: true, forwardAsk: true}
	out := env.handle(rpcRequest{Method: "tools/list"}).Result.(map[string]any)["tools"].([]toolDefinition)
	if len(out) != 2 || out[0].Name != "svp_overview" || out[1].Name != "svp_detail" {
		t.Fatal("unexpected scheduled tools", out)
	}
	for _, role := range []string{"worker", "coordinator"} {
		for _, enabled := range []bool{false, true} {
			env := bridgeEnv{role: role, svp: enabled}
			out := env.handle(rpcRequest{Method: "tools/list"}).Result.(map[string]any)["tools"].([]toolDefinition)
			for _, name := range []string{"svp_overview", "svp_detail"} {
				if slices.ContainsFunc(out, func(def toolDefinition) bool { return def.Name == name }) != (enabled && role == "coordinator") {
					t.Fatal(role, enabled, name)
				}
			}
		}
	}
}
