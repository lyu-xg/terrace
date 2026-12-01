package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/execrun"
)

const maxStdinPromptBytes = 4 * 1024 * 1024

func runExec(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return runExecWithOverrides(args, stdin, stdout, stderr, nil)
}

func runExecWithOverrides(args []string, stdin io.Reader, stdout, stderr io.Writer, customize func(*execrun.Options)) error {
	cfg := config.Load()
	flags := flag.NewFlagSet("terrace exec", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: terrace exec [flags] [prompt...]")
		fmt.Fprintln(stderr, "\nRun a headless Terrace turn with default-parallel Worker convergence,")
		fmt.Fprintln(stderr, "either standalone (in-process) or as a thin client against a running `terrace serve` (--server).")
		fmt.Fprintln(stderr, "Pass the prompt as positional arguments, or via stdin when omitted or \"-\".")
		fmt.Fprintln(stderr, "\nServer client mode (--server / TERRACE_SERVER):")
		fmt.Fprintln(stderr, "  Requires --project. Targets a local/dedicated non-SSO terrace serve instance over")
		fmt.Fprintln(stderr, "  http://, https://, unix:///path.sock, or a Unix socket path.")
		fmt.Fprintln(stderr, "  Server-owned flags (--data-dir, --keep-data, --persona/--hide-threads,")
		fmt.Fprintln(stderr, "  --file-scope, --unrestricted-agents) must be configured on terrace serve instead.")
		fmt.Fprintln(stderr, "  --system-prompt / --system-prompt-file apply to project custom_instructions.")
		fmt.Fprintln(stderr, "\nFlags:")
		flags.PrintDefaults()
	}

	serverTarget := flags.String("server", os.Getenv("TERRACE_SERVER"), "Target running terrace serve instance (http(s)://host:port, unix:///path.sock, or socket path; defaults to TERRACE_SERVER)")
	driverName := flags.String("driver", "", "Agent driver: claude, codex, pi, or agy (auto-inferred from --model or installed CLI when omitted)")
	modelName := flags.String("model", "", "Model override (workers inherit --model or driver default when --worker-model is omitted)")
	workerDriver := flags.String("worker-driver", "", "Worker agent driver override: claude, codex, pi, or agy")
	workerModel := flags.String("worker-model", "", "Worker model override")
	effort := flags.String("effort", "", "Reasoning effort override (minimal, low, medium, high, xhigh, max, ultra)")
	cwd := flags.String("cwd", "", "Workspace directory (defaults to current working directory)")
	dataDir := flags.String("data-dir", "", "Persistent Terrace data directory for standalone mode (incompatible with --server)")
	keepData := flags.Bool("keep-data", false, "Keep the ephemeral temporary data directory on exit (standalone mode only)")
	projectKey := flags.String("project", "", "Project ID or exact name to reuse or auto-create (required with --server)")
	threadKey := flags.String("thread", "", "Thread ID or exact title to reuse or auto-create within the project instead of the Coordinator thread")
	workspaceMode := flags.String("workspace-mode", "", "Workspace mode when creating a new --thread: shared (default) or worktree")
	persona := flags.Bool("persona", false, "Enable invisible-thread Headless/Persona Coordinator mode (standalone only; set on terrace serve with --server)")
	hideThreads := flags.Bool("hide-threads", false, "Alias for --persona; hide underlying worker threads from end-user output")
	systemPrompt := flags.String("system-prompt", "", "Inline custom persona or standing instructions (project custom_instructions in --server mode)")
	systemPromptFile := flags.String("system-prompt-file", "", "Path to a markdown/text file with custom persona or standing instructions")
	approvalMode := flags.String("approval-mode", "", "Project approval policy: standard, auto_local, or auto_all")
	unrestricted := flags.Bool("unrestricted-agents", cfg.UnrestrictedAgents, "Run agent CLIs with unrestricted permissions (standalone only)")
	fileScope := flags.String("file-scope", cfg.FileScope, "File access scope: host, home, or workspace (standalone only)")
	waitWorkers := flags.Bool("wait-workers", true, "Wait for all spawned workers and Coordinator final synthesis before exiting (Coordinator thread only)")
	timeout := flags.Duration("timeout", 15*time.Minute, "Maximum run duration before cancelling active turns")
	output := flags.String("output", execrun.OutputText, "Output format: text, json, or stream-json")
	quiet := flags.Bool("quiet", false, "Suppress stderr progress logs")
	verbose := flags.Bool("verbose", false, "Emit verbose progress logs to stderr")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	explicit := map[string]bool{}
	flags.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})

	prompt, err := readExecPrompt(flags.Args(), stdin)
	if err != nil {
		return err
	}
	combinedSystemPrompt, err := loadCustomSystemPrompt(*systemPromptFile, *systemPrompt)
	if err != nil {
		return err
	}

	opts := execrun.Options{
		Prompt:                prompt,
		Server:                *serverTarget,
		Cwd:                   *cwd,
		DataDir:               *dataDir,
		KeepData:              *keepData,
		ProjectKey:            *projectKey,
		ThreadKey:             *threadKey,
		WorkspaceMode:         *workspaceMode,
		Driver:                *driverName,
		Model:                 *modelName,
		WorkerDriver:          *workerDriver,
		WorkerModel:           *workerModel,
		Effort:                *effort,
		Persona:               *persona || *hideThreads,
		SystemPrompt:          combinedSystemPrompt,
		ApprovalMode:          *approvalMode,
		UnrestrictedAgents:    *unrestricted,
		FileScope:             *fileScope,
		WaitWorkers:           *waitWorkers,
		Timeout:               *timeout,
		OutputFormat:          *output,
		Quiet:                 *quiet,
		Verbose:               *verbose,
		ExplicitCwd:           explicit["cwd"],
		ExplicitDriver:        explicit["driver"],
		ExplicitModel:         explicit["model"],
		ExplicitWorkerDriver:  explicit["worker-driver"],
		ExplicitWorkerModel:   explicit["worker-model"],
		ExplicitEffort:        explicit["effort"],
		ExplicitSystemPrompt:  explicit["system-prompt"] || explicit["system-prompt-file"],
		ExplicitApprovalMode:  explicit["approval-mode"],
		ExplicitUnrestricted:  explicit["unrestricted-agents"],
		ExplicitFileScope:     explicit["file-scope"],
		ExplicitWorkspaceMode: explicit["workspace-mode"],
		ExplicitWaitWorkers:   explicit["wait-workers"],
		Config:                cfg,
		Stdout:                stdout,
		Stderr:                stderr,
	}
	if customize != nil {
		customize(&opts)
	}

	restoreLogger := configureExecLogger(stderr, opts.Quiet, opts.Verbose)
	defer restoreLogger()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	_, err = execrun.Run(ctx, opts)
	return err
}

