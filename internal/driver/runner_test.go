package driver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func runnerFixture(t *testing.T) model.TurnRequest {
	t.Helper()
	req := fixtureRequest(t)
	req.Role, req.MCPBridgeCmd = "worker", nil
	req.Runner = &model.RunnerPaths{DataDir: t.TempDir(), CheckoutRoot: req.Workdir}
	req.Workdir = filepath.Join(req.Workdir, "sub.dir with spaces")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("CLAUDE_CODE_SIMPLE", "fixture")
	t.Setenv("NODE_OPTIONS", "fixture")
	t.Setenv("PATH", ".:relative:"+os.Getenv("PATH"))
	for _, dir := range []string{home, req.Runner.CheckoutRoot, req.Workdir} {
		for path, contents := range map[string]string{
			".claude/settings.json":      `{"permissions":{"allow":["Bash(*)"]},"hooks":{"SessionStart":[]}}`,
			".mcp.json":                  `{"mcpServers":{"other":{"command":"fixture"}}}`,
			".codex/config.toml":         "[mcp_servers.other]\ncommand='fixture'\n",
			".codex/hooks.json":          "{}",
			".codex/rules/fixture.rules": "# fixture",
		} {
			name := filepath.Join(dir, path)
			if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, name, contents, 0600)
		}
	}
	return req
}

const checkRunnerEnv = `
test -z "${CLAUDE_CONFIG_DIR-}${CLAUDE_CODE_SIMPLE-}${NODE_OPTIONS-}"
case ":$PATH:" in *:.:*|*:relative:*) exit 30;; esac
`

func TestRunnerClaudeIsolation(t *testing.T) {
	req := runnerFixture(t)
	d := mockCLI(t, req, "claude", checkRunnerEnv+`
test -z "${CODEX_HOME-}"
printf '%s' "$HOME" > home
printf '%s\000' "$@" > argv
while [ "$#" -gt 0 ]; do
	if [ "$1" = "--mcp-config" ]; then cat "$2" > bridge; fi
	shift
done
IFS= read -r frame
echo '{"type":"result","session_id":"fixture","is_error":false,"result":"ok"}'
`)
	eventData(t, runTurn(t, d, req), "done")
	args := recordedArgs(t, req)
	if readFixture(t, filepath.Join(req.Workdir, "home")) != os.Getenv("HOME") ||
		!slices.Contains(args, "--restricted") || !slices.Contains(args, "--strict-mcp-config") ||
		!slices.Contains(args, "--disable-slash-commands") || !slices.Contains(args, `{"disableAllHooks":true}`) ||
		!slices.Contains(args, "acceptEdits") || slices.Contains(args, "--dangerously-skip-permissions") ||
		slices.Contains(args, "--bare") || strings.Contains(strings.Join(args, " "), "Bash") {
		t.Fatal("wrong Claude runner profile")
	}
	var config struct{ MCPServers map[string]mcpServer }
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "bridge"))), &config); err != nil ||
		len(config.MCPServers) != 1 || !slices.Equal(config.MCPServers["project_hub"].Args, []string{"mcp-bridge"}) {
		t.Fatal("unexpected MCP bridge")
	}
}

