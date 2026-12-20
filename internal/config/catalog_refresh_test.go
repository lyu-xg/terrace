package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// claudeBytecodeFixture mimics a Claude Code build that ships compiled
// bytecode: no alias table, only pooled strings run together without
// separators. Family names and versions are fictional.
const claudeBytecodeFixture = "\x00\x07GIT_SHALLOW_FILEclaude-haiku-4-5claude-sonnet-4-6AZURE_TENANT_ID" +
	"claude-opus-6-1us.anthropic.claude-opus-4-1-20250805-v1:0claude-opus-4-20250514" +
	"claude-sonnet-4-5@20250929claude-zephyr-5-1\x00\x11claude-zephyr-5-2[1m]claude-zephyr-5" +
	"claude-nimbus-7-0claude-3-5-sonnetclaude-opus-4-6[1m]\x00" +
	// A pooled record header right after an ID: lengths 48-57 look like digits.
	"claude-opus-6-1" + "9\x00\x00\x80" + "claude-zephyr-5" + "0\x00\x00\x80" +
	"ANTHROPIC_DEFAULT_ZEPHYR_MODEL_DESCRIPTIONANTHROPIC_DEFAULT_OPUS_MODEL" +
	"ANTHROPIC_DEFAULT_SMALL_FAST_MODELANTHROPIC_DEFAULT_MODEL\x00"

func writeExecutable(t *testing.T, path, contents string, mtime time.Time) {
	t.Helper()
	putFile(t, path, contents, 0700)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeCatalogBytecodeBuild(t *testing.T) {
	allEfforts := SupportedEfforts("claude")
	isolatedEnv(t)
	t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "")
	cfg := Load()
	cfg.ClaudeBin = filepath.Join(t.TempDir(), "claude")
	writeExecutable(t, cfg.ClaudeBin, claudeBytecodeFixture, time.Unix(1_700_000_000, 0))

	want := []ModelOption{
		{ID: "", Label: "CLI default", Efforts: allEfforts},
		{ID: "opus", Label: "Claude Opus 6.1", Efforts: allEfforts},
		{ID: "sonnet", Label: "Claude Sonnet 4.6", Efforts: []string{"low", "medium", "high", "max"}},
		{ID: "haiku", Label: "Claude Haiku 4.5", Efforts: []string{}},
		{ID: "zephyr", Label: "Claude Zephyr 5.2", Efforts: allEfforts},
	}
	if got := claudeModelsFromCatalog(t, cfg); !reflect.DeepEqual(got, want) {
		t.Fatalf("bytecode build models =\n%+v\nwant\n%+v", got, want)
	}
	if err := cfg.ValidateWorkerModel("claude", "zephyr[1m]"); err != nil {
		t.Fatal(err)
	}
	if !cfg.IsValidModelEffort("claude", "zephyr[1m]", "xhigh") || cfg.IsValidModelEffort("claude", "haiku", "low") {
		t.Fatal("efforts should follow the inferred targets")
	}

	// The binary names no provider mappings, so other providers get
	// unversioned labels rather than a first-party guess.
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	for i, label := range []string{"Claude Opus", "Claude Sonnet", "Claude Haiku", "Claude Zephyr"} {
		if got := claudeModelsFromCatalog(t, cfg)[i+1]; got.Label != label || !slices.Equal(got.Efforts, allEfforts) {
			t.Errorf("Bedrock model %d = %+v, want %q with driver efforts", i+1, got, label)
		}
	}
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "")
	t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "claude-haiku-4-5")
	if got := claudeModelsFromCatalog(t, cfg)[4]; got.Label != "Claude Haiku 4.5" {
		t.Fatalf("override of an inferred family = %+v", got)
	}
}

