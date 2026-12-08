package execrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/server"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type remoteTestServer struct {
	sockPath string
	httpURL  string
	dataDir  string
	store    *db.Database
	orch     *orchestrator.Orchestrator
	srv      *server.Server
}

func startRemoteTestServer(t *testing.T, drv model.AgentDriver, configure func(cfg *config.Config, orch *orchestrator.Orchestrator), useTCP bool) *remoteTestServer {
	t.Helper()
	// Keep temp path short so POSIX Unix socket limits (hub.sock + web.sock) never trip.
	dir, err := os.MkdirTemp("/tmp", "terrace-uds-*")
	if err != nil {
		t.Fatalf("create short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))

	dataDir := filepath.Join(dir, "d")
	cfg := &config.Config{
		FileScope: "host",
		CodexBin:  "/bin/sh",
	}
	cfg.SetDataDir(dataDir)
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatalf("ensure data dirs: %v", err)
	}
	if configure != nil {
		configure(cfg, nil)
	}
	store, err := db.Open(cfg.DBPath, cfg.MemoryDir)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	bus, wm := orchestrator.NewEventBus(), &worktree.Manager{}
	orch := orchestrator.New(orchestrator.Options{
		Store:                 store,
		Worktrees:             wm,
		Bus:                   bus,
		ApprovalCards:         false,
		DefaultModelForDriver: cfg.DefaultModelForDriver,
		Drivers: func(name string) (model.AgentDriver, error) {
			return drv, nil
		},
		ResolveDriver: func(requested string) (string, string) {
			if requested != "" && cfg.IsDriverAvailable(requested) {
				return requested, cfg.DefaultModelForDriver(requested)
			}
			defs := cfg.GetModelCatalog(false).Defaults
			return defs.WorkerDriver, defs.WorkerModel
		},
		DataDirs: orchestrator.DataDirs{
			CtxDir:       cfg.CtxDir,
			MemoryDir:    cfg.MemoryDir,
			WorktreesDir: cfg.WorktreesDir,
			LibraryDir:   cfg.LibraryDir,
			NotesDir:     cfg.NotesDir,
			UploadsDir:   cfg.UploadsDir,
			HubSockPath:  cfg.HubSockPath,
		},
	})
	if configure != nil {
		configure(cfg, orch)
	}
	handler, err := server.New(server.Options{
		Config:       cfg,
		Store:        store,
		Orchestrator: orch,
		Worktrees:    wm,
		Bus:          bus,
		Version:      "test",
	})
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	if err := orch.StartHubServer(); err != nil {
		t.Fatalf("start hub server: %v", err)
	}

	var listener net.Listener
	var sockPath, httpURL string
	if useTCP {
		listener, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen tcp: %v", err)
		}
		httpURL = "http://" + listener.Addr().String()
	} else {
		sockPath = filepath.Join(dir, "w.sock")
		listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
		if err != nil {
			t.Fatalf("listen unix: %v", err)
		}
	}

	httpSrv := &http.Server{Handler: handler}
	go func() { _ = httpSrv.Serve(listener) }()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		_ = handler.Shutdown(ctx)
		_ = orch.StopHubServer(ctx)
		_ = store.Close()
		_ = listener.Close()
	})

	return &remoteTestServer{
		sockPath: sockPath,
		httpURL:  httpURL,
		dataDir:  dataDir,
		store:    store,
		orch:     orch,
		srv:      handler,
	}
}

