// Command terrace runs the Terrace web server and per-turn MCP bridge.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/driver"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/runner"
	"github.com/lyu-xg/terrace/internal/server"
	"github.com/lyu-xg/terrace/internal/worktree"
	"golang.org/x/sys/unix"
)

var version string

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "terrace:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "serve":
			args = args[1:]
		case "exec":
			return runExec(args[1:], os.Stdin, os.Stdout, os.Stderr)
		case "run-turn":
			if len(args) != 2 {
				return errors.New("run-turn requires a turn directory")
			}
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			cfg := config.Load()
			// The supervisor path is <data-dir>/turns/<turn-id>. The
			// parent may have overridden the data directory with a flag.
			cfg.SetDataDir(filepath.Dir(filepath.Dir(filepath.Clean(args[1]))))
			return runner.Supervise(ctx, args[1], supervisorVersion(), driver.NewRegistry(cfg).Get)
		case "guard-turn":
			if len(args) != 1 {
				return errors.New("guard-turn takes no arguments")
			}
			return runner.GuardGroup()
		case "mcp-bridge":
			if len(args) != 1 {
				return errors.New("mcp-bridge takes no arguments")
			}
			return mcp.RunStdioBridge(os.Stdin, os.Stdout)
		case "backup-db", "preflight-backup":
			return backupDB(args[1:], os.Stdout)
		case "version", "--version":
			if len(args) != 1 {
				return errors.New("version takes no arguments")
			}
			printVersion()
			return nil
		case "help", "-h", "--help":
			if len(args) == 2 {
				switch args[1] {
				case "serve":
					return serve([]string{"--help"})
				case "exec":
					return runExec([]string{"--help"}, os.Stdin, os.Stdout, os.Stderr)
				case "backup-db", "preflight-backup":
					return backupDB([]string{"--help"}, os.Stdout)
				}
			}
			printUsage()
			return nil
		default:
			if !strings.HasPrefix(args[0], "-") {
				return fmt.Errorf("unknown command %q (use serve, exec, backup-db, mcp-bridge, or version)", args[0])
			}
		}
	}
	return serve(args)
}

func printUsage() {
	fmt.Print(`Usage: terrace <command> [flags]

Commands:
  serve       Run the Terrace web server (default when no subcommand is given)
  exec        Run a headless turn with default-parallel Worker convergence
  backup-db   Create a verified hot backup of projects.db
  mcp-bridge  Run the per-turn stdio MCP bridge (internal)
  version     Print the Terrace version

Run "terrace <command> --help" for command-specific flags.
`)
}