func TestClaudeCatalogBytecodeChunkBoundary(t *testing.T) {
	// A model ID and an override variable that straddle a chunk boundary are
	// still found: the chunk where they start holds them whole.
	id, env := "claude-zephyr-5-3", "ANTHROPIC_DEFAULT_ZEPHYR_MODEL"
	data := strings.Repeat("\x00", claudeScanChunkSize-5) + id +
		strings.Repeat("\x00", claudeScanChunkSize-len(id)-2) + env + "\x00claude-opus-4-6\x00"
	defaults, err := scanClaudeAliases(strings.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if !defaults.inferred || defaults.model("zephyr", "first_party") != id || defaults.model("opus", "first_party") != "claude-opus-4-6" {
		t.Fatalf("chunk boundary inference = %+v", defaults)
	}
}

func TestParseClaudeModelToken(t *testing.T) {
	for _, tc := range []struct {
		in     string
		family string
		ver    claudeModelVersion
		ok     bool
	}{
		{"opus-4-6", "opus", claudeModelVersion{4, 6}, true},
		{"opus-4-1-20250805-v1:0", "opus", claudeModelVersion{4, 1}, true},
		{"opus-4-20250514", "opus", claudeModelVersion{4, 0}, true},
		{"sonnet-4-5@20250929", "sonnet", claudeModelVersion{4, 5}, true},
		{"zephyr-5[1m]", "zephyr", claudeModelVersion{5, 0}, true},
		{"zephyr-5-2claude-opus-9-9", "zephyr", claudeModelVersion{5, 2}, true},
		{"opus-5-10[1m]", "opus", claudeModelVersion{5, 10}, true},
		{"opus-5-10\"", "opus", claudeModelVersion{5, 10}, true},
		{"opus-6-19\x00\x00\x80", "opus", claudeModelVersion{6, 1}, true},
		{"zephyr-50\x00\x00\x80", "zephyr", claudeModelVersion{5, 0}, true},
		{"haiku-3-55\x00\x00\x80", "haiku", claudeModelVersion{3, 5}, true},
		{"3-5-sonnet", "", claudeModelVersion{}, false},
		{"opus-20250514", "", claudeModelVersion{}, false},
		{"opus-0-1", "", claudeModelVersion{}, false},
		{"code-", "", claudeModelVersion{}, false},
		{"opus", "", claudeModelVersion{}, false},
	} {
		family, ver, ok := parseClaudeModelToken([]byte(tc.in))
		if family != tc.family || ver != tc.ver || ok != tc.ok {
			t.Errorf("parseClaudeModelToken(%q) = %q %+v %v, want %q %+v %v", tc.in, family, ver, ok, tc.family, tc.ver, tc.ok)
		}
	}
}

func TestClaudeCatalogKeepsKnownFamiliesAcrossUpgrades(t *testing.T) {
	isolatedEnv(t)
	t.Setenv("ANTHROPIC_DEFAULT_ZEPHYR_MODEL", "")
	cfg := Load()
	cfg.ClaudeBin = filepath.Join(t.TempDir(), "claude")
	stamp := time.Unix(1_700_000_000, 0)
	install := func(contents string) {
		t.Helper()
		stamp = stamp.Add(time.Second)
		writeExecutable(t, cfg.ClaudeBin, contents, stamp)
	}
	labels := func() []string {
		t.Helper()
		var out []string
		for _, m := range claudeModelsFromCatalog(t, cfg)[1:] {
			out = append(out, m.ID+"="+m.Label)
		}
		return out
	}
	check := func(stage string, want ...string) {
		t.Helper()
		if got := labels(); !slices.Equal(got, want) {
			t.Fatalf("%s: models = %v, want %v", stage, got, want)
		}
	}
	table := strings.Replace(claudeCatalogFixture, `}},defaults:{}`,
		`},zephyr:{default:"claude-zephyr-5-1"}},defaults:{}`, 1)

	install(table)
	check("alias table", "opus=Claude Opus 4.6", "sonnet=Claude Sonnet 4.6", "haiku=Claude Haiku 4.5", "zephyr=Claude Zephyr 5.1")

	install("#!/bin/sh\nexit 0\n")
	check("unreadable upgrade", "opus=Claude Opus 4.6", "sonnet=Claude Sonnet 4.6", "haiku=Claude Haiku 4.5", "zephyr=Claude Zephyr 5.1")

	install("\x00claude-opus-6-1claude-sonnet-4-6claude-haiku-4-5\x00")
	check("inferred upgrade without the extra family",
		"opus=Claude Opus 6.1", "sonnet=Claude Sonnet 4.6", "haiku=Claude Haiku 4.5", "zephyr=Claude Zephyr 5.1")

	install(claudeBytecodeFixture)
	check("inferred upgrade", "opus=Claude Opus 6.1", "sonnet=Claude Sonnet 4.6", "haiku=Claude Haiku 4.5", "zephyr=Claude Zephyr 5.2")

	// An alias table is authoritative: a family it no longer lists goes away.
	install(claudeCatalogFixture)
	check("alias table without the extra family", "opus=Claude Opus 4.6", "sonnet=Claude Sonnet 4.6", "haiku=Claude Haiku 4.5")
}

func TestPiCatalogTracksAgentFiles(t *testing.T) {
	for _, profile := range []string{"default", "override", "tilde"} {
		t.Run(profile, func(t *testing.T) {
			home := isolatedEnv(t)
			dir := filepath.Join(home, ".pi", "agent")
			switch profile {
			case "override":
				dir = t.TempDir()
				t.Setenv("PI_CODING_AGENT_DIR", dir)
			case "tilde":
				dir = filepath.Join(home, "custom")
				t.Setenv("PI_CODING_AGENT_DIR", "~/custom")
			}
			bin := filepath.Join(os.Getenv("PATH"), "pi")
			putFile(t, bin, `#!/bin/sh
[ "$1" = --list-models ] || exit 1
echo called >> "$0.calls"
if [ -f "$0.list" ]; then /bin/cat "$0.list"; fi
`, 0700)
			cfg := Load()
			check := func(want string, runs int) {
				t.Helper()
				for range 2 {
					if got := cfg.HasCatalogModel("pi", "test/"+want); got != (want != "") {
						t.Fatalf("unexpected catalog membership for %q after %d probes", want, runs)
					}
				}
				if calls, err := os.ReadFile(bin + ".calls"); err != nil || strings.Count(string(calls), "called") != runs {
					t.Fatalf("want %d probes, got %q (%v)", runs, calls, err)
				}
			}
			check("", 1) // An empty listing normally puts Pi on a retry delay.
			stamp := time.Unix(1_700_000_000, 0)
			update := func(name, data, model string, mtime time.Time, runs int) {
				t.Helper()
				putFile(t, bin+".list", "test  "+model+"  1.0M  32.8K  yes  yes\n", 0600)
				path := filepath.Join(dir, name)
				putFile(t, path, data, 0600)
				if err := os.Chtimes(path, mtime, mtime); err != nil {
					t.Fatal(err)
				}
				check(model, runs)
			}
			update("auth.json", "{}", "signed-in", stamp, 2)
			update("auth.json", "{}", "reauthenticated", stamp.Add(time.Second), 3)
			update("models.json", "{}", "added", stamp, 4)
			update("models.json", "{ }", "resized", stamp, 5)
			update("settings.json", "{}", "configured", stamp, 6)
			if err := os.Remove(filepath.Join(dir, "models.json")); err != nil {
				t.Fatal(err)
			}
			check("configured", 7)
		})
	}
}

func TestCatalogCLIUpgradeRefreshesModelsWithoutRefreshFlag(t *testing.T) {
	isolatedEnv(t)
	home, _ := os.UserHomeDir()
	binDir := filepath.Join(home, ".local", "bin")
	versions := filepath.Join(home, "versions")
	agyCalls, piCalls := filepath.Join(versions, "agy-calls"), filepath.Join(versions, "pi-calls")
	stamp := time.Unix(1_700_000_000, 0)
	var cfg *Config
	agyScript := func(model string) string {
		return "#!/bin/sh\n[ \"$1\" = models ] || exit 2\necho queried >> " + agyCalls + "\n" +
			"printf '" + model + "\\t" + model + " label\\n'\n"
	}
	piScript := func(model string) string {
		return "#!/bin/sh\n[ \"$1\" = --list-models ] || exit 2\necho queried >> " + piCalls + "\n" +
			"printf 'provider  model  context  max-out  thinking  images\\n'\n" +
			"printf 'local  " + model + "  32K  8192  no  no\\n'\n"
	}
	install := func(name, target, contents string) {
		t.Helper()
		stamp = stamp.Add(time.Second)
		writeExecutable(t, target, contents, stamp)
		link := filepath.Join(binDir, name)
		if err := os.MkdirAll(binDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link+".new"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(link+".new", link); err != nil {
			t.Fatal(err)
		}
	}
	modelIDs := func(cat ModelCatalog, driver string) []string {
		t.Helper()
		for _, d := range cat.Drivers {
			if d.ID == driver {
				var ids []string
				for _, m := range d.Models[1:] {
					ids = append(ids, m.ID)
				}
				return ids
			}
		}
		t.Fatalf("%s driver missing from catalog", driver)
		return nil
	}
	calls := func(path string) int {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Count(string(data), "queried\n")
	}
	check := func(stage string, agy, pi []string, agyRuns, piRuns int) {
		t.Helper()
		cat := cfg.GetModelCatalog(false)
		if got := modelIDs(cat, "agy"); !slices.Equal(got, agy) {
			t.Errorf("%s: agy models = %v, want %v", stage, got, agy)
		}
		if got := modelIDs(cat, "pi"); !slices.Equal(got, pi) {
			t.Errorf("%s: pi models = %v, want %v", stage, got, pi)
		}
		for range 3 {
			_ = cfg.GetModelCatalog(false)
		}
		if got := calls(agyCalls); got != agyRuns {
			t.Errorf("%s: agy ran %d times, want %d", stage, got, agyRuns)
		}
		if got := calls(piCalls); got != piRuns {
			t.Errorf("%s: pi ran %d times, want %d", stage, got, piRuns)
		}
	}

	install("agy", filepath.Join(versions, "agy-1"), agyScript("model-a"))
	install("pi", filepath.Join(versions, "pi-1"), piScript("model-x"))
	cfg = Load()
	if cfg.AgyBin != filepath.Join(binDir, "agy") || cfg.PiBin != filepath.Join(binDir, "pi") {
		t.Fatalf("launchers resolved to %q and %q", cfg.AgyBin, cfg.PiBin)
	}
	check("first probe", []string{"model-a"}, []string{"local/model-x"}, 1, 1)

	// In-place self-update: same path, new contents and mtime.
	writeExecutable(t, filepath.Join(versions, "agy-1"), agyScript("model-b"), stamp.Add(time.Hour))
	check("agy rewritten in place", []string{"model-b"}, []string{"local/model-x"}, 2, 1)

	// A launcher re-pointed at a new install.
	install("pi", filepath.Join(versions, "pi-2"), piScript("model-y"))
	check("pi symlink re-pointed", []string{"model-b"}, []string{"local/model-y"}, 2, 2)

	// A broken upgrade keeps the last listing and is not rerun on every request.
	install("agy", filepath.Join(versions, "agy-2"), "#!/bin/sh\necho queried >> "+agyCalls+"\nexit 1\n")
	check("broken agy upgrade", []string{"model-b"}, []string{"local/model-y"}, 3, 2)

	// The explicit refresh still forces a probe of an unchanged binary.
	if got := modelIDs(cfg.GetModelCatalog(true), "agy"); !slices.Equal(got, []string{"model-b"}) {
		t.Fatalf("forced refresh of broken agy = %v", got)
	}
	if got := calls(agyCalls); got != 4 {
		t.Fatalf("forced refresh ran agy %d times in total, want 4", got)
	}

	// A failed forced refresh of a binary that already listed models keeps it
	// cached for good rather than moving it onto the retry schedule. The
	// broken script has the same size and mtime, so the fingerprint is unchanged.
	piBin := filepath.Join(versions, "pi-2")
	info, err := os.Stat(piBin)
	if err != nil {
		t.Fatal(err)
	}
	broken := "#!/bin/sh\necho queried >> " + piCalls + "\nexit 1\n#"
	broken += strings.Repeat("#", int(info.Size())-len(broken))
	writeExecutable(t, piBin, broken, info.ModTime())
	// Two upgrades and the forced refresh above have run pi three times.
	if got := modelIDs(cfg.GetModelCatalog(true), "pi"); !slices.Equal(got, []string{"local/model-y"}) || calls(piCalls) != 4 {
		t.Fatalf("failed forced pi refresh = %v after %d runs", got, calls(piCalls))
	}
	discovery := &cfg.catalogService().pi
	discovery.mu.Lock()
	ok := discovery.probeOK
	discovery.mu.Unlock()
	if !ok {
		t.Fatal("a failed forced refresh put a working binary on the retry schedule")
	}
}

// Project creation reads the catalog defaults, which must not run a CLI's
// model listing. A signed-out pi lists nothing, so its listing is retried and
// each run took 5 to 15 seconds on a live host.
func TestModelCatalogDefaultsRunNoCLI(t *testing.T) {
	isolatedEnv(t)
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	cfg := Load()
	stamp := time.Unix(1_700_000_000, 0)
	for _, name := range []string{"agy", "pi", "codex"} {
		writeExecutable(t, filepath.Join(dir, name), "#!/bin/sh\necho "+name+" >> "+calls+"\n", stamp)
	}
	cfg.ClaudeBin = filepath.Join(dir, "missing-claude")
	cfg.AgyBin, cfg.PiBin, cfg.CodexBin = filepath.Join(dir, "agy"), filepath.Join(dir, "pi"), filepath.Join(dir, "codex")

	got := cfg.ModelCatalogDefaults()
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("defaults ran a CLI: %v", err)
	}
	want := CatalogDefaults{CoordinatorDriver: "codex", WorkerDriver: "codex"}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if full := cfg.GetModelCatalog(false).Defaults; full != got {
		t.Fatalf("catalog defaults = %+v, ModelCatalogDefaults = %+v", full, got)
	}
	// The full catalog does list models, so the fake CLIs are live probes.
	if data, _ := os.ReadFile(calls); !strings.Contains(string(data), "pi\n") {
		t.Fatalf("catalog did not probe pi: %q", data)
	}

	cfg.CodexBin = filepath.Join(dir, "missing-codex")
	if got, want := cfg.ModelCatalogDefaults(), (CatalogDefaults{CoordinatorDriver: "pi", WorkerDriver: "pi"}); got != want {
		t.Fatalf("without codex, defaults = %+v, want %+v", got, want)
	}
}

// lookPathBeforeIsolation resolves a tool for fixture scripts; isolatedEnv
// empties PATH.
func lookPathBeforeIsolation(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s unavailable", name)
	}
	return path
}

