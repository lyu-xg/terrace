package driver

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCompactDriverIsolation(t *testing.T) {
	req := fixtureRequest(t)
	req.Compact, req.ReadOnly = true, true
	req.RemoteSessionID = "original"
	bridge, err := bridgeConfig(req)
	if err != nil || bridge.Command != "" || len(bridge.Env) != 0 {
		t.Fatal("compact exposed MCP")
	}
	args := claudePermissions(req)
	requireArg(t, args, "--tools", "")
	if slices.Contains(args, "--allowedTools") {
		t.Fatal(args)
	}
	args, err = (&piDriver{}).piArgs(req, t.TempDir(), t.TempDir())
	if err != nil || !slices.Contains(args, "--no-mcp") || !slices.Contains(args, "--no-tools") || slices.Contains(args, "--extension") {
		t.Fatal(args, err)
	}
	requireArg(t, args, "--session-id", "original")
	cmd := (codexDriver{}).command(req, bridge)
	if strings.Contains(strings.Join(cmd.Args, " "), "project_hub") || !slices.Contains(cmd.Args, "features.shell_tool=false") || codexSandboxMode(req) != "read-only" {
		t.Fatal(cmd.Args)
	}
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"result","result":{"status":"SUCCESS","response":"Summary"}}`, 0600)
	runTurn(t, mockCLI(t, req, "agy", recordingCLI), req)
	args = recordedArgs(t, req)
	requireArg(t, args, "--mode", "plan")
	requireArg(t, args, "--conversation", "original")
	if slices.Contains(args, "--add-dir") || !slices.Contains(args, "--no-server") {
		t.Fatal(args)
	}
}
