package config

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func isolatedEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("PATH", t.TempDir())
	for _, key := range []string{
		"DATA_DIR", "STATIC_DIR", "UNIX_SOCKET", "SCAN_ROOT", "FILE_SCOPE", "PATH_ALIASES", "UNRESTRICTED_AGENTS",
		"REQUIRE_SSO", "AUTH_USER_HEADER", "AUTH_SUB_HEADER", "ORIGIN",
		"ALLOW_LOCAL_SSO", "TRUSTED_PROXIES", "DISABLE_DRIVERS",
	} {
		t.Setenv("TERRACE_"+key, "")
	}
	for _, key := range []string{
		"AGY_BIN", "CODEX_BIN", "CLAUDE_BIN", "PI_BIN", "PI_CODING_AGENT_DIR",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
		"CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_USE_ANTHROPIC_AWS",
		"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "CLAUDE_CODE_USE_GATEWAY",
		"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
	} {
		t.Setenv(key, "")
	}
	return home
}

func TestLoadDataDir(t *testing.T) {
	home := isolatedEnv(t)
	homeDefault := filepath.Join(home, ".local", "share", "terrace")
	if got := Load(); got.DataDir != homeDefault || got.WorkspaceScanRoot != home {
		t.Fatalf("unexpected home defaults: %+v", got)
	}
	t.Setenv("XDG_DATA_HOME", "relative")
	if got := Load().DataDir; got != homeDefault {
		t.Fatalf("relative XDG data home set data directory to %q", got)
	}

	xdg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdg)
	if got := Load().DataDir; got != filepath.Join(xdg, "terrace") {
		t.Fatalf("XDG default = %q", got)
	}
	// Legacy AGY_PROJECTS_* env prefix is ignored.
	t.Setenv("AGY_PROJECTS_DATA_DIR", t.TempDir())
	t.Setenv("AGY_PROJECTS_SCAN_ROOT", "~/legacy")
	if got := Load(); got.DataDir != filepath.Join(xdg, "terrace") || got.WorkspaceScanRoot != home {
		t.Fatalf("legacy AGY_PROJECTS_* prefix was not ignored: %+v", got)
	}
	preferred := filepath.Join(t.TempDir(), "data")
	t.Setenv("TERRACE_DATA_DIR", preferred)
	t.Setenv("TERRACE_SCAN_ROOT", "~/projects")
	got := Load()
	if got.DataDir != preferred || got.WorkspaceScanRoot != filepath.Join(home, "projects") {
		t.Fatalf("unexpected primary settings: %+v", got)
	}
	for name, path := range map[string]string{
		"projects.db": got.DBPath, "hub.sock": got.HubSockPath, "ctx": got.CtxDir,
		"worktrees": got.WorktreesDir, "library": got.LibraryDir, "notes": got.NotesDir, "memory": got.MemoryDir,
		"uploads": got.UploadsDir,
	} {
		if want := filepath.Join(preferred, name); path != want {
			t.Errorf("derived path = %q, want %q", path, want)
		}
	}
	if _, err := os.Stat(preferred); !os.IsNotExist(err) {
		t.Fatalf("Load must leave creation to EnsureDataDirs, stat error: %v", err)
	}
}

func TestRelativePathsResolveAgainstServiceDirectory(t *testing.T) {
	isolatedEnv(t)
	t.Setenv("TERRACE_DATA_DIR", "fixture-state")
	t.Setenv("AGY_BIN", "./fixture-binaries/missing-agy")
	cfg := Load()
	dataDir, err := filepath.Abs("fixture-state")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != dataDir || cfg.HubSockPath != filepath.Join(dataDir, "hub.sock") {
		t.Fatalf("relative data path left the socket ambiguous: %q, %q", cfg.DataDir, cfg.HubSockPath)
	}
	agy, err := filepath.Abs("./fixture-binaries/missing-agy")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgyBin != agy || cfg.IsDriverAvailable("agy") {
		t.Fatalf("missing relative CLI override resolved incorrectly: %q", cfg.AgyBin)
	}
}

func TestLoadPermissionsAndAuth(t *testing.T) {
	isolatedEnv(t)
	if got := Load(); got.FileScope != "workspace" || got.UnrestrictedAgents || got.RequireSSO ||
		got.AllowLocalSSO || len(got.TrustedProxies) != 0 || got.AuthUserHeader != "x-sso-user" ||
		got.AuthSubHeader != "x-sso-sub" || got.ExpectedOrigin != "" {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	// Legacy AGY_PROJECTS_* env vars are ignored.
	t.Setenv("AGY_PROJECTS_FILE_SCOPE", "home")
	t.Setenv("AGY_PROJECTS_UNRESTRICTED_AGENTS", "yes")
	t.Setenv("AGY_PROJECTS_REQUIRE_SSO", "1")
	t.Setenv("AGY_PROJECTS_ORIGIN", "https://legacy.example/")
	if got := Load(); got.FileScope != "workspace" || got.UnrestrictedAgents || got.RequireSSO || got.ExpectedOrigin != "" {
		t.Fatalf("legacy AGY_PROJECTS_* auth settings were not ignored: %+v", got)
	}
	t.Setenv("TERRACE_FILE_SCOPE", " Host ")
	t.Setenv("TERRACE_UNRESTRICTED_AGENTS", "0")
	t.Setenv("TERRACE_REQUIRE_SSO", "false")
	t.Setenv("TERRACE_AUTH_USER_HEADER", " X-Account ")
	t.Setenv("TERRACE_AUTH_SUB_HEADER", " X-Account-Sub ")
	t.Setenv("TERRACE_ALLOW_LOCAL_SSO", "True")
	t.Setenv("TERRACE_ORIGIN", "https://terrace.example///")
	t.Setenv("TERRACE_TRUSTED_PROXIES", " 192.0.2.0/24, , 2001:db8::1 ")
	if got := Load(); got.FileScope != "host" || got.UnrestrictedAgents || got.RequireSSO ||
		!got.AllowLocalSSO || got.AuthUserHeader != "x-account" || got.AuthSubHeader != "x-account-sub" ||
		got.ExpectedOrigin != "https://terrace.example" ||
		!slices.Equal(got.TrustedProxies, []string{"192.0.2.0/24", "2001:db8::1"}) {
		t.Fatalf("unexpected primary settings: %+v", got)
	}
	t.Setenv("TERRACE_UNRESTRICTED_AGENTS", " TRUE ")
	t.Setenv("TERRACE_FILE_SCOPE", "typo")
	if got := Load(); !got.UnrestrictedAgents || got.FileScope != "workspace" {
		t.Fatalf("unexpected overrides: %+v", got)
	}
}

func TestRejectLinkedTempDir(t *testing.T) {
	isolatedEnv(t)
	cfg := Load()
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), cfg.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := cfg.EnsureDataDirs(); err == nil {
		t.Fatal("accepted a symbolic link as the scratch root")
	}
}

func TestEnsureDataDirs(t *testing.T) {
	isolatedEnv(t)
	cfg := Load()
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.LibraryDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{cfg.DataDir, cfg.CtxDir, cfg.WorktreesDir, cfg.LibraryDir, cfg.NotesDir, cfg.MemoryDir, cfg.UploadsDir, cfg.TempDir()} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Errorf("%s mode = %v, want directory with 0700", dir, info.Mode())
		}
	}
	t.Setenv("TERRACE_DATA_DIR", filepath.Join(t.TempDir(), "regular-file"))
	invalid := Load()
	if err := os.WriteFile(invalid.DataDir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := invalid.EnsureDataDirs(); err == nil {
		t.Fatal("expected creation to fail for a regular file")
	}
}