func setDiscoveryClock(d *modelDiscovery) func(time.Duration) {
	start := time.Unix(1_700_000_000, 0)
	var elapsed atomic.Int64
	d.now = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	return func(delta time.Duration) { elapsed.Add(int64(delta)) }
}

// Keep the binary fixed while its server-side listing and the clock change.
func newAgyTTLFixture(t *testing.T) (*Config, func(time.Duration)) {
	t.Helper()
	home := isolatedEnv(t)
	cfg := Load()
	cfg.AgyBin = filepath.Join(home, "agy")
	putFile(t, cfg.AgyBin, `#!/bin/sh
[ "$1" = models ] || exit 2
echo queried >> "$0.calls"
status=0
if [ -p "$0.gate" ]; then read -r status < "$0.gate"; fi
/bin/cat "$0.list"
exit "$status"
`, 0700)
	putFile(t, cfg.AgyBin+".list", "model-a  First label\nmodel-b  Model B\n", 0600)
	advance := setDiscoveryClock(&cfg.catalogService().agy)
	if _, _, known := cfg.AgyTurnModel("model-b", ""); !known {
		t.Fatal("cold turn did not record the initial listing")
	}
	return cfg, advance
}

func pendingProbe(d *modelDiscovery) *modelDiscoveryCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pending
}

