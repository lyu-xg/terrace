package config

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type ModelOption struct {
	ID            string            `json:"id"`
	Label         string            `json:"label"`
	ContextWindow int               `json:"context_window,omitempty"`
	Efforts       []string          `json:"efforts,omitempty"`
	DefaultEffort string            `json:"default_effort,omitempty"`
	EffortModels  map[string]string `json:"effort_models,omitempty"`
}

// MarshalJSON preserves the distinction between nil Efforts (omitted: fall back
// to driver defaults) and an explicit empty slice []string{} (emitted as []:
// model supports no effort choices).
func (m ModelOption) MarshalJSON() ([]byte, error) {
	type wire struct {
		ID            string            `json:"id"`
		Label         string            `json:"label"`
		ContextWindow int               `json:"context_window,omitempty"`
		Efforts       *[]string         `json:"efforts,omitempty"`
		DefaultEffort string            `json:"default_effort,omitempty"`
		EffortModels  map[string]string `json:"effort_models,omitempty"`
	}
	w := wire{
		ID:            m.ID,
		Label:         m.Label,
		ContextWindow: m.ContextWindow,
		DefaultEffort: m.DefaultEffort,
		EffortModels:  m.EffortModels,
	}
	if m.Efforts != nil {
		efforts := m.Efforts
		w.Efforts = &efforts
	}
	return json.Marshal(w)
}

// MatchesID reports whether target matches this model's canonical ID or any
// underlying grouped effort-variant model ID (case-insensitively).
func (m ModelOption) MatchesID(target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return m.ID == ""
	}
	if m.ID != "" && strings.EqualFold(m.ID, target) {
		return true
	}
	for _, variantID := range m.EffortModels {
		if variantID != "" && strings.EqualFold(variantID, target) {
			return true
		}
	}
	return false
}

// BridgeEffortModels preserves grouped variants omitted from the flat model list.
func BridgeEffortModels(models []ModelOption) map[string]map[string]string {
	var groups map[string]map[string]string
	for _, m := range models {
		if m.ID != "" && len(m.EffortModels) > 0 {
			if groups == nil {
				groups = make(map[string]map[string]string)
			}
			groups[m.ID] = maps.Clone(m.EffortModels)
		}
	}
	return groups
}

type DriverOption struct {
	CatalogCold     bool          `json:"-"` // No authoritative local model listing yet.
	ReadOnlySandbox string        `json:"read_only_sandbox,omitempty"`
	ID              string        `json:"id"`
	Label           string        `json:"label"`
	Available       bool          `json:"available"`
	Models          []ModelOption `json:"models"`
	Efforts         []string      `json:"efforts"`
}

type CatalogDefaults struct {
	CoordinatorDriver string `json:"coordinator_driver"`
	CoordinatorModel  string `json:"coordinator_model"`
	WorkerDriver      string `json:"worker_driver"`
	WorkerModel       string `json:"worker_model"`
	CoordinatorEffort string `json:"coordinator_effort,omitempty"`
	WorkerEffort      string `json:"worker_effort,omitempty"`
}

type ModelCatalog struct {
	Drivers  []DriverOption  `json:"drivers"`
	Defaults CatalogDefaults `json:"defaults"`
}

// SupportedModelEfforts resolves valid effort tiers for driver+model directly
// against a fetched ModelCatalog (for remote clients validating against a
// server's catalog rather than local host files).
func (c ModelCatalog) SupportedModelEfforts(driver, modelName string) []string {
	for _, drv := range c.Drivers {
		if drv.ID != driver {
			continue
		}
		trimmed := strings.TrimSpace(modelName)
		if trimmed != "" {
			for _, m := range drv.Models {
				if m.MatchesID(trimmed) {
					if m.Efforts != nil {
						return slices.Clone(m.Efforts)
					}
					return slices.Clone(drv.Efforts)
				}
			}
		}
		return slices.Clone(drv.Efforts)
	}
	// A server can intentionally omit a driver. Never consult the client's
	// local CLI or model cache to fill in a missing server option.
	return nil
}

// IsValidModelEffort reports whether effort is valid for driver+model within c.
func (c ModelCatalog) IsValidModelEffort(driver, modelName, effort string) bool {
	if effort == "" {
		return true
	}
	return slices.Contains(c.SupportedModelEfforts(driver, modelName), effort)
}

var agyEffortOrder = []string{"low", "medium", "high", "xhigh", "max", "ultra"}
var agyDefaultEffortPreference = []string{"high", "medium", "xhigh", "low", "max", "ultra"}

var codexFallbackModels = []ModelOption{
	{ID: "gpt-5.4", Label: "GPT-5.4", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "gpt-5.4-mini", Label: "GPT-5.4 Mini", Efforts: []string{"low", "medium", "high", "xhigh"}},
	{ID: "gpt-5.3-codex", Label: "GPT-5.3 Codex", Efforts: []string{"low", "medium", "high", "xhigh"}},
	{ID: "gpt-5.2-codex", Label: "GPT-5.2 Codex", Efforts: []string{"low", "medium", "high", "xhigh"}},
	{ID: "o3", Label: "o3", Efforts: []string{"low", "medium", "high"}},
}

var piFallbackModels = []ModelOption{
	{ID: "openrouter/anthropic/claude-sonnet-4.6", Label: "Claude Sonnet 4.6 (OpenRouter)", Efforts: []string{"minimal", "low", "medium", "high", "xhigh", "max"}},
	{ID: "openrouter/openai/gpt-5.4", Label: "GPT-5.4 (OpenRouter)", Efforts: []string{"minimal", "low", "medium", "high", "xhigh", "max"}},
	{ID: "anthropic/claude-sonnet-4-6", Label: "Claude Sonnet 4.6 (Anthropic)", Efforts: []string{"minimal", "low", "medium", "high", "xhigh", "max"}},
	{ID: "openai/gpt-5.4", Label: "GPT-5.4 (OpenAI)", Efforts: []string{"minimal", "low", "medium", "high", "xhigh", "max"}},
	{ID: "openai-codex/gpt-5.4", Label: "GPT-5.4", Efforts: []string{"minimal", "low", "medium", "high", "xhigh", "max"}},
}