func putFile(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func TestResolveCLIExecutable(t *testing.T) {
	home := isolatedEnv(t)
	local := filepath.Join(home, ".local", "bin", "agy")
	pathBin := filepath.Join(os.Getenv("PATH"), "agy")
	explicit := filepath.Join(t.TempDir(), "agy")
	putFile(t, local, "", 0600)
	putFile(t, pathBin, "", 0700)
	putFile(t, explicit, "", 0700)
	if IsExecutable(local) || IsExecutable(filepath.Dir(local)) || !IsExecutable(pathBin) || !IsExecutable("agy") {
		t.Fatal("executable detection must require executable regular files")
	}
	if got := Load().AgyBin; got != pathBin {
		t.Fatalf("non-executable local candidate hid PATH binary: %q", got)
	}
	if err := os.Chmod(local, 0700); err != nil {
		t.Fatal(err)
	}
	if got := Load().AgyBin; got != local {
		t.Fatalf("executable local candidate lost to PATH binary: %q", got)
	}
	t.Setenv("AGY_BIN", " "+explicit+" ")
	if got := Load().AgyBin; got != explicit {
		t.Fatalf("explicit binary lost to local candidate: %q", got)
	}
}

const mockAgyModels = "#!/bin/sh\n" +
	"[ \"$1\" = models ] || exit 2\n" +
	"echo queried >> \"${0%/*}/calls\"\n" +
	"printf '\\033[?25lFetching available models...\\r\\033[32mgemini-2.5-pro-high\\033[0m\\tGemini 2.5 Pro (High)\\n'\n" +
	"printf 'gemini-2.5-flash-high   Gemini 2.5 Flash (High)\\nclaude-opus-4-6-high\\tClaude Opus 4.6 (High)\\n'\n"

func TestCatalogSingleCLIAndNoCLI(t *testing.T) {
	for _, test := range []struct {
		name    string
		present []string
		want    CatalogDefaults
	}{
		{"agy only", []string{"agy"}, CatalogDefaults{CoordinatorDriver: "agy", WorkerDriver: "agy"}},
		{"codex only", []string{"codex"}, CatalogDefaults{CoordinatorDriver: "codex", WorkerDriver: "codex"}},
		{"claude only", []string{"claude"}, CatalogDefaults{CoordinatorDriver: "claude", WorkerDriver: "claude"}},
		{"pi only", []string{"pi"}, CatalogDefaults{CoordinatorDriver: "pi", WorkerDriver: "pi"}},
		{"claude before pi", []string{"claude", "pi"}, CatalogDefaults{CoordinatorDriver: "claude", WorkerDriver: "claude"}},
		{"none", nil, CatalogDefaults{}},
		{"claude coordinator with codex worker", []string{"codex", "claude"}, CatalogDefaults{CoordinatorDriver: "claude", WorkerDriver: "codex"}},
		{"codex before agy", []string{"agy", "codex"}, CatalogDefaults{CoordinatorDriver: "codex", WorkerDriver: "codex"}},
		{"claude before agy without codex", []string{"agy", "claude"}, CatalogDefaults{CoordinatorDriver: "claude", WorkerDriver: "claude"}},
		{"all clis default claude CLI default + codex cli default", []string{"agy", "codex", "claude", "pi"}, CatalogDefaults{CoordinatorDriver: "claude", WorkerDriver: "codex"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolatedEnv(t)
			binDir := os.Getenv("PATH")
			for _, name := range []string{"claude", "codex", "pi", "agy"} {
				mode := os.FileMode(0600)
				if slices.Contains(test.present, name) {
					mode = 0700
				}
				putFile(t, filepath.Join(binDir, name), mockAgyModels, mode)
			}
			cfg := Load()
			catalog := cfg.GetModelCatalog(false)
			wantOrder := []string{"claude", "codex", "pi", "agy"}
			gotOrder := make([]string, len(catalog.Drivers))
			for i, d := range catalog.Drivers {
				gotOrder[i] = d.ID
			}
			if !slices.Equal(gotOrder, wantOrder) {
				t.Fatalf("driver order = %v, want %v", gotOrder, wantOrder)
			}
			if catalog.Defaults != test.want {
				t.Fatalf("defaults = %+v, want %+v", catalog.Defaults, test.want)
			}
			for _, driver := range catalog.Drivers {
				available := slices.Contains(test.present, driver.ID)
				if driver.Available != available || cfg.IsDriverAvailable(driver.ID) != available {
					t.Errorf("availability for %s = %v, want %v", driver.ID, driver.Available, available)
				}
				if len(driver.Models) == 0 || driver.Models[0].ID != "" {
					t.Errorf("%s is missing the CLI default model option", driver.ID)
				}
				if !available && cfg.DefaultModelForDriver(driver.ID) != "" {
					t.Errorf("%s has a default model while unavailable", driver.ID)
				}
			}
			if got := cfg.DefaultModelForDriver(test.want.WorkerDriver); got != test.want.WorkerModel {
				t.Errorf("per-driver default = %q, want %q", got, test.want.WorkerModel)
			}
			if !slices.Contains(test.present, "agy") {
				if _, err := os.Stat(filepath.Join(binDir, "calls")); !os.IsNotExist(err) {
					t.Fatalf("agy discovery executed while unavailable, stat error: %v", err)
				}
			}
		})
	}
}

func TestCatalogCodexDefaultModelCachePreference(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cacheJSON string
		wantModel string
	}{
		{
			name:      "empty cache falls back to CLI default",
			cacheJSON: "",
			wantModel: "",
		},
		{
			name: "prefers gpt-5.4 when both gpt-5.4 and gpt-5.3-codex exist",
			cacheJSON: `{"models":[
				{"slug":"gpt-5.3-codex","display_name":"GPT-5.3 Codex","visibility":"list"},
				{"slug":"gpt-5.4","display_name":"GPT-5.4","visibility":"list"}
			]}`,
			wantModel: "gpt-5.4",
		},
		{
			name: "falls back to gpt-5.3-codex when gpt-5.4 is absent",
			cacheJSON: `{"models":[
				{"slug":"o3","display_name":"o3","visibility":"list"},
				{"slug":"gpt-5.3-codex","display_name":"GPT-5.3 Codex","visibility":"list"}
			]}`,
			wantModel: "gpt-5.3-codex",
		},
		{
			name: "falls back to first discovered visible model when preferred models are absent",
			cacheJSON: `{"models":[
				{"slug":"o3","display_name":"o3","visibility":"list"}
			]}`,
			wantModel: "o3",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolatedEnv(t)
			binDir := os.Getenv("PATH")
			putFile(t, filepath.Join(binDir, "claude"), "#!/bin/sh\nexit 0\n", 0700)
			putFile(t, filepath.Join(binDir, "codex"), "#!/bin/sh\nexit 0\n", 0700)
			if tc.cacheJSON != "" {
				putFile(t, filepath.Join(home, ".codex", "models_cache.json"), tc.cacheJSON, 0600)
			}
			cfg := Load()
			catalog := cfg.GetModelCatalog(true)
			want := CatalogDefaults{
				CoordinatorDriver: "claude",
				CoordinatorModel:  "",
				WorkerDriver:      "codex",
				WorkerModel:       tc.wantModel,
			}
			if catalog.Defaults != want {
				t.Fatalf("defaults = %+v, want %+v", catalog.Defaults, want)
			}
			if got := cfg.DefaultModelForDriver("codex"); got != tc.wantModel {
				t.Fatalf("DefaultModelForDriver(codex) = %q, want %q", got, tc.wantModel)
			}
		})
	}
}

func TestCatalogFindsCLIAddedToPath(t *testing.T) {
	isolatedEnv(t)
	cfg := Load()
	if got := cfg.GetModelCatalog(false); got.Defaults != (CatalogDefaults{}) {
		t.Fatalf("expected no driver before installation: %+v", got.Defaults)
	}
	putFile(t, filepath.Join(os.Getenv("PATH"), "codex"), "#!/bin/sh\nexit 0\n", 0700)
	if got := cfg.GetModelCatalog(true).Defaults; got.CoordinatorDriver != "codex" || got.WorkerDriver != "codex" {
		t.Fatalf("refresh did not pick up installed CLI: %+v", got)
	}
}

