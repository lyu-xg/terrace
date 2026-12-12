package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const runtimeRoute = "/api/projects/runtime"

func TestBulkProjectRuntime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	must(t, os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(`{"models":[{"slug":"quartz-sample","visibility":"list","supported_reasoning_levels":[{"effort":"high"}]}]}`), 0600))
	f := setup(t, nil, "")
	p, coord, err := f.store.CreateProject(model.Project{Name: "Pinecone", CoordinatorRunningMode: "queue", CoordinatorModel: "old-sample"})
	must(t, err)
	match, _, err := f.store.CreateProject(model.Project{Name: "Puddle", CoordinatorDriver: "codex", CoordinatorModel: "quartz-sample", CoordinatorEffort: "high"})
	must(t, err)
	type result struct {
		Changed   []map[string]string `json:"changed"`
		Unchanged int                 `json:"unchanged"`
		Skipped   []map[string]string `json:"skipped"`
		Projects  []model.Project     `json:"projects"`
	}
	body := map[string]any{"role": "coordinator", "driver": "codex", "model": "quartz-sample", "effort": " HIGH "}
	request := func(status int) result {
		t.Helper()
		buf, err := json.Marshal(body)
		must(t, err)
		data, _ := f.raw(http.MethodPut, runtimeRoute, bytes.NewReader(buf), nil, status)
		return decodeResponse[result](t, data)
	}
	for key, invalid := range map[string]any{"role": "other", "driver": " ", "model": nil, "effort": "low"} {
		before := body[key]
		body[key] = invalid
		request(http.StatusBadRequest)
		body[key] = before
	}
	for _, key := range []string{"driver", "model"} {
		before := body[key]
		body[key] = "absent-sample"
		res := request(http.StatusOK)
		eq(t, len(res.Skipped), 2)
		eq(t, res.Skipped[0]["name"], p.Name)
		eq(t, len(res.Changed), 0)
		body[key] = before
	}
	preview := request(http.StatusOK)
	eq(t, len(preview.Changed), 1)
	eq(t, preview.Changed[0]["name"], p.Name)
	eq(t, preview.Unchanged, 1)
	saved, err := f.store.GetProject(p.ID)
	must(t, err)
	eq(t, saved.UpdatedAt, p.UpdatedAt)
	body["confirmed"] = preview.Changed
	_, _, err = f.store.CreateProject(model.Project{Name: "Sundial"})
	must(t, err)
	request(http.StatusConflict)
	saved, err = f.store.GetProject(p.ID)
	must(t, err)
	eq(t, saved.UpdatedAt, p.UpdatedAt)
	delete(body, "confirmed")
	body["confirmed"] = request(http.StatusOK).Changed
	ws := f.ws(nil)
	applied := request(http.StatusOK)
	eq(t, len(applied.Changed), 2)
	eq(t, len(applied.Projects), 2)
	eq(t, applied.Unchanged, 1)
	ev := event(t, ws, "projects.updated", nil)
	eq(t, ev.Data["runtime_role"], any("coordinator"))
	eq(t, len(ev.Data["projects"].([]any)), 2)
	saved, err = f.store.GetProject(p.ID)
	must(t, err)
	eq(t, saved.CoordinatorDriver, "codex")
	eq(t, saved.CoordinatorModel, "quartz-sample")
	eq(t, saved.CoordinatorEffort, "high")
	eq(t, saved.CoordinatorRunningMode, "queue")
	eq(t, saved.WorkerDriver, p.WorkerDriver)
	thread, err := f.store.GetThread(coord.ID)
	must(t, err)
	eq(t, thread.Driver, coord.Driver)
	eq(t, thread.Model, coord.Model)
	eq(t, thread.UpdatedAt, coord.UpdatedAt)
	saved, err = f.store.GetProject(match.ID)
	must(t, err)
	eq(t, saved.UpdatedAt, match.UpdatedAt)
	delete(body, "confirmed")
	eq(t, request(http.StatusOK).Unchanged, 3)
	body["role"] = "worker"
	body["model"] = ""
	body["effort"] = ""
	body["confirmed"] = request(http.StatusOK).Changed
	eq(t, len(request(http.StatusOK).Changed), 3)
	saved, err = f.store.GetProject(p.ID)
	must(t, err)
	eq(t, saved.WorkerDriver, "codex")
	eq(t, saved.CoordinatorModel, "quartz-sample")
}

