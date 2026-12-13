package driver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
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

var (
	ErrRunnerCodexMissing   = errors.New("runner Codex is not installed. Install the Codex CLI or set CODEX_BIN")
	ErrRunnerCodexSignedOut = errors.New("runner Codex is signed out. Run terrace runner login codex locally with the same --data-dir")
	ErrRunnerCodexConfig    = errors.New("runner Codex configuration error. Check the CLI and the private login-only codex directory (0700, no config.toml, hooks or rules)")
)

// Codex merges MCP tables. Use a private, login-only home for this runner,
// never the personal profile or the briefing login helper.
func runnerCodexProfile(home string) error {
	if info, err := os.Lstat(home); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return ErrRunnerCodexConfig
	}
	for _, name := range []string{"config.toml", "hooks.json", "rules"} {
		if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
			return ErrRunnerCodexConfig
		}
	}
	return nil
}

func runnerCodexCommand(ctx context.Context, bin string, r *model.RunnerPaths, args ...string) (*exec.Cmd, error) {
	home := filepath.Join(r.DataDir, "codex")
	if err := os.Mkdir(home, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, ErrRunnerCodexConfig
	}
	if err := runnerCodexProfile(home); err != nil {
		return nil, err
	}
	if !config.IsExecutable(bin) {
		return nil, ErrRunnerCodexMissing
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Env = home, runnerCodexEnv(r)
	return cmd, nil
}

// RunnerCodexStatus is the supervisor's noninteractive preflight. Codex also
// exits 1 on configuration and auth store errors. Only its explicit signed-out
// message is grounds to start a new login. Never forward the diagnostics.
func RunnerCodexStatus(ctx context.Context, bin string, r *model.RunnerPaths) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd, err := runnerCodexCommand(ctx, bin, r, "login", "status")
	if err != nil {
		return err
	}
	var diagnostic strings.Builder
	cmd.Stderr = &diagnostic
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if profileErr := runnerCodexProfile(cmd.Dir); profileErr != nil {
		return profileErr
	}
	if err == nil {
		return nil
	}
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 {
		for line := range strings.Lines(diagnostic.String()) {
			if strings.TrimSpace(line) == "Not logged in" {
				return ErrRunnerCodexSignedOut
			}
		}
	}
	return ErrRunnerCodexConfig
}

// LoginRunnerCodex is only called by the foreground runner login command.
// The CLI owns the entire exchange and all credential storage.
func LoginRunnerCodex(ctx context.Context, bin string, r *model.RunnerPaths, tty *os.File) error {
	if err := RunnerCodexStatus(ctx, bin, r); err != ErrRunnerCodexSignedOut {
		return err
	}
	cmd, err := runnerCodexCommand(ctx, bin, r, "login")
	if err != nil {
		return err
	}
	before, err := os.Lstat(cmd.Dir)
	if err != nil || !before.IsDir() {
		return ErrRunnerCodexConfig
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	err = cmd.Run()
	// The profile was clean immediately before login. Keep any newly
	// generated config outside Codex's search path, even on cancellation.
	if cmd.ProcessState != nil {
		if after, e := os.Lstat(cmd.Dir); e != nil || !os.SameFile(before, after) || after.Mode().Perm() != 0700 {
			return ErrRunnerCodexConfig
		}
		if profileErr := preserveLoginConfig(cmd.Dir); profileErr != nil {
			return profileErr
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("runner Codex login failed. Run terrace runner status codex locally")
	}
	return RunnerCodexStatus(ctx, bin, r)
}

func preserveLoginConfig(home string) error {
	path := filepath.Join(home, "config.toml")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return ErrRunnerCodexConfig
	}
	dir, err := os.MkdirTemp(home, "login-config-")
	if err != nil || os.Rename(path, filepath.Join(dir, "config.toml")) != nil {
		return ErrRunnerCodexConfig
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
