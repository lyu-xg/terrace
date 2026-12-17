package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/execrun"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type cliMockDriver struct {
	run func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error
}

func (m *cliMockDriver) Name() string              { return "codex" }
func (m *cliMockDriver) SupportsNativeSteer() bool { return false }
func (m *cliMockDriver) SteerActiveTurn(context.Context, string, string) (bool, error) {
	return false, nil
}
func (m *cliMockDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	return m.run(ctx, req, emit)
}

func injectMockDriver(drv model.AgentDriver) func(*execrun.Options) {
	return func(opts *execrun.Options) {
		opts.SettleWindow = 30 * time.Millisecond
		opts.IsAvailable = func(string) bool { return true }
		opts.DefaultModel = func(name string) string {
			switch name {
			case "codex":
				return "gpt-5.4"
			case "claude":
				return "sonnet"
			case "agy":
				return "gemini-2.5-pro-high"
			default:
				return ""
			}
		}
		opts.ModelCatalog = func() config.ModelCatalog {
			return config.ModelCatalog{
				Drivers: []config.DriverOption{
					{ID: "codex", Available: true, Models: []config.ModelOption{{ID: "gpt-5.4"}}},
					{ID: "agy", Available: true, Models: []config.ModelOption{{ID: "gemini-2.5-pro-high"}}},
				},
				Defaults: config.CatalogDefaults{
					CoordinatorDriver: "codex", CoordinatorModel: "gpt-5.4",
					WorkerDriver: "codex", WorkerModel: "gpt-5.4",
				},
			}
		}
		opts.Drivers = func(string) (model.AgentDriver, error) { return drv, nil }
	}
}

func TestExecCLIStdinAndSystemPromptFile(t *testing.T) {
	cwd := t.TempDir()
	promptFile := filepath.Join(t.TempDir(), "SOUL.md")
	if err := os.WriteFile(promptFile, []byte("You are the operations assistant."), 0600); err != nil {
		t.Fatal(err)
	}

	var captured model.TurnRequest
	drv := &cliMockDriver{
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			captured = req
			emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "收到，我来核对。"}})
			return nil
		},
	}

	// Test stdin with omitted positional args + --persona + --system-prompt-file + --effort + --approval-mode.
	t.Run("stdin_omitted_and_persona_file", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		var gotApprovalMode string
		err := runExecWithOverrides([]string{
			"--cwd", cwd,
			"--model", "gpt-5.4",
			"--effort", "high",
			"--persona",
			"--system-prompt-file", promptFile,
			"--system-prompt", "Reply concisely in Chinese.",
			"--approval-mode", "auto_local",
			"--output", "json",
		}, strings.NewReader("帮我查一下状态\n"), &stdout, &stderr, func(opts *execrun.Options) {
			gotApprovalMode = opts.ApprovalMode
			injectMockDriver(drv)(opts)
		})
		if err != nil {
			t.Fatalf("runExec failed: %v", err)
		}
		if gotApprovalMode != model.ApprovalModeAutoLocal {
			t.Fatalf("approval mode = %q, want %q", gotApprovalMode, model.ApprovalModeAutoLocal)
		}
		if captured.Prompt != "帮我查一下状态" {
			t.Fatalf("prompt from stdin = %q, want %q", captured.Prompt, "帮我查一下状态")
		}
		if captured.Effort != "high" {
			t.Fatalf("effort = %q, want high", captured.Effort)
		}
		for _, want := range []string{
			"# Persona and Standing Instructions",
			"You are the operations assistant.",
			"Reply concisely in Chinese.",
			"# Headless Execution & Parallel Delegation Rules",
			"`request_approval`",
		} {
			if !strings.Contains(captured.SystemContext, want) {
				t.Fatalf("SystemContext missing %q:\n%s", want, captured.SystemContext)
			}
		}
		if strings.Contains(captured.SystemContext, "Project Approval Policy:") {
			t.Fatalf("SystemContext should not inject conflicting approval_auto_*.md policy text:\n%s", captured.SystemContext)
		}
		if strings.Contains(captured.SystemContext, "thread://") || strings.Contains(captured.TurnContext, "Terrace") {
			t.Fatalf("persona context leaked thread:// or Terrace branding:\n%s\n%s", captured.SystemContext, captured.TurnContext)
		}
		var parsed execrun.Result
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("decode json stdout: %v", err)
		}
		if parsed.Reply != "收到，我来核对。" {
			t.Fatalf("unexpected reply: %q", parsed.Reply)
		}
	})

	// Test explicit "-" positional arg reads from stdin.
	t.Run("stdin_dash_arg", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		err := runExecWithOverrides([]string{
			"--cwd", cwd,
			"--model", "gpt-5.4",
			"-",
		}, strings.NewReader("prompt via dash"), &stdout, &stderr, injectMockDriver(drv))
		if err != nil {
			t.Fatalf("runExec dash failed: %v", err)
		}
		if captured.Prompt != "prompt via dash" {
			t.Fatalf("prompt = %q, want %q", captured.Prompt, "prompt via dash")
		}
		if stdout.String() != "收到，我来核对。\n" {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})
}

