package driver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// Recheck at the supervisor boundary, before choosing any local/SVP paths.
func validateRunner(req model.TurnRequest) error {
	r := req.Runner
	rel, err := filepath.Rel(r.CheckoutRoot, req.Workdir)
	if req.Role != "worker" || req.UnrestrictedMode || req.SVP || req.ScheduledBrief ||
		req.CanForwardAsk || len(req.ExtraDirs) != 0 || len(req.MCPBridgeCmd) != 0 || len(req.Attachments) != 0 ||
		!filepath.IsAbs(r.DataDir) || !filepath.IsAbs(r.CheckoutRoot) || err != nil || !filepath.IsLocal(rel) {
		return errors.New("invalid remote worker permissions or paths")
	}
	return nil
}

// Keep launchd's executable search path, dropping relative entries that could
// resolve inside the checkout. Do not inherit provider overrides, shell startup
// variables, plugin paths, or other Terrace process capabilities.
func runnerEnv(home string) []string {
	var paths []string
	for _, path := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(path) {
			paths = append(paths, path)
		}
	}
	env := []string{"HOME=" + home, "PATH=" + strings.Join(paths, string(os.PathListSeparator))}
	for _, key := range []string{"LANG", "LC_ALL", "TMPDIR", "USER", "LOGNAME"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func runnerCodexEnv(r *model.RunnerPaths) []string {
	home := filepath.Join(r.DataDir, "codex")
	return append(runnerEnv(home), "CODEX_HOME="+home)
}

// Codex merges MCP tables. Use a private, login-only home for this runner,
// never the personal profile or the briefing login helper. The CLI alone
// manages login state. Never inspect its contents or forward diagnostics.
func (d codexDriver) checkRunnerLogin(ctx context.Context, r *model.RunnerPaths) error {
	home := filepath.Join(r.DataDir, "codex")
	if err := os.Mkdir(home, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("cannot create private Codex directory under runner data directory")
	}
	if info, err := os.Lstat(home); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("remote Codex requires a private codex directory (0700) under the runner data directory")
	}
	for _, name := range []string{"config.toml", "hooks.json", "rules"} {
		if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("remote Codex requires a login-only CODEX_HOME without custom config, hooks or rules")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.bin, "login", "status")
	cmd.Dir, cmd.Env = home, runnerCodexEnv(r)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("remote Codex requires local sign-in. In the runner data directory, run CODEX_HOME=\"$PWD/codex\" codex login")
	}
	return nil
}

func runnerCodexArgs(req model.TurnRequest) []string {
	// Explicitly distrust every project layer, including nested workdirs.
	// Use a TOML table value because dotted CLI keys split paths on dots.
	var projects []string
	for dir := filepath.Clean(req.Workdir); ; dir = filepath.Dir(dir) {
		projects = append(projects, tomlString(dir)+`={trust_level="untrusted"}`)
		if dir == filepath.Clean(req.Runner.CheckoutRoot) {
			break
		}
	}
	return []string{"--strict-config", "-c", "projects={" + strings.Join(projects, ",") + "}",
		"-c", "features.hooks=false", "-c", "features.apps=false", "-c", "allow_login_shell=false"}
}
