package execrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

type mockDriver struct {
	name string
	run  func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error
}

func (m *mockDriver) Name() string              { return m.name }
func (m *mockDriver) SupportsNativeSteer() bool { return false }
func (m *mockDriver) SteerActiveTurn(context.Context, string, string) (bool, error) {
	return false, nil
}
func (m *mockDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	return m.run(ctx, req, emit)
}

func callRealMCP(t *testing.T, hubSock, token, tool string, args map[string]any) map[string]any {
	t.Helper()
	conn, err := net.DialTimeout("unix", hubSock, 2*time.Second)
	if err != nil {
		t.Fatalf("dial MCP hub %s: %v", hubSock, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reqPayload := map[string]any{
		"token": token,
		"tool":  tool,
		"args":  args,
	}
	data, err := json.Marshal(reqPayload)
	if err != nil {
		t.Fatalf("marshal MCP call: %v", err)
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		t.Fatalf("write MCP call: %v", err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read MCP response for %s: %v", tool, err)
	}
	var resp map[string]any
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("decode MCP response %q: %v", string(line), err)
	}
	if errMsg, ok := resp["error"].(string); ok && errMsg != "" {
		t.Fatalf("MCP tool %s failed: %s", tool, errMsg)
	}
	return resp
}

func testCatalog(available ...string) config.ModelCatalog {
	avail := map[string]bool{}
	for _, d := range available {
		avail[d] = true
	}
	drivers := []config.DriverOption{
		{ID: "claude", Label: "Claude", Available: avail["claude"], Models: []config.ModelOption{{ID: "sonnet"}, {ID: "opus"}}},
		{ID: "codex", Label: "Codex", Available: avail["codex"], Models: []config.ModelOption{{ID: "gpt-5.4"}, {ID: "gpt-5.3-codex"}}},
		{ID: "pi", Label: "Pi", Available: avail["pi"], Models: []config.ModelOption{{ID: "openrouter/anthropic/claude-sonnet-4.6"}}},
		{ID: "agy", Label: "Antigravity", Available: avail["agy"], Models: []config.ModelOption{{ID: "gemini-2.5-pro-high"}}},
	}
	var defs config.CatalogDefaults
	for _, d := range drivers {
		if d.Available {
			defs = config.CatalogDefaults{
				CoordinatorDriver: d.ID,
				CoordinatorModel:  d.Models[0].ID,
				WorkerDriver:      d.ID,
				WorkerModel:       d.Models[0].ID,
			}
			break
		}
	}
	return config.ModelCatalog{Drivers: drivers, Defaults: defs}
}

func baseTestOptions(t *testing.T, drv *mockDriver) Options {
	t.Helper()
	return Options{
		Cwd:          t.TempDir(),
		WaitWorkers:  true,
		Timeout:      15 * time.Second,
		SettleWindow: 40 * time.Millisecond,
		Config:       &config.Config{FileScope: "host"},
		IsAvailable:  func(name string) bool { return true },
		DefaultModel: func(name string) string {
			switch name {
			case "codex":
				return "gpt-5.4"
			case "claude":
				return "sonnet"
			case "agy":
				return "gemini-2.5-pro-high"
			case "pi":
				return "openrouter/anthropic/claude-sonnet-4.6"
			default:
				return ""
			}
		},
		ModelCatalog: func() config.ModelCatalog {
			return testCatalog("agy", "codex", "claude", "pi")
		},
		Drivers: func(name string) (model.AgentDriver, error) {
			return drv, nil
		},
	}
}

func TestInferDriverFromModel(t *testing.T) {
	cases := []struct {
		model string
		want  string
	}{
		{"gpt-5.4", "codex"},
		{"gpt-5.4-mini", "codex"},
		{"GPT-5.3-codex", "codex"},
		{"o3", "codex"},
		{"o3-mini", "codex"},
		{"o4-mini", "codex"},
		{"o1-pro", "codex"},
		{"codex-latest", "codex"},
		{"claude-sonnet-4-6", "claude"},
		{"claude-opus-4-6", "claude"},
		{"sonnet", "claude"},
		{"opus", "claude"},
		{"haiku", "claude"},
		{"gemini-2.5-pro-high", "agy"},
		{"gemini-2.5-flash-high", "agy"},
		{"openrouter/anthropic/claude-sonnet-4.6", "pi"},
		{"openai/gpt-5.4", "pi"},
		{"anthropic/claude-sonnet-4-6", "pi"},
		{"custom-unknown-model", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := InferDriverFromModel(tc.model); got != tc.want {
			t.Errorf("InferDriverFromModel(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}

func TestDriverInferenceAndFallbackEndToEnd(t *testing.T) {
	cases := []struct {
		name           string
		driverFlag     string
		modelFlag      string
		workerDriver   string
		workerModel    string
		available      []string
		wantCoordDrv   string
		wantCoordModel string
		wantWorkDrv    string
		wantWorkModel  string
	}{
		{
			name: "infer codex from gpt-5.4 and inherit worker model",
			modelFlag: "gpt-5.4", available: []string{"agy", "codex"},
			wantCoordDrv: "codex", wantCoordModel: "gpt-5.4",
			wantWorkDrv: "codex", wantWorkModel: "gpt-5.4",
		},
		{
			name: "infer pi from provider/model",
			modelFlag: "openrouter/openai/gpt-5.4", available: []string{"agy", "pi"},
			wantCoordDrv: "pi", wantCoordModel: "openrouter/openai/gpt-5.4",
			wantWorkDrv: "pi", wantWorkModel: "openrouter/openai/gpt-5.4",
		},
		{
			name: "infer claude from claude-*",
			modelFlag: "claude-sonnet-4-6", available: []string{"claude", "codex"},
			wantCoordDrv: "claude", wantCoordModel: "claude-sonnet-4-6",
			wantWorkDrv: "claude", wantWorkModel: "claude-sonnet-4-6",
		},
		{
			name: "infer agy from gemini-* with distinct worker driver",
			modelFlag: "gemini-2.5-pro-high", workerDriver: "codex", available: []string{"agy", "codex"},
			wantCoordDrv: "agy", wantCoordModel: "gemini-2.5-pro-high",
			wantWorkDrv: "codex", wantWorkModel: "gpt-5.4",
		},
		{
			name: "unknown model falls back to installed default driver",
			modelFlag: "my-custom-model", available: []string{"codex"},
			wantCoordDrv: "codex", wantCoordModel: "my-custom-model",
			wantWorkDrv: "codex", wantWorkModel: "my-custom-model",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			avail := map[string]bool{}
			for _, a := range tc.available {
				avail[a] = true
			}
			var gotCoordDrv, gotCoordModel, gotWorkDrv, gotWorkModel string
			drv := &mockDriver{
				name: "mock",
				run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
					if req.Role == "coordinator" {
						gotCoordModel = req.Model
						if strings.Contains(req.TurnContext, "direct user message") {
							resp := callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
								"title": "Check defaults", "brief": "Ping", "workspace_mode": "shared",
							})
							gotWorkDrv, _ = resp["driver"].(string)
							gotWorkModel, _ = resp["model"].(string)
						}
						emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "ok"}})
						return nil
					}
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "worker ok"}})
					return nil
				},
			}
			opts := baseTestOptions(t, drv)
			opts.Prompt = "test driver resolution"
			opts.Driver = tc.driverFlag
			opts.Model = tc.modelFlag
			opts.WorkerDriver = tc.workerDriver
			opts.WorkerModel = tc.workerModel
			opts.ExplicitModel = tc.modelFlag != ""
			opts.IsAvailable = func(name string) bool { return avail[name] }
			opts.ModelCatalog = func() config.ModelCatalog { return testCatalog(tc.available...) }
			opts.Drivers = func(name string) (model.AgentDriver, error) {
				if !avail[name] {
					return nil, fmt.Errorf("agent driver is unavailable: %s", name)
				}
				if gotCoordDrv == "" {
					gotCoordDrv = name
				}
				return drv, nil
			}
			var stdout, stderr bytes.Buffer
			opts.Stdout, opts.Stderr = &stdout, &stderr
			res, err := Run(context.Background(), opts)
			if err != nil {
				t.Fatalf("Run failed: %v", err)
			}
			if res.Driver != tc.wantCoordDrv || gotCoordModel != tc.wantCoordModel {
				t.Fatalf("coordinator = (%s, %s), want (%s, %s)", res.Driver, gotCoordModel, tc.wantCoordDrv, tc.wantCoordModel)
			}
			if gotWorkDrv != tc.wantWorkDrv || gotWorkModel != tc.wantWorkModel {
				t.Fatalf("worker = (%s, %s), want (%s, %s)", gotWorkDrv, gotWorkModel, tc.wantWorkDrv, tc.wantWorkModel)
			}
		})
	}
}

