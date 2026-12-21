package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBridgeLoginUsesPrivateHome(t *testing.T) {
	binary := terraceTestBinary(t)
	dir := filepath.Join(t.TempDir(), "runner")
	for name, want := range map[string]string{"codex": "login", "claude": "auth login", "agy": "login", "pi": "auth login example"} {
		t.Run(name, func(t *testing.T) {
			probe := filepath.Join(t.TempDir(), name)
			err := os.WriteFile(probe, []byte(`#!/bin/sh
set -eu
test "$HOME" = "$EXPECTED"
test "$CODEX_HOME" = "$HOME/.codex"
test "$CLAUDE_CONFIG_DIR" = "$HOME/.claude"
test "$PI_CODING_AGENT_DIR" = "$HOME/.pi/agent"
test -z "${OPENAI_API_KEY:-}"
printf '%s' "$*"
`), 0700)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"bridge", "login", name, "--data-dir", dir}
			if name == "pi" {
				args = append(args, "--provider", "example")
			}
			cmd := exec.CommandContext(t.Context(), binary, args...)
			cmd.Env = append(os.Environ(), strings.ToUpper(name)+"_BIN="+probe, "EXPECTED="+filepath.Join(dir, "cli-home"), "OPENAI_API_KEY=synthetic")
			if out, err := cmd.Output(); err != nil || string(out) != want {
				t.Fatalf("login arguments %q, error %v", out, err)
			}
		})
	}
}
