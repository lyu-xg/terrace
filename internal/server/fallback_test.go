package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestQuotaFallbackProjectSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cli := filepath.Join(t.TempDir(), "fake-cli")
	must(t, os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0700))
	f := setup(t, func(cfg *config.Config) { cfg.ClaudeBin = cli; cfg.CodexBin = cli }, "")
	type result struct {
		Project model.Project `json:"project"`
	}
	created := decodeResponse[result](t, f.request("POST", "/api/projects", response{"name": "Quota example", "workspace_path": f.cfg.WorkspaceScanRoot}, 200)).Project
	if !created.CoordinatorFallback.Enabled || !created.WorkerFallback.Enabled {
		t.Fatal("missing new-project defaults")
	}
	path := "/api/projects/" + created.ID
	for _, r := range []model.Runtime{{Driver: "unknown"}, {Driver: "codex", Effort: "invalid"}} {
		f.request("PATCH", path, response{"worker_fallback": model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{r}}}, 400)
	}
	f.request("PATCH", path, response{"coordinator_fallback": model.FallbackPolicy{}}, 200)
	p := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "claude", Model: "sonnet"}, {Driver: "codex", Model: "gpt-5.4", Effort: "high"}}}
	f.request("PATCH", path, response{"worker_fallback": p}, 200)
	saved := decodeResponse[result](t, f.request("GET", path, nil, 200)).Project
	if saved.CoordinatorFallback.Enabled || !saved.WorkerFallback.Enabled || len(saved.WorkerFallback.Runtimes) != 2 || saved.WorkerFallback.Runtimes[0] != p.Runtimes[0] || saved.WorkerFallback.Runtimes[1] != p.Runtimes[1] {
		t.Fatalf("incorrect saved fallback: %+v", saved.WorkerFallback)
	}
}