func TestEphemeralOneShotTextJSONAndCleanup(t *testing.T) {
	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "Hello from Terrace!"}})
			emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Hello from Terrace!"}})
			return nil
		},
	}

	// Text output + ephemeral cleanup.
	t.Run("text_and_cleanup", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		opts := baseTestOptions(t, drv)
		opts.Prompt = "say hello"
		opts.Model = "gpt-5.4"
		opts.OutputFormat = OutputText
		opts.Verbose = true
		opts.Stdout, opts.Stderr = &stdout, &stderr

		res, err := Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if stdout.String() != "Hello from Terrace!\n" {
			t.Fatalf("stdout polluted or mismatched: %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "terrace exec:") {
			t.Fatalf("expected verbose log on stderr, got: %q", stderr.String())
		}
		if _, err := os.Stat(res.DataDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ephemeral data dir %q was not cleaned up (stat err=%v)", res.DataDir, err)
		}
	})

	// JSON output + --keep-data preserves ephemeral directory.
	t.Run("json_and_keep_data", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		opts := baseTestOptions(t, drv)
		opts.Prompt = "say hello json"
		opts.Model = "gpt-5.4"
		opts.OutputFormat = OutputJSON
		opts.KeepData = true
		opts.Stdout, opts.Stderr = &stdout, &stderr

		res, err := Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		defer os.RemoveAll(res.DataDir)

		var parsed Result
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("invalid JSON stdout %q: %v", stdout.String(), err)
		}
		if parsed.ProjectID == "" || parsed.ThreadID == "" || parsed.Reply != "Hello from Terrace!" || parsed.Turns != 1 || parsed.Workers == nil {
			t.Fatalf("unexpected JSON result: %+v", parsed)
		}
		if _, err := os.Stat(res.DataDir); err != nil {
			t.Fatalf("expected --keep-data dir %q to remain: %v", res.DataDir, err)
		}
	})
}