// CatalogService caches model discovery by binary and Pi provider configuration.
// The server-side agy listing can also change independently of local files.
// It is safe to use from concurrent requests.
type CatalogService struct {
	cfg    *Config
	agy    modelDiscovery
	codex  codexCacheDiscovery
	claude claudeAliasDiscovery
	pi     modelDiscovery
}

func NewCatalogService(cfg *Config) *CatalogService {
	return &CatalogService{
		cfg: cfg,
		agy: modelDiscovery{ttl: 6 * time.Hour},
		pi:  modelDiscovery{pi: true},
	}
}

func (cfg *Config) catalogService() *CatalogService {
	cfg.catalogOnce.Do(func() { cfg.catalog = NewCatalogService(cfg) })
	return cfg.catalog
}

func (cfg *Config) GetModelCatalog(refresh bool) ModelCatalog {
	return cfg.catalogService().GetModelCatalog(refresh)
}

// ModelCatalogDefaults returns GetModelCatalog(false).Defaults without
// running any CLI's model listing.
func (cfg *Config) ModelCatalogDefaults() CatalogDefaults {
	return cfg.catalogService().Defaults()
}

func (cfg *Config) IsDriverAvailable(driver string) bool {
	if cfg.IsDriverDisabled(driver) {
		return false
	}
	switch driver {
	case "agy":
		return IsExecutable(cfg.AgyBin)
	case "codex":
		return IsExecutable(cfg.CodexBin)
	case "claude":
		return IsExecutable(cfg.ClaudeBin)
	case "pi":
		return IsExecutable(cfg.PiBin)
	default:
		return false
	}
}

func (cfg *Config) DefaultModelForDriver(driver string) string {
	return cfg.catalogService().DefaultModelForDriver(driver)
}

// IsValidModelEffort reports whether effort is valid for driver+model. Empty
// effort (CLI default) is always accepted.
func (cfg *Config) IsValidModelEffort(driver, modelName, effort string) bool {
	if cfg == nil {
		return IsValidModelEffort(driver, modelName, effort)
	}
	return cfg.catalogService().IsValidModelEffort(driver, modelName, effort)
}

// ResolveAgyModelVariant resolves an agy grouped model + effort into the exact
// underlying variant model ID and effort flag (omitting contradictory --effort).
func (cfg *Config) ResolveAgyModelVariant(modelName, effort string) (string, string) {
	if cfg == nil {
		return resolveAgyModelVariantFromList(modelName, effort, nil)
	}
	return cfg.catalogService().ResolveAgyModelVariant(modelName, effort)
}

// AgyTurnModel resolves an agy model and effort for starting a turn and
// reports whether agy listed the resolved model. When nothing is recorded for
// agy yet, as after a restart before any catalog request, it waits for the
// probe in flight or runs one; concurrent turns share it, and it times out
// after 15 s. Later calls use the recorded list while it refreshes.
func (cfg *Config) AgyTurnModel(modelName, effort string) (resolved, resolvedEffort string, known bool) {
	if cfg == nil || cfg.IsDriverDisabled("agy") {
		resolved, resolvedEffort = resolveAgyModelVariantFromList(modelName, effort, nil)
		return resolved, resolvedEffort, false
	}
	models := cfg.catalogService().agy.ensure(cfg.AgyBin, "models", parseAgyModels)
	resolved, resolvedEffort = resolveAgyModelVariantFromList(modelName, effort, models)
	known = strings.TrimSpace(resolved) != "" && slices.ContainsFunc(models, func(m ModelOption) bool {
		return m.MatchesID(resolved)
	})
	return resolved, resolvedEffort, known
}

// PrefetchAgyModels lists agy's models in the background so the first agy
// turn and the first catalog request need not wait for it. An empty listing
// is not recorded: the next caller probes again.
func (cfg *Config) PrefetchAgyModels() {
	if cfg == nil || !cfg.IsDriverAvailable("agy") {
		return
	}
	go cfg.catalogService().agy.prefetch(cfg.AgyBin, "models", parseAgyModels)
}

// IsKnownAgyModel checks already discovered agy models. It never starts a CLI
// probe while handling a failed CLI launch.
func (cfg *Config) IsKnownAgyModel(modelID string) bool {
	if cfg == nil || strings.TrimSpace(modelID) == "" {
		return false
	}
	return slices.ContainsFunc(cfg.catalogService().agy.cached(), func(m ModelOption) bool {
		return m.MatchesID(modelID)
	})
}

func (s *CatalogService) IsDriverAvailable(driver string) bool {
	return s.cfg.IsDriverAvailable(driver)
}

func (s *CatalogService) DefaultModelForDriver(driver string) string {
	if !s.IsDriverAvailable(driver) {
		return ""
	}
	if driver == "codex" {
		return defaultModel(driver, s.codex.load(false))
	}
	return defaultModel(driver, nil)
}

// catalogDriverOrder is the order of ModelCatalog.Drivers.
var catalogDriverOrder = []string{"claude", "codex", "pi", "agy"}

func CatalogDriverOrder() []string { return slices.Clone(catalogDriverOrder) }

// HasCatalogModel checks the listed models of one installed driver, including
// grouped variants. Validating a saved default must not probe unrelated CLIs.
func (cfg *Config) HasCatalogModel(driver, id string) bool {
	if !cfg.IsDriverAvailable(driver) {
		return false
	}
	if id == "" {
		return true
	}
	models := cfg.catalogService().listedModels(driver, false)
	return slices.ContainsFunc(models, func(m ModelOption) bool { return m.MatchesID(id) })
}

// AllowsSavedModel checks a previously validated instance default without
// launching a CLI. A cold agy or Pi cache cannot disprove membership. Pi's
// built-in list supplies effort metadata, but is not an exhaustive model list.
func (cfg *Config) AllowsSavedModel(driver, id string) bool {
	if !cfg.IsDriverAvailable(driver) {
		return false
	}
	if id == "" {
		return true
	}
	s := cfg.catalogService()
	var models []ModelOption
	switch driver {
	case "agy":
		models = s.agy.cached()
	case "pi":
		models = s.pi.cached()
	default:
		// Claude and Codex read local files only.
		return cfg.HasCatalogModel(driver, id)
	}
	return len(models) == 0 || slices.ContainsFunc(models, func(m ModelOption) bool { return m.MatchesID(id) })
}

