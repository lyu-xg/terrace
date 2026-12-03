package execrun

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func TestExecCoordinatorTitleSelection(t *testing.T) {
	threads := []model.Thread{
		{ID: "peer", Role: "coordinator", Title: "Build"},
		{ID: "worker", Role: "worker", Title: "Build"},
		{ID: "default", Role: "coordinator", Title: "Coordinator", IsDefault: true},
	}
	for key, want := range map[string]string{"Build": "worker", "peer": "peer", "Coordinator": "default"} {
		if got := matchThreadByKey(threads, key); got == nil || got.ID != want {
			t.Errorf("--thread %q selected %+v, want %s", key, got, want)
		}
	}
	threads[0].Title = "Peer only"
	if got := matchThreadByKey(threads, "Peer only"); got != nil {
		t.Errorf("unmatched worker title should create a worker, selected %+v", got)
	}

	// Older servers omit is_default and have only one Coordinator.
	threads = threads[1:]
	threads[1].IsDefault = false
	if got := matchThreadByKey(threads, "Coordinator"); got == nil || got.ID != "default" {
		t.Errorf("old server default title selected %+v", got)
	}
}

// The single-Coordinator API returned project-wide activity and no default marker.
func TestExecOldServerCoordinatorScope(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/projects/p", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"threads":[{"id":"w","project_id":"p","role":"worker"},{"id":"c","project_id":"p","role":"coordinator"}]}`)
	})
	mux.HandleFunc("/api/projects/p/activity", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("coordinator_id"); got != "c" {
			t.Errorf("coordinator_id = %q", got)
		}
		_, _ = io.WriteString(w, `{"active_turns":1,"running_workers":1}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ep, err := parseServerEndpoint(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := newRemoteClient(ep)
	defer client.Close()
	target, detail, _, _, _, _, err := ensureRemoteThread(t.Context(), client, &model.Project{ID: "p"}, "", "", Options{}, nil, nil)
	if err != nil || target == nil || target.ID != "c" {
		t.Fatalf("legacy default = %+v, err %v", target, err)
	}
	scope := newRunThreads(target, detail.Threads, true)
	ev := model.Event{Type: "thread.updated", Data: map[string]any{"project_id": "p", "thread": detail.Threads[0]}}
	if !scope.handle(ev, func(model.Event, *model.Thread) {}) {
		t.Fatal("legacy ownerless worker missing from scope")
	}
	act, err := client.getCoordinatorActivity(t.Context(), "p", target.ID)
	if err != nil || act.ActiveTurns != 1 || act.RunningWorkers != 1 {
		t.Fatalf("legacy activity = %+v, err %v", act, err)
	}
}

func TestExecWorkerReassignmentDuringRun(t *testing.T) {
	const project = "project"
	main := model.Thread{ID: "default", ProjectID: project, Role: "coordinator", IsDefault: true}
	peer := model.Thread{ID: "peer", ProjectID: project, Role: "coordinator"}
	worker := model.Thread{ID: "worker", ProjectID: project, Role: "worker", ParentThreadID: &peer.ID}
	threads := []model.Thread{main, peer, worker}
	run := newRunThreads(&main, threads, true)
	seen := 0
	emit := func(model.Event, *model.Thread) { seen++ }
	message := model.Event{Type: "message.done", Data: map[string]any{"project_id": project, "thread_id": worker.ID}}
	if run.handle(message, emit) || seen != 0 {
		t.Fatal("unrelated worker reached the stream or triggered a poll")
	}
	worker.ParentThreadID = &main.ID
	update := model.Event{Type: "thread.updated", Data: map[string]any{"project_id": project, "thread": worker}}
	if !run.handle(update, emit) || !run.handle(message, emit) || seen != 2 {
		t.Fatal("missed events after adoption")
	}
	threads[2] = worker
	if got := run.workerSummaries(threads); len(got) != 1 || got[0].CreatedInRun {
		t.Fatalf("adopted worker summary = %+v", got)
	}
	worker.ParentThreadID = &peer.ID
	update.Data["thread"] = worker
	if run.handle(update, emit) || run.handle(message, emit) || seen != 2 {
		t.Fatal("lost adoption did not stop event delivery")
	}
	threads[2] = worker
	if got := run.workerSummaries(threads); len(got) != 0 {
		t.Fatalf("retained the former worker in final summaries: %+v", got)
	}
}

func TestExecConvergesWhileAnotherCoordinatorIsBusy(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprintf("server=%t", remote), func(t *testing.T) {
			targetStarted := make(chan struct{})
			otherEmitted := make(chan struct{})
			var otherID string
			drv := &mockDriver{name: "codex", run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
				var reply string
				switch {
				case req.ThreadID == otherID:
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-targetStarted:
					}
					callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
						"title": "Other investigation", "brief": "Check the other build", "workspace_mode": "shared",
					})
					emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "Other investigation still running"}})
					close(otherEmitted)
					<-ctx.Done()
					return ctx.Err()
				case req.Prompt == "Check this build":
					close(targetStarted)
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-otherEmitted:
					}
					callRealMCP(t, req.HubSock, req.MCPToken, "spawn_worker_thread", map[string]any{
						"title": "Build check", "brief": "Check compilation", "workspace_mode": "shared",
					})
					reply = "Checking."
				case req.Role == "worker":
					reply = "Build checked."
				default:
					reply = "Build verified."
				}
				emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": reply}})
				return nil
			}}

			opts := baseTestOptions(t, drv)
			// The other turn has no time-based release. Completion proves isolation
			// even on a busy builder, so allow room for race-instrumented HTTP and SQLite.
			opts.Timeout = 45 * time.Second
			var store *db.Database
			var srv *remoteTestServer
			if remote {
				srv = startRemoteTestServer(t, drv, nil, false)
				opts.Server = "unix://" + srv.sockPath
				store = srv.store
			} else {
				// Keep the path short enough for the hub's Unix socket.
				dir, err := os.MkdirTemp("", "exec-coords-")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dir) })
				opts.DataDir = dir
				opts.Config.SetDataDir(dir)
				if err := opts.Config.EnsureDataDirs(); err != nil {
					t.Fatal(err)
				}
				store, err = db.Open(opts.Config.DBPath, opts.Config.MemoryDir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = store.Close() })
			}
			project, other, err := store.CreateProject(model.Project{
				Name: "Builds", WorkspacePath: opts.Cwd, CoordinatorDriver: "codex", CoordinatorModel: "gpt-5.4",
				WorkerDriver: "codex", WorkerModel: "gpt-5.4",
			})
			if err != nil {
				t.Fatal(err)
			}
			otherID = other.ID
			peer, err := store.CreateThread(model.Thread{
				ProjectID: project.ID, Role: "coordinator", Title: "Nightly", Driver: "codex", Model: "gpt-5.4", Workdir: opts.Cwd,
			})
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			opts.Stdout, opts.Stderr = &stdout, &stderr
			opts.ProjectKey, opts.ThreadKey = project.ID, peer.Title
			opts.Prompt = "Check the topic"
			named, err := Run(t.Context(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if named.ThreadID == peer.ID || named.ThreadTitle != peer.Title || named.Reply != "Build checked." {
				t.Fatalf("title matching a peer must create a worker: %+v", named)
			}
			stdout.Reset()
			stderr.Reset()
			if remote {
				_, err := srv.orch.SubmitUserMessageWithOptions(t.Context(), otherID, orchestrator.UserMessageOptions{Prompt: "Check the other build"})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				// Standalone owns the directory lock. Seed an update before startup so
				// the hub replays a real concurrent turn for the other Coordinator.
				worker, err := store.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker", Title: "Earlier build", Workdir: opts.Cwd})
				if err != nil {
					t.Fatal(err)
				}
				_, err = store.UpsertThreadRequest(model.ThreadRequest{
					ProjectID: project.ID, ThreadID: worker.ID, Kind: "clarification", Owner: "user", Question: "Which build?", NotifyCoordinator: true,
				}, model.PendingCoordinatorUpdate{PayloadJSON: `{"Body":"Which build?","WorkerTitle":"Earlier build"}`})
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
			}
			opts.ThreadKey = peer.ID
			opts.OutputFormat, opts.Verbose = OutputStreamJSON, true
			opts.Prompt = "Check this build"
			res, err := Run(t.Context(), opts)
			if err != nil {
				if remote {
					own, ownErr := srv.orch.CoordinatorActivity(peer.ID)
					other, otherErr := srv.orch.CoordinatorActivity(otherID)
					t.Logf("selected activity %+v (%v), concurrent activity %+v (%v)", own, ownErr, other, otherErr)
				}
				t.Fatalf("run: %v; result=%+v; stdout=%s; stderr=%s", err, res, stdout.String(), stderr.String())
			}
			t.Logf("selected Coordinator completed in %d ms", res.ElapsedMS)
			if res.Reply != "Build verified." || len(res.Workers) != 1 || res.Workers[0].Title != "Build check" {
				t.Fatalf("wrong synthesis or worker summary: %+v", res)
			}
			if strings.Contains(stdout.String(), otherID) || strings.Contains(stdout.String()+stderr.String(), "Other investigation") {
				t.Fatalf("unrelated activity reached output: stdout=%s stderr=%s", stdout.String(), stderr.String())
			}
			if remote {
				act, err := srv.orch.CoordinatorActivity(otherID)
				if err != nil || !act.CoordinatorRunning {
					t.Fatalf("other Coordinator should still be running, activity %+v, err %v", act, err)
				}
			}
		})
	}
}