func TestMultiWorkerParallelConvergence(t *testing.T) {
	for _, format := range []string{OutputText, OutputJSON, OutputStreamJSON} {
		t.Run(format, func(t *testing.T) {
			var coordTurn atomic.Int32
			var workersStarted sync.WaitGroup
			workersStarted.Add(2)
			releaseWorkers := make(chan struct{})

			var mu sync.Mutex
			var seenReports []string

			drv := &mockDriver{
				name: "codex",
				run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
					if req.Role == "coordinator" {
						turn := coordTurn.Add(1)
						if turn == 1 {
							// Spawn 2 parallel workers over the REAL MCP Unix socket!
							callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
								"title": "Audit Auth", "brief": "Inspect auth module", "workspace_mode": "shared",
							})
							callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
								"title": "Audit DB", "brief": "Inspect DB migrations", "workspace_mode": "shared",
							})
							interim := "Dispatching two workers in parallel..."
							emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": interim}})
							emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": interim}})
							return nil
						}
						mu.Lock()
						seenReports = append(seenReports, req.Prompt)
						allSeen := strings.Join(seenReports, "\n")
						haveBoth := strings.Contains(allSeen, "AUTH_OK") && strings.Contains(allSeen, "DB_OK")
						mu.Unlock()
						reply := "Waiting for remaining worker..."
						if haveBoth {
							reply = "Final synthesis: Auth (AUTH_OK) and DB (DB_OK) both passed."
						}
						emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": reply}})
						emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": reply}})
						return nil
					}

					// Worker turn: wait until BOTH workers are executing concurrently!
					workersStarted.Done()
					select {
					case <-releaseWorkers:
					case <-ctx.Done():
						return ctx.Err()
					}
					if strings.Contains(req.Prompt, "auth") {
						emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "AUTH_OK: token validation clean"}})
					} else {
						emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "DB_OK: migrations clean"}})
					}
					return nil
				},
			}

			// Release both workers ONLY after verifying both started in parallel!
			go func() {
				workersStarted.Wait()
				close(releaseWorkers)
			}()

			var stdout, stderr bytes.Buffer
			opts := baseTestOptions(t, drv)
			opts.Prompt = "Audit auth and DB in parallel"
			opts.Model = "gpt-5.4"
			opts.OutputFormat = format
			opts.Verbose = true
			opts.Stdout, opts.Stderr = &stdout, &stderr

			res, err := Run(context.Background(), opts)
			if err != nil {
				t.Fatalf("Run(%s) failed: %v", format, err)
			}
			const wantReply = "Final synthesis: Auth (AUTH_OK) and DB (DB_OK) both passed."
			if res.Reply != wantReply {
				t.Fatalf("Result.Reply = %q, want %q", res.Reply, wantReply)
			}
			if len(res.Workers) != 2 {
				t.Fatalf("expected 2 workers, got %d (%+v)", len(res.Workers), res.Workers)
			}
			if res.Turns < 2 {
				t.Fatalf("expected >= 2 coordinator turns, got %d", res.Turns)
			}

			switch format {
			case OutputText:
				if stdout.String() != wantReply+"\n" {
					t.Fatalf("text stdout = %q, want ONLY %q", stdout.String(), wantReply+"\n")
				}
				if strings.Contains(stdout.String(), "Dispatching") {
					t.Fatalf("Turn-1 interim text leaked into stdout: %q", stdout.String())
				}
			case OutputJSON:
				var parsed Result
				if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
					t.Fatalf("decode json stdout: %v\n%s", err, stdout.String())
				}
				if parsed.Reply != wantReply || len(parsed.Workers) != 2 || parsed.Turns < 2 {
					t.Fatalf("unexpected JSON output: %+v", parsed)
				}
			case OutputStreamJSON:
				lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
				sawStart, sawResult, workerCreated := false, false, 0
				for _, line := range lines {
					var ev map[string]any
					if err := json.Unmarshal([]byte(line), &ev); err != nil {
						t.Fatalf("invalid NDJSON line %q: %v", line, err)
					}
					switch ev["type"] {
					case "start":
						sawStart = true
					case "worker.created":
						workerCreated++
					case "result":
						sawResult = true
						if ev["reply"] != wantReply {
							t.Fatalf("stream-json final reply = %v, want %q", ev["reply"], wantReply)
						}
					}
				}
				if !sawStart || !sawResult || workerCreated != 2 {
					t.Fatalf("missing stream-json events: start=%v result=%v worker.created=%d\n%s",
						sawStart, sawResult, workerCreated, stdout.String())
				}
			}
		})
	}
}

