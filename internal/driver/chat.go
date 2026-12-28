package driver

import (
	"github.com/lyu-xg/terrace/internal/model"
	"path/filepath"
)

func chatEnv(req model.TurnRequest, name string) []string {
	base := req.CtxDir
	home := filepath.Join(base, "home")
	config := filepath.Join(base, "config")
	env := []string{"HOME=" + home, "TMPDIR=" + filepath.Join(base, "tmp"), "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8",
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local/share"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "XDG_STATE_HOME=" + filepath.Join(home, ".local/state")}
	switch name {
	case "codex":
		env = append(env, "CODEX_HOME="+config)
	case "claude":
		env = append(env, "CLAUDE_CONFIG_DIR="+config)
	case "pi":
		env = append(env, "PI_CODING_AGENT_DIR="+config)
	}
	return env
}

const agyChatSettings = `{"permissions":{"deny":["read_file(*)","write_file(*)","command(*)","unsandboxed(*)","mcp(*)","execute_url(*)","read_url(*)"]}}`