// Hold each subsequent CLI invocation until the test supplies an exit status.
// Releasing the CLI returns a channel closed once its result is recorded.
func holdAgyProbes(t *testing.T, cfg *Config) func(string) <-chan struct{} {
	t.Helper()
	path := cfg.AgyBin + ".gate"
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	d := &cfg.catalogService().agy
	t.Cleanup(func() {
		if call := pendingProbe(d); call != nil {
			_, _ = gate.WriteString("1\n")
			<-call.done
		}
		gate.Close()
	})
	return func(status string) <-chan struct{} {
		t.Helper()
		call := pendingProbe(d)
		if call == nil {
			t.Fatal("expected a background probe")
		}
		if _, err := gate.WriteString(status + "\n"); err != nil {
			t.Fatal(err)
		}
		return call.done
	}
}

func checkProbeCount(t *testing.T, d *modelDiscovery, bin string, want int) {
	t.Helper()
	if pendingProbe(d) != nil {
		t.Fatal("unexpected probe in flight")
	}
	if data, err := os.ReadFile(bin + ".calls"); err != nil || string(data) != strings.Repeat("queried\n", want) {
		t.Fatalf("want %d probes, got %q (%v)", want, data, err)
	}
}

func agyListing(cat ModelCatalog) []ModelOption {
	for _, d := range cat.Drivers {
		if d.ID == "agy" {
			return d.Models[1:] // Omit the CLI default.
		}
	}
	return nil
}