func TestWaitWorkersFalseExitsAfterFirstTurnAndCancelsWorkers(t *testing.T) {
	workerStarted := make(chan struct{})
	workerCancelled := make(chan struct{})

	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			if req.Role == "coordinator" {
				callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
					"title": "Slow background task", "brief": "Wait forever", "workspace_mode": "shared",
				})
				select {
				case <-workerStarted:
				case <-ctx.Done():
					return ctx.Err()
				}
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Started task in background."}})
				return nil
			}
			close(workerStarted)
			<-ctx.Done()
			close(workerCancelled)
			return ctx.Err()
		},
	}

	var stdout, stderr bytes.Buffer
	opts := baseTestOptions(t, drv)
	opts.Prompt = "launch and exit"
	opts.Model = "gpt-5.4"
	opts.WaitWorkers = false
	opts.Stdout, opts.Stderr = &stdout, &stderr

	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Reply != "Started task in background." || res.Turns != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	select {
	case <-workerCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("background worker was not cancelled on exit")
	}
}

func TestWorkerAuthorizationConvergesWithoutHang(t *testing.T) {
	for _, tool := range []string{"report_to_coordinator", "request_approval"} {
		t.Run(tool, func(t *testing.T) {
			var coordTurn atomic.Int32
			drv := &mockDriver{
				name: "codex",
				run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
					if req.Role == "coordinator" {
						if coordTurn.Add(1) == 1 {
							callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
								"title": "Deploy service", "brief": "Restart production service", "workspace_mode": "shared",
							})
							emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": ""}})
							return nil
						}
						if !strings.Contains(req.Prompt, "**blocked**") || !strings.Contains(req.Prompt, "Restart example service") {
							t.Errorf("unexpected blocker: %s", req.Prompt)
						}
						emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "May I restart the production service now?"}})
						return nil
					}
					if tool == "request_approval" {
						result := callRealMCP(t, req.HubSock, req.MCPToken, tool, map[string]any{
							"action": "Restart example service", "target": "example", "category": "production_restart", "risk": "high",
						})
						if result["status"] != "blocked" || result["approval"] != nil {
							t.Errorf("unexpected result: %+v", result)
						}
					} else {
						callRealMCP(t, req.HubSock, req.MCPToken, tool, map[string]any{
							"status":  "needs_user",
							"kind":    "authorization",
							"owner":   "user",
							"summary": "Restart example service?",
						})
					}
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Blocked pending review."}})
					return nil
				},
			}

			var stdout, stderr bytes.Buffer
			opts := baseTestOptions(t, drv)
			opts.Prompt = "deploy"
			opts.ApprovalMode = "standard"
			if tool == "report_to_coordinator" {
				opts.ApprovalMode = "auto_all"
			}
			opts.Model = opts.DefaultModel("codex")
			opts.Persona = true
			opts.OutputFormat = OutputJSON
			opts.Stdout, opts.Stderr = &stdout, &stderr

			res, err := Run(context.Background(), opts)
			if err != nil {
				t.Fatalf("Run failed: %v", err)
			}
			if res.Reply != "May I restart the production service now?" {
				t.Fatalf("unexpected reply: %q", res.Reply)
			}
			if len(res.Workers) != 1 || res.Workers[0].Status != "done" ||
				!strings.Contains(res.Workers[0].PendingRequest, "Restart example service") {
				t.Fatalf("unexpected worker state: %+v", res.Workers)
			}
		})
	}
}