// ValidateWorkerModel checks an explicit worker choice without launching a CLI.
// Picker fallbacks provide effort hints but cannot establish membership.
func (cfg *Config) ValidateWorkerModel(driver, id string) error {
	if cfg.IsDriverDisabled(driver) {
		return fmt.Errorf("driver %q is disabled", driver)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	s := cfg.catalogService()
	lookup := id
	var models []ModelOption
	switch driver {
	case "pi":
		models = s.pi.cached()
	case "agy":
		models = s.agy.cached()
	case "codex":
		// The local cache also contains valid slugs hidden from the picker.
		models = s.codex.loadAll(false)
	case "claude":
		if VersionedClaudeModel(id) {
			return nil
		}
		lookup = claudeStripContextSuffix(id)
		models = claudeModelOptions(s.claude.cached())
	}
	if len(models) == 0 || slices.ContainsFunc(models, func(m ModelOption) bool { return m.MatchesID(lookup) }) {
		return nil
	}
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	return fmt.Errorf("unknown model %q for driver %q (valid models: %s)", id, driver, strings.Join(ids, ", "))
}

// ListedModels discovers models only for the requested CLI.
func (cfg *Config) ListedModels(driver string) []ModelOption {
	return cfg.catalogService().listedModels(driver, false)
}

func (s *CatalogService) listedModels(driver string, refresh bool) []ModelOption {
	if s.cfg.IsDriverDisabled(driver) {
		return nil
	}
	switch driver {
	case "claude":
		return claudeModelOptions(s.claude.load(s.cfg.ClaudeBin))
	case "codex":
		return listedCodexModels(s.codex.load(refresh))
	case "pi":
		if s.IsDriverAvailable(driver) {
			if models := s.pi.discover(refresh, s.cfg.PiBin, "--list-models", parsePiModels); len(models) > 0 {
				return models
			}
		}
		return piFallbackModels
	case "agy":
		if s.IsDriverAvailable(driver) {
			return s.agy.discover(refresh, s.cfg.AgyBin, "models", parseAgyModels)
		}
	}
	return nil
}

func listedCodexModels(discovered []ModelOption) []ModelOption {
	if len(discovered) == 0 {
		return codexFallbackModels
	}
	return discovered
}

func (s *CatalogService) GetModelCatalog(refresh bool) ModelCatalog {
	var codex []ModelOption
	drivers := s.driverOptions(func(id string) ([]ModelOption, bool) {
		if id == "codex" {
			codex = s.codex.load(refresh)
			return listedCodexModels(codex), false
		}
		return s.listedModels(id, refresh), false
	})
	return ModelCatalog{Drivers: drivers, Defaults: s.defaults(codex)}
}

// CachedDrivers uses the last model listings and built-in defaults. Inventory
// reads must never execute a CLI or scan a binary to populate a cold cache.
func (cfg *Config) CachedDrivers() []DriverOption {
	s := cfg.catalogService()
	return s.driverOptions(func(id string) ([]ModelOption, bool) {
		switch id {
		case "claude":
			return claudeModelOptions(s.claude.cached()), false
		case "codex":
			s.codex.mu.Lock()
			defer s.codex.mu.Unlock()
			return listedCodexModels(s.codex.models), len(s.codex.models) == 0
		case "pi":
			if models := s.pi.cached(); len(models) > 0 {
				return models, false
			}
			return piFallbackModels, true
		case "agy":
			models := s.agy.cached()
			return models, len(models) == 0
		}
		return nil, true
	})
}

func (s *CatalogService) driverOptions(list func(string) ([]ModelOption, bool)) []DriverOption {
	labels := map[string]string{
		"claude": "Claude Code CLI", "codex": "OpenAI Codex CLI",
		"pi": "Pi (OpenRouter / Multi-Provider)", "agy": "Antigravity (agy)",
	}
	drivers := make([]DriverOption, 0, len(labels))
	for _, id := range s.cfg.EnabledDriverOrder() {
		models, cold := list(id)
		drivers = append(drivers, DriverOption{
			ID: id, Label: labels[id], Available: s.IsDriverAvailable(id),
			Models: withCLIDefault(id, models), Efforts: SupportedEfforts(id), CatalogCold: cold,
		})
	}
	return drivers
}

// Defaults picks the runtimes a new project gets when it names none. It needs
// only which binaries are installed and the Codex models cache. Instance
// overrides are applied by the server after validating the selected role.
func (s *CatalogService) Defaults() CatalogDefaults {
	if s.cfg.IsDriverDisabled("codex") {
		return s.defaults(nil)
	}
	return s.defaults(s.codex.load(false))
}

func (s *CatalogService) defaults(codexDiscovered []ModelOption) CatalogDefaults {
	// The coordinator gets the first installed driver in catalog order.
	i := slices.IndexFunc(catalogDriverOrder, s.IsDriverAvailable)
	if i < 0 {
		return CatalogDefaults{}
	}
	coordDriver, workerDriver := catalogDriverOrder[i], catalogDriverOrder[i]
	if s.IsDriverAvailable("codex") {
		workerDriver = "codex"
	}
	return CatalogDefaults{
		CoordinatorDriver: coordDriver,
		CoordinatorModel:  defaultModel(coordDriver, codexDiscovered),
		WorkerDriver:      workerDriver,
		WorkerModel:       defaultModel(workerDriver, codexDiscovered),
	}
}

var driverEfforts = map[string][]string{
	"agy":    {"low", "medium", "high", "xhigh", "max", "ultra"},
	"codex":  {"low", "medium", "high", "xhigh", "max", "ultra"},
	"claude": {"low", "medium", "high", "xhigh", "max"},
	"pi":     {"minimal", "low", "medium", "high", "xhigh", "max"},
}

// SupportedEfforts returns the reasoning effort tiers accepted by a driver CLI.
func SupportedEfforts(driver string) []string {
	list, ok := driverEfforts[driver]
	if !ok || len(list) == 0 {
		return []string{}
	}
	return slices.Clone(list)
}

// AllSupportedEfforts returns a copy of the per-driver reasoning effort map.
func AllSupportedEfforts() map[string][]string {
	out := make(map[string][]string, len(driverEfforts))
	for id := range driverEfforts {
		out[id] = SupportedEfforts(id)
	}
	return out
}

// IsValidEffort reports whether effort is either empty (driver default) or a
// supported tier for the given driver.
func IsValidEffort(driver, effort string) bool {
	if effort == "" {
		return true
	}
	return slices.Contains(driverEfforts[driver], effort)
}

func (s *CatalogService) cachedModelsForDriver(driver string) []ModelOption {
	if s.cfg.IsDriverDisabled(driver) {
		return nil
	}
	switch driver {
	case "agy":
		return s.agy.cached()
	case "codex":
		if models := s.codex.loadAll(false); len(models) > 0 {
			return models
		}
		return codexFallbackModels
	case "pi":
		if models := s.pi.cached(); len(models) > 0 {
			return models
		}
		return piFallbackModels
	default:
		return nil
	}
}

func (s *CatalogService) SupportedModelEfforts(driver, modelName string) []string {
	if s.cfg.IsDriverDisabled(driver) {
		return nil
	}
	if driver == "claude" {
		return supportedClaudeModelEfforts(modelName, func() claudeAliasDefaults {
			return s.claude.load(s.cfg.ClaudeBin)
		})
	}
	return supportedModelEffortsFromList(driver, modelName, s.cachedModelsForDriver(driver))
}

func (s *CatalogService) IsValidModelEffort(driver, modelName, effort string) bool {
	if effort == "" {
		return true
	}
	return slices.Contains(s.SupportedModelEfforts(driver, modelName), effort)
}

func (s *CatalogService) ResolveAgyModelVariant(modelName, effort string) (string, string) {
	return resolveAgyModelVariantFromList(modelName, effort, s.cachedModelsForDriver("agy"))
}

// SupportedModelEfforts returns the supported effort tiers for driver+model
// using local cache / static model metadata (without spawning CLI binaries).
func SupportedModelEfforts(driver, modelName string) []string {
	var models []ModelOption
	switch driver {
	case "codex":
		if cached := localCodexCache.loadAll(false); len(cached) > 0 {
			models = cached
		} else {
			models = codexFallbackModels
		}
	case "claude":
		return supportedClaudeModelEfforts(modelName, func() claudeAliasDefaults {
			return localClaudeAliases.load(resolveCLI(userHomeDir(), "CLAUDE_BIN", "claude"))
		})
	case "pi":
		models = piFallbackModels
	}
	return supportedModelEffortsFromList(driver, modelName, models)
}

// IsValidModelEffort validates effort against the specific model's known
// capabilities, falling back to driver-wide efforts for CLI default or
// unlisted custom models.
func IsValidModelEffort(driver, modelName, effort string) bool {
	if effort == "" {
		return true
	}
	return slices.Contains(SupportedModelEfforts(driver, modelName), effort)
}

func supportedModelEffortsFromList(driver, modelName string, models []ModelOption) []string {
	if _, ok := driverEfforts[driver]; !ok {
		return []string{}
	}
	trimmed := strings.TrimSpace(modelName)
	if trimmed == "" {
		return SupportedEfforts(driver)
	}
	for _, m := range models {
		if m.MatchesID(trimmed) {
			if m.Efforts != nil {
				return slices.Clone(m.Efforts)
			}
			return SupportedEfforts(driver)
		}
	}
	return SupportedEfforts(driver)
}

func resolveAgyModelVariantFromList(modelName, effort string, models []ModelOption) (string, string) {
	trimmedModel := strings.TrimSpace(modelName)
	trimmedEffort := strings.ToLower(strings.TrimSpace(effort))
	if trimmedModel == "" {
		return "", trimmedEffort
	}
	for _, m := range models {
		if len(m.EffortModels) == 0 || !m.MatchesID(trimmedModel) {
			continue
		}
		if trimmedEffort != "" {
			if target, ok := m.EffortModels[trimmedEffort]; ok {
				return target, ""
			}
		}
		return trimmedModel, ""
	}
	return trimmedModel, trimmedEffort
}

// EstimateContextWindow uses an already discovered Pi listing when possible.
// Estimating a window during a turn must never start a CLI probe.
func (cfg *Config) EstimateContextWindow(driver, modelName string) int {
	if driver == "pi" && modelName != "" {
		d := &cfg.catalogService().pi
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, m := range d.models {
			if m.ContextWindow > 0 && m.MatchesID(modelName) {
				return m.ContextWindow
			}
		}
	}
	return EstimateContextWindow(driver, modelName)
}

// EstimateContextWindow returns a sensible prompt context window estimate (in
// tokens) when the underlying CLI does not report one explicitly.
func EstimateContextWindow(driver, modelName string) int {
	m := strings.ToLower(strings.TrimSpace(modelName))
	driver = strings.ToLower(strings.TrimSpace(driver))
	if strings.Contains(m, "[1m]") {
		return 1_000_000
	}
	if driver == "pi" {
		id := m[strings.LastIndexByte(m, '/')+1:]
		k3 := piK3.MatchString(id)
		switch {
		case id == "kimi-for-coding-highspeed", strings.HasPrefix(id, "kimi-k2"), k3 && strings.Contains(id, "-256k"):
			return 262_144
		case id == "kimi-for-coding", k3:
			return 1_000_000
		}
	}
	if strings.Contains(m, "gemini") {
		return 1_000_000
	}
	if match := gptVersionRE.FindStringSubmatch(m); match != nil {
		major, _ := strconv.Atoi(match[1])
		minor, _ := strconv.Atoi(match[2])
		if major > 5 || (major == 5 && minor >= 4) {
			return 1_000_000
		}
		return 200_000
	}
	if spec, ok := parseClaudeModelID(m); ok {
		major, _ := strconv.Atoi(spec.major)
		minor, _ := strconv.Atoi(spec.minor)
		if (spec.family == "opus" || spec.family == "sonnet") && (major > 4 || (major == 4 && minor >= 6)) {
			return 1_000_000
		}
		return 200_000
	}
	switch {
	case strings.Contains(m, "claude"), strings.Contains(m, "opus"),
		strings.Contains(m, "sonnet"), strings.Contains(m, "haiku"):
		return 200_000
	case strings.Contains(m, "o3"), strings.Contains(m, "o4"),
		strings.Contains(m, "gpt-oss"):
		return 200_000
	}
	switch driver {
	case "agy", "codex":
		return 1_000_000
	default:
		return 200_000
	}
}

func cloneModelOptions(models []ModelOption) []ModelOption {
	if len(models) == 0 {
		return nil
	}
	out := make([]ModelOption, len(models))
	for i, m := range models {
		out[i] = ModelOption{
			ID:            m.ID,
			Label:         m.Label,
			ContextWindow: m.ContextWindow,
			DefaultEffort: m.DefaultEffort,
		}
		if m.Efforts != nil {
			out[i].Efforts = slices.Clone(m.Efforts)
		}
		if len(m.EffortModels) > 0 {
			out[i].EffortModels = maps.Clone(m.EffortModels)
		}
	}
	return out
}

func withCLIDefault(driver string, models []ModelOption) []ModelOption {
	out := make([]ModelOption, 0, len(models)+1)
	out = append(out, ModelOption{Label: "CLI default", Efforts: SupportedEfforts(driver)})
	out = append(out, cloneModelOptions(models)...)
	return out
}

func defaultModel(driver string, discovered []ModelOption) string {
	switch driver {
	case "codex":
		if len(discovered) == 0 {
			return ""
		}
		for _, preferred := range []string{"gpt-5.4", "gpt-5.3-codex", "gpt-5.2-codex"} {
			if slices.ContainsFunc(discovered, func(m ModelOption) bool { return m.MatchesID(preferred) }) {
				return preferred
			}
		}
		return discovered[0].ID
	}
	return ""
}

var piConfigFiles = [...]string{"auth.json", "models.json", "settings.json"}

type discoveryFingerprint struct {
	binary  binaryFingerprint
	piDir   string
	piFiles [len(piConfigFiles)]struct {
		exists  bool
		size    int64
		modTime time.Time
	}
}

func (d *modelDiscovery) fingerprint(bin string) discoveryFingerprint {
	var key discoveryFingerprint
	key.binary, _, _ = fingerprintExecutable(bin)
	if d.pi {
		dir := os.Getenv("PI_CODING_AGENT_DIR")
		if dir == "" {
			dir = "~/.pi/agent"
		}
		key.piDir = ExpandHome(dir)
		// Inspect metadata only. Pi owns the credentials and provider config.
		for i, name := range piConfigFiles {
			if info, err := os.Stat(filepath.Join(key.piDir, name)); err == nil {
				f := &key.piFiles[i]
				f.exists, f.size, f.modTime = true, info.Size(), info.ModTime()
			}
		}
	}
	return key
}

type modelDiscoveryCall struct {
	key    discoveryFingerprint
	done   chan struct{}
	models []ModelOption
	// prefetch marks a startup probe. If it lists nothing, the result is
	// not recorded and callers that waited for it probe again.
	prefetch bool
	empty    bool
}

// modelDiscoveryRetry spaces out probes of a binary whose last probe failed
// or listed nothing, so a broken CLI is not run on every catalog request.
const modelDiscoveryRetry = time.Minute

// A stale listing remains usable, so retry a failed refresh less often.
const modelRefreshRetry = 15 * time.Minute

// modelDiscovery caches a CLI's listing by fingerprint. A nonzero TTL also
// allows a successful listing to be refreshed in the background.
type modelDiscovery struct {
	pi       bool
	ttl      time.Duration
	now      func() time.Time
	mu       sync.Mutex
	models   []ModelOption
	probed   discoveryFingerprint
	probedAt time.Time
	probeOK  bool
	retryAt  time.Time
	pending  *modelDiscoveryCall
}

func (d *modelDiscovery) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *modelDiscovery) cached() []ModelOption {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneModelOptions(d.models)
}

