package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func runBridge(args []string) error {
	const usage = "usage: terrace bridge pair|run|status|login [options]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	action, args := args[0], args[1:]
	f := flag.NewFlagSet("bridge "+action, flag.ContinueOnError)
	// flag errors may quote arguments, including a misplaced ticket.
	f.SetOutput(io.Discard)
	data := f.String("data-dir", filepath.Join(home, ".terrace-bridge"), "private bridge data")
	var p bridge.PairOptions
	var opts bridge.RunOptions
	var isolated bool
	var local bridgeConfig
	var driver, provider string
	switch action {
	case "pair":
		f.StringVar(&p.Server, "server", "", "https://host:port or unix:///path")
		f.StringVar(&p.Mode, "mode", "", "runner or agent (defaults to ticket mode)")
		f.StringVar(&p.Name, "name", "", "local label")
		f.StringVar(&p.Code, "code", "", "one-time pairing ticket")
		f.StringVar(&p.Public, "server-pub-b64", "", "expected server public key")
		f.StringVar(&p.Fingerprint, "fingerprint", "", "expected SHA-256 certificate fingerprint (hex)")
		f.BoolVar(&p.Insecure, "insecure-skip-verify", false, "skip CA validation during pairing only")
		f.StringVar(&p.CAFile, "ca-file", "", "trusted PEM certificate")
	case "run", "status":
		local.flags(f, action == "run")
		f.BoolVar(&isolated, "isolated-cli-home", false, "use the private cli-home")
		if action == "run" {
			f.StringVar(&opts.Sandbox, "sandbox", os.Getenv("TERRACE_BRIDGE_SANDBOX"), "per-turn sandbox (bwrap)")
			f.StringVar(&opts.BwrapBin, "bwrap-bin", "bwrap", "bubblewrap executable")
			f.Func("sandbox-ro-bind", "read-only src[:dst] mount (repeatable)", func(v string) error { opts.SandboxRO = append(opts.SandboxRO, v); return nil })
			f.Func("sandbox-rw-bind", "writable src[:dst] mount (repeatable)", func(v string) error { opts.SandboxRW = append(opts.SandboxRW, v); return nil })
			f.IntVar(&opts.MaxTurns, "max-turns", 1, "maximum concurrent turns")
			f.BoolVar(&opts.AllowUnrestricted, "allow-unrestricted", false, "allow unrestricted worker turns")
		}
	case "login":
		if len(args) == 0 {
			return errors.New("specify claude, codex, pi or agy")
		}
		driver, args = args[0], args[1:]
		isolated = true
		f.StringVar(&provider, "provider", "", "Pi authentication provider")
	default:
		return errors.New(usage)
	}
	if err = f.Parse(args); errors.Is(err, flag.ErrHelp) {
		f.SetOutput(os.Stdout)
		f.Usage()
		return nil
	}
	if local.mappingErr != nil {
		return local.mappingErr
	}
	if err != nil || f.NArg() != 0 {
		return errors.New(usage)
	}
	dir, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	if action == "pair" {
		id, err := bridge.Pair(ctx, dir, p)
		if err == nil {
			fmt.Println("Paired", id.ID, id.Mode)
		}
		return err
	}
	var settings bridgeConfig
	if action != "login" {
		settings, err = loadBridgeConfig(dir, local)
		if err != nil {
			return err
		}
		if action == "run" && opts.MaxTurns < 1 {
			return errors.New("max-turns must be positive")
		}
	}
	if isolated {
		if err = isolateBridgeCLI(dir); err != nil {
			return err
		}
	}
	cfg := config.Load()
	bins := map[string]string{"claude": cfg.ClaudeBin, "codex": cfg.CodexBin, "agy": cfg.AgyBin, "pi": cfg.PiBin}
	if action == "login" {
		login := []string{"login"}
		switch driver {
		case "claude":
			login = []string{"auth", "login"}
		case "codex", "agy":
		case "pi":
			if provider == "" {
				fmt.Fprintln(os.Stderr, "Use /login in Pi, then exit.")
				login = nil
			} else {
				login = []string{"auth", "login", provider}
			}
		default:
			return errors.New("specify claude, codex, pi or agy")
		}
		cmd := exec.CommandContext(ctx, bins[driver], login...)
		cmd.Dir = os.Getenv("HOME")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	opts.Workspaces = settings.Workspaces
	if settings.DefaultWorkdir != nil {
		opts.DefaultWorkdir = *settings.DefaultWorkdir
	}
	for name := range bins {
		if !settings.enabled(name) {
			delete(bins, name)
		}
	}
	id, err := bridge.LoadIdentity(dir)
	if err != nil {
		return err
	}
	caps := bridgeDrivers(ctx, cfg, bins)
	if action == "status" {
		fmt.Printf("%s %s %s %s\n", id.ID, id.Server, id.Mode, id.Name)
		for _, name := range config.CatalogDriverOrder() {
			if _, ok := bins[name]; !ok {
				continue
			}
			status := "unavailable"
			for _, d := range caps {
				if d.Name == name {
					status = fmt.Sprintf("%s logged_in=%t", d.Version, d.LoggedIn)
				}
			}
			fmt.Println(name, status)
		}
		return nil
	}
	opts.Dir, opts.Version, opts.Drivers = dir, supervisorVersion(), caps
	opts.Executable, err = os.Executable()
	if err != nil {
		return err
	}
	return bridge.Run(ctx, id, opts)
}

// This command owns the process. Apply the same environment to discovery,
// interactive login and the detached supervisor before loading its config.
func isolateBridgeCLI(dir string) error {
	home := filepath.Join(dir, "cli-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	for _, path := range []string{dir, home} {
		if st, e := os.Lstat(path); e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
			return errors.New("bridge and cli-home directories must be private (0700)")
		}
	}
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "CODEX_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "GEMINI_API_KEY", "OPENROUTER_API_KEY", "SSH_AUTH_SOCK"} {
		os.Unsetenv(key)
	}
	for k, sub := range map[string]string{"HOME": "", "CODEX_HOME": ".codex", "CLAUDE_CONFIG_DIR": ".claude", "PI_CODING_AGENT_DIR": ".pi/agent", "XDG_CONFIG_HOME": ".config", "XDG_DATA_HOME": ".local/share", "XDG_CACHE_HOME": ".cache", "XDG_STATE_HOME": ".local/state"} {
		if err := os.Setenv(k, filepath.Join(home, sub)); err != nil {
			return err
		}
	}
	return os.Chdir(home)
}