func TestExecCLIValidationAndUnknownCommandHelp(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	if err := run([]string{"does-not-exist"}); err == nil || !strings.Contains(err.Error(), "exec") {
		t.Fatalf("unknown command error should list exec, got: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := runExec([]string{"--help"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("exec --help failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "-persona") || !strings.Contains(stderr.String(), "-wait-workers") {
		t.Fatalf("exec --help missing expected flags:\n%s", stderr.String())
	}

	// Invalid flag values fail fast with clear errors.
	if err := runExecWithOverrides([]string{"--cwd", t.TempDir(), "--output", "xml", "hi"}, nil, &stdout, &stderr, injectMockDriver(&cliMockDriver{})); err == nil || !strings.Contains(err.Error(), "invalid --output") {
		t.Fatalf("expected invalid --output error, got: %v", err)
	}
	if err := runExecWithOverrides([]string{"--cwd", t.TempDir(), "--approval-mode", "bogus", "hi"}, nil, &stdout, &stderr, injectMockDriver(&cliMockDriver{})); err == nil || !strings.Contains(err.Error(), "invalid --approval-mode") {
		t.Fatalf("expected invalid --approval-mode error, got: %v", err)
	}
	if err := runExecWithOverrides([]string{"--cwd", t.TempDir(), "--driver", "codex", "--effort", "bogus", "hi"}, nil, &stdout, &stderr, injectMockDriver(&cliMockDriver{})); err == nil || !strings.Contains(err.Error(), "invalid --effort") {
		t.Fatalf("expected invalid --effort error, got: %v", err)
	}
	if err := runExecWithOverrides([]string{"--cwd", t.TempDir(), "--driver", "codex", "--model", "gpt-5.4", "--effort", "ultra", "hi"}, nil, &stdout, &stderr, injectMockDriver(&cliMockDriver{})); err == nil || !strings.Contains(err.Error(), "invalid --effort") {
		t.Fatalf("expected invalid --effort error for gpt-5.4 ultra, got: %v", err)
	}

	// Lock contention via cmd/terrace lockDataDir interoperability.
	dir := t.TempDir()
	lock, err := lockDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	err = runExecWithOverrides([]string{
		"--cwd", t.TempDir(),
		"--data-dir", dir,
		"hello",
	}, nil, &stdout, &stderr, injectMockDriver(&cliMockDriver{}))
	if err == nil || !strings.Contains(err.Error(), "already locked") {
		t.Fatalf("expected lock contention error between serve and exec locks, got: %v", err)
	}
}

func startCLIUnixServe(t *testing.T, extraArgs []string, drv model.AgentDriver) (sockPath string, stop func()) {
	t.Helper()
	// Keep CLI serve tests hermetic regardless of parent Terrace service env vars.
	t.Setenv("TERRACE_DETACHED_TURNS", "0")
	t.Setenv("TERRACE_REQUIRE_SSO", "0")
	t.Setenv("TERRACE_PERSONA", "")
	t.Setenv("TERRACE_SYSTEM_PROMPT", "")
	t.Setenv("TERRACE_SYSTEM_PROMPT_FILE", "")

	dir, err := os.MkdirTemp("/tmp", "terrace-cli-srv-*")
	if err != nil {
		t.Fatalf("create short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	dataDir := filepath.Join(dir, "d")
	sockPath = filepath.Join(dir, "w.sock")
	cfg := &config.Config{
		FileScope: "host",
		CodexBin:  "/bin/sh",
	}
	cfg.SetDataDir(dataDir)

	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)

	args := append([]string{"--data-dir", dataDir, "--uds", sockPath}, extraArgs...)
	go func() {
		done <- serveWithOverrides(ctx, args, &serveOverrides{
			Config: cfg,
			Drivers: func(string) (model.AgentDriver, error) {
				return drv, nil
			},
			OnReady: func(net.Addr) {
				close(ready)
			},
		})
	}()

	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("serveWithOverrides exited before ready: %v", err)
	// OnReady follows a full database migration on a fresh temp directory.
	// Under -race, allow the migration to finish before asserting readiness.
	case <-time.After(45 * time.Second):
		cancel()
		t.Fatal("timed out waiting for serveWithOverrides to listen")
	}

	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("serveWithOverrides shutdown error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("timed out shutting down serveWithOverrides")
			}
		})
	}
	t.Cleanup(stop)
	return sockPath, stop
}