func TestBulkProjectRuntimeAuth(t *testing.T) {
	const body = `{"role":"worker","driver":"codex","model":"","effort":"","set_default":true,"confirmed":[]}`
	f := setup(t, func(cfg *config.Config) { cfg.RequireSSO = true; cfg.TrustedProxies = []string{"127.0.0.1/32"} }, "")
	headers := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture"}
	f.raw(http.MethodPut, runtimeRoute, strings.NewReader(body), nil, http.StatusForbidden)
	f.raw(http.MethodPut, runtimeRoute, strings.NewReader(body), headers, http.StatusOK)
	headers["Origin"] = "https://cross.example"
	f.raw(http.MethodPut, runtimeRoute, strings.NewReader(body), headers, http.StatusForbidden)
	local := setup(t, nil, "")
	req := httptest.NewRequest(http.MethodPut, "http://localhost"+runtimeRoute, strings.NewReader(body))
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	rec := httptest.NewRecorder()
	local.s.ServeHTTP(rec, req)
	eq(t, rec.Code, http.StatusForbidden)
}

func TestInstanceRuntimeDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	cache := filepath.Join(home, "models_cache.json")
	must(t, os.WriteFile(cache, []byte(`{"models":[{"slug":"opal-sample","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}]}]}`), 0600))
	f := setup(t, nil, "")
	original := f.cfg.ModelCatalogDefaults()
	apply := func(role, selected, effort string, save bool, confirmed any, status int) {
		t.Helper()
		body := response{"role": role, "driver": "codex", "model": selected, "effort": effort, "set_default": save}
		if confirmed != nil {
			body["confirmed"] = confirmed
		}
		f.request(http.MethodPut, runtimeRoute, body, status)
	}
	read := func(path string) map[string]string {
		t.Helper()
		var meta struct {
			Catalog struct {
				Defaults map[string]string `json:"defaults"`
			} `json:"catalog"`
		}
		must(t, json.Unmarshal(f.request("GET", path, nil, http.StatusOK), &meta))
		return meta.Catalog.Defaults
	}
	// A preview, a rejected effort, an unknown model and an unchecked box must never persist.
	apply("coordinator", "opal-sample", "medium", true, nil, 200)
	apply("coordinator", "opal-sample", "low", true, []string{}, 400)
	apply("worker", "absent-sample", "", true, []string{}, 200)
	apply("worker", "opal-sample", "medium", false, []string{}, 200)
	defaults, err := f.store.ProjectRuntimeDefaults()
	must(t, err)
	eq(t, len(defaults), 0)
	ws := f.ws(nil)
	// Even if no project needs updating, the instance setting must be saved and broadcast.
	apply("coordinator", "opal-sample", " MEDIUM ", true, []string{}, 200)
	ev := event(t, ws, "projects.updated", nil)
	eq(t, ev.Data["default_runtime"].(map[string]any)["effort"], any("medium"))
	eq(t, read("/api/meta")["worker_effort"], "")
	apply("worker", "", "high", true, []string{}, 200)
	for _, path := range []string{"/api/meta", "/api/config"} {
		defaults := read(path)
		eq(t, defaults["coordinator_driver"], "codex")
		eq(t, defaults["coordinator_model"], "opal-sample")
		eq(t, defaults["coordinator_effort"], "medium")
		eq(t, defaults["worker_model"], "")
		eq(t, defaults["worker_effort"], "high")
	}
	created := f.project("Dune Sample", f.cfg.WorkspaceScanRoot)
	eq(t, created.Project.CoordinatorModel, "opal-sample")
	eq(t, created.Project.CoordinatorEffort, "medium")
	eq(t, created.Coordinator.Effort, "medium")
	eq(t, created.Project.WorkerEffort, "high")
	// An explicit model or effort takes precedence, including a request for CLI defaults.
	explicit := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "Mist Sample", "workspace_path": f.cfg.WorkspaceScanRoot, "coordinator_model": "", "worker_effort": "",
	}, http.StatusOK))
	eq(t, explicit.Project.CoordinatorModel, "")
	eq(t, explicit.Project.CoordinatorEffort, "")
	eq(t, explicit.Project.WorkerEffort, "")
	// Removing a model invalidates just that role. New projects use the current catalog.
	must(t, os.WriteFile(cache, []byte(`{"models":[]}`), 0600))
	_ = f.cfg.GetModelCatalog(true)
	fallback := f.project("Dawn Sample", f.cfg.WorkspaceScanRoot)
	eq(t, fallback.Project.CoordinatorModel, f.cfg.ModelCatalogDefaults().CoordinatorModel)
	eq(t, fallback.Project.CoordinatorEffort, "")
	eq(t, fallback.Project.CoordinatorDriver, original.CoordinatorDriver)
	eq(t, fallback.Project.WorkerEffort, "high")
	eq(t, read("/api/meta")["coordinator_effort"], "")
}
