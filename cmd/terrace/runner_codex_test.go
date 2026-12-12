package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const runnerLoginCLI = `#!/bin/sh
set -eu
test "$HOME" = "$CODEX_HOME" && test "$PWD" = "$HOME" || exit 9
test -z "${CODEX_BIN-}${OPENAI_API_KEY-}${TERRACE_MCP_TOKEN-}${NODE_OPTIONS-}${BASH_ENV-}"
test "$PATH" = "/usr/bin:/bin"
echo "$*" >> calls
case "$*" in
  "login status")
    test ! -t 0
    if read -r line; then exit 8; fi
    echo private-marker
    echo private-marker >&2
    if test -f broken; then exit 1; fi
    if test -f ready; then exit 0; fi
    echo "Not logged in" >&2
    exit 1 ;;
  login)
    test -t 0 && test -t 1 && test -t 2 || exit 9
    echo interactive-marker >&2
    echo '# generated' > config.toml
    if test -f fail; then exit 4; fi
    if test -f cancel; then kill -TERM "$PPID"; exec sleep 30; fi
    touch ready ;;
  *) exit 9 ;;
esac
`

func runnerLoginFixture(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"mock cli": runnerLoginCLI, ".codex/hooks.json": "fixture", ".codex/config.toml": "fixture", ".codex/ready": "fixture",
	} {
		path := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

// Re-exec the real parser. For login only, give it a disposable foreground
// terminal while redirecting Terrace's own output to check for prompt leaks.
func runnerCommand(t *testing.T, base string, terminal bool, want int, message string, args ...string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	cmd := exec.CommandContext(ctx, bin, append([]string{"runner"}, args...)...)
	if terminal {
		const line = `"$TEST_BIN" runner login codex --data-dir "runner space" >log 2>&1; echo $? >code`
		switch runtime.GOOS {
		case "darwin":
			cmd = exec.CommandContext(ctx, "/usr/bin/script", "-q", "/dev/null", "/bin/sh", "-c", line)
		case "linux":
			cmd = exec.CommandContext(ctx, "/usr/bin/script", "-qc", line, "/dev/null")
		default:
			t.Skip("requires a pseudo-terminal")
		}
	}
	cmd.Dir = base
	cmd.Env = []string{
		"TERRACE_TEST_RUNNER_CHILD=1", "TEST_BIN=" + bin, "SHELL=/bin/sh", "HOME=" + base, "PATH=.:relative:/usr/bin:/bin",
		"CODEX_BIN=./mock cli", "CODEX_HOME=" + filepath.Join(base, ".codex"), "OPENAI_API_KEY=fixture",
		"TERRACE_MCP_TOKEN=fixture", "NODE_OPTIONS=fixture", "BASH_ENV=fixture",
	}
	cmd.Stdin = strings.NewReader("fixture\n")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil || cmd.ProcessState == nil {
		t.Fatalf("runner failed: %v", err)
	}
	code := cmd.ProcessState.ExitCode()
	if terminal {
		if !strings.Contains(string(out), "interactive-marker") || strings.Contains(string(out), "private-marker") {
			t.Fatalf("unexpected terminal output %q", out)
		}
		out = []byte(runnerRead(t, base, "log"))
		code, err = strconv.Atoi(strings.TrimSpace(runnerRead(t, base, "code")))
		if err != nil {
			t.Fatal(err)
		}
	}
	if code != want || !strings.Contains(string(out), message) || strings.Contains(string(out), "marker") || strings.Contains(string(out), base) {
		t.Fatalf("runner %v returned %d, %q", args, code, out)
	}
}

func runnerRead(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestRunnerCodexLogin(t *testing.T) {
	for _, tc := range []struct {
		marker  string
		code    int
		message string
	}{
		{"", 0, "ready"}, {"fail", 1, "login failed"}, {"cancel", 1, "canceled"},
	} {
		t.Run("login-"+tc.marker, func(t *testing.T) {
			base := runnerLoginFixture(t)
			home := filepath.Join(base, "runner space", "codex")
			runnerCommand(t, base, false, 1, "terrace runner login codex", "--data-dir", "runner space", "status", "codex")
			if tc.marker != "" {
				if err := os.WriteFile(filepath.Join(home, tc.marker), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			runnerCommand(t, base, true, tc.code, tc.message)
			for _, dir := range []string{home, filepath.Dir(home)} {
				if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
					t.Fatal("expected private directory")
				}
			}
			matches, err := filepath.Glob(filepath.Join(home, "login-config-*", "config.toml"))
			if err != nil || len(matches) != 1 || runnerRead(t, filepath.Dir(matches[0]), "config.toml") != "# generated\n" {
				t.Fatal("generated config lost")
			}
			if tc.code == 0 {
				runnerCommand(t, base, false, 0, "ready", "status", "codex", "--data-dir=runner space")
			} else {
				runnerCommand(t, base, false, 1, "signed out", "status", "codex", "--data-dir=runner space")
			}
			if calls := runnerRead(t, home, "calls"); strings.Count(calls, "login\n") != 1 {
				t.Fatalf("unexpected calls %q", calls)
			}
		})
	}
}

func TestRunnerCodexStatus(t *testing.T) {
	base := runnerLoginFixture(t)
	home := filepath.Join(base, ".terrace-runner", "codex")
	status := func(code int, message string) { runnerCommand(t, base, false, code, message, "status", "codex") }
	status(1, "signed out")
	if err := os.WriteFile(filepath.Join(home, "broken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	status(2, "configuration error")
	if calls := runnerRead(t, home, "calls"); calls != "login status\nlogin status\n" {
		t.Fatal(calls)
	}
	if err := os.Rename(filepath.Join(base, "mock cli"), filepath.Join(base, "missing")); err != nil {
		t.Fatal(err)
	}
	status(3, "not installed")
}

func TestRunnerCodexRejects(t *testing.T) {
	base := runnerLoginFixture(t)
	for _, args := range [][]string{
		{"--pair", "login", "codex"}, {"--pair=false", "status", "codex"}, {"login", "codex", "--pair"},
		{"--check", "login", "codex"}, {"--check=false", "status", "codex"}, {"status", "codex", "--check"},
		{"login"}, {"status", "other"}, {"login", "codex", "--with-api-key"}, {"status", "codex", "extra"},
		{"--data-dir", "one", "login", "codex", "--data-dir", "two"},
	} {
		runnerCommand(t, base, false, 1, "--pair or --check separately", args...)
	}
	runnerCommand(t, base, false, 1, "either --pair or --check", "--pair=false", "--check")
	runnerCommand(t, base, false, 1, "foreground terminal", "login", "codex")
	if _, err := os.Stat(filepath.Join(base, ".terrace-runner", "codex")); !os.IsNotExist(err) {
		t.Fatal("unexpected profile")
	}
	for _, name := range []string{"data", "codex", "mode", "rules", "config.toml", "hooks.json"} {
		t.Run(name, func(t *testing.T) {
			base := runnerLoginFixture(t)
			data := filepath.Join(base, ".terrace-runner")
			home := filepath.Join(data, "codex")
			path := filepath.Join(home, name)
			switch name {
			case "data":
				path = data
			case "codex", "mode":
				path = home
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if name == "mode" {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(filepath.Join(base, ".codex"), path); err != nil {
				t.Fatal(err)
			}
			runnerCommand(t, base, false, 2, "configuration error", "status", "codex")
			if _, err := os.Stat(filepath.Join(home, "calls")); !os.IsNotExist(err) {
				t.Fatal("unexpected CLI invocation")
			}
		})
	}
}
