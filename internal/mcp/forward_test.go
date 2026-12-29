package mcp

import (
	"slices"
	"strings"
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

func TestExplainToolListing(t *testing.T) {
	env := bridgeEnv{role: "worker", explain: true}
	out := env.handle(rpcRequest{Method: "tools/list"}).Result.(map[string]any)["tools"].([]toolDefinition)
	var names []string
	for _, tool := range out {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"project_library_read", "project_library_search", "project_memory_list", "project_memory_search", "read_board"}) {
		t.Fatal(names)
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

func TestChoiceToolListing(t *testing.T) {
	if !coordinatorOnly("ask_user") {
		t.Fatal("missing coordinator guard")
	}
	for i, env := range []bridgeEnv{{role: "coordinator"}, {role: "worker"}, {role: "coordinator", svp: true, scheduled: true}, {role: "worker", explain: true}, {role: "coordinator", externalReadOnly: true}} {
		out := env.handle(rpcRequest{Method: "tools/list"}).Result.(map[string]any)["tools"].([]toolDefinition)
		index := slices.IndexFunc(out, func(d toolDefinition) bool { return d.Name == "ask_user" })
		if (index >= 0) != (i == 0) {
			t.Fatal(i)
		}
		if index >= 0 {
			for _, want := range []string{"Prefer", "2–6", "two-way", "numbered lists", "recommended: true", "End the turn", "request_approval"} {
				if !strings.Contains(out[index].Description, want) {
					t.Errorf("ask_user description missing %q", want)
				}
			}
		}
	}
}