func TestAgyCatalogTTL(t *testing.T) {
	for _, first := range []string{"catalog", "turn", "concurrent"} {
		t.Run(first, func(t *testing.T) {
			cfg, advance := newAgyTTLFixture(t)
			d := &cfg.catalogService().agy
			release := holdAgyProbes(t, cfg)
			putFile(t, cfg.AgyBin+".list", "model-a  Updated label\nmodel-c  Model C\n", 0600)
			checkCached := func(entry string) {
				t.Helper()
				if entry == "turn" {
					if _, _, known := cfg.AgyTurnModel("model-b", ""); !known {
						t.Error("turn lost the cached model")
					}
				} else if got := agyListing(cfg.GetModelCatalog(false)); len(got) != 2 || got[0].Label != "First label" || got[1].ID != "model-b" {
					t.Errorf("unexpected cached listing: %+v", got)
				}
			}
			advance(6*time.Hour - time.Nanosecond)
			checkCached("catalog")
			checkCached("turn")
			checkProbeCount(t, d, cfg.AgyBin, 1)

			advance(time.Nanosecond)
			if first == "concurrent" {
				var wg sync.WaitGroup
				start := make(chan struct{})
				for range 8 {
					for _, entry := range []string{"turn", "catalog"} {
						wg.Go(func() {
							<-start
							checkCached(entry)
						})
					}
				}
				close(start)
				wg.Wait()
			} else {
				checkCached(first)
			}
			<-release("0")
			if got := agyListing(cfg.GetModelCatalog(false)); len(got) != 2 || got[0].ID != "model-a" || got[0].Label != "Updated label" || got[1].ID != "model-c" {
				t.Fatalf("unexpected refreshed listing: %+v", got)
			}
			if _, _, known := cfg.AgyTurnModel("model-b", ""); known {
				t.Fatal("turn still recognizes a removed model")
			}
			checkProbeCount(t, d, cfg.AgyBin, 2)
		})
	}
}