var cliVersion = regexp.MustCompile(`\b[0-9]+\.[0-9]+(?:\.[0-9]+)?\b`)

func bridgeDrivers(ctx context.Context, cfg *config.Config, bins map[string]string) []model.BridgeDriverCapability {
	var drivers []model.BridgeDriverCapability
	for _, name := range config.CatalogDriverOrder() {
		if bins[name] == "" || !cfg.IsDriverAvailable(name) {
			continue
		}
		probe := func(args ...string) ([]byte, bool) {
			ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bins[name], args...)
			cmd.WaitDelay = time.Second
			data, err := cmd.Output()
			return data, err == nil
		}
		v, _ := probe("--version")
		cap := model.BridgeDriverCapability{Name: name, Version: string(cliVersion.Find(v)), Efforts: config.SupportedEfforts(name), Models: []string{}}
		models := cfg.ListedModels(name)
		cap.EffortModels = config.BridgeEffortModels(models)
		for _, m := range models {
			if m.ID != "" {
				cap.Models = append(cap.Models, m.ID)
			}
		}
		switch name {
		case "claude":
			data, ok := probe("auth", "status")
			var status struct {
				LoggedIn *bool `json:"loggedIn"`
			}
			err := json.Unmarshal(data, &status)
			cap.LoggedIn = ok && err == nil && status.LoggedIn != nil && *status.LoggedIn
		case "codex":
			_, cap.LoggedIn = probe("login", "status")
		case "agy":
			_, cap.LoggedIn = probe("login", "--status")
		case "pi":
			seen := map[string]bool{}
			for _, m := range cap.Models {
				provider, _, ok := strings.Cut(m, "/")
				if !ok || seen[provider] {
					continue
				}
				seen[provider] = true
				if _, ok = probe("auth", "check", "--provider", provider, "--no-refresh"); ok {
					cap.LoggedIn = true
					break
				}
			}
		}
		drivers = append(drivers, cap)
	}
	return drivers
}
