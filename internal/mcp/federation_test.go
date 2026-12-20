package mcp

import (
	"slices"
	"testing"
)

func TestFederationToolVisibility(t *testing.T) {
	names := func(env bridgeEnv) []string {
		r := env.handle(rpcRequest{Method: "tools/list"})
		var names []string
		for _, tool := range r.Result.(map[string]any)["tools"].([]toolDefinition) {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		return names
	}
	for _, env := range []bridgeEnv{{role: "worker", federation: true}, {role: "coordinator", svp: true, federation: true}, {role: "coordinator"}, {role: "coordinator", federation: true}} {
		listed := names(env)
		for _, name := range []string{"list_remote_peers", "message_remote_peer"} {
			if slices.Contains(listed, name) != (env.federation && !env.svp && env.role == "coordinator") || !coordinatorOnly(name) {
				t.Fatalf("incorrect visibility %s: %+v", name, env)
			}
		}
	}
	listed := names(bridgeEnv{role: "coordinator", externalReadOnly: true, federation: true})
	if !slices.Equal(listed, []string{"list_notes", "project_library_read", "project_library_search", "project_memory_list", "project_memory_search", "read_board", "read_note"}) {
		t.Fatal(listed)
	}
}