func TestRemoteMultiProjectAndMultiThreadConcurrency(t *testing.T) {
	cwd := t.TempDir()

	// Call A (dm:alice Coordinator) spawns 2 parallel workers via REAL MCP.
	var coordTurnA atomic.Int32
	var workersAStarted sync.WaitGroup
	workersAStarted.Add(2)
	releaseWorkersA := make(chan struct{})
	var muA sync.Mutex
	var seenReportsA []string
	var coordASystemContext string

	// Call B (group:ops / topic:fast) and Call C (group:ops / topic:slow) run concurrently
	// in the SAME project; Call C MUST block until AFTER Call B has already returned!
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	var fastReturned atomic.Bool
	var slowSawMemory atomic.Bool

	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			// Call A Coordinator + its 2 MCP-spawned workers
			if req.Role == "coordinator" {
				turn := coordTurnA.Add(1)
				if turn == 1 {
					muA.Lock()
					coordASystemContext = req.SystemContext
					muA.Unlock()
					callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
						"title": "Audit Auth", "brief": "Check auth tokens", "workspace_mode": "shared",
					})
					callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
						"title": "Audit Cache", "brief": "Check cache eviction", "workspace_mode": "shared",
					})
					interim := "Working on both checks..."
					emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": interim}})
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": interim}})
					return nil
				}
				muA.Lock()
				seenReportsA = append(seenReportsA, req.Prompt)
				all := strings.Join(seenReportsA, "\n")
				haveBoth := strings.Contains(all, "AUTH_GREEN") && strings.Contains(all, "CACHE_GREEN")
				muA.Unlock()
				reply := "Waiting on second check..."
				if haveBoth {
					reply = "Alice final report: Auth (AUTH_GREEN) and Cache (CACHE_GREEN) verified."
				}
				emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": reply}})
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": reply}})
				return nil
			}

			// Call A's 2 workers
			if strings.Contains(req.Prompt, "Check auth tokens") || strings.Contains(req.Prompt, "Check cache eviction") {
				workersAStarted.Done()
				select {
				case <-releaseWorkersA:
				case <-ctx.Done():
					return ctx.Err()
				}
				if strings.Contains(req.Prompt, "auth") {
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "AUTH_GREEN"}})
				} else {
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "CACHE_GREEN"}})
				}
				return nil
			}

			// Call B: group:ops / topic:fast — writes Shared Project Memory and finishes fast!
			if strings.Contains(req.Prompt, "FAST_TOPIC_PROMPT") {
				callRealMCP(t, req.HubSock, req.MCPToken, "project_memory_write", map[string]any{
					"category": "ops",
					"key":      "Deploy window",
					"content":  "Tuesday 02:00 UTC",
					"pinned":   true,
				})
				emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "FAST_TOPIC_REPLY"}})
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "FAST_TOPIC_REPLY"}})
				return nil
			}

			// Call C: group:ops / topic:slow — waits until after Call B has returned, then verifies Shared Project Memory!
			if strings.Contains(req.Prompt, "SLOW_TOPIC_PROMPT") {
				close(slowStarted)
				select {
				case <-releaseSlow:
				case <-ctx.Done():
					return ctx.Err()
				}
				memResp := callRealMCP(t, req.HubSock, req.MCPToken, "project_memory_list", map[string]any{})
				raw, _ := json.Marshal(memResp)
				if strings.Contains(string(raw), "Tuesday 02:00 UTC") {
					slowSawMemory.Store(true)
				}
				emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "SLOW_TOPIC_REPLY"}})
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "SLOW_TOPIC_REPLY"}})
				return nil
			}

			emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "unexpected prompt: " + req.Prompt}})
			return nil
		},
	}

	go func() {
		workersAStarted.Wait()
		close(releaseWorkersA)
	}()

	srv := startRemoteTestServer(t, drv, func(_ *config.Config, orch *orchestrator.Orchestrator) {
		if orch != nil {
			orch.SetHeadlessPersona(true, "You are a concise engineering assistant.")
		}
	}, false)

	var (
		resA, resB, resC          *Result
		errA, errB, errC          error
		outA, outB, outC          bytes.Buffer
		errBufA, errBufB, errBufC bytes.Buffer
	)

	var wg sync.WaitGroup
	wg.Add(3)

	// Launch Call A: unix:// URI targeting dm:alice Coordinator (spawns 2 parallel workers).
	go func() {
		defer wg.Done()
		resA, errA = Run(context.Background(), Options{
			Server:       "unix://" + srv.sockPath,
			Cwd:          cwd,
			ProjectKey:   "dm:alice",
			Prompt:       "Run auth and cache checks in parallel",
			WaitWorkers:  true,
			Timeout:      45 * time.Second,
			SettleWindow: 40 * time.Millisecond,
			OutputFormat: OutputText,
			Stdout:       &outA,
			Stderr:       &errBufA,
		})
	}()

	// Launch Call C first (slow topic in group:ops) and Call B concurrently (fast topic in group:ops).
	go func() {
		defer wg.Done()
		resC, errC = Run(context.Background(), Options{
			Server:       srv.sockPath, // bare Unix socket path
			Cwd:          cwd,
			ProjectKey:   "group:ops",
			ThreadKey:    "topic:slow",
			Prompt:       "SLOW_TOPIC_PROMPT",
			WaitWorkers:  true,
			Timeout:      45 * time.Second,
			SettleWindow: 40 * time.Millisecond,
			OutputFormat: OutputText,
			Stdout:       &outC,
			Stderr:       &errBufC,
		})
	}()

	go func() {
		defer wg.Done()
		// Wait until Call C is actually executing on topic:slow so Call B overlaps with it!
		select {
		case <-slowStarted:
		case <-time.After(20 * time.Second):
			errB = errors.New("timed out waiting for slow topic to start")
			return
		}
		resB, errB = Run(context.Background(), Options{
			Server:       srv.sockPath,
			Cwd:          cwd,
			ProjectKey:   "group:ops",
			ThreadKey:    "topic:fast",
			Prompt:       "FAST_TOPIC_PROMPT",
			WaitWorkers:  true,
			Timeout:      45 * time.Second,
			SettleWindow: 40 * time.Millisecond,
			OutputFormat: OutputText,
			Stdout:       &outB,
			Stderr:       &errBufB,
		})
		// Call B MUST have returned BEFORE we release Call C!
		fastReturned.Store(true)
		close(releaseSlow)
	}()

	wg.Wait()

	if errA != nil {
		t.Fatalf("Call A failed: %v\nstderr: %s", errA, errBufA.String())
	}
	if errB != nil {
		t.Fatalf("Call B failed: %v\nstderr: %s", errB, errBufB.String())
	}
	if errC != nil {
		t.Fatalf("Call C failed: %v\nstderr: %s", errC, errBufC.String())
	}

	// Verify Call A: Turn 2 consolidated output ONLY, 2 parallel workers, headless persona applied.
	const wantA = "Alice final report: Auth (AUTH_GREEN) and Cache (CACHE_GREEN) verified."
	if outA.String() != wantA+"\n" {
		t.Fatalf("Call A stdout = %q, want ONLY %q", outA.String(), wantA+"\n")
	}
	if strings.Contains(outA.String(), "Working on both checks") {
		t.Fatalf("Call A leaked Turn 1 interim output: %q", outA.String())
	}
	if resA.Turns < 2 || len(resA.Workers) != 2 {
		t.Fatalf("Call A expected >=2 turns and 2 workers, got turns=%d workers=%+v", resA.Turns, resA.Workers)
	}
	muA.Lock()
	sysA := coordASystemContext
	muA.Unlock()
	if !strings.Contains(sysA, "You are a concise engineering assistant.") || !strings.Contains(sysA, "# Headless Execution & Parallel Delegation Rules") {
		t.Fatalf("Call A did not receive server persona prompt:\n%s", sysA)
	}

	// Verify Call B & Call C: same project, distinct threads, B returned before C, shared memory visible, zero cross-contamination.
	if !fastReturned.Load() {
		t.Fatal("Call B did not return before Call C was released")
	}
	if resB.ProjectID != resC.ProjectID {
		t.Fatalf("Call B and Call C created duplicate projects: %s vs %s", resB.ProjectID, resC.ProjectID)
	}
	if resB.ProjectID == resA.ProjectID {
		t.Fatalf("dm:alice and group:ops collided on project ID %s", resA.ProjectID)
	}
	if resB.ThreadID == resC.ThreadID {
		t.Fatalf("topic:fast and topic:slow collided on thread ID %s", resB.ThreadID)
	}
	if outB.String() != "FAST_TOPIC_REPLY\n" {
		t.Fatalf("Call B stdout = %q, want FAST_TOPIC_REPLY\\n", outB.String())
	}
	if outC.String() != "SLOW_TOPIC_REPLY\n" {
		t.Fatalf("Call C stdout = %q, want SLOW_TOPIC_REPLY\\n", outC.String())
	}
	if !slowSawMemory.Load() {
		t.Fatal("Call C did not observe Shared Project Memory written by sibling thread Call B")
	}

	// Verify zero duplicate projects in SQLite.
	projects, err := srv.store.ListProjects()
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("expected exactly 2 projects (dm:alice and group:ops), got %d: %+v", len(projects), projects)
	}
}