func TestCatalogAgyDiscoveryAndCache(t *testing.T) {
	isolatedEnv(t)
	dir := os.Getenv("PATH")
	bin := filepath.Join(dir, "agy")
	putFile(t, bin, mockAgyModels, 0700)
	cfg := Load()
	service := NewCatalogService(cfg)
	want := []ModelOption{
		{ID: "", Label: "CLI default", Efforts: SupportedEfforts("agy")},
		{ID: "gemini-2.5-pro-high", Label: "Gemini 2.5 Pro (High)", Efforts: []string{}},
		{ID: "gemini-2.5-flash-high", Label: "Gemini 2.5 Flash (High)", Efforts: []string{}},
		{ID: "claude-opus-4-6-high", Label: "Claude Opus 4.6 (High)", Efforts: []string{}},
	}
	agyDriver := func(cat ModelCatalog) DriverOption {
		t.Helper()
		for _, d := range cat.Drivers {
			if d.ID == "agy" {
				return d
			}
		}
		t.Fatal("agy driver missing from catalog")
		return DriverOption{}
	}
	catalog := service.GetModelCatalog(false)
	if got := agyDriver(catalog).Models; !reflect.DeepEqual(got, want) {
		t.Fatalf("agy models = %+v, want %+v", got, want)
	}
	agyDriver(catalog).Models[1].ID = "mutation"
	if got := agyDriver(service.GetModelCatalog(false)).Models; !reflect.DeepEqual(got, want) {
		t.Fatalf("cached discovery was modified: %+v", got)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(calls) != "queried\n" {
		t.Fatalf("expected one discovery, got %q (error %v)", calls, err)
	}
	putFile(t, bin, "#!/bin/sh\nexit 1\n", 0700)
	if got := agyDriver(service.GetModelCatalog(true)).Models; !reflect.DeepEqual(got, want) {
		t.Fatalf("successful cache lost after a failed refresh: %+v", got)
	}
	putFile(t, bin, "#!/bin/sh\nprintf 'new-model  New Model\\n'\n", 0700)
	refreshed := service.GetModelCatalog(true)
	wantRefreshed := []ModelOption{want[0], {ID: "new-model", Label: "New Model", Efforts: []string{}}}
	if got := agyDriver(refreshed).Models; !reflect.DeepEqual(got, wantRefreshed) {
		t.Fatalf("unexpected refreshed models: %+v", got)
	}
	if refreshed.Defaults != (CatalogDefaults{CoordinatorDriver: "agy", WorkerDriver: "agy"}) {
		t.Fatalf("expected native defaults when preferred models are absent: %+v", refreshed.Defaults)
	}
	if err := os.Chmod(bin, 0600); err != nil {
		t.Fatal(err)
	}
	if got := service.GetModelCatalog(false); agyDriver(got).Available || got.Defaults != (CatalogDefaults{}) {
		t.Fatalf("cached discovery hid executable removal: %+v", got)
	}
}

func TestResolvePiExecutable(t *testing.T) {
	home := isolatedEnv(t)
	local := filepath.Join(home, ".local", "bin", "pi")
	pathBin := filepath.Join(os.Getenv("PATH"), "pi")
	override := filepath.Join(home, "custom", "launcher")
	putFile(t, local, "", 0600)
	putFile(t, pathBin, "", 0700)
	putFile(t, override, "", 0600)

	if got := Load(); got.PiBin != pathBin || !got.IsDriverAvailable("pi") {
		t.Fatalf("non-executable local pi hid the PATH binary: %q", got.PiBin)
	}
	if err := os.Chmod(local, 0700); err != nil {
		t.Fatal(err)
	}
	if got := Load().PiBin; got != local {
		t.Fatalf("home-local Pi resolution = %q, want %q", got, local)
	}
	t.Setenv("PI_BIN", "~/custom/launcher")
	if got := Load(); got.PiBin != override || got.IsDriverAvailable("pi") {
		t.Fatalf("invalid explicit Pi override was bypassed: %q", got.PiBin)
	}
	if err := os.Chmod(override, 0700); err != nil {
		t.Fatal(err)
	}
	if got := Load(); got.PiBin != override || !got.IsDriverAvailable("pi") {
		t.Fatalf("explicit Pi override = %q", got.PiBin)
	}
}

func TestEstimatePiContextWindow(t *testing.T) {
	for name, want := range map[string]int{
		"k3":                                    1_000_000,
		"kimi-coding/k3.1-pro":                  1_000_000,
		"kimi-coding/k3.1-pro-highspeed":        1_000_000,
		"kimi-coding/k3-256k":                   262_144,
		"KIMI-CODING/KIMI-FOR-CODING":           1_000_000,
		"kimi-coding/kimi-for-coding-highspeed": 262_144,
		"moonshotai/kimi-k2.6":                  262_144,
		"openrouter/moonshotai/kimi-k3":         1_000_000,
		"other/unknown":                         200_000,
		"other/k30":                             200_000,
	} {
		if got := EstimateContextWindow("pi", name); got != want {
			t.Errorf("Pi model %q: estimated %d, want %d", name, got, want)
		}
	}
}

func TestPiModelDiscoveryAndFallback(t *testing.T) {
	isolatedEnv(t)
	dir := os.Getenv("PATH")
	bin := filepath.Join(dir, "pi")
	putFile(t, bin, "#!/bin/sh\nexit 1\n", 0700)
	cfg := Load()
	piModels := func(refresh bool) []ModelOption {
		t.Helper()
		for _, driver := range cfg.GetModelCatalog(refresh).Drivers {
			if driver.ID == "pi" {
				return driver.Models
			}
		}
		t.Fatal("Pi is absent from the catalog")
		return nil
	}
	fallback := piModels(false)
	if len(fallback) < 3 || fallback[0].ID != "" ||
		!slices.ContainsFunc(fallback, func(m ModelOption) bool { return strings.HasPrefix(m.ID, "openrouter/") }) {
		t.Fatalf("Pi fallback models = %+v", fallback)
	}

	putFile(t, bin, `#!/bin/sh
[ "$#" = 1 ] && [ "$1" = --list-models ] || exit 2
echo queried >> "${0%/*}/pi-calls"
/bin/cat <<'MODELS'
warning: registry refresh failed for an unrelated provider
provider    model                         context  max-out  thinking  images
openrouter  anthropic/claude-sonnet-4.6    1M       128K     yes       yes
openrouter  anthropic/claude-sonnet-4.6    1M       128K     yes       yes
openrouter  vendor/model:free             128K     16K      no        no
local       local-model                   32K      8192     no        no
MODELS
`, 0700)
	want := []ModelOption{
		{ID: "", Label: "CLI default", Efforts: SupportedEfforts("pi")},
		{ID: "openrouter/anthropic/claude-sonnet-4.6", Label: "openrouter/anthropic/claude-sonnet-4.6", Efforts: SupportedEfforts("pi"), ContextWindow: 1_000_000},
		{ID: "openrouter/vendor/model:free", Label: "openrouter/vendor/model:free", Efforts: []string{}, ContextWindow: 128_000},
		{ID: "local/local-model", Label: "local/local-model", Efforts: []string{}, ContextWindow: 32_000},
	}
	models := piModels(true)
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("Pi discovery = %+v, want %+v", models, want)
	}
	if err := cfg.ValidateWorkerModel("pi", "local/local-model"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.ValidateWorkerModel("pi", "local/typo"); err == nil || !strings.Contains(err.Error(), "local/local-model") {
		t.Fatalf("expected the discovered Pi listing, got %v", err)
	}
	models[1].ID = "mutated"
	models[1].Efforts[0] = "mutated"
	if got := cfg.EstimateContextWindow("pi", "openrouter/vendor/model:free"); got != 128_000 {
		t.Fatalf("Pi discovered context window = %d", got)
	}
	if got := piModels(false); !reflect.DeepEqual(got, want) {
		t.Fatalf("Pi cached discovery = %+v", got)
	}
	if calls, err := os.ReadFile(filepath.Join(dir, "pi-calls")); err != nil || string(calls) != "queried\n" {
		t.Fatalf("expected one Pi discovery, got %q (%v)", calls, err)
	}
	putFile(t, bin, "#!/bin/sh\nprintf 'No models available.\\n'\n", 0700)
	if got := piModels(true); !reflect.DeepEqual(got, want) {
		t.Fatalf("Pi lost its cache after an empty refresh: %+v", got)
	}
	// Verify per-model thinking validation for discovered Pi models.
	if !cfg.IsValidModelEffort("pi", "openrouter/anthropic/claude-sonnet-4.6", "minimal") ||
		!cfg.IsValidModelEffort("pi", "openrouter/anthropic/claude-sonnet-4.6", "high") {
		t.Fatalf("Pi thinking=yes model should accept minimal and high efforts")
	}
	if cfg.IsValidModelEffort("pi", "openrouter/vendor/model:free", "high") ||
		cfg.IsValidModelEffort("pi", "local/local-model", "low") {
		t.Fatalf("Pi thinking=no models must reject non-empty efforts")
	}
	if !cfg.IsValidModelEffort("pi", "openrouter/vendor/model:free", "") {
		t.Fatalf("Pi thinking=no model must still accept empty default effort")
	}
	if !cfg.IsValidModelEffort("pi", "openrouter/custom/unlisted", "high") {
		t.Fatalf("unlisted custom Pi model should fall back to driver efforts")
	}
}

func TestWorktreeRootOverridePreservesExistingPermissions(t *testing.T) {
	isolatedEnv(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0750); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERRACE_WORKTREES_DIR", root)
	cfg := Load()
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorktreesDir != root || info.Mode().Perm() != 0750 {
		t.Fatalf("worktree directory %q mode %o, want %q mode 750", cfg.WorktreesDir, info.Mode().Perm(), root)
	}
}

func TestLoadStaticDirAndUnixSocket(t *testing.T) {
	home := isolatedEnv(t)
	if got := Load(); got.StaticDir != "" || got.UnixSocket != "" {
		t.Fatalf("unexpected default static/socket settings: %+v", got)
	}

	t.Setenv("TERRACE_STATIC_DIR", "~/static")
	t.Setenv("TERRACE_UNIX_SOCKET", "~/terrace.sock")
	got := Load()
	if got.StaticDir != filepath.Join(home, "static") || got.UnixSocket != filepath.Join(home, "terrace.sock") {
		t.Fatalf("unexpected tilde static/socket settings: %+v", got)
	}

	t.Setenv("TERRACE_STATIC_DIR", "rel-static")
	t.Setenv("TERRACE_UNIX_SOCKET", "rel-web.sock")
	got = Load()
	wantStatic, err := filepath.Abs("rel-static")
	if err != nil {
		t.Fatal(err)
	}
	wantSock, err := filepath.Abs("rel-web.sock")
	if err != nil {
		t.Fatal(err)
	}
	if got.StaticDir != wantStatic || got.UnixSocket != wantSock {
		t.Fatalf("primary static/socket = (%q, %q), want (%q, %q)", got.StaticDir, got.UnixSocket, wantStatic, wantSock)
	}
}

func TestSupportedEffortsAllDrivers(t *testing.T) {
	wantByDriver := map[string][]string{
		"agy":    {"low", "medium", "high", "xhigh", "max", "ultra"},
		"codex":  {"low", "medium", "high", "xhigh", "max", "ultra"},
		"claude": {"low", "medium", "high", "xhigh", "max"},
		"pi":     {"minimal", "low", "medium", "high", "xhigh", "max"},
	}
	all := AllSupportedEfforts()
	for driver, want := range wantByDriver {
		if got := SupportedEfforts(driver); !slices.Equal(got, want) {
			t.Errorf("SupportedEfforts(%q) = %v, want %v", driver, got, want)
		}
		if got := all[driver]; !slices.Equal(got, want) {
			t.Errorf("AllSupportedEfforts()[%q] = %v, want %v", driver, got, want)
		}
		for _, level := range append([]string{""}, want...) {
			if !IsValidEffort(driver, level) {
				t.Errorf("IsValidEffort(%q, %q) = false, want true", driver, level)
			}
		}
		if IsValidEffort(driver, "bogus") {
			t.Errorf("IsValidEffort(%q) accepted bogus effort", driver)
		}
		if driver != "codex" && driver != "agy" && IsValidEffort(driver, "ultra") {
			t.Errorf("IsValidEffort(%q) should reject ultra", driver)
		}
		if driver != "pi" && IsValidEffort(driver, "minimal") {
			t.Errorf("IsValidEffort(%q) should reject minimal", driver)
		}
	}
	if got := SupportedEfforts("unknown"); len(got) != 0 {
		t.Errorf("SupportedEfforts(unknown) = %v, want empty", got)
	}
	if IsValidEffort("unknown", "high") || !IsValidEffort("unknown", "") {
		t.Errorf("IsValidEffort(unknown) behaved unexpectedly")
	}

	isolatedEnv(t)
	catalog := Load().GetModelCatalog(false)
	for _, driver := range catalog.Drivers {
		if !slices.Equal(driver.Efforts, wantByDriver[driver.ID]) {
			t.Errorf("catalog driver %q efforts = %v, want %v", driver.ID, driver.Efforts, wantByDriver[driver.ID])
		}
	}
}

func TestAgyModelGroupingAndVariantResolution(t *testing.T) {
	isolatedEnv(t)
	sample := strings.Join([]string{
		"Fetching available models...",
		"gemini-2.5-pro-high            Gemini 2.5 Pro (High)",
		"gemini-2.5-pro-xhigh           Gemini 2.5 Pro (XHigh)",
		"gemini-2.5-pro-medium          Gemini 2.5 Pro (Medium)",
		"gemini-2.5-pro-low             Gemini 2.5 Pro (Low)",
		"gemini-2.5-flash-medium        Gemini 2.5 Flash (Medium)",
		"gemini-2.5-flash-high          Gemini 2.5 Flash (High)",
		"gemini-2.5-flash-low           Gemini 2.5 Flash (Low)",
		"gemini-2.5-router              Router (Auto)",
		"claude-opus-4-6-low            Claude Opus 4.6 (Low)",
		"claude-opus-4-6-medium         Claude Opus 4.6 (Medium)",
		"claude-opus-4-6-high           Claude Opus 4.6 (High)",
		"gpt-oss-120b-medium            GPT-OSS 120B (Medium)",
	}, "\n")

	grouped := parseAgyModels(sample)
	groups := BridgeEffortModels(grouped)
	if len(groups) == 0 || groups[grouped[0].ID]["medium"] != grouped[0].EffortModels["medium"] {
		t.Fatal(groups)
	}
	delete(groups[grouped[0].ID], "medium") // Capability snapshots must not mutate the catalog.
	want := []ModelOption{
		{
			ID:            "gemini-2.5-pro-high",
			Label:         "Gemini 2.5 Pro",
			Efforts:       []string{"low", "medium", "high", "xhigh"},
			DefaultEffort: "high",
			EffortModels: map[string]string{
				"low":    "gemini-2.5-pro-low",
				"medium": "gemini-2.5-pro-medium",
				"high":   "gemini-2.5-pro-high",
				"xhigh":  "gemini-2.5-pro-xhigh",
			},
		},
		{
			ID:            "gemini-2.5-flash-high",
			Label:         "Gemini 2.5 Flash",
			Efforts:       []string{"low", "medium", "high"},
			DefaultEffort: "high",
			EffortModels: map[string]string{
				"low":    "gemini-2.5-flash-low",
				"medium": "gemini-2.5-flash-medium",
				"high":   "gemini-2.5-flash-high",
			},
		},
		{ID: "gemini-2.5-router", Label: "Router (Auto)", Efforts: []string{}},
		{
			ID:            "claude-opus-4-6-high",
			Label:         "Claude Opus 4.6",
			Efforts:       []string{"low", "medium", "high"},
			DefaultEffort: "high",
			EffortModels: map[string]string{
				"low":    "claude-opus-4-6-low",
				"medium": "claude-opus-4-6-medium",
				"high":   "claude-opus-4-6-high",
			},
		},
		{ID: "gpt-oss-120b-medium", Label: "GPT-OSS 120B (Medium)", Efforts: []string{}},
	}
	if !reflect.DeepEqual(grouped, want) {
		t.Fatalf("parseAgyModels grouped =\n%+v\nwant:\n%+v", grouped, want)
	}

	// JSON marshaling must unambiguously distinguish empty [] vs nil (omitted).
	emptyRaw, err := json.Marshal(ModelOption{ID: "gemini-2.5-router", Label: "Router (Auto)", Efforts: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(emptyRaw), `"efforts":[]`) {
		t.Fatalf("empty efforts slice must serialize as []: %s", emptyRaw)
	}
	nilRaw, err := json.Marshal(ModelOption{ID: "custom", Label: "Custom"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(nilRaw), `"efforts"`) {
		t.Fatalf("nil efforts slice must be omitted in JSON: %s", nilRaw)
	}

	// Dynamic discovery populates per-model validation and variant resolution.
	bin := filepath.Join(os.Getenv("PATH"), "agy")
	putFile(t, bin, "#!/bin/sh\nprintf '%s\\n' '"+sample+"'\n", 0700)
	cfg := Load()
	_ = cfg.GetModelCatalog(true)

	if !cfg.IsValidModelEffort("agy", "gemini-2.5-pro-xhigh", "xhigh") || cfg.IsValidModelEffort("agy", "gemini-2.5-pro-xhigh", "max") {
		t.Fatalf("gemini-2.5-pro should support low..xhigh and reject max")
	}
	if !cfg.IsValidModelEffort("agy", "gemini-2.5-flash-high", "high") || cfg.IsValidModelEffort("agy", "gemini-2.5-flash-high", "xhigh") {
		t.Fatalf("gemini-2.5-flash should support low..high and reject xhigh")
	}
	if cfg.IsValidModelEffort("agy", "gemini-2.5-router", "high") || !cfg.IsValidModelEffort("agy", "gemini-2.5-router", "") {
		t.Fatalf("Router (Auto) must reject non-empty efforts and accept empty default")
	}
	if !cfg.IsValidModelEffort("agy", "", "max") || !cfg.IsValidModelEffort("agy", "custom-unsuffixed-agy", "max") {
		t.Fatalf("CLI default and custom agy models must accept driver effort tiers")
	}
	if m, e := cfg.ResolveAgyModelVariant("gemini-2.5-pro-high", "xhigh"); m != "gemini-2.5-pro-xhigh" || e != "" {
		t.Fatalf("ResolveAgyModelVariant(pro-high, xhigh) = (%q, %q)", m, e)
	}
	if m, e := cfg.ResolveAgyModelVariant("gemini-2.5-pro-xhigh", ""); m != "gemini-2.5-pro-xhigh" || e != "" {
		t.Fatalf("ResolveAgyModelVariant(pro-xhigh, empty) = (%q, %q)", m, e)
	}
	if m, e := cfg.ResolveAgyModelVariant("", "medium"); m != "" || e != "medium" {
		t.Fatalf("ResolveAgyModelVariant(CLI default, medium) = (%q, %q)", m, e)
	}
}

func TestCodexModelsCacheDiscoveryAndEfforts(t *testing.T) {
	isolatedEnv(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)

	// Missing cache falls back cleanly to static codexFallbackModels.
	cfg := Load()
	fallbackCatalog := cfg.GetModelCatalog(false)
	var codexDriver DriverOption
	for _, d := range fallbackCatalog.Drivers {
		if d.ID == "codex" {
			codexDriver = d
		}
	}
	if len(codexDriver.Models) < 5 || codexDriver.Models[1].ID != "gpt-5.4" {
		t.Fatalf("unexpected codex fallback models: %+v", codexDriver.Models)
	}
	if !slices.Contains(codexDriver.Models[1].Efforts, "max") || slices.Contains(codexDriver.Models[1].Efforts, "ultra") {
		t.Fatalf("codex fallback gpt-5.4 efforts unexpected: %+v", codexDriver.Models[1])
	}

	// Write a realistic models_cache.json respecting visibility and per-model levels.
	cacheJSON := `{
		"models": [
			{
				"slug": "gpt-5.4-pro",
				"display_name": "GPT-5.4 Pro",
				"visibility": "list",
				"default_reasoning_level": "low",
				"supported_reasoning_levels": [
					{"effort": "low"}, {"effort": "medium"}, {"effort": "high"},
					{"effort": "xhigh"}, {"effort": "max"}, {"effort": "ultra"}
				]
			},
			{
				"slug": "gpt-hidden",
				"display_name": "Hidden Model",
				"visibility": "hide",
				"default_reasoning_level": "medium",
				"supported_reasoning_levels": [{"effort": "medium"}]
			},
			{
				"slug": "gpt-5.4",
				"display_name": "GPT-5.4",
				"visibility": "list",
				"default_reasoning_level": "medium",
				"supported_reasoning_levels": [
					{"effort": "low"}, {"effort": "medium"}, {"effort": "high"},
					{"effort": "xhigh"}, {"effort": "max"}
				]
			},
			{
				"slug": "gpt-instant",
				"display_name": "GPT-Instant",
				"visibility": "list",
				"supported_reasoning_levels": []
			},
			{
				"slug": "gpt-unspecified",
				"display_name": "GPT-Unspecified",
				"visibility": "list"
			}
		]
	}`
	putFile(t, filepath.Join(codexHome, "models_cache.json"), cacheJSON, 0600)

	fresh := cfg.GetModelCatalog(true)
	for _, d := range fresh.Drivers {
		if d.ID == "codex" {
			codexDriver = d
		}
	}
	want := []ModelOption{
		{ID: "", Label: "CLI default", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}},
		{ID: "gpt-5.4-pro", Label: "GPT-5.4 Pro", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}, DefaultEffort: "low"},
		{ID: "gpt-5.4", Label: "GPT-5.4", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "medium"},
		{ID: "gpt-instant", Label: "GPT-Instant", Efforts: []string{}},
		{ID: "gpt-unspecified", Label: "GPT-Unspecified", Efforts: nil},
	}
	if !reflect.DeepEqual(codexDriver.Models, want) {
		t.Fatalf("codex cache models =\n%+v\nwant:\n%+v", codexDriver.Models, want)
	}
	if !cfg.IsValidModelEffort("codex", "gpt-5.4-pro", "ultra") {
		t.Fatalf("gpt-5.4-pro should accept ultra")
	}
	if cfg.IsValidModelEffort("codex", "gpt-5.4", "ultra") || !cfg.IsValidModelEffort("codex", "gpt-5.4", "max") {
		t.Fatalf("gpt-5.4 must reject ultra and accept max")
	}
	if cfg.IsValidModelEffort("codex", "gpt-hidden", "ultra") || !cfg.IsValidModelEffort("codex", "gpt-hidden", "medium") {
		t.Fatalf("hidden cached codex model must retain its exact capability limits")
	}
	if cfg.IsValidModelEffort("codex", "gpt-instant", "low") || !cfg.IsValidModelEffort("codex", "gpt-instant", "") {
		t.Fatalf("gpt-instant must reject non-empty efforts and accept default")
	}
	if !cfg.IsValidModelEffort("codex", "gpt-unspecified", "ultra") {
		t.Fatalf("codex model omitting supported_reasoning_levels must fall back to driver efforts")
	}
	if !cfg.IsValidModelEffort("codex", "custom-unlisted-codex", "ultra") {
		t.Fatalf("unlisted custom codex model should fall back to driver superset")
	}
}

func TestClaudePerModelEfforts(t *testing.T) {
	isolatedEnv(t)
	cfg := Load()
	cfg.ClaudeBin = installClaudeCatalogFixture(t)
	if !cfg.IsValidModelEffort("claude", "", "high") ||
		!cfg.IsValidModelEffort("claude", "", "xhigh") ||
		!cfg.IsValidModelEffort("claude", "", "max") ||
		cfg.IsValidModelEffort("claude", "", "ultra") {
		t.Fatalf("claude CLI default (empty model) must accept full claude effort tiers and reject ultra")
	}
	if got := EstimateContextWindow("claude", ""); got != 200_000 {
		t.Fatalf("EstimateContextWindow(claude, \"\") = %d, want 200000", got)
	}
	for _, alias := range []string{"opus", "sonnet"} {
		if !cfg.IsValidModelEffort("claude", alias, "max") || cfg.IsValidModelEffort("claude", alias, "xhigh") {
			t.Fatalf("first-party claude 4.6 %q should accept max and reject xhigh", alias)
		}
	}
	if cfg.IsValidModelEffort("claude", "haiku", "low") {
		t.Fatalf("first-party claude haiku 4.5 should reject non-empty efforts")
	}
	if cfg.IsValidModelEffort("claude", "claude-haiku-4-5", "low") || cfg.IsValidModelEffort("claude", "claude-sonnet-4-5", "high") {
		t.Fatalf("legacy claude 4.5 models must reject non-empty efforts")
	}
	if !cfg.IsValidModelEffort("claude", "claude-sonnet-4-6", "max") || cfg.IsValidModelEffort("claude", "claude-sonnet-4-6", "xhigh") {
		t.Fatalf("claude-sonnet-4-6 should accept max and reject xhigh")
	}

	// Explicit Claude alias env override takes precedence.
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "claude-sonnet-4-5")
	if cfg.IsValidModelEffort("claude", "sonnet", "high") {
		t.Fatalf("ANTHROPIC_DEFAULT_SONNET_MODEL=claude-sonnet-4-5 should disable efforts for sonnet")
	}
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "")

	// Third-party Bedrock maps haiku -> claude-haiku-4-5 and sonnet -> claude-sonnet-4-5 (no effort support).
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	if cfg.IsValidModelEffort("claude", "haiku", "low") || cfg.IsValidModelEffort("claude", "sonnet", "high") {
		t.Fatalf("bedrock claude haiku/sonnet must reject non-empty efforts")
	}
	if !cfg.IsValidModelEffort("claude", "opus", "max") {
		t.Fatalf("bedrock claude opus should still accept max")
	}
	catalog := cfg.GetModelCatalog(true)
	for _, d := range catalog.Drivers {
		if d.ID != "claude" {
			continue
		}
		for _, m := range d.Models {
			if (m.ID == "haiku" || m.ID == "sonnet") && len(m.Efforts) != 0 {
				t.Fatalf("bedrock %q expected empty efforts, got %v", m.ID, m.Efforts)
			}
		}
	}
}