func TestWorkerDriversThroughCLI(t *testing.T) {
	for _, mode := range []string{"serve", "exec"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("TERRACE_SERVER", "")
			t.Setenv("TERRACE_SVP_SCHEDULED", "")
			drv := &cliMockDriver{run: func(_ context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
				t.Setenv("TERRACE_HUB_SOCK", req.HubSock)
				t.Setenv("TERRACE_MCP_TOKEN", req.MCPToken)
				t.Setenv("TERRACE_THREAD_ROLE", req.Role)
				var out bytes.Buffer
				if err := mcp.RunStdioBridge(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), &out); err != nil {
					return err
				}
				var reply struct {
					Result struct {
						Tools []struct {
							Name        string
							InputSchema struct {
								Properties map[string]struct{ Enum []string }
							}
						}
					}
				}
				if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
					return err
				}
				for _, tool := range reply.Result.Tools {
					if tool.Name == "spawn_worker_thread" {
						drivers := strings.Join(tool.InputSchema.Properties["driver"].Enum, ",")
						emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": drivers}})
						return nil
					}
				}
				return errors.New("missing spawn_worker_thread")
			}}
			args := []string{"--project", "Example", "--cwd", t.TempDir(), "List worker drivers"}
			var stdout, stderr bytes.Buffer
			var err error
			if mode == "serve" {
				sock, _ := startCLIUnixServe(t, nil, drv)
				err = runExec(append([]string{"--server", sock}, args...), nil, &stdout, &stderr)
			} else {
				err = runExecWithOverrides(args, nil, &stdout, &stderr, func(opts *execrun.Options) {
					injectMockDriver(drv)(opts)
					opts.IsAvailable = func(name string) bool { return name == "codex" }
				})
			}
			if err != nil || strings.TrimSpace(stdout.String()) != "codex" {
				t.Fatalf("worker drivers = %q, err = %v, stderr = %s", stdout.String(), err, stderr.String())
			}
		})
	}
}

func TestServePersonaVsDefaultWithExecServer(t *testing.T) {
	cwd := t.TempDir()
	personaFile := filepath.Join(t.TempDir(), "PERSONA.md")
	if err := os.WriteFile(personaFile, []byte("You are a direct-report ops specialist."), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Dedicated `terrace serve --persona --system-prompt-file` injects coordinator_headless.md + custom persona.
	var personaMu sync.Mutex
	var personaSysCtx string
	personaDrv := &cliMockDriver{
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			personaMu.Lock()
			personaSysCtx = req.SystemContext
			personaMu.Unlock()
			emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "persona reply"}})
			return nil
		},
	}
	personaSock, _ := startCLIUnixServe(t, []string{"--persona", "--system-prompt-file", personaFile}, personaDrv)

	// Exercise TERRACE_SERVER env fallback via CLI runExec!
	t.Setenv("TERRACE_SERVER", "unix://"+personaSock)
	var stdout1, stderr1 bytes.Buffer
	if err := runExec([]string{
		"--cwd", cwd,
		"--project", "dm:persona-check",
		"check service health",
	}, strings.NewReader(""), &stdout1, &stderr1); err != nil {
		t.Fatalf("exec against --persona server failed: %v\nstderr: %s", err, stderr1.String())
	}
	if stdout1.String() != "persona reply\n" {
		t.Fatalf("persona stdout = %q, want %q", stdout1.String(), "persona reply\n")
	}
	personaMu.Lock()
	gotPersonaCtx := personaSysCtx
	personaMu.Unlock()
	for _, want := range []string{
		"# Persona and Standing Instructions",
		"You are a direct-report ops specialist.",
		"# Headless Execution & Parallel Delegation Rules",
	} {
		if !strings.Contains(gotPersonaCtx, want) {
			t.Fatalf("--persona server SystemContext missing %q:\n%s", want, gotPersonaCtx)
		}
	}
	for _, forbidden := range []string{
		"## Your Role: Project Coordinator",
		"Approval cards are disabled for this runtime",
		"thread://",
	} {
		if strings.Contains(gotPersonaCtx, forbidden) {
			t.Fatalf("--persona server SystemContext leaked %q:\n%s", forbidden, gotPersonaCtx)
		}
	}

	// 2. Default `terrace serve` (without --persona) keeps standard coordinator.md unchanged.
	var defaultMu sync.Mutex
	var defaultSysCtx string
	defaultDrv := &cliMockDriver{
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			defaultMu.Lock()
			defaultSysCtx = req.SystemContext
			defaultMu.Unlock()
			emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "default reply"}})
			return nil
		},
	}
	defaultSock, _ := startCLIUnixServe(t, nil, defaultDrv)

	var stdout2, stderr2 bytes.Buffer
	if err := runExec([]string{
		"--server", defaultSock,
		"--cwd", cwd,
		"--project", "dm:default-check",
		"check service health",
	}, strings.NewReader(""), &stdout2, &stderr2); err != nil {
		t.Fatalf("exec against default server failed: %v\nstderr: %s", err, stderr2.String())
	}
	if stdout2.String() != "default reply\n" {
		t.Fatalf("default stdout = %q, want %q", stdout2.String(), "default reply\n")
	}
	defaultMu.Lock()
	gotDefaultCtx := defaultSysCtx
	defaultMu.Unlock()
	if !strings.Contains(gotDefaultCtx, "## Your Role: Project Coordinator") {
		t.Fatalf("default server SystemContext missing standard coordinator.md:\n%s", gotDefaultCtx)
	}
	if strings.Contains(gotDefaultCtx, "# Headless Execution & Parallel Delegation Rules") {
		t.Fatalf("default server unexpectedly used coordinator_headless.md:\n%s", gotDefaultCtx)
	}
}