func TestRemoteIdempotentReuseAndSameThreadQueueing(t *testing.T) {
	cwd := t.TempDir()

	var mu sync.Mutex
	var captured []model.TurnRequest
	var firstOnce sync.Once
	firstRunning := make(chan struct{})
	signalFirstRunning := func() { firstOnce.Do(func() { close(firstRunning) }) }
	releaseFirst := make(chan struct{})

	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			mu.Lock()
			captured = append(captured, req)
			mu.Unlock()

			switch {
			case strings.Contains(req.Prompt, "TURN_1"):
				emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "sess_fast_topic_42"}})
				callRealMCP(t, req.HubSock, req.MCPToken, "project_memory_write", map[string]any{
					"category": "ops",
					"key":      "On-call lead",
					"content":  "Dana",
					"pinned":   true,
				})
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "REPLY_1"}})
			case strings.Contains(req.Prompt, "TURN_2"):
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "REPLY_2"}})
			case strings.Contains(req.Prompt, "QUEUED_FIRST"):
				signalFirstRunning()
				select {
				case <-releaseFirst:
				case <-ctx.Done():
					return ctx.Err()
				}
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "FIRST_DONE"}})
			case strings.Contains(req.Prompt, "QUEUED_SECOND"):
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "SECOND_DONE"}})
			default:
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "OK"}})
			}
			return nil
		},
	}

	srv := startRemoteTestServer(t, drv, nil, false)

	// Sequential call 1 creates group:ops + topic:fast.
	var out1, err1 bytes.Buffer
	res1, err := Run(context.Background(), Options{
		Server:       srv.sockPath,
		Cwd:          cwd,
		ProjectKey:   "group:ops",
		ThreadKey:    "topic:fast",
		Prompt:       "TURN_1",
		WaitWorkers:  true,
		Timeout:      15 * time.Second,
		SettleWindow: 30 * time.Millisecond,
		OutputFormat: OutputText,
		Stdout:       &out1,
		Stderr:       &err1,
	})
	if err != nil {
		t.Fatalf("sequential call 1 failed: %v", err)
	}

	// Sequential call 2 reuses exact same project_id and thread_id, preserving session and memory.
	var out2, err2 bytes.Buffer
	res2, err := Run(context.Background(), Options{
		Server:       srv.sockPath,
		Cwd:          cwd,
		ProjectKey:   "group:ops",
		ThreadKey:    "topic:fast",
		Prompt:       "TURN_2",
		WaitWorkers:  true,
		Timeout:      15 * time.Second,
		SettleWindow: 30 * time.Millisecond,
		OutputFormat: OutputText,
		Stdout:       &out2,
		Stderr:       &err2,
	})
	if err != nil {
		t.Fatalf("sequential call 2 failed: %v", err)
	}

	if res1.ProjectID != res2.ProjectID {
		t.Fatalf("project_id changed across calls: %s vs %s", res1.ProjectID, res2.ProjectID)
	}
	if res1.ThreadID != res2.ThreadID {
		t.Fatalf("thread_id changed across calls: %s vs %s", res1.ThreadID, res2.ThreadID)
	}
	if out1.String() != "REPLY_1\n" || out2.String() != "REPLY_2\n" {
		t.Fatalf("unexpected outputs: %q / %q", out1.String(), out2.String())
	}

	mu.Lock()
	if len(captured) < 2 {
		mu.Unlock()
		t.Fatalf("expected 2 driver calls, got %d", len(captured))
	}
	turn2Req := captured[1]
	mu.Unlock()
	if turn2Req.RemoteSessionID != "sess_fast_topic_42" {
		t.Fatalf("turn 2 RemoteSessionID = %q, want sess_fast_topic_42", turn2Req.RemoteSessionID)
	}
	if !strings.Contains(turn2Req.TurnContext, "Dana") {
		t.Fatalf("turn 2 missing Shared Project Memory in TurnContext:\n%s", turn2Req.TurnContext)
	}
	if captured[0].SystemContext != turn2Req.SystemContext {
		t.Fatalf("SystemContext mutated across turns on same thread")
	}

	// Verify no duplicate projects or threads were created.
	threads, err := srv.store.ListThreads(res1.ProjectID)
	if err != nil {
		t.Fatalf("list threads: %v", err)
	}
	topicCount := 0
	for _, th := range threads {
		if th.Title == "topic:fast" {
			topicCount++
			if th.WorkspaceMode != "shared" {
				t.Fatalf("topic:fast workspace_mode = %q, want shared", th.WorkspaceMode)
			}
		}
	}
	if topicCount != 1 {
		t.Fatalf("expected exactly 1 topic:fast thread, got %d", topicCount)
	}

	// Bonus: two concurrent calls hitting the EXACT SAME thread queue safely without cross-contamination.
	var (
		qRes1, qRes2 *Result
		qErr1, qErr2 error
		qOut1, qOut2 bytes.Buffer
		qWg          sync.WaitGroup
	)
	qWg.Add(2)
	go func() {
		defer qWg.Done()
		defer signalFirstRunning()
		qRes1, qErr1 = Run(context.Background(), Options{
			Server:       srv.sockPath,
			Cwd:          cwd,
			ProjectKey:   "group:ops",
			ThreadKey:    "topic:queued",
			Prompt:       "QUEUED_FIRST",
			WaitWorkers:  true,
			Timeout:      15 * time.Second,
			SettleWindow: 30 * time.Millisecond,
			OutputFormat: OutputText,
			Stdout:       &qOut1,
			Stderr:       &bytes.Buffer{},
		})
	}()
	go func() {
		defer qWg.Done()
		<-firstRunning
		// Submit second call while first is still running, then release first once queued.
		go func() {
			time.Sleep(150 * time.Millisecond)
			close(releaseFirst)
		}()
		qRes2, qErr2 = Run(context.Background(), Options{
			Server:       srv.sockPath,
			Cwd:          cwd,
			ProjectKey:   "group:ops",
			ThreadKey:    "topic:queued",
			Prompt:       "QUEUED_SECOND",
			WaitWorkers:  true,
			Timeout:      15 * time.Second,
			SettleWindow: 30 * time.Millisecond,
			OutputFormat: OutputText,
			Stdout:       &qOut2,
			Stderr:       &bytes.Buffer{},
		})
	}()
	qWg.Wait()
	if qErr1 != nil || qErr2 != nil {
		t.Fatalf("same-thread queued calls failed: err1=%v err2=%v", qErr1, qErr2)
	}
	if qRes1.ThreadID != qRes2.ThreadID {
		t.Fatalf("same-thread queued calls got different thread IDs: %s vs %s", qRes1.ThreadID, qRes2.ThreadID)
	}
	if qOut1.String() != "FIRST_DONE\n" || qOut2.String() != "SECOND_DONE\n" {
		t.Fatalf("same-thread queued reply mismatch: q1=%q q2=%q", qOut1.String(), qOut2.String())
	}
}

