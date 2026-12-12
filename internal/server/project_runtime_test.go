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
	const body = `{"role":"worker","driver":"codex","model":"","effort":"","confirmed":[]}`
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
