package config

import (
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