func TestRemoteConcurrentCoordinatorCallsQueueWithoutSteering(t *testing.T) {
	cwd := t.TempDir()

	var firstOnce sync.Once
	firstRunning := make(chan struct{})
	signalFirstRunning := func() { firstOnce.Do(func() { close(firstRunning) }) }
	releaseFirst := make(chan struct{})
	var firstThreadID atomic.Value
	var firstInterrupted atomic.Bool

	drv := &mockDriver{
		name: "codex",
		run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
			switch {
			case strings.Contains(req.Prompt, "COORD_FIRST"):
				firstThreadID.Store(req.ThreadID)
				signalFirstRunning()
				select {
				case <-releaseFirst:
				case <-ctx.Done():
					firstInterrupted.Store(true)
					return ctx.Err()
				}
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "COORD_FIRST_DONE"}})
			case strings.Contains(req.Prompt, "COORD_SECOND"):
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "COORD_SECOND_DONE"}})
			default:
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "OK"}})
			}
			return nil
		},
	}

	srv := startRemoteTestServer(t, drv, nil, false)

	// Two concurrent --server calls targeting the SAME Coordinator thread (default coordinator_running_mode="steer")
	// MUST explicitly queue rather than steering/interrupting each other.
	var (
		res1, res2 *Result
		err1, err2 error
		out1, out2 bytes.Buffer
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer signalFirstRunning()
		res1, err1 = Run(context.Background(), Options{
			Server:       srv.sockPath,
			Cwd:          cwd,
			ProjectKey:   "dm:coord-concurrent",
			Prompt:       "COORD_FIRST",
			WaitWorkers:  true,
			Timeout:      15 * time.Second,
			SettleWindow: 30 * time.Millisecond,
			OutputFormat: OutputText,
			Stdout:       &out1,
			Stderr:       &bytes.Buffer{},
		})
	}()
	go func() {
		defer wg.Done()
		<-firstRunning
		// Wait until COORD_SECOND is deterministically persisted in the Coordinator queue
		// before releasing COORD_FIRST (so a regression to mode="auto" would interrupt COORD_FIRST).
		go func() {
			defer close(releaseFirst)
			tid, _ := firstThreadID.Load().(string)
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if firstInterrupted.Load() {
					return
				}
				if tid != "" {
					if queued, err := srv.store.ListQueuedTurns(tid); err == nil && len(queued) > 0 {
						return
					}
				}
				time.Sleep(15 * time.Millisecond)
			}
		}()
		res2, err2 = Run(context.Background(), Options{
			Server:       srv.sockPath,
			Cwd:          cwd,
			ProjectKey:   "dm:coord-concurrent",
			Prompt:       "COORD_SECOND",
			WaitWorkers:  true,
			Timeout:      15 * time.Second,
			SettleWindow: 30 * time.Millisecond,
			OutputFormat: OutputText,
			Stdout:       &out2,
			Stderr:       &bytes.Buffer{},
		})
	}()
	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("concurrent coordinator calls failed: err1=%v err2=%v", err1, err2)
	}
	if firstInterrupted.Load() {
		t.Fatal("first concurrent coordinator exec call was steered/interrupted instead of second call queuing")
	}
	if res1.ThreadID != res2.ThreadID {
		t.Fatalf("expected same coordinator thread ID, got %s vs %s", res1.ThreadID, res2.ThreadID)
	}
	proj, err := srv.store.GetProject(res1.ProjectID)
	if err != nil || proj.CoordinatorRunningMode != model.CoordinatorRunningModeSteer {
		t.Fatalf("expected default steer project, got %+v, err=%v", proj, err)
	}
	if out1.String() != "COORD_FIRST_DONE\n" || out2.String() != "COORD_SECOND_DONE\n" {
		t.Fatalf("unexpected concurrent coordinator outputs: out1=%q out2=%q", out1.String(), out2.String())
	}
}