func TestAgyCatalogTTLFailureBackoff(t *testing.T) {
	for _, tc := range []struct{ name, listing, status string }{
		{"failed", "model-c  Partial output\n", "1"},
		{"empty", "", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, advance := newAgyTTLFixture(t)
			before := agyListing(cfg.GetModelCatalog(false))
			release := holdAgyProbes(t, cfg)
			putFile(t, cfg.AgyBin+".list", tc.listing, 0600)
			advance(6 * time.Hour)
			cfg.GetModelCatalog(false)
			<-release(tc.status)
			advance(15*time.Minute - time.Second)
			for range 3 {
				if got := agyListing(cfg.GetModelCatalog(false)); !reflect.DeepEqual(got, before) {
					t.Fatalf("failed refresh changed the listing: %+v", got)
				}
				if _, _, known := cfg.AgyTurnModel("model-b", ""); !known {
					t.Fatal("turn lost the cached model during backoff")
				}
			}
			checkProbeCount(t, &cfg.catalogService().agy, cfg.AgyBin, 2)
			putFile(t, cfg.AgyBin+".list", "model-c  Model C\n", 0600)
			advance(time.Second) // Exactly at retryAt.
			cfg.AgyTurnModel("model-b", "")
			<-release("0")
			if _, _, known := cfg.AgyTurnModel("model-c", ""); !known {
				t.Fatal("turn did not see the successful retry")
			}
			checkProbeCount(t, &cfg.catalogService().agy, cfg.AgyBin, 3)
		})
	}
}

func TestAgyCatalogTTLExplicitRefresh(t *testing.T) {
	cfg, advance := newAgyTTLFixture(t)
	advance(5 * time.Hour)
	putFile(t, cfg.AgyBin+".list", "model-c  New label\n", 0600)
	got := agyListing(cfg.GetModelCatalog(true))
	if len(got) != 1 || got[0].ID != "model-c" {
		t.Fatalf("explicit refresh returned %+v", got)
	}
	advance(time.Hour)
	putFile(t, cfg.AgyBin+".list", "", 0600)
	if after := agyListing(cfg.GetModelCatalog(true)); !reflect.DeepEqual(after, got) {
		t.Fatalf("empty explicit refresh returned %+v", after)
	}
	release := holdAgyProbes(t, cfg)
	advance(5*time.Hour - time.Nanosecond)
	cfg.GetModelCatalog(false)
	checkProbeCount(t, &cfg.catalogService().agy, cfg.AgyBin, 3)
	advance(time.Nanosecond)
	cfg.GetModelCatalog(false)
	<-release("0")
}

