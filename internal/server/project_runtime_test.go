package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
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

func TestMetaPicksUpPiLogin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	bin := filepath.Join(dir, "pi")
	must(t, os.WriteFile(bin, []byte(`#!/bin/sh
[ -f "$PI_CODING_AGENT_DIR/auth.json" ] || exit 0
echo 'test  large  512K  32K  yes  no'
`), 0700))
	f := setup(t, func(cfg *config.Config) { cfg.PiBin = bin }, "")
	window := func() int {
		t.Helper()
		meta := decodeResponse[struct {
			Catalog config.ModelCatalog `json:"catalog"`
		}](t, f.request("GET", "/api/meta", nil, http.StatusOK))
		for _, d := range meta.Catalog.Drivers {
			if d.ID == "pi" {
				for _, m := range d.Models {
					if m.ID == "test/large" {
						return m.ContextWindow
					}
				}
			}
		}
		return 0
	}
	if got := window(); got != 0 {
		t.Fatalf("unexpected Pi window before login: %d", got)
	}
	must(t, os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{}"), 0600))
	if got := window(); got != 512_000 {
		t.Fatalf("Pi window after login: %d", got)
	}
}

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
	var logs bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	originalCache, err := os.ReadFile(cache)
	must(t, err)
	// Removing a model invalidates just that role. New projects use the current catalog.
	must(t, os.WriteFile(cache, []byte(`{"models":[]}`), 0600))
	_ = f.cfg.GetModelCatalog(true)
	fallback := f.project("Dawn Sample", f.cfg.WorkspaceScanRoot)
	eq(t, fallback.Project.CoordinatorModel, f.cfg.ModelCatalogDefaults().CoordinatorModel)
	eq(t, fallback.Project.CoordinatorEffort, "")
	eq(t, fallback.Project.CoordinatorDriver, original.CoordinatorDriver)
	eq(t, fallback.Project.WorkerEffort, "high")
	eq(t, read("/api/meta")["coordinator_effort"], "")
	checkNotice := func(want bool) {
		t.Helper()
		meta := decodeResponse[struct {
			Unavailable map[string]bool `json:"default_unavailable"`
		}](t, f.request("GET", "/api/meta?refresh_models=1", nil, 200))
		eq(t, meta.Unavailable["coordinator"], want)
		eq(t, meta.Unavailable["worker"], false)
	}
	checkNotice(true)
	const warning = "role=coordinator driver=codex model=opal-sample"
	eq(t, strings.Count(logs.String(), warning), 1)
	must(t, os.WriteFile(cache, originalCache, 0600))
	checkNotice(false)
	must(t, os.WriteFile(cache, []byte(`{"models":[]}`), 0600))
	checkNotice(true)
	eq(t, strings.Count(logs.String(), warning), 2)
}