func printVersion() {
	build, available := debug.ReadBuildInfo()
	display := buildVersion()
	fmt.Printf("terrace %s (%s, %s/%s)\n", display, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	if available {
		for _, setting := range build.Settings {
			if setting.Key == "vcs.revision" {
				fmt.Println("revision", setting.Value)
			}
		}
	}
}

func buildVersion() string {
	build, available := debug.ReadBuildInfo()
	display := version
	if display == "" && available {
		display = build.Main.Version
	}
	if display == "" {
		display = "(devel)"
	}
	return display
}

func supervisorVersion() string {
	build, ok := debug.ReadBuildInfo()
	if ok {
		for _, setting := range build.Settings {
			if setting.Key == "vcs.revision" {
				return buildVersion() + " (" + setting.Value + ")"
			}
		}
	}
	return buildVersion()
}

type serveOverrides struct {
	Config          *config.Config
	Drivers         func(name string) (model.AgentDriver, error)
	DefaultModel    func(name string) string
	ResolveDriver   func(requested string) (string, string)
	OnReady         func(addr net.Addr)
	onShutdownStart func()
}

func envBoolFlag(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func serve(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveWithOverrides(ctx, args, &serveOverrides{onShutdownStart: stop})
}

func serveWithOverrides(ctx context.Context, args []string, overrides *serveOverrides) error {
	var cfg *config.Config
	if overrides != nil && overrides.Config != nil {
		cfg = overrides.Config
	} else {
		cfg = config.Load()
	}
	flags := flag.NewFlagSet("terrace serve", flag.ContinueOnError)
	host := flags.String("host", "127.0.0.1", "TCP listen address")
	port := flags.Int("port", 8088, "TCP listen port (0 selects a free port)")
	uds := flags.String("uds", "", "listen on a Unix-domain socket")
	unixSocket := flags.String("unix-socket", "", "alias for --uds; listen on a Unix-domain socket")
	dataDir := flags.String("data-dir", cfg.DataDir, "Terrace data directory")
	staticDir := flags.String("static-dir", "", "serve live static assets from disk instead of embedded assets")
	devStatic := flags.String("dev-static", "", "alias for --static-dir; serve static assets from this development directory")
	fileScope := flags.String("file-scope", cfg.FileScope, "file access scope: host, home, or workspace")
	unrestricted := flags.Bool("unrestricted-agents", cfg.UnrestrictedAgents, "run agent CLIs with unrestricted permissions")
	allowRemote := flags.Bool("allow-remote", false, "allow non-loopback TCP listening without SSO")
	persona := flags.Bool("persona", envBoolFlag("TERRACE_PERSONA"), "enable invisible-thread Headless/Persona Coordinator mode (disables approval cards)")
	hideThreads := flags.Bool("hide-threads", false, "alias for --persona; hide underlying worker threads from Coordinator replies")
	systemPrompt := flags.String("system-prompt", os.Getenv("TERRACE_SYSTEM_PROMPT"), "inline custom persona or standing instructions for Coordinator")
	systemPromptFile := flags.String("system-prompt-file", os.Getenv("TERRACE_SYSTEM_PROMPT_FILE"), "path to a markdown/text file with custom persona or standing instructions")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	personaEnabled := *persona || *hideThreads
	extraSystemPrompt, err := loadCustomSystemPrompt(*systemPromptFile, *systemPrompt)
	if err != nil {
		return err
	}
	if *uds != "" && *unixSocket != "" && *uds != *unixSocket {
		return errors.New("--uds and --unix-socket specify different paths")
	}
	socketPath := *uds
	if socketPath == "" {
		socketPath = *unixSocket
	}
	if socketPath == "" {
		socketPath = cfg.UnixSocket
	}
	if *staticDir != "" && *devStatic != "" && *staticDir != *devStatic {
		return errors.New("--static-dir and --dev-static specify different paths")
	}
	resolvedStaticDir := *staticDir
	if resolvedStaticDir == "" {
		resolvedStaticDir = *devStatic
	}
	if resolvedStaticDir == "" {
		resolvedStaticDir = cfg.StaticDir
	}
	if resolvedStaticDir != "" {
		absStatic, err := resolveCLIPath(resolvedStaticDir)
		if err != nil {
			return fmt.Errorf("resolve static directory: %w", err)
		}
		resolvedStaticDir = absStatic
		cfg.StaticDir = absStatic
	}
	bindHost := strings.TrimSuffix(strings.TrimPrefix(*host, "["), "]")
	if strings.EqualFold(bindHost, "localhost") {
		bindHost = "127.0.0.1"
	}
	if !hasSystemdActivation() && socketPath == "" && !loopbackHost(bindHost) && !*allowRemote && !cfg.RequireSSO {
		return errors.New("non-loopback TCP listening requires --allow-remote or TERRACE_REQUIRE_SSO=1")
	}
	switch *fileScope {
	case "host", "home", "workspace":
	default:
		return fmt.Errorf("invalid --file-scope %q", *fileScope)
	}
	cfg.SetDataDir(*dataDir)
	cfg.FileScope, cfg.UnrestrictedAgents = *fileScope, *unrestricted
	if err := cfg.EnsureDataDirs(); err != nil {
		return err
	}

	lock, err := lockDataDir(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lock.Close()

	listener, cleanup, activated, err := listenWithActivation(bindHost, *port, socketPath)
	if err != nil {
		return err
	}
	defer cleanup()

	isUnix := listener.Addr().Network() == "unix"
	isRemoteTCP := false
	if tcpAddr, ok := listener.Addr().(*net.TCPAddr); ok {
		isRemoteTCP = tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback()
	}
	if isRemoteTCP && !*allowRemote && !cfg.RequireSSO {
		return errors.New("non-loopback TCP listening requires --allow-remote or TERRACE_REQUIRE_SSO=1")
	}

	store, err := db.Open(cfg.DBPath, cfg.MemoryDir)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.ResetRunningThreadsOnBoot(); err != nil {
		return err
	}
	maxOffline := 24 * time.Hour
	if value := os.Getenv("TERRACE_DETACHED_MAX_OFFLINE"); value != "" {
		maxOffline, err = time.ParseDuration(value)
		if err != nil || maxOffline < 4*runner.PollInterval {
			return errors.New("TERRACE_DETACHED_MAX_OFFLINE must be a duration of at least 160ms")
		}
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	turnRunner, err := runner.New(cfg.DataDir, executable, supervisorVersion(), maxOffline)
	if err != nil {
		return err
	}
	bus, worktrees := orchestrator.NewEventBus(), &worktree.Manager{}
	var driverGetter func(string) (model.AgentDriver, error)
	if overrides != nil && overrides.Drivers != nil {
		driverGetter = overrides.Drivers
	} else {
		registry := driver.NewRegistry(cfg)
		driverGetter = func(name string) (model.AgentDriver, error) {
			if !cfg.IsDriverAvailable(name) {
				return nil, fmt.Errorf("agent driver is unavailable: %s", name)
			}
			return registry.Get(name)
		}
	}
	defaultModelForDriver := cfg.DefaultModelForDriver
	if overrides != nil && overrides.DefaultModel != nil {
		defaultModelForDriver = overrides.DefaultModel
	}
	resolveDriver := func(requested string) (string, string) {
		if requested != "" && cfg.IsDriverAvailable(requested) {
			return requested, defaultModelForDriver(requested)
		}
		defaults := cfg.GetModelCatalog(false).Defaults
		return defaults.WorkerDriver, defaults.WorkerModel
	}
	if overrides != nil && overrides.ResolveDriver != nil {
		resolveDriver = overrides.ResolveDriver
	}
	approvalCards := cfg.RequireSSO && (isUnix || len(cfg.TrustedProxies) > 0)
	if personaEnabled {
		approvalCards = false
	}
	orch := orchestrator.New(orchestrator.Options{
		Store: store, Worktrees: worktrees, Bus: bus, UnrestrictedAgents: cfg.UnrestrictedAgents,
		ApprovalCards: approvalCards,
		TurnRunner:    turnRunner, LaunchDetachedTurns: strings.TrimSpace(os.Getenv("TERRACE_DETACHED_TURNS")) == "1",
		Drivers:               driverGetter,
		DefaultModelForDriver: defaultModelForDriver,
		ResolveDriver:         resolveDriver,
		ValidateModelEffort:   cfg.IsValidModelEffort,
		DataDirs: orchestrator.DataDirs{
			CtxDir: cfg.CtxDir, WorktreesDir: cfg.WorktreesDir, LibraryDir: cfg.LibraryDir,
			MemoryDir: cfg.MemoryDir, UploadsDir: cfg.UploadsDir, HubSockPath: cfg.HubSockPath,
		},
	})
	if personaEnabled || extraSystemPrompt != "" {
		orch.SetHeadlessPersona(personaEnabled, extraSystemPrompt)
	}
	handler, err := server.New(server.Options{
		Config: cfg, Store: store, Orchestrator: orch, Worktrees: worktrees, Bus: bus,
		StaticDir: resolvedStaticDir, Version: buildVersion(),
		AllowRemoteHost: isRemoteTCP,
	})
	if err != nil {
		return err
	}
	if err := orch.StartHubServer(); err != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return errors.Join(err, orch.StopHubServer(stopCtx))
	}

	httpServer := &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
		MaxHeaderBytes: 64 << 10, ConnContext: server.ApprovalProxyContext,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(listener) }()
	if overrides != nil && overrides.OnReady != nil {
		overrides.OnReady(listener.Addr())
	}
	slog.Info("Terrace listening", "address", listener.Addr(), "socket_activated", activated, "live_static", resolvedStaticDir != "", "persona", personaEnabled)
	select {
	case <-ctx.Done():
		if overrides != nil && overrides.onShutdownStart != nil {
			overrides.onShutdownStart()
		}
	case err = <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	httpDone := make(chan error, 1)
	go func() {
		shutdownErr := httpServer.Shutdown(shutdownCtx)
		if shutdownErr != nil {
			shutdownErr = errors.Join(shutdownErr, httpServer.Close())
		}
		httpDone <- shutdownErr
	}()
	wsDone := make(chan error, 1)
	go func() { wsDone <- handler.Shutdown(shutdownCtx) }()
	hubErr := orch.StopHubServer(shutdownCtx)
	return errors.Join(err, <-httpDone, <-wsDone, hubErr)
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func listenWithActivation(host string, port int, socket string) (net.Listener, func(), bool, error) {
	if listener, ok, err := systemdListener(); err != nil {
		return nil, nil, false, err
	} else if ok {
		return listener, func() { _ = listener.Close() }, true, nil
	}
	listener, cleanup, err := listen(host, port, socket)
	if err != nil {
		return nil, nil, false, err
	}
	return listener, cleanup, false, nil
}

func listen(host string, port int, socket string) (net.Listener, func(), error) {
	if socket == "" {
		if port < 0 || port > 65535 {
			return nil, nil, fmt.Errorf("invalid TCP port %d", port)
		}
		listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return nil, nil, err
		}
		return listener, func() { listener.Close() }, nil
	}
	path, err := filepath.Abs(socket)
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, nil, err
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, err
	}
	listener.SetUnlinkOnClose(false)
	identity, err := os.Lstat(path)
	if err != nil {
		listener.Close()
		return nil, nil, err
	}
	cleanup := func() {
		listener.Close()
		if current, err := os.Lstat(path); err == nil && os.SameFile(identity, current) {
			os.Remove(path)
		}
	}
	if err := os.Chmod(path, 0660); err != nil {
		cleanup()
		return nil, nil, err
	}
	return listener, cleanup, nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("Unix socket path is occupied by a non-socket: %s", path)
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		conn.Close()
		return fmt.Errorf("Unix socket is already accepting connections: %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check existing Unix socket: %w", err)
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("Unix socket changed while checking it: %s", path)
	}
	return os.Remove(path)
}

// Hold ownership before opening SQLite or clearing stale running statuses.
func lockDataDir(path string) (*os.File, error) {
	name := filepath.Join(path, ".terrace.lock")
	fd, err := unix.Open(name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, fmt.Errorf("open data directory lock: %w", err)
	}
	lock := os.NewFile(uintptr(fd), name)
	info, statErr := lock.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		lock.Close()
		return nil, fmt.Errorf("data directory lock is not a regular file: %s", name)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("data directory is already locked or unavailable: %w", err)
	}
	return lock, nil
}
