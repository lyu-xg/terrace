package driver

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestSVPBriefDriverPermissions(t *testing.T) {
	for _, unrestricted := range []bool{true, false} {
		req := model.TurnRequest{SVP: true, ScheduledBrief: true, UnrestrictedMode: unrestricted}
		if got := claudePermissions(req); !slices.Equal(got, []string{"--strict-mcp-config", "--tools", "", "--permission-mode", "plan", "--allowedTools", "mcp__project_hub__svp_overview", "mcp__project_hub__svp_detail"}) {
			t.Fatalf("Claude: %q", got)
		}
		if codexSandboxMode(req) != "read-only" || !reflect.DeepEqual(codexSandboxPolicy(req), object{"type": "readOnly", "networkAccess": false}) {
			t.Fatal("Codex sandbox")
		}
		dir := t.TempDir()
		args, err := (&piDriver{}).piArgs(req, dir, dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(args) < 6 || !slices.Equal(args[6:], []string{"--no-approve", "--no-extensions", "--extension", "builtin:mcp", "--tools", "mcp__project_hub__svp_overview,mcp__project_hub__svp_detail"}) {
			t.Fatalf("pi: %q", args)
		}
		if err := (agyDriver{}).RunTurn(context.Background(), req, nil); err == nil || !strings.Contains(err.Error(), "no read-only mode") {
			t.Fatalf("agy: %v", err)
		}
	}
}

func TestCodexInteractiveAgentDefaults(t *testing.T) {
	d := codexDriver{cliDriver{bin: "codex"}}
	for _, svp := range []bool{false, true} {
		req := model.TurnRequest{Role: "coordinator", SVP: svp, MCPBridgeCmd: []string{"bridge", "mcp-bridge"}}
		bridge, err := bridgeConfig(req)
		if err != nil {
			t.Fatal(err)
		}
		want := append([]string{"app-server", "--stdio"}, codexMCPArgs(bridge)...)
		if got := d.command(req, bridge).Args[1:]; !slices.Equal(got, want) {
			t.Fatalf("interactive SVP=%t flags %q, want %q", svp, got, want)
		}
	}
}

func TestCodexScheduledBriefIsolation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	writeFixture(t, filepath.Join(dir, "config.toml"), "[mcp_servers.example]\ncommand='example'\n", 0600)
	writeFixture(t, filepath.Join(dir, "auth.json"), "{}", 0600)
	req := model.TurnRequest{Workdir: dir, ThreadID: "desk", Role: "coordinator", ScheduledBrief: true, SVP: true, UnrestrictedMode: true, RemoteSessionID: "interactive", MCPBridgeCmd: []string{"bridge", "mcp-bridge"}, Prompt: "Brief"}
	script := `
test ! -e "$CODEX_HOME/config.toml"
test -f "$CODEX_HOME/auth.json"
printf '%s' "$CODEX_HOME" > brief-home
` + codexAppServerHandshake("brief", "daily") + `
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"brief","turn":{"id":"daily","status":"completed","items":[]}}}'
`
	events := runTurn(t, mockCLI(t, req, "codex", script), req)
	for _, ev := range events {
		if ev.Type == "session_id" || ev.Type == "error" {
			t.Fatal(ev.Type)
		}
	}
	home := readFixture(t, filepath.Join(dir, "brief-home"))
	if home == "" || home == dir {
		t.Fatal("inherited user configuration")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("brief home retained")
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	want := []string{"app-server", "--stdio", "-c", `web_search="disabled"`,
		"-c", "features.shell_tool=false", "-c", "features.unified_exec=false",
		"-c", "features.view_image=false", "-c", "features.goals=false",
		"-c", "features.multi_agent=false", "-c", "features.multi_agent_v2=false",
		"-c", "agents.enabled=false",
		"-c", `mcp_servers.project_hub.command="bridge"`,
		"-c", `mcp_servers.project_hub.args=["mcp-bridge"]`,
		"-c", "mcp_servers.project_hub.env={}",
		"-c", `mcp_servers.project_hub.env_vars=["TERRACE_FORWARD_ASK", "TERRACE_HUB_SOCK", "TERRACE_MCP_TOKEN", "TERRACE_SVP_READ", "TERRACE_SVP_SCHEDULED", "TERRACE_THREAD_ROLE"]`,
		"-c", `mcp_servers.project_hub.default_tools_approval_mode="approve"`}
	if got := recordedArgs(t, req); !slices.Equal(got, want) {
		t.Fatalf("flags %q", got)
	}
	rpc := readRPCMessages(t, filepath.Join(dir, "rpc.jsonl"))
	if len(rpc) != 4 || rpc[2]["method"] != "thread/start" || asObject(rpc[2]["params"])["cwd"] != filepath.Join(home, "work") {
		t.Fatal("brief inherited interactive session or project")
	}
}

func TestFederationReadOnlyDrivers(t *testing.T) {
	req := model.TurnRequest{ExternalReadOnly: true, UnrestrictedMode: true, Role: "coordinator", FederationTools: true}
	bridge, err := bridgeConfig(req)
	if err != nil || bridge.Env["TERRACE_EXTERNAL_READ_ONLY"] != "true" || bridge.Env["TERRACE_FEDERATION_TOOLS"] != "true" {
		t.Fatalf("bridge: %v %+v", err, bridge.Env)
	}
	tools := readOnlyTools(req)
	if len(tools) != len(model.ExternalReadTools()) || strings.Contains(strings.Join(tools, ","), "svp_") ||
		!slices.Contains(tools, "mcp__project_hub__read_board") || slices.Contains(tools, "mcp__project_hub__update_board") {
		t.Fatal(tools)
	}
	if !slices.Equal(claudePermissions(req), append([]string{"--strict-mcp-config", "--tools", "", "--permission-mode", "plan", "--allowedTools"}, tools...)) {
		t.Fatal(claudePermissions(req))
	}
	if codexSandboxMode(req) != "read-only" || !reflect.DeepEqual(codexSandboxPolicy(req), object{"type": "readOnly", "networkAccess": false}) {
		t.Fatal("Codex sandbox")
	}
	dir := t.TempDir()
	args, err := (&piDriver{}).piArgs(req, dir, dir)
	if err != nil || !slices.Contains(args, "--no-approve") || !slices.Contains(args, strings.Join(tools, ",")) {
		t.Fatalf("pi: %v %v", args, err)
	}
	if err := (agyDriver{}).RunTurn(t.Context(), req, nil); err == nil {
		t.Fatal("agy accepted read-only input")
	}
}

func TestHeartbeatNoTools(t *testing.T) {
	req := model.TurnRequest{Scheduled: model.ProjectHeartbeat, ReadOnly: true, PinRuntime: true, ThreadID: "thr_heartbeat_example", Role: "worker"}
	bridge, err := bridgeConfig(req)
	if err != nil || bridge.Command != "" || len(readOnlyTools(req)) != 0 {
		t.Fatal("heartbeat exposed bridge")
	}
	claude := strings.Join(claudePermissions(req), " ")
	if strings.Contains(claude, "allowedTools") || !strings.Contains(claude, "--strict-mcp-config") || !strings.Contains(claude, "disableAllHooks") {
		t.Fatal(claude)
	}
	codex := codexDriver{cliDriver{bin: "fixture"}}
	args := strings.Join(codex.command(req, bridge).Args, " ")
	if strings.Contains(args, "project_hub") || !strings.Contains(args, "features.shell_tool=false") || codexSandboxMode(req) != "read-only" {
		t.Fatal(args)
	}
	pi := &piDriver{}
	argv, err := pi.piArgs(req, t.TempDir(), t.TempDir())
	if err != nil || !slices.Contains(argv, "--no-mcp") || !slices.Contains(argv, "--no-tools") || slices.Contains(argv, "--extension") {
		t.Fatal(argv, err)
	}
	if err := (agyDriver{}).RunTurn(t.Context(), req, nil); err == nil || !strings.Contains(err.Error(), "scheduled turn refused") {
		t.Fatal("agy accepted")
	}
}
