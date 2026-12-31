package mcp

import (
	"slices"
	"strings"
	"testing"
)

func TestChannelToolListing(t *testing.T) {
	for _, role := range []string{"coordinator", "worker"} {
		for _, bound := range []bool{false, true} {
			env := bridgeEnv{role: role, channel: bound}
			result := env.handle(rpcRequest{Method: "tools/list"})
			schemas := result.Result.(map[string]any)["tools"].([]toolDefinition)
			for _, name := range []string{"channel_no_reply", "channel_send"} {
				found := slices.ContainsFunc(schemas, func(d toolDefinition) bool { return d.Name == name })
				if !coordinatorOnly(name) || found != (role == "coordinator" && bound) {
					t.Fatalf("%s role=%s bound=%v listed=%v", name, role, bound, found)
				}
			}
		}
	}
	env := bridgeEnv{role: "coordinator", channel: true, externalReadOnly: true}
	out := env.handle(rpcRequest{Method: "tools/list"}).Result.(map[string]any)["tools"].([]toolDefinition)
	if slices.ContainsFunc(out, func(d toolDefinition) bool { return d.Name == "channel_send" }) {
		t.Fatal("read-only turn advertised channel_send")
	}
	schema := channelSend.InputSchema
	if !slices.Equal(schema.Required, []string{"text"}) || len(schema.Properties) != 6 || schema.Properties["inherit_reply"].Type != "boolean" || schema.Properties["content_kind"].Default != "markdown" {
		t.Fatal(schema)
	}
	for _, want := range []string{"queued or duplicate send suppresses the automatic final reply", "final text stays internal", "explicit outbound mode"} {
		if !strings.Contains(channelSend.Description, want) {
			t.Errorf("missing %q in %q", want, channelSend.Description)
		}
	}
	if !strings.Contains(channelNoReply.Description, "direct channel message") || !strings.Contains(channelNoReply.Description, "Background updates already stay internal") {
		t.Fatal(channelNoReply.Description)
	}
}