func TestAgyCatalogTTLWithBinaryUpgrade(t *testing.T) {
	cfg, advance := newAgyTTLFixture(t)
	advance(6 * time.Hour)
	putFile(t, cfg.AgyBin, `#!/bin/sh
echo queried >> "$0.calls"
echo 'model-c  Model C'
`, 0700)
	// A warm turn still leaves binary upgrades to the next catalog request.
	if _, _, known := cfg.AgyTurnModel("model-b", ""); !known {
		t.Fatal("turn lost its recorded listing during an upgrade")
	}
	checkProbeCount(t, &cfg.catalogService().agy, cfg.AgyBin, 1)
	if got := agyListing(cfg.GetModelCatalog(false)); len(got) != 1 || got[0].ID != "model-c" {
		t.Fatalf("catalog did not probe the new binary synchronously: %+v", got)
	}
	checkProbeCount(t, &cfg.catalogService().agy, cfg.AgyBin, 2)
}

// Pause after the old CLI has exited but before its listing is published.
// Only channel waits remain when the tests below call synctest.Wait.
func pauseAgyRefresh(t *testing.T, cfg *Config) func() {
	t.Helper()
	release := holdAgyProbes(t, cfg)
	putFile(t, cfg.AgyBin+".list", "model-c  Refreshed label\n", 0600)
	parsed, publish := make(chan struct{}), make(chan struct{})
	d := &cfg.catalogService().agy
	d.discover(false, cfg.AgyBin, "models", func(output string) []ModelOption {
		models := parseAgyModels(output)
		close(parsed)
		<-publish
		return models
	})
	done := release("0")
	select {
	case <-parsed:
	case <-done:
		t.Fatal("background CLI exited without producing a listing")
	}
	resume := sync.OnceFunc(func() {
		close(publish)
		<-done
	})
	t.Cleanup(resume)
	// A duplicate probe must show up in the call count without hanging on the FIFO.
	if err := os.Remove(cfg.AgyBin + ".gate"); err != nil {
		t.Fatal(err)
	}
	return resume
}

func catalogDuringAgyRefresh(t *testing.T, cfg *Config, refresh bool, resume func()) []ModelOption {
	t.Helper()
	result := make(chan []ModelOption, 1)
	go func() { result <- agyListing(cfg.GetModelCatalog(refresh)) }()
	synctest.Wait()
	if len(result) != 0 {
		t.Error("catalog returned before the in-flight refresh completed")
	}
	resume()
	return <-result
}

func TestAgyCatalogTTLUpgradeDuringRefresh(t *testing.T) {
	cfg, advance := newAgyTTLFixture(t)
	advance(6 * time.Hour)
	synctest.Test(t, func(t *testing.T) {
		resume := pauseAgyRefresh(t, cfg)
		putFile(t, cfg.AgyBin, `#!/bin/sh
echo queried >> "$0.calls"
echo 'model-d  Upgraded label'
`, 0700)
		turn := make(chan bool, 1)
		go func() {
			_, _, known := cfg.AgyTurnModel("model-b", "")
			turn <- known
		}()
		synctest.Wait()
		select {
		case known := <-turn:
			if !known {
				t.Error("warm turn lost the cached model")
			}
		default:
			t.Error("warm turn blocked on the in-flight refresh")
		}
		got := catalogDuringAgyRefresh(t, cfg, false, resume)
		if len(got) != 1 || got[0].ID != "model-d" {
			t.Fatalf("catalog did not re-probe the upgraded binary: %+v", got)
		}
		if _, _, known := cfg.AgyTurnModel("model-d", ""); !known {
			t.Fatal("upgraded listing was not cached")
		}
		checkProbeCount(t, &cfg.catalogService().agy, cfg.AgyBin, 3)
	})
}

func TestAgyCatalogTTLExplicitRefreshJoinsPending(t *testing.T) {
	cfg, advance := newAgyTTLFixture(t)
	advance(6 * time.Hour)
	synctest.Test(t, func(t *testing.T) {
		resume := pauseAgyRefresh(t, cfg)
		got := catalogDuringAgyRefresh(t, cfg, true, resume)
		if len(got) != 1 || got[0].ID != "model-c" || got[0].Label != "Refreshed label" {
			t.Fatalf("explicit refresh did not return the in-flight listing: %+v", got)
		}
		checkProbeCount(t, &cfg.catalogService().agy, cfg.AgyBin, 2)
	})
}

func TestPiCatalogHasNoTTL(t *testing.T) {
	home := isolatedEnv(t)
	cfg := Load()
	cfg.PiBin = filepath.Join(home, "pi")
	putFile(t, cfg.PiBin, `#!/bin/sh
echo queried >> "$0.calls"
echo 'local  model-x  32K  8192  no  no'
`, 0700)
	d := &cfg.catalogService().pi
	advance := setDiscoveryClock(d)
	cfg.GetModelCatalog(false)
	advance(24 * time.Hour)
	cfg.GetModelCatalog(false)
	checkProbeCount(t, d, cfg.PiBin, 1)
}

