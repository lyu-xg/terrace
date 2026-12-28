package driver

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

func chatEnv(req model.TurnRequest, name string) []string {
	base := req.CtxDir
	home := filepath.Join(base, "home")
	config := filepath.Join(base, "config")
	var paths []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) {
			paths = append(paths, dir)
		}
	}
	paths = append(paths, "/usr/local/bin", "/usr/bin", "/bin")
	env := []string{"HOME=" + home, "TMPDIR=" + filepath.Join(base, "tmp"), "PATH=" + strings.Join(paths, string(os.PathListSeparator)), "LANG=C.UTF-8",
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local/share"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "XDG_STATE_HOME=" + filepath.Join(home, ".local/state")}
	switch name {
	case "codex":
		env = append(env, "CODEX_HOME="+config)
	case "claude":
		env = append(env, "CLAUDE_CONFIG_DIR="+config)
	case "pi":
		env = append(env, "PI_CODING_AGENT_DIR="+config)
	}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		var allowed bool
		switch key {
		case "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS":
			allowed = true
		case "OPENAI_API_KEY":
			allowed = name == "codex" || name == "pi"
		case "ANTHROPIC_API_KEY":
			allowed = name == "claude" || name == "pi"
		case "OPENAI_BASE_URL":
			allowed = name == "codex"
		case "ANTHROPIC_BASE_URL":
			allowed = name == "claude"
		case "GEMINI_API_KEY", "GOOGLE_API_KEY":
			allowed = name == "agy" || name == "pi"
		case "OPENROUTER_BASE_URL", "OPENROUTER_API_KEY", "DEEPSEEK_API_KEY", "MOONSHOT_API_KEY":
			allowed = name == "pi"
		default:
			allowed = name == "pi" && strings.HasPrefix(key, "PI_") && key != "PI_CODING_AGENT_DIR"
		}
		if allowed {
			env = append(env, pair)
		}
	}
	return env
}

const agyChatSettings = `{"permissions":{"deny":["read_file(*)","write_file(*)","command(*)","unsandboxed(*)","mcp(*)","execute_url(*)","read_url(*)"]}}`
