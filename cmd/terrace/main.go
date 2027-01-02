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

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/driver"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/notify"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/runner"
	"github.com/lyu-xg/terrace/internal/server"
	"github.com/lyu-xg/terrace/internal/worktree"
	"golang.org/x/sys/unix"
)

var version string

func main() {
	// Child processes receive only credentials issued for their own launch.
	_ = os.Unsetenv("TERRACE_TURN_IDENTITY_TOKEN")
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
		case "identity":
			return runIdentity(args[1:], os.Stdout)
		case "ops":
			return runOps(args[1:], os.Stdout, os.Stderr)
		case "channel":
			return runChannel(args[1:], os.Stdout, os.Stderr)
		case "exec":
			return runExec(args[1:], os.Stdin, os.Stdout, os.Stderr)
		case "bridge":
			return runBridge(args[1:])
		case "run-turn":
			if len(args) != 2 {
				return errors.New("run-turn requires a turn directory")
			}
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			cfg := config.LoadSettings()
			// The supervisor path is <data-dir>/turns/<turn-id>. The
			// parent may have overridden the data directory with a flag.
			cfg.SetDataDir(filepath.Dir(filepath.Dir(filepath.Clean(args[1]))))
			return runner.Supervise(ctx, args[1], supervisorVersion(), func(name string) (model.AgentDriver, error) {
				if cfg.IsDriverDisabled(name) {
					return nil, orchestrator.ErrDriverUnavailable
				}
				cfg.ResolveDriverBinaries([]string{name})
				return driver.NewRegistry(cfg).Get(name)
			})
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
		case "backup-db":
			return backupDB(args[1:], os.Stdout, os.Stderr)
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
				case "ops":
					return runOps([]string{"--help"}, os.Stdout, os.Stderr)
				case "channel":
					return runChannel([]string{"--help"}, os.Stdout, os.Stderr)
				case "exec":
					return runExec([]string{"--help"}, os.Stdin, os.Stdout, os.Stderr)
				case "backup-db":
					return backupDB([]string{"--help"}, os.Stdout, os.Stderr)
				}
			}
			printUsage()
			return nil
		default:
			if !strings.HasPrefix(args[0], "-") {
				return fmt.Errorf("unknown command %q (use serve, exec, identity, channel, ops, bridge, backup-db, mcp-bridge, or version)", args[0])
			}
		}
	}
	return serve(args)
}

func printUsage() {
	fmt.Print(`Usage: terrace <command> [flags]

Commands:
  serve       Run the Terrace web server (default when no subcommand is given)
  identity    Export the turn signing public key (public-key)
  exec        Run a headless turn with default-parallel Worker convergence
  channel     Manage channel bindings on a running local server
  ops         Inspect usage and hygiene or manage retention via the root-only Unix socket
  backup-db   Create a verified hot backup of projects.db
  bridge      Pair, run, inspect or sign into an Agent Bridge (pair|run|status|login)
  mcp-bridge  Run the per-turn stdio MCP bridge (internal)
  version     Print the Terrace version

Run "terrace <command> --help" for command-specific flags.
`)
}

func buildMeta() (display, revision string) {
	display = version
	if build, ok := debug.ReadBuildInfo(); ok {
		if display == "" {
			display = build.Main.Version
		}
		for _, setting := range build.Settings {
			if setting.Key == "vcs.revision" {
				revision = setting.Value
				break
			}
		}
	}
	if display == "" {
		display = "(devel)"
	}
	return display, revision
}