// refreshDue reports whether to revalidate a successful listing under d.mu.
func (d *modelDiscovery) refreshDue() bool {
	if d.ttl == 0 || !d.probeOK || len(d.models) == 0 || d.pending != nil {
		return false
	}
	now := d.clock()
	return now.Sub(d.probedAt) >= d.ttl && !now.Before(d.retryAt)
}

// Reserve the probe under d.mu before returning the stale listing.
func (d *modelDiscovery) refreshIfDueLocked(bin, arg string, parse func(string) []ModelOption) {
	if !d.refreshDue() {
		return
	}
	call := &modelDiscoveryCall{key: d.probed, done: make(chan struct{})}
	d.pending = call
	go d.run(call, bin, arg, parse)
}

func (d *modelDiscovery) discover(refresh bool, bin, arg string, parse func(string) []ModelOption) []ModelOption {
	for {
		fingerprint := d.fingerprint(bin)
		d.mu.Lock()
		if !refresh && fingerprint == d.probed && (d.probeOK || d.clock().Before(d.retryAt)) {
			d.refreshIfDueLocked(bin, arg, parse)
			models := cloneModelOptions(d.models)
			d.mu.Unlock()
			return models
		}
		if call := d.pending; call != nil {
			d.mu.Unlock()
			<-call.done
			if call.key != fingerprint || (call.prefetch && call.empty) {
				continue
			}
			return cloneModelOptions(call.models)
		}
		call := &modelDiscoveryCall{key: fingerprint, done: make(chan struct{})}
		d.pending = call
		d.mu.Unlock()
		return d.run(call, bin, arg, parse)
	}
}