func TestRemoteTimeoutDoesNotCancelReplacementTurn(t *testing.T) {
	firstDone := make(chan struct{})
	secondStarted := make(chan struct{})
	secondDone := make(chan struct{})
	thirdStarted := make(chan struct{})
	var calls atomic.Int32
	drv := &mockDriver{name: "codex", run: func(ctx context.Context, _ model.TurnRequest, emit func(model.DriverEvent)) error {
		switch calls.Add(1) {
		case 1:
			select {
			case <-firstDone:
			case <-ctx.Done():
				return ctx.Err()
			}
		case 2:
			close(secondStarted)
			select {
			case <-secondDone:
			case <-ctx.Done():
				return ctx.Err()
			}
		case 3:
			close(thirdStarted)
		}
		emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "done"}})
		return nil
	}}
	srv := startRemoteTestServer(t, drv, nil, true)
	cwd := t.TempDir()
	project, _, err := srv.store.CreateProject(model.Project{
		Name: "timeout:race", WorkspacePath: cwd, CoordinatorDriver: "codex",
		CoordinatorModel: "gpt-5.4", WorkerDriver: "codex", WorkerModel: "gpt-5.4",
	})
	if err != nil {
		t.Fatal(err)
	}
	requestErrors := make(chan error, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if threadPath, ok := strings.CutSuffix(r.URL.Path, "/cancel"); ok && r.Method == http.MethodPost {
			threadID := filepath.Base(threadPath)
			var replacementQueueID string
			for _, prompt := range []string{"replacement", "next queued turn"} {
				result, err := srv.orch.SubmitUserMessage(r.Context(), threadID, prompt, "fixture", nil, "", "", "queue")
				if err != nil || result["action"] != "queued" {
					requestErrors <- errors.New("failed to queue replacement or next turn")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if prompt == "replacement" {
					replacementQueueID = result["queued_item"].(model.PublicQueuedTurn).ID
				}
			}
			close(firstDone)
			select {
			case <-secondStarted:
			case <-r.Context().Done():
				requestErrors <- r.Context().Err()
				return
			}
			// A matching queue item cannot override a mismatching message ID.
			cancelled, err := srv.orch.CancelThread(r.Context(), threadID, orchestrator.CancelExpectation{
				QueueID: replacementQueueID, MessageID: "other-message",
			})
			if err != nil || cancelled {
				requestErrors <- errors.New("cancellation accepted conflicting ownership IDs")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		srv.srv.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	res, err := Run(t.Context(), Options{
		Server: proxy.URL, Cwd: cwd, ProjectKey: project.ID,
		Prompt: "first turn", Timeout: 5 * time.Second,
	})
	select {
	case err := <-requestErrors:
		t.Fatal(err)
	default:
	}
	if err == nil || res == nil || res.Status != "timeout" {
		t.Fatalf("Run returned %v, %v, want timeout", res, err)
	}
	select {
	case <-secondStarted:
	default:
		t.Fatal("cleanup never reached the replacement turn")
	}
	close(secondDone)
	select {
	case <-thirdStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("conditional cancellation interrupted the replacement turn or paused its queue")
	}
}

func TestRemoteOutputFormatsTimeoutAndErrors(t *testing.T) {
	cwd := t.TempDir()

	// 1. Output formats (text, json, stream-json) over HTTP TCP server.
	t.Run("output_formats_over_http", func(t *testing.T) {
		drv := &mockDriver{
			name: "codex",
			run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
				emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "Hello "}})
				emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "remote!"}})
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Hello remote!"}})
				return nil
			},
		}
		srv := startRemoteTestServer(t, drv, nil, true)

		for _, format := range []string{OutputText, OutputJSON, OutputStreamJSON} {
			var stdout, stderr bytes.Buffer
			res, err := Run(context.Background(), Options{
				Server:       srv.httpURL,
				Cwd:          cwd,
				ProjectKey:   "http:formats",
				ThreadKey:    "topic:" + format,
				Prompt:       "say hi " + format,
				WaitWorkers:  true,
				Timeout:      10 * time.Second,
				SettleWindow: 30 * time.Millisecond,
				OutputFormat: format,
				Stdout:       &stdout,
				Stderr:       &stderr,
			})
			if err != nil {
				t.Fatalf("Run(%s) failed: %v", format, err)
			}
			if res.Reply != "Hello remote!" {
				t.Fatalf("Run(%s) reply = %q, want Hello remote!", format, res.Reply)
			}
			switch format {
			case OutputText:
				if stdout.String() != "Hello remote!\n" {
					t.Fatalf("text stdout = %q", stdout.String())
				}
			case OutputJSON:
				var parsed Result
				if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
					t.Fatalf("decode json: %v\n%s", err, stdout.String())
				}
				if parsed.Reply != "Hello remote!" || parsed.ThreadTitle != "topic:json" || parsed.Status != "done" {
					t.Fatalf("unexpected json result: %+v", parsed)
				}
			case OutputStreamJSON:
				lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
				sawStart, sawDelta, sawDone, sawResult := false, false, false, false
				for _, line := range lines {
					var ev map[string]any
					if err := json.Unmarshal([]byte(line), &ev); err != nil {
						t.Fatalf("invalid NDJSON %q: %v", line, err)
					}
					switch ev["type"] {
					case "start":
						sawStart = true
					case "message.delta":
						sawDelta = true
					case "message.done":
						sawDone = true
					case "result":
						sawResult = true
						if ev["reply"] != "Hello remote!" {
							t.Fatalf("stream-json result reply = %v", ev["reply"])
						}
					}
				}
				if !sawStart || !sawDelta || !sawDone || !sawResult {
					t.Fatalf("missing stream-json frames: start=%v delta=%v done=%v result=%v\n%s",
						sawStart, sawDelta, sawDone, sawResult, stdout.String())
				}
			}
		}
	})

	// 2. Timeout calls POST /api/threads/{tid}/cancel and exits non-zero cleanly without hanging.
	t.Run("timeout_cancels_remote_turn", func(t *testing.T) {
		turnStarted := make(chan struct{})
		turnCancelled := make(chan struct{})
		drv := &mockDriver{
			name: "codex",
			run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
				close(turnStarted)
				<-ctx.Done()
				close(turnCancelled)
				return ctx.Err()
			},
		}
		srv := startRemoteTestServer(t, drv, nil, false)
		project, _, err := srv.store.CreateProject(model.Project{
			Name: "timeout:proj", WorkspacePath: cwd, CoordinatorDriver: "codex",
			CoordinatorModel: "gpt-5.4", WorkerDriver: "codex", WorkerModel: "gpt-5.4",
		})
		if err != nil {
			t.Fatal(err)
		}

		var stdout, stderr bytes.Buffer
		res, err := Run(context.Background(), Options{
			Server:       srv.sockPath,
			Cwd:          cwd,
			ProjectKey:   project.ID,
			Prompt:       "hang forever",
			WaitWorkers:  true,
			Timeout:      6 * time.Second,
			SettleWindow: 30 * time.Millisecond,
			OutputFormat: OutputJSON,
			Stdout:       &stdout,
			Stderr:       &stderr,
		})
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("expected timeout error, got: %v", err)
		}
		if res == nil || res.Status != "timeout" {
			t.Fatalf("expected timeout status, got: %+v", res)
		}
		select {
		case <-turnStarted:
		default:
			t.Fatal("server-side turn did not reach the driver before the timeout")
		}
		select {
		case <-turnCancelled:
		case <-time.After(3 * time.Second):
			t.Fatal("server-side turn was not cancelled via /cancel on timeout")
		}
	})

	// 3. SSO-protected server returns HTTP 403 -> clean error, zero spoofed headers.
	t.Run("sso_403_clean_error", func(t *testing.T) {
		drv := &mockDriver{
			name: "codex",
			run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
				t.Fatal("driver must never run against SSO-protected server without auth")
				return nil
			},
		}
		srv := startRemoteTestServer(t, drv, func(cfg *config.Config, _ *orchestrator.Orchestrator) {
			cfg.RequireSSO = true
		}, false)

		_, err := Run(context.Background(), Options{
			Server:     srv.sockPath,
			Cwd:        cwd,
			ProjectKey: "sso:test",
			Prompt:     "hello",
			Stdout:     &bytes.Buffer{},
			Stderr:     &bytes.Buffer{},
		})
		if err == nil {
			t.Fatal("expected HTTP 403 error against SSO-protected server")
		}
		if !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "non-SSO") {
			t.Fatalf("expected clean 403 non-SSO guidance error, got: %v", err)
		}
	})

	// 4. Unreachable Unix socket and invalid flag combinations fail fast.
	t.Run("unreachable_socket_and_flag_validation", func(t *testing.T) {
		missingSock := filepath.Join(t.TempDir(), "does-not-exist.sock")
		_, err := Run(context.Background(), Options{
			Server:     missingSock,
			Cwd:        cwd,
			ProjectKey: "missing:proj",
			Prompt:     "hello",
			Stdout:     &bytes.Buffer{},
			Stderr:     &bytes.Buffer{},
		})
		if err == nil || !strings.Contains(err.Error(), "connect to Terrace server") {
			t.Fatalf("expected unreachable socket error, got: %v", err)
		}

		cases := []struct {
			name string
			opts Options
			want string
		}{
			{
				name: "missing project",
				opts: Options{Server: missingSock, Prompt: "hi"},
				want: "--project is required",
			},
			{
				name: "data-dir rejected",
				opts: Options{Server: missingSock, ProjectKey: "p", DataDir: "/tmp/x", Prompt: "hi"},
				want: "--data-dir cannot be used with --server",
			},
			{
				name: "keep-data rejected",
				opts: Options{Server: missingSock, ProjectKey: "p", KeepData: true, Prompt: "hi"},
				want: "--keep-data cannot be used with --server",
			},
			{
				name: "persona rejected",
				opts: Options{Server: missingSock, ProjectKey: "p", Persona: true, Prompt: "hi"},
				want: "--persona/--hide-threads cannot be set per-call with --server",
			},
			{
				name: "file-scope rejected",
				opts: Options{Server: missingSock, ProjectKey: "p", ExplicitFileScope: true, FileScope: "home", Prompt: "hi"},
				want: "--file-scope cannot be used with --server",
			},
			{
				name: "unrestricted-agents rejected",
				opts: Options{Server: missingSock, ProjectKey: "p", ExplicitUnrestricted: true, UnrestrictedAgents: true, Prompt: "hi"},
				want: "--unrestricted-agents cannot be used with --server",
			},
			{
				name: "unsupported scheme",
				opts: Options{Server: "ftp://127.0.0.1:8088", ProjectKey: "p", Prompt: "hi"},
				want: "unsupported --server scheme",
			},
			{
				name: "invalid workspace-mode",
				opts: Options{Server: missingSock, ProjectKey: "p", WorkspaceMode: "bogus", Prompt: "hi"},
				want: "invalid --workspace-mode",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tc.opts.Stdout = &bytes.Buffer{}
				tc.opts.Stderr = &bytes.Buffer{}
				_, err := Run(context.Background(), tc.opts)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("got err=%v, want substring %q", err, tc.want)
				}
			})
		}
	})

	// 5. Endpoint credential redaction and invalid --effort rejected before creating orphan threads.
	t.Run("redaction_and_precreate_effort_validation", func(t *testing.T) {
		ep, err := parseServerEndpoint("http://alice:supersecret@127.0.0.1:8088/prefix/")
		if err != nil {
			t.Fatalf("parseServerEndpoint: %v", err)
		}
		if strings.Contains(ep.display, "supersecret") || !strings.Contains(ep.display, "127.0.0.1:8088") {
			t.Fatalf("expected redacted endpoint display, got: %q", ep.display)
		}

		drv := &mockDriver{
			name: "codex",
			run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
				t.Fatal("driver should not run on invalid effort")
				return nil
			},
		}
		srv := startRemoteTestServer(t, drv, nil, false)
		_, err = Run(context.Background(), Options{
			Server:         srv.sockPath,
			Cwd:            cwd,
			ProjectKey:     "effort:guard",
			ThreadKey:      "topic:orphan-check",
			Effort:         "bogus",
			ExplicitEffort: true,
			Prompt:         "should fail before creating thread",
			Stdout:         &bytes.Buffer{},
			Stderr:         &bytes.Buffer{},
		})
		if err == nil || !strings.Contains(err.Error(), "invalid --effort") {
			t.Fatalf("expected invalid --effort error, got: %v", err)
		}
		// Per-model validation: gpt-5.4 must also reject ultra before creating a thread.
		_, err = Run(context.Background(), Options{
			Server:         srv.sockPath,
			Cwd:            cwd,
			ProjectKey:     "effort:guard",
			ThreadKey:      "topic:orphan-check",
			Model:          "gpt-5.4",
			ExplicitModel:  true,
			Effort:         "ultra",
			ExplicitEffort: true,
			Prompt:         "gpt-5.4 does not support ultra",
			Stdout:         &bytes.Buffer{},
			Stderr:         &bytes.Buffer{},
		})
		if err == nil || !strings.Contains(err.Error(), "invalid --effort") {
			t.Fatalf("expected invalid --effort error for gpt-5.4 ultra, got: %v", err)
		}
		projects, err := srv.store.ListProjects()
		if err != nil {
			t.Fatalf("list projects: %v", err)
		}
		if len(projects) == 1 {
			threads, err := srv.store.ListThreads(projects[0].ID)
			if err != nil {
				t.Fatalf("list threads: %v", err)
			}
			for _, th := range threads {
				if th.Title == "topic:orphan-check" {
					t.Fatalf("orphan thread was created despite invalid --effort: %+v", th)
				}
			}
		}
	})

	// 6. Standalone mode also supports --thread cleanly.
	t.Run("standalone_thread_routing", func(t *testing.T) {
		dataDir, err := os.MkdirTemp("/tmp", "t-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
		var sessSeen string
		var call atomic.Int32
		drv := &mockDriver{
			name: "codex",
			run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
				if call.Add(1) == 1 {
					emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "standalone_thr_sess"}})
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "standalone_1"}})
					return nil
				}
				sessSeen = req.RemoteSessionID
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "standalone_2"}})
				return nil
			},
		}
		o1 := baseTestOptions(t, drv)
		o1.DataDir = dataDir
		o1.ProjectKey = "local:proj"
		o1.ThreadKey = "topic:notes"
		o1.Prompt = "first note"
		o1.Stdout, o1.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
		r1, err := Run(context.Background(), o1)
		if err != nil {
			t.Fatalf("standalone thread run 1: %v", err)
		}

		o2 := baseTestOptions(t, drv)
		o2.DataDir = dataDir
		o2.ProjectKey = "local:proj"
		o2.ThreadKey = "topic:notes"
		o2.Prompt = "second note"
		o2.Stdout, o2.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
		r2, err := Run(context.Background(), o2)
		if err != nil {
			t.Fatalf("standalone thread run 2: %v", err)
		}
		if r1.ThreadID != r2.ThreadID || r2.ThreadTitle != "topic:notes" || sessSeen != "standalone_thr_sess" {
			t.Fatalf("standalone thread reuse mismatch: r1=%+v r2=%+v sess=%q", r1, r2, sessSeen)
		}
	})
}

func TestChannelBindOlderWebServer(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			if r.Method != "POST" {
				t.Error(r.Method)
			}
			w.WriteHeader(400)
			w.Write([]byte(`{"detail":"invalid channel input: select a Coordinator in this project"}`))
		case 2:
			if r.Method != "GET" || r.URL.Path != "/api/projects/p" {
				t.Error(r.URL)
			}
			w.Write([]byte(`{"threads":[{"role":"coordinator","id":"c","is_default":true}]}`))
		case 3:
			var entry model.ChannelBindEntry
			if err := json.NewDecoder(r.Body).Decode(&entry); err != nil || entry.ThreadID != "c" {
				t.Error(entry, err)
			}
			w.Write([]byte(`{"binding":{"id":"binding"}}`))
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	client := ChannelClient{newRemoteClient(serverEndpoint{baseHTTP: srv.URL})}
	defer client.Close()
	b, err := client.Bind(t.Context(), model.ChannelBindEntry{ProjectID: "p", AdapterID: "adapter", ConversationID: "chat", ConversationKind: "direct"})
	if err != nil || b.ID != "binding" {
		t.Fatal(b, err)
	}
}
