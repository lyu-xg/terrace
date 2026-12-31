package driver

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestExecPolicyCodexBriefHome(t *testing.T) {
	t.Setenv("CODEX_HOME", "/host")
	for _, policy := range []*model.ExecutionPolicy{nil, {EnvMode: "allowlist"}} {
		req := model.TurnRequest{Compact: true, ExecPolicy: policy}
		cmd := (codexDriver{}).command(req, mcpServer{}, "CODEX_HOME=/brief")
		var homes []string
		for _, pair := range cmd.Env {
			if strings.HasPrefix(pair, "CODEX_HOME=") {
				homes = append(homes, pair)
			}
		}
		if !slices.Equal(homes, []string{"CODEX_HOME=/brief"}) {
			t.Fatal("brief home missing or duplicated")
		}
	}
}

func TestExecPolicyEnv(t *testing.T) {
	t.Setenv("FAKE_SECRET_TOKEN", "topsecret")
	t.Setenv("ALLOWED_PROXY", "host")
	t.Setenv("PATH", "")
	if err := os.Unsetenv("PATH"); err != nil {
		t.Fatal(err)
	}
	req := model.TurnRequest{ExecPolicy: &model.ExecutionPolicy{EnvSet: map[string]string{"ALLOWED_PROXY": "static"}}}
	got := driverExecEnv(req)
	if !slices.Contains(got, "FAKE_SECRET_TOKEN=topsecret") || !slices.Contains(got, "ALLOWED_PROXY=static") || slices.Contains(got, "ALLOWED_PROXY=host") {
		t.Fatal("inherit overlay")
	}
	req.ExecPolicy.EnvMode = "allowlist"
	got = driverExecEnv(req, "ALLOWED_PROXY=driver")
	if !slices.Contains(got, "PATH=/usr/local/bin:/usr/bin:/bin") || !slices.Contains(got, "ALLOWED_PROXY=driver") || slices.Contains(got, "FAKE_SECRET_TOKEN=topsecret") {
		t.Fatal("empty allowlist or precedence")
	}
	req.Role = "chat"
	if !slices.Equal(driverExecEnv(req), chatEnv(req, "")) {
		t.Fatal("chat policy changed")
	}
}

const envProbe = `
printf '%s\n' "${FAKE_SECRET_TOKEN-unset}" "$ALLOWED_PROXY" "${STATIC_ENV-unset}" "${ALLOWED_PROXY_OTHER-unset}" > probe
`

func TestExecPolicyDriverProcesses(t *testing.T) {
	t.Setenv("FAKE_SECRET_TOKEN", "topsecret")
	t.Setenv("ALLOWED_PROXY", "http://127.0.0.1:9999")
	t.Setenv("ALLOWED_PROXY_OTHER", "unlisted")
	t.Setenv("STATIC_ENV", "host")
	for _, name := range []string{"agy", "acp", "codex", "pi", "claude"} {
		for _, isolated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/isolated=%t", name, isolated), func(t *testing.T) {
				req := fixtureRequest(t)
				req.HubSock = filepath.Join(t.TempDir(), "s")
				bin, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				req.MCPBridgeCmd = []string{bin, "-test.run=^TestExecPolicyStdioHelper$"}
				want := "topsecret\nhttp://127.0.0.1:9999\nhost\nunlisted\n"
				if isolated {
					req.ExecPolicy = &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"ALLOWED_PROXY"}, EnvSet: map[string]string{"STATIC_ENV": "explicit"}}
					want = "unset\nhttp://127.0.0.1:9999\nexplicit\nunset\n"
				}
				var d model.AgentDriver
				switch name {
				case "agy":
					d = mockCLI(t, req, name, envProbe+`
cp context/.agents/plugins/project-hub/mcp_config.json bridge
echo '{"event":"result","result":"done"}'
`)
				case "acp":
					d = fakeAgyACP(t, req, envProbe+"read_frame prompt\ntext a done\nfinish 10")
				case "codex":
					d = mockCLI(t, req, name, envProbe+`
printf '%s\n' "$TERRACE_MCP_TOKEN" "$TERRACE_HUB_SOCK" > bridge
`+codexAppServerHandshake("id", "turn")+`
echo '{"method":"turn/completed","params":{"threadId":"id","turn":{"id":"turn","status":"completed","items":[]}}}'
`)
				case "pi":
					d = mockCLI(t, req, name, envProbe+`
while [ "$#" -gt 1 ]; do
 if [ "$1" = --extension ] && [ -f "$2" ]; then cp "$2" bridge; fi
 shift
done
`+piReadPrompt+`
echo '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"stopReason":"stop"}}'
echo '{"type":"agent_settled","aborted":false}'
`)
				case "claude":
					d = mockCLI(t, req, name, envProbe+`
while [ "$#" -gt 1 ]; do
 if [ "$1" = --mcp-config ]; then cp "$2" bridge; fi
 shift
done
IFS= read -r prompt
echo '{"type":"result","session_id":"test","is_error":false,"result":"done"}'
`)
				}
				runTurn(t, d, req)
				if readFixture(t, filepath.Join(req.Workdir, "probe")) != want {
					t.Fatal("unexpected shell environment")
				}
				if isolated {
					checkPolicyBridge(t, name, req)
				}
			})
		}
	}
}