func printVersion() {
	display, revision := buildMeta()
	fmt.Printf("terrace %s (%s, %s/%s)\n", display, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	if revision != "" {
		fmt.Println("revision", revision)
	}
}

func buildVersion() string {
	display, _ := buildMeta()
	return display
}

func supervisorVersion() string {
	display, revision := buildMeta()
	if revision != "" {
		return display + " (" + revision + ")"
	}
	return display
}

type serveOverrides struct {
	Config          *config.Config
	Drivers         func(name string) (model.AgentDriver, error)
	DefaultModel    func(name string) string
	ResolveDriver   func(requested string) (string, string)
	OnReady         func(addr net.Addr)
	onShutdownStart func()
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
		cfg = config.LoadSettings()
	}
	flags := flag.NewFlagSet("terrace serve", flag.ContinueOnError)
	flags.Func("disable-driver", "exclude drivers (comma-separated, repeatable)", func(raw string) error {
		cfg.DisableDrivers(raw)
		return nil
	})
	host := flags.String("host", "127.0.0.1", "TCP listen address")
	port := flags.Int("port", 8088, "TCP listen port (0 selects a free port)")
	uds := flags.String("uds", "", "listen on a Unix-domain socket")
	operatorPath := flags.String("operator-uds", "", "Named systemd operator Unix socket (Linux)")
	channelSocket := flags.String("channel-uds", "", "adapter Unix-domain socket")
	channelAddress := flags.String("channel-listen", "", "adapter loopback TCP address")
	var adapters, recorders []string
	flags.Func("channel-adapter", "adapter ID=token_file (repeatable)", func(spec string) error { adapters = append(adapters, spec); return nil })
	flags.Func("channel-recorder", "record_only adapter ID=token_file (repeatable)", func(spec string) error { recorders = append(recorders, spec); return nil })
	identityFlags := addIdentityFlags(flags)
	dataDir := flags.String("data-dir", cfg.DataDir, "Terrace data directory")
	staticDir := flags.String("static-dir", "", "serve live static assets from disk instead of embedded assets")
	fileScope := flags.String("file-scope", cfg.FileScope, "file access scope: host, home, or workspace")
	unrestricted := flags.Bool("unrestricted-agents", cfg.UnrestrictedAgents, "run agent CLIs with unrestricted permissions")
	allowRemote := flags.Bool("allow-remote", false, "allow non-loopback TCP listening without SSO")
	persona := flags.Bool("persona", config.EnvBool("TERRACE_PERSONA"), "enable invisible-thread Headless/Persona Coordinator mode (disables approval cards)")
	systemPrompt := flags.String("system-prompt", os.Getenv("TERRACE_SYSTEM_PROMPT"), "inline custom persona or standing instructions for Coordinator")
	systemPromptFile := flags.String("system-prompt-file", os.Getenv("TERRACE_SYSTEM_PROMPT_FILE"), "path to a markdown/text file with custom persona or standing instructions")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cfg.ValidateDisabledDrivers(); err != nil {
		return err
	}
	if err := cfg.ValidatePathAliases(); err != nil {
		return err
	}
	if overrides == nil || overrides.Config == nil {
		cfg.ResolveDriverBinaries(config.CatalogDriverOrder())
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if (*channelSocket != "" || *channelAddress != "") && len(adapters)+len(recorders) == 0 {
		return errors.New("channel listeners require --channel-adapter or --channel-recorder")
	}
	seenTokens := map[string]bool{}
	tokens, err := readAdapterTokens(adapters, "channel-adapter", seenTokens)
	if err != nil {
		return err
	}
	recorderTokens, err := readAdapterTokens(recorders, "channel-recorder", seenTokens)
	if err != nil {
		return err
	}
	personaEnabled := *persona
	extraSystemPrompt, err := loadCustomSystemPrompt(*systemPromptFile, *systemPrompt)
	if err != nil {
		return err
	}
	socketPath := *uds
	if socketPath == "" {
		socketPath = cfg.UnixSocket
	}
	resolvedStaticDir := *staticDir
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
	web, operator, err := systemdListenerFromEnv(os.Getpid(), os.Getenv, os.Unsetenv, sdListenFdsStart)
	if err != nil {
		return err
	}
	if web != nil {
		defer web.Close()
	}
	if operator != nil {
		defer operator.Close()
	}
	if web != nil && *operatorPath != "" && web.Addr().Network() == "unix" && web.Addr().String() == *operatorPath {
		return errors.New("operator socket passed as Web listener")
	}
	if operator, err = secureOperator(operator, *operatorPath); err != nil {
		return err
	}
	if web == nil && socketPath == "" && !loopbackHost(bindHost) && !*allowRemote && !cfg.RequireSSO {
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
	signer, err := identityFlags.open(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("turn identity: %w", err)
	}

	listener, cleanup, activated, err := listenWithActivation(bindHost, *port, socketPath, web)
	if err != nil {
		return err
	}
	defer cleanup()

	channelListeners, closeChannels, err := openChannelListeners(*channelSocket, *channelAddress)
	if err != nil {
		return err
	}
	defer closeChannels()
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
	fed, err := server.NewFederation(cfg, store)
	if err != nil {
		return err
	}
	if fed != nil {
		stopSweeper := fed.StartNonceSweeper()
		defer stopSweeper()
	}
	if err := store.PruneChannelDiscoveries(); err != nil {
		return err
	}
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
	bus, worktrees := orchestrator.NewEventBus(), &worktree.Manager{TempDir: cfg.TempDir()}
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
		defaults := cfg.ModelCatalogDefaults()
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
		TurnSigner:    signer,
		ApprovalCards: approvalCards,
		TurnRunner:    turnRunner, LaunchDetachedTurns: config.EnvBool("TERRACE_DETACHED_TURNS"),
		Drivers:               driverGetter,
		IsDriverDisabled:      cfg.IsDriverDisabled,
		IsDriverAvailable:     cfg.IsDriverAvailable,
		DefaultModelForDriver: defaultModelForDriver,
		ResolveDriver:         resolveDriver,
		CachedDrivers:         cfg.CachedDrivers,
		ListedModels:          cfg.ListedModels,
		ValidateWorkerModel:   cfg.ValidateWorkerModel,
		ValidateModelEffort:   cfg.IsValidModelEffort,
		EstimateContextWindow: cfg.EstimateContextWindow,
		DataDirs: orchestrator.DataDirs{
			CtxDir: cfg.CtxDir, WorktreesDir: cfg.WorktreesDir, LibraryDir: cfg.LibraryDir, NotesDir: cfg.NotesDir,
			MemoryDir: cfg.MemoryDir, UploadsDir: cfg.UploadsDir, HubSockPath: cfg.HubSockPath,
		},
	})
	if personaEnabled || extraSystemPrompt != "" {
		orch.SetHeadlessPersona(personaEnabled, extraSystemPrompt)
	}
	// Web Push binds devices to direct SSO users, the same provenance
	// approval cards need, so it runs only where those can work.
	var pushService *notify.Service
	if approvalCards && !config.EnvFalse("TERRACE_WEB_PUSH") {
		if pushService, err = newPushService(cfg, store); err != nil {
			return err
		}
	}
	bridges, err := bridge.New(store, orch, cfg.DataDir, cfg.BridgeListen, cfg.BridgeSocket)
	if err != nil {
		return err
	}
	if bridges != nil {
		defer bridges.Close()
		orch.SetBridgeServer(bridges)
	}
	handler, err := server.New(server.Options{
		Bridges: bridges,
		Config:  cfg, Store: store, Orchestrator: orch, Worktrees: worktrees, Bus: bus,
		StaticDir: resolvedStaticDir, Version: buildVersion(),
		AllowRemoteHost: isRemoteTCP, Notify: pushService, Federation: fed,
	})
	if err != nil {
		return err
	}
	if pushService != nil {
		pushCtx, stopPush := context.WithCancel(context.Background())
		pushDone := make(chan struct{})
		go func() {
			defer close(pushDone)
			pushService.Run(pushCtx, bus)
		}()
		defer func() {
			stopPush()
			<-pushDone
		}()
	}
	if !cfg.IsDriverDisabled("agy") {
		cfg.PrefetchAgyModels()
	}
	if err := orch.StartHubServer(); err != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return errors.Join(err, orch.StopHubServer(stopCtx))
	}

	go orch.RunSVP(ctx, cfg.DataDir)
	httpServer := &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
		MaxHeaderBytes: 64 << 10, ConnContext: server.ApprovalProxyContext,
	}
	serveErr := make(chan error, 4+len(channelListeners))
	if bridges != nil {
		bridges.Start(serveErr)
	}
	channelServer := &http.Server{Handler: handler.ChannelHandlerWithRecorders(tokens, recorderTokens), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10}
	var operatorServer *http.Server
	if operator != nil {
		operatorServer = &http.Server{Handler: handler.OperatorHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10}
		go func() { serveErr <- operatorServer.Serve(operator) }()
	}
	for _, l := range channelListeners {
		go func() { serveErr <- channelServer.Serve(l) }()
	}
	diskCtx, stopDisk := context.WithCancel(ctx)
	scheduleDone := make(chan struct{})
	go func() { defer close(scheduleDone); orch.MonitorSchedules(diskCtx) }()
	idleDone := make(chan struct{})
	go func() { defer close(idleDone); handler.MonitorIdleCompact(diskCtx) }()
	diskDone := make(chan struct{})
	go func() { defer close(diskDone); handler.MonitorDisk(diskCtx) }()
	go func() { serveErr <- httpServer.Serve(listener) }()
	if overrides != nil && overrides.OnReady != nil {
		overrides.OnReady(listener.Addr())
	}
	slog.Info("Terrace listening", "address", listener.Addr(), "socket_activated", activated, "live_static", resolvedStaticDir != "", "persona", personaEnabled)
	// Expire idle adapters' discovery metadata even when no operator opens the UI.
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
serving:
	for {
		select {
		case <-ctx.Done():
			if overrides != nil && overrides.onShutdownStart != nil {
				overrides.onShutdownStart()
			}
			break serving
		case err = <-serveErr:
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			break serving
		case <-prune.C:
			if pruneErr := store.PruneChannelDiscoveries(); pruneErr != nil {
				slog.Warn("prune channel discoveries", "error", pruneErr)
			}
		}
	}

	stopDisk()
	<-diskDone
	<-idleDone
	<-scheduleDone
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
	channelErr := channelServer.Shutdown(shutdownCtx)
	if channelErr != nil {
		channelErr = errors.Join(channelErr, channelServer.Close())
	}
	var operatorErr error
	if operatorServer != nil {
		operatorErr = operatorServer.Shutdown(shutdownCtx)
		if operatorErr != nil {
			operatorErr = errors.Join(operatorErr, operatorServer.Close())
		}
	}
	return errors.Join(err, <-httpDone, <-wsDone, hubErr, channelErr, operatorErr)
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func listenWithActivation(host string, port int, socket string, inherited net.Listener) (net.Listener, func(), bool, error) {
	if listener := inherited; listener != nil {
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
	if err := mcp.PrepareUnixSocket(path, 0750); err != nil {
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