// ensure serves a recorded listing even during a refresh. An empty cache
// can still join a probe in flight.
func (d *modelDiscovery) ensure(bin, arg string, parse func(string) []ModelOption) []ModelOption {
	d.mu.Lock()
	if !d.retryAt.IsZero() && (d.pending == nil || len(d.models) > 0) {
		// Stat only when due, outside the lock. Leave binary changes to
		// catalog requests so a warm turn never probes synchronously.
		if d.refreshDue() {
			d.mu.Unlock()
			fingerprint := d.fingerprint(bin)
			d.mu.Lock()
			if fingerprint == d.probed {
				d.refreshIfDueLocked(bin, arg, parse)
			}
		}
		models := cloneModelOptions(d.models)
		d.mu.Unlock()
		return models
	}
	d.mu.Unlock()
	return d.discover(false, bin, arg, parse)
}

// prefetch probes once if nothing is recorded and no probe is in flight.
func (d *modelDiscovery) prefetch(bin, arg string, parse func(string) []ModelOption) {
	fingerprint := d.fingerprint(bin)
	d.mu.Lock()
	if !d.retryAt.IsZero() || d.pending != nil {
		d.mu.Unlock()
		return
	}
	call := &modelDiscoveryCall{key: fingerprint, done: make(chan struct{}), prefetch: true}
	d.pending = call
	d.mu.Unlock()
	d.run(call, bin, arg, parse)
}