func TestCreateWithSavedRuntimeDoesNotProbeCLI(t *testing.T) {
	for _, tc := range []struct{ driver, selected, listing, effort string }{
		{"agy", "amber-sample-low", "amber-sample-low  Amber Sample (Low)\namber-sample-high  Amber Sample (High)", ""},
		{"pi", "sample/amber", "sample  amber  64K  8K  yes  no", "medium"},
	} {
		t.Run(tc.driver, func(t *testing.T) {
			data := t.TempDir()
			paths := &config.Config{}
			paths.SetDataDir(data)
			must(t, paths.EnsureDataDirs())
			bin := filepath.Join(t.TempDir(), tc.driver)
			calls := bin + ".calls"
			configure := func(cfg *config.Config) {
				cfg.SetDataDir(data)
				if tc.driver == "agy" {
					cfg.AgyBin = bin
				} else {
					cfg.PiBin = bin
				}
			}
			prefix := "#!/bin/sh\necho invoked >> \"$0.calls\"\n"
			must(t, os.WriteFile(bin, []byte(prefix+"echo '"+tc.listing+"'\n"), 0700))
			t.Run("save", func(t *testing.T) {
				f := setup(t, configure, "")
				saved := decodeResponse[struct {
					Default *model.ProjectRuntime `json:"default_runtime"`
				}](t, f.request("PUT", runtimeRoute, response{
					"role": "worker", "driver": tc.driver, "model": tc.selected, "effort": tc.effort,
					"set_default": true, "confirmed": []string{},
				}, http.StatusOK))
				if saved.Default == nil || saved.Default.Model != tc.selected {
					t.Fatal("expected a saved default")
				}
			})
			// A fresh server has no listing yet. An empty CLI response here used to
			// delay creation and silently discard the selected model.
			must(t, os.WriteFile(bin, []byte(prefix), 0700))
			must(t, os.WriteFile(calls, nil, 0600))
			f := setup(t, configure, "")
			created := f.project("Ochre Garden", f.cfg.WorkspaceScanRoot)
			recorded, err := os.ReadFile(calls)
			must(t, err)
			if len(recorded) != 0 {
				t.Fatalf("create invoked %s %d time(s)", tc.driver, bytes.Count(recorded, []byte("invoked")))
			}
			eq(t, created.Project.WorkerDriver, tc.driver)
			eq(t, created.Project.WorkerModel, tc.selected)
			eq(t, created.Project.WorkerEffort, tc.effort)
			// Metadata still checks the full list and rejects the missing model.
			meta := decodeResponse[struct {
				Catalog config.ModelCatalog `json:"catalog"`
			}](t, f.request("GET", "/api/meta", nil, 200))
			eq(t, meta.Catalog.Defaults.WorkerDriver, "codex")
			recorded, err = os.ReadFile(calls)
			must(t, err)
			if len(recorded) == 0 {
				t.Fatal("metadata did not request a listing")
			}
			// A populated cache is authoritative. A missing saved model falls
			// back for this role without deleting the instance setting.
			replacement := strings.ReplaceAll(tc.listing, "amber", "cobalt")
			must(t, os.WriteFile(bin, []byte(prefix+"echo '"+replacement+"'\n"), 0700))
			f.request("GET", "/api/meta?refresh_models=1", nil, http.StatusOK)
			fallback := f.project("Cobalt Garden", f.cfg.WorkspaceScanRoot)
			eq(t, fallback.Project.WorkerDriver, "codex")
			saved, err := f.store.ProjectRuntimeDefaults()
			must(t, err)
			eq(t, len(saved), 1)
			eq(t, saved[0].Model, tc.selected)
		})
	}
}

func TestBulkProjectRuntimeAllowsSavedPickerModel(t *testing.T) {
	f := setup(t, nil, "")
	source, _, err := f.store.CreateProject(model.Project{Name: "Sandglass", WorkerDriver: "codex", WorkerModel: "local-sample"})
	must(t, err)
	other, _, err := f.store.CreateProject(model.Project{Name: "Moss Clock"})
	must(t, err)
	body := response{"role": "worker", "driver": "codex", "model": source.WorkerModel, "effort": "medium"}
	type result struct {
		Changed   []model.RuntimeTarget `json:"changed"`
		Skipped   []model.RuntimeTarget `json:"skipped"`
		Projects  []model.Project       `json:"projects"`
		Default   *model.ProjectRuntime `json:"default_runtime"`
		SavedOnly bool                  `json:"saved_only"`
	}
	request := func() result {
		t.Helper()
		return decodeResponse[result](t, f.request("PUT", runtimeRoute, body, 200))
	}
	preview := request()
	eq(t, preview.SavedOnly, true)
	eq(t, len(preview.Skipped), 0)
	eq(t, len(preview.Changed), 2)
	body["confirmed"] = preview.Changed
	body["set_default"] = true
	denied := request()
	eq(t, denied.Default, nil)
	eq(t, len(denied.Projects), 0)
	body["set_default"] = false
	eq(t, len(request().Projects), 2)
	saved, err := f.store.GetProject(other.ID)
	must(t, err)
	eq(t, saved.WorkerModel, source.WorkerModel)
	eq(t, saved.WorkerEffort, "medium")
}
