package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/driver"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestExecPolicyRunnerProcess(t *testing.T) {
	t.Setenv("FAKE_SECRET_TOKEN", "topsecret")
	t.Setenv("ALLOWED_PROXY", "http://127.0.0.1:9999")
	s, _, turn := localFixture(t)
	if err := json.Unmarshal([]byte(`{"unrestricted_mode":true,"exec_policy":{"env_mode":"allowlist","env_allowlist":["ALLOWED_PROXY"],"env_set":{"STATIC_ENV":"explicit"},"unrestricted":false}}`), &turn.offer); err != nil {
		t.Fatal(err)
	}
	req, err := s.checkout(t.Context(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if req.UnrestrictedMode || !req.ExecPolicy.RestrictsExecution() {
		t.Fatal("runner lost policy")
	}
	bin := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
if [ "$1" = acp ]; then echo 'unknown command "acp"' >&2; exit 1; fi
printf '%s\n' "${FAKE_SECRET_TOKEN-unset}" "$ALLOWED_PROXY" "$STATIC_ENV" > probe
echo '{"event":"result","result":"done"}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	d, err := driver.NewRegistry(&config.Config{AgyBin: bin}).Get("agy")
	if err != nil {
		t.Fatal(err)
	}
	if err = d.RunTurn(t.Context(), req, func(model.DriverEvent) {}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(req.Workdir, "probe"))
	if err != nil || string(data) != "unset\nhttp://127.0.0.1:9999\nexplicit\n" {
		t.Fatal("unexpected runner environment", err)
	}
}