// Replay the actual configuration received by each CLI through the stdio
// bridge and verify that the hub receives an authenticated tool call.
func checkPolicyBridge(t *testing.T, name string, req model.TurnRequest) {
	t.Helper()
	var server mcpServer
	if name == "acp" {
		p := asObject(acpFrame(t, req, "session")["params"])
		s := asObject(asArray(p["mcpServers"])[0])
		server.Command = asString(s["command"])
		for _, arg := range asArray(s["args"]) {
			server.Args = append(server.Args, asString(arg))
		}
		server.Env = map[string]string{}
		for _, pair := range asArray(s["env"]) {
			v := asObject(pair)
			server.Env[asString(v["name"])] = asString(v["value"])
		}
	} else {
		raw := readFixture(t, filepath.Join(req.Workdir, "bridge"))
		switch name {
		case "codex":
			lines := strings.Split(raw, "\n")
			args, want := recordedArgs(t, req), codexMCPArgs(mustBridgeConfig(t, req))
			if len(args) < len(want) || !slices.Equal(args[len(args)-len(want):], want) {
				t.Fatal("missing codex bridge arguments")
			}
			server = mcpServer{Command: req.MCPBridgeCmd[0], Args: req.MCPBridgeCmd[1:], Env: map[string]string{"TERRACE_MCP_TOKEN": lines[0], "TERRACE_HUB_SOCK": lines[1]}}
		case "pi":
			_, raw, _ = strings.Cut(raw, `pi.registerMcpServer("project_hub", `)
			raw, _, _ = strings.Cut(raw, ");")
			if err := json.Unmarshal([]byte(raw), &server); err != nil {
				t.Fatal(err)
			}
		default:
			var cfg struct {
				MCPServers map[string]mcpServer `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
				t.Fatal(err)
			}
			server = cfg.MCPServers["project_hub"]
		}
	}
	listener, err := net.Listen("unix", req.HubSock)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var msg struct{ Token, Tool string }
		if json.NewDecoder(conn).Decode(&msg) == nil && msg.Token == req.MCPToken && msg.Tool == "read_board" {
			fmt.Fprintln(conn, `{"ok":"fixture-ok"}`)
		}
	}()
	cmd := exec.CommandContext(t.Context(), server.Command, server.Args...)
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0", "BRIDGE_FIXTURE=1"}
	for key, v := range server.Env {
		cmd.Env = append(cmd.Env, key+"="+v)
	}
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_board"}}`)
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), "fixture-ok") {
		t.Fatal("bridge call failed", err)
	}
}

func mustBridgeConfig(t *testing.T, req model.TurnRequest) mcpServer {
	t.Helper()
	server, err := bridgeConfig(req)
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func TestExecPolicyStdioHelper(t *testing.T) {
	if os.Getenv("BRIDGE_FIXTURE") != "1" {
		return
	}
	if err := mcp.RunStdioBridge(os.Stdin, os.Stdout); err != nil {
		t.Fatal(err)
	}
}
