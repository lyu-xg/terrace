package driver

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/driver/chatsandbox"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestChatDriverPolicies(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("TERRACE_SENTINEL", "secret")
	t.Setenv("SSH_AUTH_SOCK", "secret")
	root := filepath.Join(t.TempDir(), "chat-sandbox")
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"auth.json", "config.toml", "AGENTS.md"} {
		if err := os.WriteFile(filepath.Join(home, ".codex", file), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, web := range []bool{false, true} {
		r := model.TurnRequest{Role: "chat", ThreadID: "chat_a", RemoteSessionID: "previous", ChatWebSearch: web, UnrestrictedMode: true, SystemContext: "neutral"}
		cleanup, err := chatsandbox.Prepare(t.Context(), root, "codex", &r)
		if err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(filepath.Join(r.CtxDir, "config"))
		if err != nil || len(files) != 1 || files[0].Name() != "auth.json" {
			t.Fatal(files, err)
		}
		cmd := (codexDriver{cliDriver{bin: "codex"}}).command(r, mcpServer{Command: "fake", Env: map[string]string{"TERRACE_SECRET": "secret"}})
		args := strings.Join(cmd.Args, " ")
		for _, flag := range []string{"shell_tool", "unified_exec", "view_image", "multi_agent", "multi_agent_v2", "apps", "plugins", "goals", "hooks"} {
			if !strings.Contains(args, "features."+flag+"=false") {
				t.Fatal(args)
			}
		}
		if !slices.Contains(cmd.Args, "project_doc_max_bytes=0") || strings.Contains(args, "mcp_servers") || strings.Contains(args, `web_search="live"`) != web || codexSandboxMode(r) != "read-only" || codexSandboxPolicy(r)["networkAccess"] != false {
			t.Fatal(args)
		}
		for _, name := range []string{"pi", "agy", "claude", "codex"} {
			env := strings.Join(chatEnv(r, name), " ")
			if strings.Contains(env, "secret") || strings.Contains(env, home) || !strings.Contains(env, "HOME="+r.CtxDir+"/home") {
				t.Fatal(env)
			}
		}
		flags := claudePermissions(r)
		for _, arg := range []string{"--strict-mcp-config", "--disable-slash-commands", "--setting-sources", "", "plan", `{"disableAllHooks":true}`} {
			if !slices.Contains(flags, arg) {
				t.Fatal(flags)
			}
		}
		if web {
			requireArg(t, flags, "--tools", "WebSearch")
			requireArg(t, flags, "--allowedTools", "WebSearch")
		}
		if slices.Contains(flags, "--no-session-persistence") || strings.Contains(strings.Join(flags, " "), "WebFetch") || slices.Contains(flags, "WebSearch") != web || slices.Contains(flags, "--allowedTools") != web {
			t.Fatal(flags)
		}
		pi, err := (&piDriver{}).piArgs(r, r.CtxDir, "sessions")
		if err != nil {
			t.Fatal(err)
		}
		for _, flag := range []string{"--agent-dir", "--no-approve", "--no-extensions", "--no-mcp", "--no-tools", "--no-context-files", "--no-prompt-templates", "--no-skills", "--no-themes", "--session-id", "previous"} {
			if !slices.Contains(pi, flag) {
				t.Fatal(pi)
			}
		}
		cleanup()
		if !chatsandbox.Capabilities()["agy"].Supported {
			continue
		}
		cleanup, err = chatsandbox.Prepare(t.Context(), root, "agy", &r)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(r.Workdir, ".agents", "hooks.json"))
		if err != nil {
			t.Fatal(err)
		}
		var hooks struct {
			Hooks struct {
				PreToolUse []struct {
					Matcher string
					Hooks   []struct{ Command string }
				}
			}
		}
		if err = json.Unmarshal(data, &hooks); err != nil {
			t.Fatal(err)
		}
		hook := hooks.Hooks.PreToolUse[0]
		if hook.Matcher != "*" {
			t.Fatal(hook)
		}
		for _, tool := range []string{"search_web", "read_file", "run_command", "mcp", "unknown"} {
			cmd := exec.Command("/bin/sh", "-c", hook.Hooks[0].Command)
			cmd.Stdin = strings.NewReader(`{"toolCall":{"name":"` + tool + `"}}`)
			out, err := cmd.Output()
			if err != nil || strings.Contains(string(out), `"allow"`) != (web && tool == "search_web") {
				t.Fatal(string(out), err)
			}
		}
		cleanup()
	}
}