func (d *modelDiscovery) run(call *modelDiscoveryCall, bin, arg string, parse func(string) []ModelOption) (res []ModelOption) {
	var parsed []ModelOption
	defer func() {
		d.mu.Lock()
		// Only a non-empty listing renews the TTL. An empty startup
		// prefetch records nothing, so the first turn can still probe.
		call.empty = len(parsed) == 0
		if !call.prefetch || !call.empty {
			now := d.clock()
			retry := modelDiscoveryRetry
			if !call.empty {
				d.models, d.probeOK = parsed, true
				d.probedAt = now
			} else if call.key != d.probed {
				d.probeOK = false
			} else if d.probeOK && d.ttl > 0 {
				retry = modelRefreshRetry
			}
			d.probed = call.key
			d.retryAt = now.Add(retry)
		}
		call.models = cloneModelOptions(d.models)
		d.pending = nil
		close(call.done)
		res = cloneModelOptions(call.models)
		d.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, arg)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if output, err := cmd.Output(); err == nil {
		parsed = parse(string(output))
	}
	return nil
}

type codexCacheDiscovery struct {
	mu        sync.Mutex
	path      string
	modTime   time.Time
	size      int64
	models    []ModelOption
	allModels []ModelOption
}

var localCodexCache codexCacheDiscovery

func codexModelsCachePath() string {
	if codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); codexHome != "" {
		return filepath.Join(codexHome, "models_cache.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".codex", "models_cache.json")
}

func (c *codexCacheDiscovery) loadBoth(refresh bool) (listed, all []ModelOption) {
	path := codexModelsCachePath()
	if path == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		c.mu.Lock()
		c.path, c.modTime, c.size, c.models, c.allModels = "", time.Time{}, 0, nil, nil
		c.mu.Unlock()
		return nil, nil
	}
	c.mu.Lock()
	if !refresh && c.path == path && c.modTime.Equal(info.ModTime()) && c.size == info.Size() && len(c.allModels) > 0 {
		l := cloneModelOptions(c.models)
		a := cloneModelOptions(c.allModels)
		c.mu.Unlock()
		return l, a
	}
	c.mu.Unlock()

	listed, all = parseCodexModelsCacheFile(path)
	if len(all) == 0 {
		return nil, nil
	}
	c.mu.Lock()
	c.path = path
	c.modTime = info.ModTime()
	c.size = info.Size()
	c.models = listed
	c.allModels = all
	c.mu.Unlock()
	return cloneModelOptions(listed), cloneModelOptions(all)
}

func (c *codexCacheDiscovery) load(refresh bool) []ModelOption {
	listed, _ := c.loadBoth(refresh)
	return listed
}

func (c *codexCacheDiscovery) loadAll(refresh bool) []ModelOption {
	_, all := c.loadBoth(refresh)
	return all
}

type codexModelsCacheFile struct {
	Models []struct {
		Slug                     string `json:"slug"`
		DisplayName              string `json:"display_name"`
		Visibility               string `json:"visibility"`
		DefaultReasoningLevel    string `json:"default_reasoning_level"`
		SupportedReasoningLevels *[]struct {
			Effort string `json:"effort"`
		} `json:"supported_reasoning_levels"`
	} `json:"models"`
}

func parseCodexModelsCacheFile(path string) (listed, all []ModelOption) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	return parseCodexModelsCache(data)
}

func parseCodexModelsCache(data []byte) (listed, all []ModelOption) {
	var parsed codexModelsCacheFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, nil
	}
	listed = make([]ModelOption, 0, len(parsed.Models))
	all = make([]ModelOption, 0, len(parsed.Models))
	seen := make(map[string]bool, len(parsed.Models))
	for _, entry := range parsed.Models {
		slug := strings.TrimSpace(entry.Slug)
		if slug == "" || seen[slug] {
			continue
		}
		label := strings.TrimSpace(entry.DisplayName)
		if label == "" {
			label = slug
		}
		var efforts []string
		if entry.SupportedReasoningLevels != nil {
			levels := *entry.SupportedReasoningLevels
			efforts = make([]string, 0, len(levels))
			seenEffort := make(map[string]bool, len(levels))
			for _, lvl := range levels {
				e := strings.ToLower(strings.TrimSpace(lvl.Effort))
				if e == "" || seenEffort[e] {
					continue
				}
				efforts = append(efforts, e)
				seenEffort[e] = true
			}
		}
		def := strings.ToLower(strings.TrimSpace(entry.DefaultReasoningLevel))
		if def != "" && efforts != nil && !slices.Contains(efforts, def) {
			def = ""
		}
		opt := ModelOption{
			ID:            slug,
			Label:         label,
			Efforts:       efforts,
			DefaultEffort: def,
		}
		all = append(all, opt)
		vis := strings.ToLower(strings.TrimSpace(entry.Visibility))
		if vis == "" || vis == "list" {
			listed = append(listed, opt)
		}
		seen[slug] = true
	}
	return listed, all
}