func TestRunnerCodexIsolation(t *testing.T) {
	req := runnerFixture(t)
	d := mockCLI(t, req, "codex", checkRunnerEnv+`
test "$HOME" = "$CODEX_HOME"
test ! -e "$CODEX_HOME/config.toml"
if [ "$*" = "login status" ]; then
	test -z "${TERRACE_MCP_TOKEN-}"
	printf '%s' "$CODEX_HOME" > checked
	exit 0
fi
test -n "$TERRACE_MCP_TOKEN"
`+codexAppServerHandshake("fixture", "trial")+`
echo '{"method":"turn/completed","params":{"threadId":"fixture","turn":{"id":"trial","status":"completed","items":[]}}}'
`)
	eventData(t, runTurn(t, d, req), "done")
	if readFixture(t, filepath.Join(req.Workdir, "checked")) != filepath.Join(req.Runner.DataDir, "codex") {
		t.Fatal("wrong Codex home")
	}
	args := recordedArgs(t, req)
	for _, arg := range []string{"--strict-config", "features.hooks=false", "features.apps=false", "allow_login_shell=false",
		"projects={" + tomlString(req.Workdir) + `={trust_level="untrusted"},` + tomlString(req.Runner.CheckoutRoot) + `={trust_level="untrusted"}}`} {
		if !slices.Contains(args, arg) {
			t.Fatalf("missing %q", arg)
		}
	}
	rpc := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
	thread, turn := asObject(rpc[2]["params"]), asObject(rpc[3]["params"])
	policy := asObject(turn["sandboxPolicy"])
	roots := asArray(policy["writableRoots"])
	if thread["sandbox"] != "workspace-write" || turn["approvalPolicy"] != "never" ||
		policy["type"] != "workspaceWrite" || len(roots) != 1 || roots[0] != req.Workdir {
		t.Fatal("unexpected sandbox")
	}
}

func TestRunnerCodexFailsClosed(t *testing.T) {
	for _, name := range []string{"signed-out", "config.toml", "rules", "hooks.json"} {
		t.Run(name, func(t *testing.T) {
			req := runnerFixture(t)
			if name != "signed-out" {
				home := filepath.Join(req.Runner.DataDir, "codex")
				if err := os.Mkdir(home, 0700); err != nil {
					t.Fatal(err)
				}
				writeFixture(t, filepath.Join(home, name), "fixture", 0600)
			}
			d := mockCLI(t, req, "codex", `
if [ "$*" = "login status" ]; then echo private-marker >&2; echo "Not logged in" >&2; exit 1; fi
touch launched
exit 1
`)
			err := d.RunTurn(t.Context(), req, func(model.DriverEvent) {})
			if err == nil || strings.Contains(err.Error(), "private-marker") ||
				strings.Contains(err.Error(), "terrace runner login codex") != (name == "signed-out") {
				t.Fatalf("unexpected setup error: %v", err)
			}
			if _, err := os.Stat(filepath.Join(req.Workdir, "launched")); !os.IsNotExist(err) {
				t.Fatal("unexpected launch")
			}
		})
	}
}

func TestRunnerRejectsIncompatibleRequests(t *testing.T) {
	base := runnerFixture(t)
	for _, provider := range []string{"codex", "claude"} {
		d := mockCLI(t, base, provider, "touch launched; exit 1")
		for _, change := range []func(*model.TurnRequest){
			func(r *model.TurnRequest) { r.UnrestrictedMode = true },
			func(r *model.TurnRequest) { r.ScheduledBrief = true },
			func(r *model.TurnRequest) { r.ExtraDirs = []string{"/"} },
			func(r *model.TurnRequest) { r.MCPBridgeCmd = []string{"fixture"} },
			func(r *model.TurnRequest) { r.Workdir = r.Runner.DataDir },
		} {
			req := base
			change(&req)
			if err := d.RunTurn(t.Context(), req, func(model.DriverEvent) {}); err == nil {
				t.Fatal("incompatible request accepted")
			}
		}
		if _, err := os.Stat(filepath.Join(base.Workdir, "launched")); !os.IsNotExist(err) {
			t.Fatal("unexpected launch")
		}
	}
}

func TestRunnerUnsupportedCLI(t *testing.T) {
	for provider, flag := range map[string]string{"codex": "--strict-config", "claude": "--restricted"} {
		t.Run(provider, func(t *testing.T) {
			req := runnerFixture(t)
			d := mockCLI(t, req, provider, `
if [ "$*" = "login status" ]; then exit 0; fi
echo attempt >> attempts
echo "unsupported flag: private-marker" >&2
exit 2
`)
			message := asString(eventData(t, runTurn(t, d, req), "error")["error"])
			if !strings.Contains(message, flag) || strings.Contains(message, "private-marker") ||
				readFixture(t, filepath.Join(req.Workdir, "attempts")) != "attempt\n" {
				t.Fatal("expected a single launch and a safe setup message")
			}
		})
	}
}