func claudeModelsFromCatalog(t *testing.T, cfg *Config) []ModelOption {
	t.Helper()
	for _, d := range cfg.GetModelCatalog(true).Drivers {
		if d.ID == "claude" {
			return d.Models
		}
	}
	t.Fatal("claude driver missing from catalog")
	return nil
}

const claudeCatalogFixture = `catalog={models:[],aliases:{
	opus:{default:"claude-opus-4-6",per_provider:{bedrock:"claude-opus-4-6",vertex:"claude-opus-4-6",foundry:"claude-opus-4-6",mantle:"claude-opus-4-6",anthropic_aws:"claude-opus-4-6",gateway:"claude-opus-4-6"}},
	sonnet:{default:"claude-sonnet-4-6",per_provider:{bedrock:"claude-sonnet-4-5",vertex:"claude-sonnet-4-6",foundry:"claude-sonnet-4-6",mantle:"claude-sonnet-4-6",anthropic_aws:"claude-sonnet-4-6",gateway:"claude-sonnet-4-6"}},
	haiku:{default:"claude-haiku-4-5",per_provider:{bedrock:"claude-haiku-4-5",vertex:"claude-haiku-4-5",foundry:"claude-haiku-4-5",mantle:"claude-haiku-4-5",anthropic_aws:"claude-haiku-4-5",anthropic_google_cloud:"claude-haiku-4-5",gateway:"claude-haiku-4-5"}}},defaults:{}}`