func TestChatNativeImages(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "chat-sandbox")
	file := filepath.Join(t.TempDir(), "input.png")
	raw := testPNG(t, 16, 16)
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	req := model.TurnRequest{Role: "chat", ThreadID: "chat_a", Attachments: []model.Attachment{{IsImage: true, MimeType: "image/png", FilePath: file}}}
	frame, err := claudeInitialFrame(req)
	if err != nil || frame.Message.Content[0].Source == nil || frame.Message.Content[0].Source.Data != base64.StdEncoding.EncodeToString(raw) {
		t.Fatal(err, frame)
	}
	pi := piPrompt(req)
	if len(pi.Images) != 1 || string(pi.Images[0].Data) != string(raw) {
		t.Fatal(pi)
	}
	cleanup, err := chatsandbox.Prepare(t.Context(), root, "codex", &req)
	if err != nil {
		t.Fatal(err)
	}
	input := codexUserInput(req)
	copyPath := input[0]["path"].(string)
	info, err := os.Stat(copyPath)
	if err != nil || input[0]["type"] != "localImage" || filepath.Dir(copyPath) != filepath.Join(req.CtxDir, "inputs") || info.Mode().Perm() != 0400 {
		t.Fatal(err, input)
	}
	cleanup()
	if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatal("copy remained")
	}
}

func TestChatSandboxAuthRotation(t *testing.T) {
	for name, rel := range map[string]string{"codex": ".codex/auth.json", "claude": ".claude/.credentials.json", "pi": ".pi/agent/auth.json"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", "")
			t.Setenv("HOME", home)
			root := filepath.Join(t.TempDir(), "chats")
			source := filepath.Join(home, rel)
			if err := os.MkdirAll(filepath.Dir(source), 0700); err != nil {
				t.Fatal(err)
			}
			write := func(path, value string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(path, want string) {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil || string(b) != want {
					t.Fatal(path, err)
				}
			}
			absent := func(path string) {
				t.Helper()
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("credential retained", err)
				}
			}
			prepare := func(id string) (string, func()) {
				r := model.TurnRequest{ThreadID: "chat_" + id, Role: "chat"}
				cleanup, err := chatsandbox.Prepare(t.Context(), root, name, &r)
				if err != nil {
					t.Fatal(err)
				}
				if info, err := os.Stat(filepath.Join(r.Workdir, ".git")); err != nil || !info.IsDir() {
					cleanup()
					t.Fatal("missing git boundary")
				}
				return filepath.Join(r.CtxDir, "config", filepath.Base(source)), cleanup
			}
			write(source, "{\"token\":1}")
			old, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			target, cleanup := prepare("one")
			write(target, "{\"token\":2}")
			cleanup()
			check(source, "{\"token\":2}")
			now, err := os.Stat(source)
			if err != nil || os.SameFile(old, now) || now.Mode().Perm() != 0600 {
				t.Fatal("expected atomic private replacement")
			}
			absent(target)
			second, cleanup := prepare("two")
			check(second, "{\"token\":2}")
			write(source, "{\"token\":3}")
			write(second, "{\"token\":4}")
			cleanup()
			check(source, "{\"token\":3}")
			write(target, "stale")
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}
			_, cleanup = prepare("one")
			absent(target)
			cleanup()
			absent(source)
		})
	}
}

