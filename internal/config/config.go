// Package config loads Terrace's runtime settings and CLI model catalog.
package config

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// PathAlias maps an old absolute path prefix to a current one for read-only
// fallback lookup on file endpoints.
type PathAlias struct {
	From string
	To   string
}

type Config struct {
	DataDir                    string
	DBPath                     string
	HubSockPath                string
	CtxDir                     string
	WorktreesDir               string
	LibraryDir                 string
	NotesDir                   string
	MemoryDir                  string
	UploadsDir                 string
	StaticDir                  string
	UnixSocket                 string
	BridgeListen, BridgeSocket string
	WorkspaceScanRoot          string
	FileScope                  string
	PathAliases                []PathAlias
	pathAliasErr               error

	UnrestrictedAgents bool
	RequireSSO         bool
	AuthUserHeader     string
	AuthSubHeader      string
	ExpectedOrigin     string
	AllowLocalSSO      bool
	TrustedProxies     []string

	FederationEnabled               bool
	FederationPublicURL             string
	FederationDisplayName           string
	FederationAllowPrivateEndpoints bool

	DisabledDrivers []string
	AgyBin          string
	CodexBin        string
	ClaudeBin       string
	PiBin           string

	catalogOnce sync.Once
	catalog     *CatalogService
}

// Load reads the current environment. Directory creation is left to EnsureDataDirs.
func Load() *Config {
	cfg := LoadSettings()
	cfg.ResolveDriverBinaries(catalogDriverOrder)
	return cfg
}

// LoadSettings defers executable discovery until serve has applied CLI exclusions.
func LoadSettings() *Config {
	home := userHomeDir()

	dataDir := terraceEnv("DATA_DIR", "")
	if dataDir == "" {
		dataHome := os.Getenv("XDG_DATA_HOME")
		if !filepath.IsAbs(dataHome) && home != "" {
			dataHome = filepath.Join(home, ".local", "share")
		}
		if filepath.IsAbs(dataHome) {
			dataDir = filepath.Join(dataHome, "terrace")
		}
	}

	staticDir := strings.TrimSpace(terraceEnv("STATIC_DIR", ""))
	if staticDir != "" {
		staticDir, _ = filepath.Abs(expandHome(staticDir, home))
	}
	unixSocket := strings.TrimSpace(terraceEnv("UNIX_SOCKET", ""))
	if unixSocket != "" {
		unixSocket, _ = filepath.Abs(expandHome(unixSocket, home))
	}

	fileScope := strings.ToLower(strings.TrimSpace(terraceEnv("FILE_SCOPE", "workspace")))
	switch fileScope {
	case "host", "home", "workspace":
	default:
		fileScope = "workspace"
	}

	cfg := &Config{
		StaticDir:    staticDir,
		UnixSocket:   unixSocket,
		BridgeListen: strings.TrimSpace(terraceEnv("BRIDGE_LISTEN", "")), BridgeSocket: strings.TrimSpace(terraceEnv("BRIDGE_SOCKET", "")),
		WorkspaceScanRoot:               expandHome(terraceEnv("SCAN_ROOT", home), home),
		FileScope:                       fileScope,
		UnrestrictedAgents:              envBool("UNRESTRICTED_AGENTS"),
		RequireSSO:                      envBool("REQUIRE_SSO"),
		AuthUserHeader:                  strings.ToLower(strings.TrimSpace(terraceEnv("AUTH_USER_HEADER", "x-sso-user"))),
		AuthSubHeader:                   strings.ToLower(strings.TrimSpace(terraceEnv("AUTH_SUB_HEADER", "x-sso-sub"))),
		ExpectedOrigin:                  strings.TrimRight(strings.TrimSpace(terraceEnv("ORIGIN", "")), "/"),
		AllowLocalSSO:                   envBool("ALLOW_LOCAL_SSO"),
		FederationEnabled:               envBool("FEDERATION_ENABLED"),
		FederationPublicURL:             strings.TrimSpace(terraceEnv("FEDERATION_PUBLIC_URL", "")),
		FederationDisplayName:           strings.TrimSpace(terraceEnv("FEDERATION_DISPLAY_NAME", "")),
		FederationAllowPrivateEndpoints: envBool("FEDERATION_ALLOW_PRIVATE_ENDPOINTS"),
	}
	if raw := os.Getenv("TERRACE_DISABLE_DRIVERS"); raw != "" {
		cfg.DisableDrivers(raw)
	}
	if raw := os.Getenv("TERRACE_PATH_ALIASES"); raw != "" {
		cfg.setPathAliases(raw, home)
	}
	for _, proxy := range strings.Split(terraceEnv("TRUSTED_PROXIES", ""), ",") {
		if proxy = strings.TrimSpace(proxy); proxy != "" {
			cfg.TrustedProxies = append(cfg.TrustedProxies, proxy)
		}
	}
	cfg.setDataDir(dataDir, home)
	return cfg
}

