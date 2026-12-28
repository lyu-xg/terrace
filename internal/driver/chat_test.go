package driver

import (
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
		cleanup, err := chatsandbox.Prepare(root, "codex", &r)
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
		if strings.Contains(args, "mcp_servers") || strings.Contains(args, `web_search="live"`) != web || codexSandboxMode(r) != "read-only" || codexSandboxPolicy(r)["networkAccess"] != false {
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
		if slices.Contains(flags, "--no-session-persistence") || slices.Contains(flags, "WebSearch,WebFetch") != web || slices.Contains(flags, "--allowedTools") != web {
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
		cleanup, err = chatsandbox.Prepare(root, "agy", &r)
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
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "chat-sandbox")
	file := filepath.Join(t.TempDir(), "input.png")
	if err := os.WriteFile(file, []byte("bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	req := model.TurnRequest{Role: "chat", ThreadID: "chat_a", Attachments: []model.Attachment{{IsImage: true, MimeType: "image/png", FilePath: file}}}
	frame, err := claudeInitialFrame(req)
	if err != nil || frame.Message.Content[0].Source.Data != "Ynl0ZXM=" {
		t.Fatal(err, frame)
	}
	pi, err := piPrompt(req)
	if err != nil || len(pi.Images) != 1 || string(pi.Images[0].Data) != "bytes" {
		t.Fatal(err, pi)
	}
	cleanup, err := chatsandbox.Prepare(root, "codex", &req)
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