func TestPersistentProjectReusesSessionAndMemory(t *testing.T) {
	dataDir, err := os.MkdirTemp("/tmp", "t-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	cwd := t.TempDir()

	var turn1Req, turn2Req model.TurnRequest
	var callCount atomic.Int32
	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			n := callCount.Add(1)
			if n == 1 {
				turn1Req = req
				emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "sess_alice_001"}})
				callRealMCP(t, req.HubSock, req.MCPToken, "project_memory_write", map[string]any{
					"category": "preferences",
					"key":      "Alice coffee order",
					"content":  "Oat latte, no sugar",
					"pinned":   true,
				})
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Remembered your oat latte preference!"}})
				return nil
			}
			turn2Req = req
			emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Your usual is an oat latte, no sugar."}})
			return nil
		},
	}

	var out1, err1 bytes.Buffer
	opts1 := baseTestOptions(t, drv)
	opts1.Cwd = cwd
	opts1.DataDir = dataDir
	opts1.ProjectKey = "chat:dm:alice"
	opts1.Model = "gpt-5.4"
	opts1.Persona = true
	opts1.SystemPrompt = "You are a chat assistant replying in a direct message."
	opts1.ExplicitSystemPrompt = true
	opts1.Prompt = "Remember I like oat lattes with no sugar."
	opts1.Stdout, opts1.Stderr = &out1, &err1

	res1, err := Run(context.Background(), opts1)
	if err != nil {
		t.Fatalf("Turn 1 failed: %v", err)
	}

	// Turn 2: omit --system-prompt and --model to verify persistent project settings,
	// conversation session, persona instructions, and Shared Project Memory carry forward!
	var out2, err2 bytes.Buffer
	opts2 := baseTestOptions(t, drv)
	opts2.Cwd = cwd
	opts2.DataDir = dataDir
	opts2.ProjectKey = "chat:dm:alice"
	opts2.Persona = true
	opts2.Prompt = "What is my usual coffee?"
	opts2.Stdout, opts2.Stderr = &out2, &err2

	res2, err := Run(context.Background(), opts2)
	if err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}

	if res1.ProjectID != res2.ProjectID {
		t.Fatalf("project ID changed across persistent runs: %s vs %s", res1.ProjectID, res2.ProjectID)
	}
	if res1.ThreadID != res2.ThreadID {
		t.Fatalf("coordinator thread ID changed across persistent runs: %s vs %s", res1.ThreadID, res2.ThreadID)
	}
	if turn2Req.RemoteSessionID != "sess_alice_001" {
		t.Fatalf("expected RemoteSessionID sess_alice_001 on turn 2, got %q", turn2Req.RemoteSessionID)
	}
	if !strings.Contains(turn2Req.TurnContext, "Oat latte, no sugar") {
		t.Fatalf("turn 2 did not receive shared project memory in TurnContext:\n%s", turn2Req.TurnContext)
	}
	if turn1Req.SystemContext != turn2Req.SystemContext {
		t.Fatalf("SystemContext mutated across persistent turns, breaking prefix cache")
	}
	if !strings.Contains(turn2Req.SystemContext, "You are a chat assistant replying in a direct message.") {
		t.Fatalf("turn 2 did not preserve persisted persona prompt:\n%s", turn2Req.SystemContext)
	}
	if strings.Contains(turn1Req.SystemContext, "thread://") || strings.Contains(turn2Req.SystemContext, "thread://") ||
		strings.Contains(turn2Req.TurnContext, "thread://") || strings.Contains(turn2Req.TurnContext, "Terrace") {
		t.Fatal("persona context leaked thread:// or Terrace branding")
	}
	if out2.String() != "Your usual is an oat latte, no sugar.\n" {
		t.Fatalf("unexpected turn 2 stdout: %q", out2.String())
	}
}