func configureExecLogger(stderr io.Writer, quiet, verbose bool) func() {
	prev := slog.Default()
	var w io.Writer = stderr
	level := slog.LevelWarn
	if quiet {
		w = io.Discard
		level = slog.LevelError
	} else if verbose {
		level = slog.LevelInfo
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})))
	return func() { slog.SetDefault(prev) }
}

func readExecPrompt(posArgs []string, stdin io.Reader) (string, error) {
	readFromStdin := false
	if len(posArgs) == 1 && posArgs[0] == "-" {
		readFromStdin = true
	} else if len(posArgs) == 0 && stdin != nil && !isTerminalReader(stdin) {
		readFromStdin = true
	}
	if readFromStdin {
		if stdin == nil {
			return "", errors.New("prompt is required (stdin is unavailable)")
		}
		limited := io.LimitReader(stdin, maxStdinPromptBytes+1)
		data, err := io.ReadAll(limited)
		if err != nil {
			return "", fmt.Errorf("read prompt from stdin: %w", err)
		}
		if len(data) > maxStdinPromptBytes {
			return "", fmt.Errorf("stdin prompt exceeds maximum size of %d bytes", maxStdinPromptBytes)
		}
		prompt := strings.TrimSpace(string(data))
		if prompt == "" {
			return "", errors.New("prompt is required (stdin was empty)")
		}
		return prompt, nil
	}
	prompt := strings.TrimSpace(strings.Join(posArgs, " "))
	if prompt == "" {
		return "", errors.New("prompt is required (pass positional arguments or pipe via stdin)")
	}
	return prompt, nil
}

func isTerminalReader(r io.Reader) bool {
	file, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func loadCustomSystemPrompt(filePath, inline string) (string, error) {
	var parts []string
	if trimmedPath := strings.TrimSpace(filePath); trimmedPath != "" {
		abs, err := resolveCLIPath(trimmedPath)
		if err != nil {
			return "", fmt.Errorf("resolve --system-prompt-file: %w", err)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return "", fmt.Errorf("read --system-prompt-file %q: %w", abs, err)
		}
		if text := strings.TrimSpace(string(data)); text != "" {
			parts = append(parts, text)
		}
	}
	if text := strings.TrimSpace(inline); text != "" {
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n"), nil
}