func installClaudeCatalogFixture(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(claudeCatalogFixture), 0700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestClaudeCatalogChunkOverlap(t *testing.T) {
	// Split both the marker and its object across the boundary. Put another
	// alias table later in the file to ensure a non-model match is ignored.
	prefix := strings.Index(claudeCatalogFixture, claudeAliasMarker)
	data := strings.Repeat("\x00", claudeScanChunkSize-prefix-3) + claudeCatalogFixture +
		strings.Repeat("\x00", claudeScanChunkSize) + `aliases:{opus:"unrelated"}`
	defaults, err := scanClaudeAliases(strings.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if got := defaults.model("sonnet", "bedrock"); got != "claude-sonnet-4-5" {
		t.Fatalf("chunk boundary Bedrock Sonnet = %q, want claude-sonnet-4-5", got)
	}
}

func TestClaudeCatalogPartialProviderMapping(t *testing.T) {
	isolatedEnv(t)
	cfg := Load()
	cfg.ClaudeBin = filepath.Join(t.TempDir(), "claude")
	const fixture = `{aliases:{opus:{default:"claude-opus-6-0",per_provider:{bedrock:42,vertex:null,gateway:""}},haiku:{default:"claude-haiku-4-5"}}}`
	if err := os.WriteFile(cfg.ClaudeBin, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) {
		t.Helper()
		got := claudeModelsFromCatalog(t, cfg)
		for i, label := range want {
			if got[i+1].Label != label {
				t.Errorf("alias %q = %q, want %q", got[i+1].ID, got[i+1].Label, label)
			}
		}
	}
	check("Claude Opus 6", "Claude Sonnet", "Claude Haiku 4.5")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	check("Claude Opus 6", "Claude Sonnet", "Claude Haiku 4.5")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "1")
	check("Claude Opus 6", "Claude Sonnet", "Claude Haiku 4.5")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "")
	t.Setenv("CLAUDE_CODE_USE_GATEWAY", "1")
	check("Claude Opus 6", "Claude Sonnet", "Claude Haiku 4.5")
}

func TestClaudeCatalogBinaryFingerprint(t *testing.T) {
	isolatedEnv(t)
	dir := t.TempDir()
	stamp := time.Unix(1_700_000_000, 0)
	write := func(path, contents string, mtime time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Load()
	cfg.ClaudeBin = filepath.Join(dir, "claude")
	initial := filepath.Join(dir, "initial")
	upgrade := filepath.Join(dir, "upgrade")
	pointAt := func(target string) {
		t.Helper()
		if err := os.Symlink(target, upgrade+".link"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(upgrade+".link", cfg.ClaudeBin); err != nil {
			t.Fatal(err)
		}
	}
	check := func(refresh bool, want string) {
		t.Helper()
		for _, driver := range cfg.GetModelCatalog(refresh).Drivers {
			if driver.ID != "claude" {
				continue
			}
			if got := driver.Models[1]; got.ID != "opus" || got.Label != want {
				t.Fatalf("opus = %+v, want %q", got, want)
			}
			return
		}
		t.Fatal("claude driver missing from catalog")
	}
	withOpus := func(id string) string {
		return strings.ReplaceAll(claudeCatalogFixture, "claude-opus-4-6", id)
	}

	write(initial, claudeCatalogFixture, stamp)
	pointAt(initial)
	check(false, "Claude Opus 4.6")

	write(initial, withOpus("claude-opus-6-0"), stamp)
	check(true, "Claude Opus 4.6") // Same fingerprint, even on explicit catalog refresh.

	stamp = stamp.Add(time.Second)
	write(initial, withOpus("claude-opus-6-0"), stamp)
	check(false, "Claude Opus 6")
	if !cfg.IsValidModelEffort("claude", "opus", "xhigh") ||
		!cfg.IsValidModelEffort("claude", "claude-opus-6-0", "max") {
		t.Fatal("unknown model version should inherit Claude driver efforts")
	}

	write(initial, withOpus("claude-opus-7-0")+" ", stamp)
	check(false, "Claude Opus 7") // Only size changed.

	write(upgrade, withOpus("claude-opus-8-0")+" ", stamp)
	pointAt(upgrade)
	check(false, "Claude Opus 8") // Only resolved path changed.

	if err := os.Remove(upgrade); err != nil {
		t.Fatal(err)
	}
	check(false, "Claude Opus")
}

func TestClaudeCatalogUnparseableBinary(t *testing.T) {
	isolatedEnv(t)
	cfg := Load()
	cfg.ClaudeBin = filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(cfg.ClaudeBin, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	models := claudeModelsFromCatalog(t, cfg)
	for i, id := range []string{"opus", "sonnet", "haiku"} {
		got := models[i+1]
		want := ModelOption{ID: id, Label: "Claude " + claudeFamilyTitle(id), Efforts: SupportedEfforts("claude")}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("unparseable binary: model = %+v, want %+v", got, want)
		}
	}
	t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "opus[1m]")
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "haiku")
	t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "claude-haiku-4-5-20251001[1m]")
	models = claudeModelsFromCatalog(t, cfg)
	if models[1].Label != "Claude Opus" || models[2].Label != "Claude Haiku 4.5" || models[3].Label != "Claude Haiku 4.5" {
		t.Fatalf("overrides with unparseable binary: %+v", models)
	}
	// Package helpers must also respect the configured executable and current env.
	resetLocalClaudeAliases(t)
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "")
	t.Setenv("CLAUDE_BIN", cfg.ClaudeBin)
	if !IsValidModelEffort("claude", "sonnet[1m]", "high") {
		t.Fatal("package helper should inherit driver efforts when the binary is unparseable")
	}
	t.Setenv("CLAUDE_BIN", installClaudeCatalogFixture(t))
	if IsValidModelEffort("claude", "sonnet[1m]", "high") {
		t.Fatal("package helper should resolve Bedrock Sonnet 4.5 from the fixture")
	}
	// A later binary the scanner cannot read keeps what the earlier one showed.
	t.Setenv("CLAUDE_BIN", cfg.ClaudeBin)
	if IsValidModelEffort("claude", "sonnet[1m]", "high") {
		t.Fatal("package helper dropped the known Bedrock Sonnet 4.5 mapping")
	}
}

func resetLocalClaudeAliases(t *testing.T) {
	t.Helper()
	reset := func() {
		localClaudeAliases.mu.Lock()
		defer localClaudeAliases.mu.Unlock()
		localClaudeAliases.fingerprint = binaryFingerprint{}
		localClaudeAliases.defaults = claudeAliasDefaults{}
		localClaudeAliases.known = claudeAliasDefaults{}
	}
	reset()
	t.Cleanup(reset)
}

func TestClaudeCatalogInstalledBinary(t *testing.T) {
	home, _ := os.UserHomeDir()
	bin, err := exec.LookPath(resolveCLI(home, "CLAUDE_BIN", "claude"))
	if err != nil {
		t.Skip("Claude Code executable is unavailable")
	}
	isolatedEnv(t)
	cfg := &Config{ClaudeBin: bin}
	start := time.Now()
	models := claudeModelsFromCatalog(t, cfg)
	t.Logf("installed binary catalog lookup including cold probe: %s", time.Since(start))
	start = time.Now()
	cached := claudeModelsFromCatalog(t, cfg)
	t.Logf("installed binary catalog lookup with cache hit: %s", time.Since(start))
	if !reflect.DeepEqual(models, cached) {
		t.Fatalf("cached catalog %+v differs from initial catalog %+v", cached, models)
	}
	if len(models) < 4 {
		t.Fatalf("installed binary models = %+v, want at least 4 entries", models)
	}
	for i, want := range []struct {
		id     string
		prefix string
	}{
		{"opus", "Claude Opus"},
		{"sonnet", "Claude Sonnet"},
		{"haiku", "Claude Haiku"},
	} {
		got := models[i+1]
		if got.ID != want.id || !strings.HasPrefix(got.Label, want.prefix) {
			t.Errorf("installed binary model[%d] = %+v, want ID %q with prefix %q", i+1, got, want.id, want.prefix)
		}
	}
	for i := 4; i < len(models); i++ {
		got := models[i]
		if !isClaudeAliasKey(got.ID) || !strings.HasPrefix(got.Label, "Claude ") || got.Efforts == nil {
			t.Errorf("installed binary extra model[%d] = %+v, want valid alias, Claude label, and non-nil efforts", i, got)
		}
	}
}