// DisableDrivers retains invalid entries (including empty elements) for
// startup validation, preserving the order of the first occurrence.
func (cfg *Config) DisableDrivers(raw string) {
	for _, name := range strings.Split(raw, ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		if !slices.Contains(cfg.DisabledDrivers, name) {
			cfg.DisabledDrivers = append(cfg.DisabledDrivers, name)
		}
	}
}

func (cfg *Config) ValidateDisabledDrivers() error {
	for _, name := range cfg.DisabledDrivers {
		if !slices.Contains(catalogDriverOrder, name) {
			return fmt.Errorf("invalid disabled driver %q (expected one of %s)", name, strings.Join(catalogDriverOrder, ", "))
		}
	}
	return nil
}

func (cfg *Config) setPathAliases(raw, home string) {
	cfg.PathAliases = nil
	cfg.pathAliasErr = nil
	aliases, err := parsePathAliases(raw, home)
	if err != nil {
		cfg.pathAliasErr = err
		return
	}
	cfg.PathAliases = aliases
}

func parsePathAliases(raw, home string) ([]PathAlias, error) {
	var aliases []PathAlias
	seen := make(map[string]struct{})
	for _, entry := range strings.Split(raw, ",") {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES: empty entry in %q", raw)
		}
		rawFrom, rawTo, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q: expected from=to", trimmed)
		}
		from := strings.TrimSpace(rawFrom)
		to := strings.TrimSpace(rawTo)
		if from == "" || to == "" {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q: both sides of '=' must be non-empty", trimmed)
		}
		if strings.ContainsRune(from, 0) || strings.ContainsRune(to, 0) {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q: path must not contain NUL bytes", trimmed)
		}
		from = expandHome(from, home)
		to = expandHome(to, home)
		if !filepath.IsAbs(from) || !filepath.IsAbs(to) {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q: paths must be absolute", trimmed)
		}
		from = filepath.Clean(from)
		to = filepath.Clean(to)
		if from == "/" {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q: cannot alias filesystem root", trimmed)
		}
		if from == to {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q: source and target paths must differ", trimmed)
		}
		if _, dup := seen[from]; dup {
			return nil, fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q: duplicate source prefix %q", trimmed, from)
		}
		seen[from] = struct{}{}
		aliases = append(aliases, PathAlias{From: from, To: to})
	}
	slices.SortFunc(aliases, func(a, b PathAlias) int {
		if len(a.From) != len(b.From) {
			return cmp.Compare(len(b.From), len(a.From))
		}
		return cmp.Compare(a.From, b.From)
	})
	return aliases, nil
}

// ValidatePathAliases reports any invalid TERRACE_PATH_ALIASES configuration.
func (cfg *Config) ValidatePathAliases() error {
	if cfg == nil {
		return nil
	}
	if cfg.pathAliasErr != nil {
		return cfg.pathAliasErr
	}
	seen := make(map[string]struct{}, len(cfg.PathAliases))
	for _, alias := range cfg.PathAliases {
		if alias.From == "" || alias.To == "" || strings.TrimSpace(alias.From) != alias.From || strings.TrimSpace(alias.To) != alias.To {
			return fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q=%q: both paths must be non-empty", alias.From, alias.To)
		}
		if strings.ContainsRune(alias.From, 0) || strings.ContainsRune(alias.To, 0) {
			return fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q=%q: path must not contain NUL bytes", alias.From, alias.To)
		}
		if !filepath.IsAbs(alias.From) || !filepath.IsAbs(alias.To) {
			return fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q=%q: paths must be absolute", alias.From, alias.To)
		}
		from := filepath.Clean(alias.From)
		to := filepath.Clean(alias.To)
		if from == "/" {
			return fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q=%q: cannot alias filesystem root", alias.From, alias.To)
		}
		if from == to {
			return fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q=%q: source and target paths must differ", alias.From, alias.To)
		}
		if _, dup := seen[from]; dup {
			return fmt.Errorf("invalid TERRACE_PATH_ALIASES entry %q=%q: duplicate source prefix %q", alias.From, alias.To, from)
		}
		seen[from] = struct{}{}
	}
	return nil
}

func (cfg *Config) IsDriverDisabled(driver string) bool {
	return cfg != nil && slices.Contains(cfg.DisabledDrivers, strings.ToLower(strings.TrimSpace(driver)))
}

func (cfg *Config) EnabledDriverOrder() []string {
	return slices.DeleteFunc(CatalogDriverOrder(), cfg.IsDriverDisabled)
}

// ResolveDriverBinaries looks up only the requested enabled CLIs. Detached
// supervisors need just the driver selected by the serving process.
func (cfg *Config) ResolveDriverBinaries(names []string) {
	home := userHomeDir()
	for _, name := range names {
		if cfg.IsDriverDisabled(name) {
			continue
		}
		switch name {
		case "agy":
			cfg.AgyBin = resolveCLI(home, "AGY_BIN", name)
		case "codex":
			cfg.CodexBin = resolveCLI(home, "CODEX_BIN", name)
		case "claude":
			cfg.ClaudeBin = resolveCLI(home, "CLAUDE_BIN", name)
		case "pi":
			cfg.PiBin = resolveCLI(home, "PI_BIN", name)
		}
	}
}