func TestDataDirLockContentionFailsFast(t *testing.T) {
	dataDir := t.TempDir()
	lock, err := LockDataDir(dataDir)
	if err != nil {
		t.Fatalf("acquire initial lock: %v", err)
	}
	defer lock.Close()

	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			t.Fatal("driver should never run when data dir is locked")
			return nil
		},
	}
	opts := baseTestOptions(t, drv)
	opts.DataDir = dataDir
	opts.Prompt = "should fail fast"
	opts.Model = "gpt-5.4"
	var stdout, stderr bytes.Buffer
	opts.Stdout, opts.Stderr = &stdout, &stderr

	_, err = Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "already locked") {
		t.Fatalf("expected clear lock contention error, got: %v", err)
	}
}

func TestTimeoutCancelsActiveTurnsAndCleansEphemeralDir(t *testing.T) {
	workerStarted := make(chan struct{})
	workerCancelled := make(chan struct{})
	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			if req.Role == "coordinator" {
				callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
					"title": "Long Worker", "brief": "Sleep", "workspace_mode": "shared",
				})
				select {
				case <-workerStarted:
				case <-ctx.Done():
					return ctx.Err()
				}
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "dispatched"}})
				return nil
			}
			close(workerStarted)
			<-ctx.Done()
			close(workerCancelled)
			return ctx.Err()
		},
	}

	var stdout, stderr bytes.Buffer
	opts := baseTestOptions(t, drv)
	opts.Prompt = "run slow task"
	opts.Model = "gpt-5.4"
	opts.Timeout = 1200 * time.Millisecond
	opts.OutputFormat = OutputJSON
	opts.Stdout, opts.Stderr = &stdout, &stderr

	res, err := Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got: %v", err)
	}
	if res == nil || res.Status != "timeout" {
		t.Fatalf("expected timeout result status, got: %+v", res)
	}
	select {
	case <-workerCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("worker was not cancelled after timeout")
	}
	if _, statErr := os.Stat(res.DataDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ephemeral data dir %q was not cleaned up on timeout (err=%v)", res.DataDir, statErr)
	}
}

func TestCoordinatorErrorReturnsNonZeroError(t *testing.T) {
	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "upstream rate limit exceeded"}})
			return nil
		},
	}

	var stdout, stderr bytes.Buffer
	opts := baseTestOptions(t, drv)
	opts.Prompt = "trigger error"
	opts.Model = "gpt-5.4"
	opts.OutputFormat = OutputText
	opts.Stdout, opts.Stderr = &stdout, &stderr

	res, err := Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "upstream rate limit exceeded") {
		t.Fatalf("expected rate limit error, got: %v", err)
	}
	if res == nil || res.Status != "error" {
		t.Fatalf("expected error status, got: %+v", res)
	}
	if stdout.Len() != 0 {
		t.Fatalf("text mode should not write error prose to stdout, got: %q", stdout.String())
	}
}

func TestDisabledDriverExec(t *testing.T) {
	for _, opts := range []Options{
		{Driver: "CLAUDE", Config: &config.Config{DisabledDrivers: []string{"claude"}}},
		{WorkerDriver: "claude", Config: &config.Config{DisabledDrivers: []string{"claude"}}},
		{Config: &config.Config{DisabledDrivers: []string{"unknown"}}},
	} {
		opts.Prompt = "hello"
		opts.Cwd = t.TempDir() + "/missing"
		if _, err := Run(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "disabled") {
			t.Fatalf("expected rejection before preparing workspace, got %v", err)
		}
	}
}