func TestClaudeDynamicFamilies(t *testing.T) {
	allEfforts := []string{"low", "medium", "high", "xhigh", "max"}
	maxNoXHigh := []string{"low", "medium", "high", "max"}

	const extraFamilyFixture = `catalog={models:[],aliases:{
	opus:{default:"claude-opus-4-6",per_provider:{bedrock:"claude-opus-4-6",vertex:"claude-opus-4-6",foundry:"claude-opus-4-6",mantle:"claude-opus-4-6",anthropic_aws:"claude-opus-4-6",gateway:"claude-opus-4-6"}},
	sonnet:{default:"claude-sonnet-4-6",per_provider:{bedrock:"claude-sonnet-4-5",vertex:"claude-sonnet-4-6",foundry:"claude-sonnet-4-6",mantle:"claude-sonnet-4-6",anthropic_aws:"claude-sonnet-4-6",gateway:"claude-sonnet-4-6"}},
	haiku:{default:"claude-haiku-4-5",per_provider:{bedrock:"claude-haiku-4-5",vertex:"claude-haiku-4-5",foundry:"claude-haiku-4-5",mantle:"claude-haiku-4-5",anthropic_aws:"claude-haiku-4-5",anthropic_google_cloud:"claude-haiku-4-5",gateway:"claude-haiku-4-5"}},
	zephyr:{default:"claude-zephyr-5-2",per_provider:{gateway:"claude-zephyr-5"}}},defaults:{},best:"opus",latest_per_family:{zephyr:"claude-zephyr-5-2",opus:"claude-opus-4-6",sonnet:"claude-sonnet-4-6",haiku:"claude-haiku-4-5"},alias_migration:{}}`

	installFixture := func(t *testing.T, body string) string {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(bin, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		return bin
	}

	t.Run("discovers extra family with provider mapping env overrides and efforts", func(t *testing.T) {
		isolatedEnv(t)
		t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "")
		cfg := Load()
		cfg.ClaudeBin = installFixture(t, extraFamilyFixture)

		want := []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
			{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
			{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
			{ID: "zephyr", Label: "Claude Zephyr 5.2", Efforts: allEfforts},
		}
		if got := claudeModelsFromCatalog(t, cfg); !reflect.DeepEqual(got, want) {
			t.Fatalf("first-party dynamic claude models =\n%+v\nwant:\n%+v", got, want)
		}
		if !cfg.IsValidModelEffort("claude", "zephyr", "xhigh") ||
			!cfg.IsValidModelEffort("claude", "zephyr", "max") ||
			!cfg.IsValidModelEffort("claude", "zephyr[1m]", "xhigh") ||
			!cfg.IsValidModelEffort("claude", "claude-zephyr-5-2", "xhigh") ||
			cfg.IsValidModelEffort("claude", "zephyr", "ultra") {
			t.Fatalf("unexpected effort validation for dynamic family")
		}

		// Provider mapping applies to extra family when present.
		t.Setenv("CLAUDE_CODE_USE_GATEWAY", "1")
		got := claudeModelsFromCatalog(t, cfg)
		if got[4].ID != "zephyr" || got[4].Label != "Claude Zephyr 5" || !slices.Equal(got[4].Efforts, allEfforts) {
			t.Fatalf("gateway zephyr = %+v, want Claude Zephyr 5 with full efforts", got[4])
		}
		t.Setenv("CLAUDE_CODE_USE_GATEWAY", "")

		// Provider without a per_provider entry falls back to the embedded default,
		// while standard families preserve provider-specific behavior.
		t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
		got = claudeModelsFromCatalog(t, cfg)
		if got[2].Label != "Claude Sonnet 4.5" || len(got[2].Efforts) != 0 {
			t.Fatalf("bedrock sonnet = %+v, want Claude Sonnet 4.5 with empty efforts", got[2])
		}
		if got[4].Label != "Claude Zephyr 5.2" || !slices.Equal(got[4].Efforts, allEfforts) {
			t.Fatalf("bedrock fallback zephyr = %+v, want Claude Zephyr 5.2 with full efforts", got[4])
		}
		t.Setenv("CLAUDE_CODE_USE_BEDROCK", "")

		// Dynamic ANTHROPIC_DEFAULT_<FAMILY>_MODEL env override works for versioned,
		// dated/Bedrock, dotted, legacy-format, low-major, custom, and legacy-target IDs.
		overrideCases := []struct {
			override    string
			wantLabel   string
			wantEfforts []string
		}{
			{"claude-zephyr-6-0", "Claude Zephyr 6", allEfforts},
			{"us.anthropic.claude-zephyr-5-3-20261001-v1:0", "Claude Zephyr 5.3", allEfforts},
			{"claude-zephyr-5.4[1m]", "Claude Zephyr 5.4", allEfforts},
			{"claude-zephyr-1-0", "Claude Zephyr 1", allEfforts},
			{"claude-3-5-zephyr-20260101", "Claude Zephyr 3.5", allEfforts},
			{"custom-proxy-zephyr", "Claude Zephyr", allEfforts},
			{"claude-haiku-4-5", "Claude Haiku 4.5", []string{}},
		}
		for _, tc := range overrideCases {
			t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", tc.override)
			got = claudeModelsFromCatalog(t, cfg)
			if got[4].Label != tc.wantLabel || !slices.Equal(got[4].Efforts, tc.wantEfforts) {
				t.Errorf("override %q -> %+v, want label %q efforts %v", tc.override, got[4], tc.wantLabel, tc.wantEfforts)
			}
		}
		if cfg.IsValidModelEffort("claude", "zephyr", "low") {
			t.Fatalf("zephyr overridden to claude-haiku-4-5 must reject non-empty efforts")
		}
		// Package-level helper resolves dynamic alias via CLAUDE_BIN too.
		t.Setenv("CLAUDE_BIN", cfg.ClaudeBin)
		if IsValidModelEffort("claude", "zephyr[1m]", "low") {
			t.Fatalf("package helper should resolve zephyr[1m] override to claude-haiku-4-5")
		}

		// Self-referential, chained, and cyclic overrides with dynamic aliases.
		t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "zephyr[1m]")
		got = claudeModelsFromCatalog(t, cfg)
		if got[4].Label != "Claude Zephyr 5.2" || !slices.Equal(got[4].Efforts, allEfforts) {
			t.Fatalf("self-referential zephyr[1m] = %+v, want Claude Zephyr 5.2", got[4])
		}
		t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "")
		t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "zephyr[1m]")
		got = claudeModelsFromCatalog(t, cfg)
		if got[1].Label != "Claude Zephyr 5.2" || !slices.Equal(got[1].Efforts, allEfforts) {
			t.Fatalf("chained opus->zephyr[1m] = %+v, want Claude Zephyr 5.2", got[1])
		}
		t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "opus")
		got = claudeModelsFromCatalog(t, cfg)
		if got[1].Label != "Claude Opus 4.6" || !slices.Equal(got[1].Efforts, maxNoXHigh) {
			t.Fatalf("cyclic opus->zephyr->opus = %+v, want Claude Opus 4.6", got[1])
		}
		if got[4].Label != "Claude Zephyr 5.2" || !slices.Equal(got[4].Efforts, allEfforts) {
			t.Fatalf("cyclic zephyr->opus->zephyr = %+v, want Claude Zephyr 5.2", got[4])
		}
	})

	t.Run("merges latest_per_family after and before aliases without clobbering aliases", func(t *testing.T) {
		isolatedEnv(t)
		t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "")
		t.Setenv("ANTHROPIC_DEFAULT_AURORA_MODEL", "")
		cfg := Load()

		// latest_per_family after aliases adds aurora, fills empty default for zephyr
		// while preserving zephyr's per_provider, ignores invalid values, and does not
		// overwrite existing alias defaults.
		const afterFixture = `catalog={models:[],aliases:{
			opus:{default:"claude-opus-4-6"},
			sonnet:{default:"claude-sonnet-4-6"},
			haiku:{default:"claude-haiku-4-5"},
			zephyr:{per_provider:{gateway:"claude-zephyr-5"}}
		},defaults:{latest_per_family:{bogus:"claude-bogus-1-0"}},best:"opus",latest_per_family:{
			zephyr:"claude-zephyr-5-2",
			aurora:"claude-aurora-2-0",
			badnum:42,
			badnull:null,
			opus:"claude-opus-9-9"
		}};var unrelated={latest_per_family:{leaked:"claude-leaked-1-0"}}`

		cfg.ClaudeBin = installFixture(t, afterFixture)
		want := []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
			{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
			{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
			{ID: "zephyr", Label: "Claude Zephyr 5.2", Efforts: allEfforts},
			{ID: "aurora", Label: "Claude Aurora 2", Efforts: allEfforts},
		}
		if got := claudeModelsFromCatalog(t, cfg); !reflect.DeepEqual(got, want) {
			t.Fatalf("latest_per_family after aliases =\n%+v\nwant:\n%+v", got, want)
		}
		t.Setenv("CLAUDE_CODE_USE_GATEWAY", "1")
		got := claudeModelsFromCatalog(t, cfg)
		if got[4].Label != "Claude Zephyr 5" || got[5].Label != "Claude Aurora 2" {
			t.Fatalf("gateway with merged latest_per_family = %+v", got[4:])
		}
		t.Setenv("CLAUDE_CODE_USE_GATEWAY", "")

		// latest_per_family before aliases in the same enclosing object is also discovered,
		// while an outer unrelated object's latest_per_family is ignored.
		const beforeFixture = `var outer={latest_per_family:{leaked:"claude-leaked-1-0"}};var catalog={
			latest_per_family:{aurora:"claude-aurora-3-1",opus:"claude-opus-9-9"},
			defaults:{latest_per_family:{nested:"claude-nested-1-0"}},
			aliases:{opus:{default:"claude-opus-4-6"},sonnet:{default:"claude-sonnet-4-6"},haiku:{default:"claude-haiku-4-5"}}
		}`
		cfg.ClaudeBin = installFixture(t, beforeFixture)
		wantBefore := []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
			{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
			{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
			{ID: "aurora", Label: "Claude Aurora 3.1", Efforts: allEfforts},
		}
		if got := claudeModelsFromCatalog(t, cfg); !reflect.DeepEqual(got, wantBefore) {
			t.Fatalf("latest_per_family before aliases =\n%+v\nwant:\n%+v", got, wantBefore)
		}
	})

	t.Run("chunk overlap preserves dynamic families and ignores unrelated alias objects", func(t *testing.T) {
		const chunkCatalog = `catalog={models:[],aliases:{opus:{default:"claude-opus-4-6"},sonnet:{default:"claude-sonnet-4-6"},haiku:{default:"claude-haiku-4-5"},zephyr:{default:"claude-zephyr-5-2",per_provider:{gateway:"claude-zephyr-5"}}},defaults:{},latest_per_family:{aurora:"claude-aurora-1-5"}}`
		prefix := strings.Index(chunkCatalog, claudeAliasMarker)
		data := strings.Repeat("\x00", claudeScanChunkSize-prefix-3) + chunkCatalog +
			strings.Repeat("\x00", claudeScanChunkSize) + `aliases:{flag:{default:"help"}}`
		defaults, err := scanClaudeAliases(strings.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		if got := defaults.aliases(); !slices.Equal(got, []string{"opus", "sonnet", "haiku", "zephyr", "aurora"}) {
			t.Fatalf("chunk overlap aliases = %v, want [opus sonnet haiku zephyr aurora]", got)
		}
		if got := defaults.model("zephyr", "gateway"); got != "claude-zephyr-5" {
			t.Fatalf("chunk overlap gateway zephyr = %q, want claude-zephyr-5", got)
		}
		if got := defaults.model("aurora", "first_party"); got != "claude-aurora-1-5" {
			t.Fatalf("chunk overlap aurora = %q, want claude-aurora-1-5", got)
		}
	})

	t.Run("binary without extra family matches legacy three-family behavior", func(t *testing.T) {
		isolatedEnv(t)
		cfg := Load()
		cfg.ClaudeBin = installFixture(t, extraFamilyFixture)
		if got := claudeModelsFromCatalog(t, cfg); len(got) != 5 {
			t.Fatalf("expected 5 entries with extra family, got %+v", got)
		}
		// Replacing with a 3-family binary drops the extra family cleanly.
		cfg.ClaudeBin = installClaudeCatalogFixture(t)
		want := []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
			{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
			{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
		}
		if got := claudeModelsFromCatalog(t, cfg); !reflect.DeepEqual(got, want) {
			t.Fatalf("three-family binary models =\n%+v\nwant:\n%+v", got, want)
		}
	})
}

func TestClaudeModelLabelsAndResolution(t *testing.T) {
	allEfforts := []string{"low", "medium", "high", "xhigh", "max"}
	maxNoXHigh := []string{"low", "medium", "high", "max"}

	t.Run("first party defaults", func(t *testing.T) {
		isolatedEnv(t)
		cfg := Load()
		cfg.ClaudeBin = installClaudeCatalogFixture(t)
		got := claudeModelsFromCatalog(t, cfg)
		want := []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
			{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
			{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("first-party claude models =\n%+v\nwant:\n%+v", got, want)
		}
		for _, m := range got {
			if strings.Contains(m.Label, "(Claude Code)") {
				t.Fatalf("redundant (Claude Code) suffix still present in %+v", m)
			}
		}
	})

	t.Run("provider specific mappings", func(t *testing.T) {
		cases := []struct {
			name string
			env  string
			want []ModelOption
		}{
			{
				name: "bedrock",
				env:  "CLAUDE_CODE_USE_BEDROCK",
				want: []ModelOption{
					{ID: "", Label: "CLI default", Efforts: allEfforts},
					{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
					{ID: "sonnet", Label: "Claude Sonnet 4.5", Efforts: []string{}},
					{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
				},
			},
			{
				name: "gateway",
				env:  "CLAUDE_CODE_USE_GATEWAY",
				want: []ModelOption{
					{ID: "", Label: "CLI default", Efforts: allEfforts},
					{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
					{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
					{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
				},
			},
			{
				name: "mantle",
				env:  "CLAUDE_CODE_USE_MANTLE",
				want: []ModelOption{
					{ID: "", Label: "CLI default", Efforts: allEfforts},
					{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
					{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
					{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
				},
			},
			{
				name: "anthropic_aws",
				env:  "CLAUDE_CODE_USE_ANTHROPIC_AWS",
				want: []ModelOption{
					{ID: "", Label: "CLI default", Efforts: allEfforts},
					{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
					{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
					{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
				},
			},
			{
				name: "vertex",
				env:  "CLAUDE_CODE_USE_VERTEX",
				want: []ModelOption{
					{ID: "", Label: "CLI default", Efforts: allEfforts},
					{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
					{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
					{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
				},
			},
			{
				name: "foundry",
				env:  "CLAUDE_CODE_USE_FOUNDRY",
				want: []ModelOption{
					{ID: "", Label: "CLI default", Efforts: allEfforts},
					{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
					{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
					{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
				},
			},
			{
				name: "anthropic_google_cloud",
				env:  "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
				want: []ModelOption{
					{ID: "", Label: "CLI default", Efforts: allEfforts},
					{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
					{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: maxNoXHigh},
					{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				isolatedEnv(t)
				t.Setenv(tc.env, "1")
				cfg := Load()
				cfg.ClaudeBin = installClaudeCatalogFixture(t)
				got := claudeModelsFromCatalog(t, cfg)
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("%s claude models =\n%+v\nwant:\n%+v", tc.name, got, tc.want)
				}
			})
		}
	})

	t.Run("env overrides versioned dated bedrock dotted and custom", func(t *testing.T) {
		isolatedEnv(t)
		t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "claude-opus-4-6")
		t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "claude-sonnet-4-20250514")
		t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "claude-3-5-haiku-20241022")
		cfg := Load()
		got := claudeModelsFromCatalog(t, cfg)
		want := []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
			{ID: "sonnet", Label: "Claude Sonnet 4", Efforts: []string{}},
			{ID: "haiku", Label: "Claude Haiku 3.5", Efforts: []string{}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("versioned overrides =\n%+v\nwant:\n%+v", got, want)
		}

		// Dated 4.6, Bedrock-prefixed 4.5, and dotted/context-suffixed IDs.
		t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "claude-opus-4-6-20260205")
		t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "us.anthropic.claude-sonnet-4-5-20250929-v1:0")
		t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "claude-haiku-4.5[1m]")
		got = claudeModelsFromCatalog(t, cfg)
		want = []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus 4.6", Efforts: maxNoXHigh},
			{ID: "sonnet", Label: "Claude Sonnet 4.5", Efforts: []string{}},
			{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("dated/bedrock/dotted overrides =\n%+v\nwant:\n%+v", got, want)
		}

		// Unrecognized custom IDs fall back cleanly to family names without version and driver-wide efforts.
		t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "custom-proxy-opus")
		t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "claude-sonnet-20260205")
		t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "arn:aws:bedrock:us-east-1:123:application-inference-profile/abc")
		got = claudeModelsFromCatalog(t, cfg)
		want = []ModelOption{
			{ID: "", Label: "CLI default", Efforts: allEfforts},
			{ID: "opus", Label: "Claude Opus", Efforts: allEfforts},
			{ID: "sonnet", Label: "Claude Sonnet", Efforts: allEfforts},
			{ID: "haiku", Label: "Claude Haiku", Efforts: allEfforts},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("custom fallback overrides =\n%+v\nwant:\n%+v", got, want)
		}
	})

	t.Run("self referential chained and cyclic overrides", func(t *testing.T) {
		isolatedEnv(t)
		cfg := Load()
		cfg.ClaudeBin = installClaudeCatalogFixture(t)

		// Self-referential override (including [1m] context suffix) is ignored in favor of provider default.
		t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "opus[1m]")
		got := claudeModelsFromCatalog(t, cfg)
		if got[1].Label != "Claude Opus 4.6" || !slices.Equal(got[1].Efforts, maxNoXHigh) {
			t.Fatalf("self-referential [1m] override = %+v, want Claude Opus 4.6", got[1])
		}
		if !cfg.IsValidModelEffort("claude", "sonnet[1m]", "max") || cfg.IsValidModelEffort("claude", "sonnet[1m]", "xhigh") {
			t.Fatalf("first-party sonnet[1m] should accept max and reject xhigh")
		}

		// Chained alias override resolves to target alias's resolved model.
		t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
		if cfg.IsValidModelEffort("claude", "sonnet[1m]", "high") {
			t.Fatalf("bedrock sonnet[1m] should reject non-empty efforts")
		}
		t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "sonnet[1m]")
		got = claudeModelsFromCatalog(t, cfg)
		if got[1].Label != "Claude Sonnet 4.5" || len(got[1].Efforts) != 0 {
			t.Fatalf("chained bedrock opus->sonnet[1m] = %+v, want Claude Sonnet 4.5 with empty efforts", got[1])
		}

		// Cyclic alias override breaks cleanly to initial alias's provider default.
		t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "opus")
		got = claudeModelsFromCatalog(t, cfg)
		if got[1].Label != "Claude Opus 4.6" || !slices.Equal(got[1].Efforts, maxNoXHigh) {
			t.Fatalf("cyclic opus->sonnet->opus = %+v, want Claude Opus 4.6", got[1])
		}
		if got[2].Label != "Claude Sonnet 4.5" || len(got[2].Efforts) != 0 {
			t.Fatalf("cyclic sonnet->opus->sonnet = %+v, want Claude Sonnet 4.5", got[2])
		}
	})

	t.Run("pi fallback preserves provider disambiguators", func(t *testing.T) {
		isolatedEnv(t)
		for _, d := range Load().GetModelCatalog(false).Drivers {
			if d.ID != "pi" {
				continue
			}
			if !slices.ContainsFunc(d.Models, func(m ModelOption) bool {
				return strings.Contains(m.Label, "(OpenRouter)")
			}) {
				t.Fatalf("pi fallback models lost (OpenRouter) disambiguator: %+v", d.Models)
			}
		}
	})
}

func TestDefaultModelForAgySkipsDiscoveryAndDiscoverIsNonBlockingSingleflight(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep binary unavailable")
	}
	isolatedEnv(t)
	dir := os.Getenv("PATH")
	bin := filepath.Join(dir, "agy")
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"echo queried >> " + calls + "\n" +
		": > " + started + "\n" +
		"i=0\n" +
		"while [ ! -f " + release + " ] && [ $i -lt 200 ]; do " + sleepBin + " 0.01; i=$((i+1)); done\n" +
		"printf 'gemini-2.5-pro-high\\tGemini 2.5 Pro (High)\\n'\n"
	putFile(t, bin, script, 0700)

	cfg := Load()
	// DefaultModelForDriver("agy") must return "" immediately without executing `agy models`.
	if got := cfg.DefaultModelForDriver("agy"); got != "" {
		t.Fatalf("DefaultModelForDriver(agy) = %q, want empty", got)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("DefaultModelForDriver(agy) unexpectedly invoked agy models")
	}

	// Launch two concurrent cold discoveries; they must coalesce into 1 subprocess
	// and never block cached() / IsKnownAgyModel while the subprocess runs.
	var wg sync.WaitGroup
	results := make([][]ModelOption, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for _, d := range cfg.GetModelCatalog(false).Drivers {
				if d.ID == "agy" {
					results[idx] = d.Models
				}
			}
		}(i)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("agy discovery subprocess did not start: %v", err)
	}

	// cached() / IsKnownAgyModel must not stall behind the in-flight subprocess.
	checkDone := make(chan bool, 1)
	go func() {
		checkDone <- cfg.IsKnownAgyModel("gemini-2.5-pro-high")
	}()
	select {
	case known := <-checkDone:
		if known {
			t.Fatal("cold cache unexpectedly reported model known before probe finished")
		}
	case <-time.After(500 * time.Millisecond):
		_ = os.WriteFile(release, nil, 0600)
		t.Fatal("IsKnownAgyModel blocked on in-flight model discovery mutex")
	}

	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	for i, models := range results {
		if len(models) != 2 || models[1].ID != "gemini-2.5-pro-high" {
			t.Fatalf("concurrent discovery[%d] = %+v", i, models)
		}
	}
	rawCalls, err := os.ReadFile(calls)
	if err != nil || string(rawCalls) != "queried\n" {
		t.Fatalf("singleflight expected 1 subprocess call, got %q (%v)", rawCalls, err)
	}
}

func TestFederationOptIn(t *testing.T) {
	for _, name := range []string{"ENABLED", "PUBLIC_URL", "DISPLAY_NAME", "ALLOW_PRIVATE_ENDPOINTS"} {
		t.Setenv("TERRACE_FEDERATION_"+name, "")
	}
	cfg := Load()
	if cfg.FederationEnabled || cfg.FederationAllowPrivateEndpoints || cfg.FederationPublicURL != "" || cfg.FederationDisplayName != "" {
		t.Fatal("federation must be opt-in")
	}
	t.Setenv("TERRACE_FEDERATION_ENABLED", "1")
	t.Setenv("TERRACE_FEDERATION_ALLOW_PRIVATE_ENDPOINTS", "1")
	t.Setenv("TERRACE_FEDERATION_DISPLAY_NAME", "Alice")
	t.Setenv("TERRACE_FEDERATION_PUBLIC_URL", "https://alice.example/terrace")
	cfg = Load()
	if !cfg.FederationEnabled || !cfg.FederationAllowPrivateEndpoints || cfg.FederationPublicURL != "https://alice.example/terrace" || cfg.FederationDisplayName != "Alice" {
		t.Fatal("federation settings not loaded")
	}
}

func TestPipelineCatalogColdAndClaudeID(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	bin := filepath.Join(t.TempDir(), "driver")
	putFile(t, bin, "#!/bin/sh\nexit 0\n", 0755)
	cfg := &Config{ClaudeBin: bin, AgyBin: bin, PiBin: bin, CodexBin: bin}
	for _, d := range cfg.CachedDrivers() {
		if d.CatalogCold != (d.ID != "claude") {
			t.Fatalf("initial catalog %s cold=%v", d.ID, d.CatalogCold)
		}
	}
	for _, id := range []string{"claude-sonnet-4", "claude-opus-4-1", "claude-3-5-haiku-20241022"} {
		if err := cfg.ValidateWorkerModel("claude", id); err != nil {
			t.Fatal(err)
		}
	}
	if cfg.ValidateWorkerModel("claude", "claude-unknown") == nil {
		t.Fatal("accepted unresolved Claude ID")
	}
}

func TestDisabledDrivers(t *testing.T) {
	home := isolatedEnv(t)
	t.Setenv("TERRACE_DISABLE_DRIVERS", " Claude , AGY, claude ,pi")
	t.Setenv("CODEX_BIN", "/bin/sh")
	cfg := Load()
	if !slices.Equal(cfg.DisabledDrivers, []string{"claude", "agy", "pi"}) || cfg.ValidateDisabledDrivers() != nil ||
		!slices.Equal(cfg.EnabledDriverOrder(), []string{"codex"}) || cfg.ClaudeBin != "" || cfg.PiBin != "" || cfg.AgyBin != "" {
		t.Fatalf("unexpected exclusions or discovery: %v, %v", cfg.DisabledDrivers, cfg.EnabledDriverOrder())
	}
	probe := filepath.Join(home, "probe")
	putFile(t, probe, "#!/bin/sh\n: > \"$HOME/ran\"\n", 0700)
	cfg.ClaudeBin, cfg.AgyBin, cfg.PiBin = probe, probe, probe
	cfg.PrefetchAgyModels()
	cfg.AgyTurnModel("test", "")
	for _, id := range cfg.DisabledDrivers {
		if cfg.IsDriverAvailable(id) || cfg.DefaultModelForDriver(id) != "" || cfg.ValidateWorkerModel(id, "") == nil ||
			cfg.ValidateWorkerModel(id, "example") == nil || len(cfg.ListedModels(id)) > 0 || cfg.IsValidModelEffort(id, "example", "high") {
			t.Fatalf("disabled driver %s accepted", id)
		}
	}
	full := cfg.GetModelCatalog(true)
	if got := full.SupportedModelEfforts("claude", "example"); len(got) != 0 {
		t.Fatalf("remote catalog restored disabled efforts: %v", got)
	}
	for _, drivers := range [][]DriverOption{full.Drivers, cfg.CachedDrivers()} {
		if len(drivers) != 1 || drivers[0].ID != "codex" || !drivers[0].Available {
			t.Fatalf("unexpected catalog: %v", drivers)
		}
	}
	if d := cfg.ModelCatalogDefaults(); d != full.Defaults || d.CoordinatorDriver != "codex" || d.WorkerDriver != "codex" {
		t.Fatalf("wrong defaults: %+v", d)
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); !os.IsNotExist(err) ||
		!reflect.DeepEqual(cfg.catalogService().claude.fingerprint, binaryFingerprint{}) {
		t.Fatal("probed or scanned a disabled CLI")
	}
	cfg.DisableDrivers("codex")
	if cfg.ModelCatalogDefaults() != (CatalogDefaults{}) || len(cfg.GetModelCatalog(false).Drivers) != 0 || len(cfg.CachedDrivers()) != 0 {
		t.Fatal("expected empty inventory")
	}
	for _, raw := range []string{"unknown", "pi,", "  ", "claude/code", "pi,,agy"} {
		t.Setenv("TERRACE_DISABLE_DRIVERS", raw)
		if LoadSettings().ValidateDisabledDrivers() == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	other := &Config{DisabledDrivers: []string{"claude"}, PiBin: "/bin/sh"}
	other.catalogService().pi.models = []ModelOption{{ID: "provider/claude-example"}}
	if err := other.ValidateWorkerModel("pi", "provider/claude-example"); err != nil {
		t.Fatal(err)
	}
}

func TestPathAliases(t *testing.T) {
	home := isolatedEnv(t)

	// Empty env var leaves aliases unset and valid.
	cfg := LoadSettings()
	if len(cfg.PathAliases) != 0 || cfg.ValidatePathAliases() != nil {
		t.Fatalf("unexpected default path aliases: %+v, err=%v", cfg.PathAliases, cfg.ValidatePathAliases())
	}

	// Valid entries are trimmed, ~-expanded, cleaned, and sorted longest-prefix first with deterministic ties.
	t.Setenv("TERRACE_PATH_ALIASES", " /legacy/home/ = ~/current/ , /legacy/home/sub = /alt/sub/dir , /legacy/beta = /target/b , /legacy/alfa = /target/a=1 ")
	cfg = LoadSettings()
	if err := cfg.ValidatePathAliases(); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
	want := []PathAlias{
		{From: "/legacy/home/sub", To: "/alt/sub/dir"},
		{From: "/legacy/alfa", To: "/target/a=1"},
		{From: "/legacy/beta", To: "/target/b"},
		{From: "/legacy/home", To: filepath.Join(home, "current")},
	}
	if !reflect.DeepEqual(cfg.PathAliases, want) {
		t.Fatalf("PathAliases = %+v, want %+v", cfg.PathAliases, want)
	}

	// Leading "~" in source expands to home too.
	t.Setenv("TERRACE_PATH_ALIASES", "~/old=/new/home")
	cfg = LoadSettings()
	if err := cfg.ValidatePathAliases(); err != nil {
		t.Fatalf("unexpected ~ source validation error: %v", err)
	}
	wantHomeSrc := []PathAlias{{From: filepath.Join(home, "old"), To: "/new/home"}}
	if !reflect.DeepEqual(cfg.PathAliases, wantHomeSrc) {
		t.Fatalf("PathAliases = %+v, want %+v", cfg.PathAliases, wantHomeSrc)
	}

	// Invalid entries fail validation and leave PathAliases empty.
	invalid := []string{
		"   ",
		"/a=/b,",
		",/a=/b",
		"/a=/b,,/c=/d",
		"/a",
		"=/b",
		"/a=",
		"=",
		"==",
		"/a=   ",
		"   =/b",
		"/a==/b",
		"relative=/abs",
		"/abs=relative",
		"/=/new",
		"///=/new",
		"/a/..=/new",
		"/a=/a",
		"/a/=/a",
		"/a/b/..=/a",
		"/a=/b,/a/=/c",
		"/a/b=/c,/a/b/=/d",
	}
	for _, raw := range invalid {
		t.Setenv("TERRACE_PATH_ALIASES", raw)
		bad := LoadSettings()
		if bad.ValidatePathAliases() == nil {
			t.Fatalf("accepted invalid TERRACE_PATH_ALIASES %q", raw)
		}
		if len(bad.PathAliases) != 0 {
			t.Fatalf("invalid TERRACE_PATH_ALIASES %q populated PathAliases: %+v", raw, bad.PathAliases)
		}
	}

	// NUL bytes cannot be placed in POSIX env vars via setenv; test parser directly.
	for _, raw := range []string{"/a\x00b=/c", "/a=/b\x00c"} {
		bad := &Config{}
		bad.setPathAliases(raw, home)
		if bad.ValidatePathAliases() == nil || len(bad.PathAliases) != 0 {
			t.Fatalf("accepted NUL byte in TERRACE_PATH_ALIASES %q", raw)
		}
	}

	// Direct struct validation catches malformed entries too.
	if (*Config)(nil).ValidatePathAliases() != nil {
		t.Fatal("nil config should validate cleanly")
	}
	for _, aliases := range [][]PathAlias{
		{{From: "", To: "/new"}},
		{{From: "/old", To: ""}},
		{{From: " /old", To: "/new"}},
		{{From: "/old\x00", To: "/new"}},
		{{From: "rel", To: "/new"}},
		{{From: "/old", To: "rel"}},
		{{From: "/", To: "/new"}},
		{{From: "/same", To: "/same/"}},
		{{From: "/dup", To: "/one"}, {From: "/dup/", To: "/two"}},
	} {
		direct := &Config{PathAliases: aliases}
		if direct.ValidatePathAliases() == nil {
			t.Fatalf("ValidatePathAliases accepted malformed struct %+v", aliases)
		}
	}
}