// SetDataDir updates all paths derived from the runtime data directory.
func (cfg *Config) SetDataDir(path string) {
	cfg.setDataDir(path, userHomeDir())
}

func (cfg *Config) setDataDir(path, home string) {
	if path != "" {
		path, _ = filepath.Abs(expandHome(path, home))
	}
	cfg.DataDir = path
	if path == "" {
		cfg.DBPath, cfg.HubSockPath, cfg.CtxDir, cfg.WorktreesDir = "", "", "", ""
		cfg.LibraryDir, cfg.NotesDir, cfg.MemoryDir, cfg.UploadsDir = "", "", "", ""
		return
	}
	cfg.DBPath = filepath.Join(path, "projects.db")
	cfg.HubSockPath = filepath.Join(path, "hub.sock")
	cfg.CtxDir = filepath.Join(path, "ctx")
	cfg.WorktreesDir = filepath.Join(path, "worktrees")
	if override := strings.TrimSpace(terraceEnv("WORKTREES_DIR", "")); override != "" {
		cfg.WorktreesDir, _ = filepath.Abs(expandHome(override, home))
	}
	cfg.LibraryDir = filepath.Join(path, "library")
	cfg.NotesDir = filepath.Join(path, "notes")
	cfg.MemoryDir = filepath.Join(path, "memory")
	cfg.UploadsDir = filepath.Join(path, "uploads")
}

func userHomeDir() string {
	home, _ := os.UserHomeDir()
	if !filepath.IsAbs(home) {
		home = ""
		if account, err := user.Current(); err == nil && filepath.IsAbs(account.HomeDir) {
			home = account.HomeDir
		}
	}
	return home
}

func terraceEnv(key, fallback string) string {
	if value := os.Getenv("TERRACE_" + key); value != "" {
		return value
	}
	return fallback
}

// EnvBool reports whether the named environment variable is set to a truthy value ("1", "true", or "yes").
func EnvBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// EnvFalse reports whether the named variable is explicitly set to a falsy
// value ("0", "false", "no" or "off"), for features that default to on.
func EnvFalse(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

func envBool(key string) bool {
	return EnvBool("TERRACE_" + key)
}

// ExpandHome expands a leading "~" or "~/" against the current user's home directory.
func ExpandHome(path string) string {
	return expandHome(path, userHomeDir())
}

func expandHome(path, home string) string {
	if home != "" {
		if path == "~" {
			return home
		}
		if suffix, ok := strings.CutPrefix(path, "~/"); ok {
			return filepath.Join(home, suffix)
		}
	}
	return path
}

func resolveCLI(home, envKey, name string) string {
	if explicit := strings.TrimSpace(os.Getenv(envKey)); explicit != "" {
		explicit = expandHome(explicit, home)
		if strings.ContainsRune(explicit, filepath.Separator) {
			// Resolve even missing overrides against the service directory.
			// Otherwise exec can find them later in the child's workdir.
			absolute, _ := filepath.Abs(explicit)
			return absolute
		}
		if path, err := exec.LookPath(explicit); err == nil {
			return path
		}
		return explicit
	}
	if home != "" {
		localPath := filepath.Join(home, ".local", "bin", name)
		if IsExecutable(localPath) {
			return localPath
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	// A CLI added to PATH later can be discovered without restarting Terrace.
	return name
}

// IsExecutable reports whether bin resolves to an executable regular file.
func IsExecutable(bin string) bool {
	if bin == "" {
		return false
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

func (cfg *Config) TempDir() string { return filepath.Join(cfg.DataDir, "tmp") }

// EnsureDataDirs creates the data root before its children and tightens permissions
// on directories carried over from earlier installations.
func (cfg *Config) EnsureDataDirs() error {
	if cfg.DataDir == "" {
		return fmt.Errorf("Terrace data directory is unset; set TERRACE_DATA_DIR or XDG_DATA_HOME")
	}
	dirs := []string{cfg.DataDir, cfg.CtxDir, cfg.LibraryDir, cfg.NotesDir, cfg.MemoryDir, cfg.UploadsDir, cfg.TempDir()}
	if cfg.WorktreesDir == filepath.Join(cfg.DataDir, "worktrees") {
		dirs = append(dirs, cfg.WorktreesDir)
	} else if err := os.MkdirAll(cfg.WorktreesDir, 0700); err != nil {
		return fmt.Errorf("create managed worktree directory %q: %w", cfg.WorktreesDir, err)
	}
	for _, path := range dirs {
		if err := os.MkdirAll(path, 0700); err != nil {
			return fmt.Errorf("create Terrace data directory %q: %w", path, err)
		}
		if path == cfg.TempDir() {
			if info, err := os.Lstat(path); err != nil || !info.IsDir() {
				return fmt.Errorf("unsafe temporary directory %q", path)
			}
		}
		if err := os.Chmod(path, 0700); err != nil {
			return fmt.Errorf("secure Terrace data directory %q: %w", path, err)
		}
	}
	return nil
}