// claudeProvider detects whether Claude Code is configured for a third-party
// provider via its documented CLAUDE_CODE_USE_* environment variables.
func claudeProvider() string {
	for _, entry := range []struct {
		env      string
		provider string
	}{
		{"CLAUDE_CODE_USE_BEDROCK", "bedrock"},
		{"CLAUDE_CODE_USE_VERTEX", "vertex"},
		{"CLAUDE_CODE_USE_FOUNDRY", "foundry"},
		{"CLAUDE_CODE_USE_MANTLE", "mantle"},
		{"CLAUDE_CODE_USE_ANTHROPIC_AWS", "anthropic_aws"},
		{"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "anthropic_google_cloud"},
		{"CLAUDE_CODE_USE_GATEWAY", "gateway"},
	} {
		if v := strings.TrimSpace(os.Getenv(entry.env)); v != "" && v != "0" && !strings.EqualFold(v, "false") {
			return entry.provider
		}
	}
	return "first_party"
}

type claudeModelSpec struct {
	family string
	major  string
	minor  string
}

func (s claudeModelSpec) version() string {
	if s.minor == "" {
		return s.major
	}
	return s.major + "." + s.minor
}

func (s claudeModelSpec) label() string {
	return "Claude " + claudeFamilyTitle(s.family) + " " + s.version()
}

func claudeFamilyTitle(family string) string {
	family = strings.ToLower(strings.TrimSpace(family))
	if family == "" {
		return ""
	}
	parts := strings.FieldsFunc(family, func(r rune) bool {
		return r == '-' || r == '_'
	})
	if len(parts) == 0 {
		return ""
	}
	for i, part := range parts {
		if part[0] >= 'a' && part[0] <= 'z' {
			parts[i] = strings.ToUpper(part[:1]) + part[1:]
		}
	}
	return strings.Join(parts, " ")
}

func claudeAliasEnvVar(alias string) string {
	alias = strings.ToLower(strings.TrimSpace(alias))
	if !isClaudeAliasKey(alias) {
		return ""
	}
	return "ANTHROPIC_DEFAULT_" + strings.ToUpper(strings.ReplaceAll(alias, "-", "_")) + "_MODEL"
}

func isKnownClaudeAlias(alias string, defaults claudeAliasDefaults) bool {
	return slices.Contains(defaultClaudeAliases[:], alias) || defaults.has(alias)
}

func claudeStripContextSuffix(modelID string) string {
	return strings.TrimSpace(claudeContextSuffixRE.ReplaceAllString(strings.TrimSpace(modelID), ""))
}

// claudeResolveAlias resolves a Claude Code short alias (e.g. "opus", "sonnet",
// "haiku", or any discovered family) to its underlying model ID, respecting
// ANTHROPIC_DEFAULT_*_MODEL overrides first and falling back to the installed
// binary's provider default.
func claudeResolveAlias(alias, provider string, defaults claudeAliasDefaults) string {
	current := alias
	seen := make(map[string]bool, max(len(defaultClaudeAliases), defaults.len()))
	for {
		seen[current] = true
		if envVar := claudeAliasEnvVar(current); envVar != "" {
			if override := strings.TrimSpace(os.Getenv(envVar)); override != "" {
				lowerOverride := strings.ToLower(claudeStripContextSuffix(override))
				if !isKnownClaudeAlias(lowerOverride, defaults) {
					return override
				}
				if !seen[lowerOverride] {
					current = lowerOverride
					continue
				}
				// Self-referential or cyclic override falls back to the initial alias's provider default.
				return defaults.model(alias, provider)
			}
		}
		return defaults.model(current, provider)
	}
}

// VersionedClaudeModel recognizes concrete IDs that Claude Code accepts
// directly, independent of its alias-only picker and environment overrides.
func VersionedClaudeModel(id string) bool {
	id = claudeStripContextSuffix(id)
	if !strings.HasPrefix(id, "claude-") || strings.ContainsAny(id, "/ :@[]") {
		return false
	}
	_, ok := parseClaudeModelID(id)
	return ok
}

func parseClaudeModelID(modelID string) (claudeModelSpec, bool) {
	id := strings.ToLower(strings.TrimSpace(modelID))
	if id == "" {
		return claudeModelSpec{}, false
	}
	if m := claudeVersionedModelRE.FindStringSubmatch(id); m != nil {
		minor := m[3]
		if minor == "0" {
			minor = ""
		}
		return claudeModelSpec{family: m[1], major: m[2], minor: minor}, true
	}
	if m := claudeLegacyModelRE.FindStringSubmatch(id); m != nil {
		minor := m[2]
		if minor == "0" {
			minor = ""
		}
		return claudeModelSpec{family: m[3], major: m[1], minor: minor}, true
	}
	return claudeModelSpec{}, false
}

func claudeModelLabel(alias, resolvedModelID string) string {
	if spec, ok := parseClaudeModelID(resolvedModelID); ok {
		return spec.label()
	}
	if title := claudeFamilyTitle(alias); title != "" {
		return "Claude " + title
	}
	return alias
}

// claudeModelEfforts encodes known per-model effort capabilities using version
// ranges; newer versions and unrecognized families inherit the driver's full
// tier list.
func claudeModelEfforts(modelID string) ([]string, bool) {
	spec, ok := parseClaudeModelID(modelID)
	if !ok {
		return nil, false
	}
	major, err := strconv.Atoi(spec.major)
	if err != nil {
		return nil, false
	}
	minor := 0
	if spec.minor != "" {
		minor, err = strconv.Atoi(spec.minor)
		if err != nil {
			return nil, false
		}
	}
	switch spec.family {
	case "haiku":
		if major <= 3 || (major == 4 && minor <= 5) {
			return []string{}, true
		}
	case "sonnet", "opus":
		if major <= 3 || (major == 4 && minor <= 5) {
			return []string{}, true
		}
		if major == 4 && minor == 6 {
			return []string{"low", "medium", "high", "max"}, true
		}
	}
	return nil, false
}

func supportedClaudeModelEfforts(modelID string, loadDefaults func() claudeAliasDefaults) []string {
	if alias := strings.ToLower(claudeStripContextSuffix(modelID)); alias != "" && !strings.HasPrefix(alias, "claude-") && isClaudeAliasKey(alias) {
		defaults := loadDefaults()
		if isKnownClaudeAlias(alias, defaults) {
			modelID = claudeResolveAlias(alias, claudeProvider(), defaults)
		}
	}
	if efforts, known := claudeModelEfforts(modelID); known {
		return efforts
	}
	return SupportedEfforts("claude")
}

func claudeModelOptions(defaults claudeAliasDefaults) []ModelOption {
	aliases := defaults.aliases()
	models := make([]ModelOption, 0, len(aliases))
	provider := claudeProvider()
	for _, alias := range aliases {
		resolved := claudeResolveAlias(alias, provider, defaults)
		efforts, known := claudeModelEfforts(resolved)
		if !known {
			efforts = SupportedEfforts("claude")
		}
		models = append(models, ModelOption{
			ID:      alias,
			Label:   claudeModelLabel(alias, resolved),
			Efforts: efforts,
		})
	}
	return models
}

var (
	ansiEscape             = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	agyModelLine           = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)(?:\t+|[ \t]{2,})(.+)$`)
	agyEffortTag           = regexp.MustCompile(`(?i)\s*\((low|medium|high|xhigh|max|ultra)\)`)
	multiSpace             = regexp.MustCompile(`\s{2,}`)
	piColumns              = regexp.MustCompile(`\t+| {2,}`)
	piTokenCount           = regexp.MustCompile(`^\d+(?:\.\d+)?[KM]?$`)
	piK3                   = regexp.MustCompile(`^(?:kimi-)?k3(?:$|[.:-])`)
	gptVersionRE           = regexp.MustCompile(`(?:^|[^a-z0-9])gpt-(\d+)(?:\.(\d+))?(?:$|[^0-9])`)
	claudeVersionedModelRE = regexp.MustCompile(`(?:^|[./:])claude-([a-z]+)-([1-9]\d?)(?:[.-](\d{1,2}))?(?:$|[-@:\[/])`)
	claudeLegacyModelRE    = regexp.MustCompile(`(?:^|[./:])claude-([1-9]\d?)(?:[.-](\d{1,2}))?-([a-z]+)(?:$|[-@:\[/])`)
	claudeContextSuffixRE  = regexp.MustCompile(`(?i)\[\d+[km]\]$`)
)

func splitAgyEffortVariant(id, label string) (baseID, baseLabel, tier string, ok bool) {
	lowerID := strings.ToLower(id)
	for _, candidate := range agyEffortOrder {
		suffix := "-" + candidate
		if !strings.HasSuffix(lowerID, suffix) || len(id) <= len(suffix) {
			continue
		}
		loc := agyEffortTag.FindStringSubmatchIndex(label)
		if loc == nil {
			return "", "", "", false
		}
		tagTier := strings.ToLower(label[loc[2]:loc[3]])
		if tagTier != candidate {
			return "", "", "", false
		}
		cleaned := strings.TrimSpace(label[:loc[0]] + label[loc[1]:])
		cleaned = multiSpace.ReplaceAllString(cleaned, " ")
		if cleaned == "" {
			return "", "", "", false
		}
		return id[:len(id)-len(suffix)], cleaned, candidate, true
	}
	return "", "", "", false
}

func groupAgyModels(raw []ModelOption) []ModelOption {
	type agyGroup struct {
		baseID    string
		baseLabel string
		variants  map[string]ModelOption
		rawOrder  []ModelOption
	}
	type slot struct {
		group      *agyGroup
		standalone *ModelOption
	}

	var slots []slot
	groups := make(map[string]*agyGroup)
	for _, item := range raw {
		baseID, baseLabel, tier, ok := splitAgyEffortVariant(item.ID, item.Label)
		if !ok {
			copyItem := ModelOption{ID: item.ID, Label: item.Label, Efforts: []string{}}
			slots = append(slots, slot{standalone: &copyItem})
			continue
		}
		key := strings.ToLower(baseID)
		g := groups[key]
		if g == nil {
			g = &agyGroup{
				baseID:    baseID,
				baseLabel: baseLabel,
				variants:  make(map[string]ModelOption),
			}
			groups[key] = g
			slots = append(slots, slot{group: g})
		}
		if _, exists := g.variants[tier]; !exists {
			g.variants[tier] = item
			g.rawOrder = append(g.rawOrder, item)
		}
	}

	out := make([]ModelOption, 0, len(slots))
	for _, s := range slots {
		if s.standalone != nil {
			out = append(out, *s.standalone)
			continue
		}
		g := s.group
		if len(g.variants) < 2 {
			only := g.rawOrder[0]
			out = append(out, ModelOption{ID: only.ID, Label: only.Label, Efforts: []string{}})
			continue
		}
		efforts := make([]string, 0, len(g.variants))
		effortModels := make(map[string]string, len(g.variants))
		for _, tier := range agyEffortOrder {
			if v, ok := g.variants[tier]; ok {
				efforts = append(efforts, tier)
				effortModels[tier] = v.ID
			}
		}
		defEffort := efforts[0]
		for _, preferred := range agyDefaultEffortPreference {
			if _, ok := effortModels[preferred]; ok {
				defEffort = preferred
				break
			}
		}
		out = append(out, ModelOption{
			ID:            effortModels[defEffort],
			Label:         g.baseLabel,
			Efforts:       efforts,
			DefaultEffort: defEffort,
			EffortModels:  effortModels,
		})
	}
	return out
}

func parseAgyModels(output string) []ModelOption {
	clean := strings.ReplaceAll(ansiEscape.ReplaceAllString(output, ""), "\r", "\n")
	var raw []ModelOption
	seen := make(map[string]bool)
	for _, line := range strings.Split(clean, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Fetching") || strings.Contains(line, "Fetching available") {
			continue
		}
		match := agyModelLine.FindStringSubmatch(line)
		if match != nil && !seen[match[1]] {
			raw = append(raw, ModelOption{ID: match[1], Label: strings.TrimSpace(match[2])})
			seen[match[1]] = true
		}
	}
	return groupAgyModels(raw)
}

// Pi rounds the table's decimal K/M values to one decimal place. The exact
// contextWindow from get_state takes precedence when a turn reports usage.
func piWindowEstimate(count string) int {
	var scale float64 = 1
	if strings.HasSuffix(count, "K") {
		scale = 1_000
	} else if strings.HasSuffix(count, "M") {
		scale = 1_000_000
	}
	n, err := strconv.ParseFloat(strings.TrimRight(count, "KM"), 64)
	if err != nil {
		return 0
	}
	return int(n*scale + 0.5)
}

// Pi displays an authenticated provider/model table with six columns:
// provider, model, context, max-out, thinking (yes/no), images (yes/no).
func parsePiModels(output string) []ModelOption {
	var models []ModelOption
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(ansiEscape.ReplaceAllString(output, ""), "\n") {
		columns := piColumns.Split(strings.TrimSpace(line), -1)
		if len(columns) != 6 || !piTokenCount.MatchString(columns[2]) || !piTokenCount.MatchString(columns[3]) {
			continue
		}
		id := columns[0] + "/" + columns[1]
		if !seen[id] {
			efforts := []string{}
			if strings.EqualFold(strings.TrimSpace(columns[4]), "yes") {
				efforts = SupportedEfforts("pi")
			}
			models = append(models, ModelOption{ID: id, Label: id, Efforts: efforts, ContextWindow: piWindowEstimate(columns[2])})
			seen[id] = true
		}
	}
	return models
}