func TestChatEnvAllowlist(t *testing.T) {
	t.Setenv("PATH", "relative::/opt/homebrew/bin")
	for _, k := range []string{"HTTPS_PROXY", "SSL_CERT_FILE", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "PI_TEST", "OPENROUTER_API_KEY", "TERRACE_TOKEN", "SSH_AUTH_SOCK", "PI_CODING_AGENT_DIR"} {
		t.Setenv(k, "fixture")
	}
	extra := map[string][]string{
		"GOOGLE_API_KEY":      {"agy", "pi"},
		"OPENAI_BASE_URL":     {"codex"},
		"ANTHROPIC_BASE_URL":  {"claude"},
		"OPENROUTER_BASE_URL": {"pi"},
	}
	for k := range extra {
		t.Setenv(k, "fixture")
	}
	for driver, key := range map[string]string{"codex": "OPENAI_API_KEY", "claude": "ANTHROPIC_API_KEY", "agy": "GEMINI_API_KEY", "pi": "OPENROUTER_API_KEY"} {
		env := chatEnv(model.TurnRequest{CtxDir: "/sandbox"}, driver)
		for k, drivers := range extra {
			if slices.Contains(env, k+"=fixture") != slices.Contains(drivers, driver) {
				t.Errorf("%s incorrect allowlist for %s", driver, k)
			}
		}
		for _, want := range []string{key + "=fixture", "HTTPS_PROXY=fixture", "SSL_CERT_FILE=fixture", "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"} {
			if !slices.Contains(env, want) {
				t.Errorf("%s missing %s", driver, want)
			}
		}
		for _, k := range []string{"TERRACE_TOKEN", "SSH_AUTH_SOCK", "PI_CODING_AGENT_DIR", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "PI_TEST", "OPENROUTER_API_KEY"} {
			if slices.Contains(env, k+"=fixture") && k != key && !(driver == "pi" && (strings.HasSuffix(k, "_API_KEY") || k == "PI_TEST")) {
				t.Errorf("%s received %s", driver, k)
			}
		}
	}
}

func TestChatAgyLargePromptOnStdin(t *testing.T) {
	req := fixtureRequest(t)
	req.Role = "chat"
	req.Prompt = "private prompt\\n" + strings.Repeat("字", 50000)
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"result","result":{"status":"SUCCESS","response":"ok"}}`, 0600)
	runTurn(t, mockCLI(t, req, "agy", "cat > prompt.stdin\n"+recordingCLI), req)
	args := recordedArgs(t, req)
	requireArg(t, args, "--input-format", "stream-json")
	requireArg(t, args, "--output-format", "stream-json")
	if strings.Contains(strings.Join(args, " "), "private prompt") {
		t.Fatal("prompt in argv")
	}
	var frame struct {
		Event   string
		Message struct{ Role, Content string }
	}
	if err := json.Unmarshal([]byte(readFixture(t, filepath.Join(req.Workdir, "prompt.stdin"))), &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Event != "user" || frame.Message.Role != "user" || frame.Message.Content != req.SystemContext+"\n\n"+req.Instruction() {
		t.Fatal("incorrect stream input")
	}
}

func TestChatThinkingStreams(t *testing.T) {
	for name, script := range map[string]string{
		"agy": `cat >/dev/null
echo '{"event":"step_update","step_update":{"step_type":"agent_response","step_index":1,"thinking":"Compare options"}}'
echo '{"event":"result","result":{"status":"SUCCESS","response":"ok"}}'
`,
		"pi": piReadPrompt + `
echo '{"type":"message_start","message":{"role":"assistant"}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"Compare options"}}'
echo '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop"}}'
echo '{"type":"agent_settled","aborted":false}'
`,
	} {
		t.Run(name, func(t *testing.T) {
			req := fixtureRequest(t)
			req.Role = "chat"
			events := runTurn(t, mockCLI(t, req, name, script), req)
			trace := eventData(t, events, "work_trace")
			if trace["kind"] != "thinking" || firstText(trace["text"], trace["delta"]) != "Compare options" {
				t.Fatal(trace)
			}
		})
	}
}