const agyFixtureModels = "fixture-model-high  Fixture model (High)\nfixture-model-low  Fixture model (Low)\n"

// After a restart nothing is recorded for agy until a catalog request. The
// first agy turn then probes once, concurrent turns share that probe, and later
// turns use the recorded list.
func TestAgyTurnModelProbesAColdCacheOnce(t *testing.T) {
	sleepBin := lookPathBeforeIsolation(t, "sleep")
	isolatedEnv(t)
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	cfg := Load()
	cfg.AgyBin = filepath.Join(dir, "agy")
	writeExecutable(t, cfg.AgyBin, "#!/bin/sh\n[ \"$1\" = models ] || exit 2\necho queried >> "+calls+
		"\n"+sleepBin+" 0.2\nprintf '"+strings.ReplaceAll(agyFixtureModels, "\n", "\\n")+"'\n", time.Unix(1_700_000_000, 0))

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if model, effort, known := cfg.AgyTurnModel("fixture-model-high", "low"); model != "fixture-model-low" || effort != "" || !known {
				t.Errorf("cold AgyTurnModel = (%q, %q, %v)", model, effort, known)
			}
		})
	}
	wg.Wait()
	if model, _, known := cfg.AgyTurnModel("custom-model", "low"); model != "custom-model" || known {
		t.Fatalf("unlisted model = (%q, %v)", model, known)
	}
	if data, _ := os.ReadFile(calls); string(data) != "queried\n" {
		t.Fatalf("agy models ran %q, want once", data)
	}
	if !cfg.IsKnownAgyModel("fixture-model-low") {
		t.Fatal("the turn probe must fill the shared agy cache")
	}
}

// The startup prefetch records a listing, but an empty one is not recorded, so
// a fixture or a CLI that lists models later is still probed by the next
// caller, including one that waited for the prefetch.
func TestAgyPrefetchRecordsOnlyAListing(t *testing.T) {
	sleepBin, catBin := lookPathBeforeIsolation(t, "sleep"), lookPathBeforeIsolation(t, "cat")
	isolatedEnv(t)
	dir := t.TempDir()
	calls, started, release, listing := filepath.Join(dir, "calls"), filepath.Join(dir, "started"),
		filepath.Join(dir, "release"), filepath.Join(dir, "models.txt")
	cfg := Load()
	cfg.AgyBin = filepath.Join(dir, "agy")
	// The listing counts only if it existed when the probe started.
	writeExecutable(t, cfg.AgyBin, "#!/bin/sh\n[ \"$1\" = models ] || exit 2\necho queried >> "+calls+"\n"+
		"ready=no\n[ -e "+listing+" ] && ready=yes\n: > "+started+"\n"+
		"while [ ! -e "+release+" ]; do "+sleepBin+" 0.02; done\n[ $ready = yes ] && "+catBin+" "+listing+"\nexit 0\n",
		time.Unix(1_700_000_000, 0))
	agy := &cfg.catalogService().agy
	waitFor := func(path string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(path); err == nil {
				return
			}
		}
		t.Fatalf("%s never appeared", path)
	}

	// An empty prefetch with a turn waiting on it: the turn probes again.
	prefetched := make(chan struct{})
	go func() {
		agy.prefetch(cfg.AgyBin, "models", parseAgyModels)
		close(prefetched)
	}()
	waitFor(started)
	turn := make(chan bool, 1)
	go func() {
		_, _, known := cfg.AgyTurnModel("fixture-model-high", "low")
		turn <- known
	}()
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(listing, []byte(agyFixtureModels), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	<-prefetched
	if !<-turn {
		t.Fatal("a turn that waited for an empty prefetch must probe again")
	}
	if data, _ := os.ReadFile(calls); string(data) != "queried\nqueried\n" {
		t.Fatalf("agy models ran %q, want twice", data)
	}

	// A recorded listing stops later prefetches and turns from running agy.
	agy.prefetch(cfg.AgyBin, "models", parseAgyModels)
	cfg.AgyTurnModel("fixture-model-high", "low")
	if data, _ := os.ReadFile(calls); string(data) != "queried\nqueried\n" {
		t.Fatalf("agy models ran %q after the listing was recorded", data)
	}
}
