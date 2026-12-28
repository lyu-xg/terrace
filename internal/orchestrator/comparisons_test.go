package orchestrator

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

func TestComparisonAtomicValidation(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	actor := mcp.Identity{ProjectID: testProject, ThreadID: parent.ID, Role: parent.Role}
	o.isDriverAvailable = func(name string) bool { return name == "agy" || name == "codex" }
	o.validateWorkerModel = func(driver, name string) error {
		if name == "bad" {
			return errors.New("unknown model")
		}
		return nil
	}
	o.validateModelEffort = func(driver, name, effort string) bool { return effort == "high" }
	a := ComparisonRuntime{Driver: "agy", Model: "gemini-a"}
	b := ComparisonRuntime{Driver: "agy", Model: "gemini-b"}
	before, err := store.ListThreads(testProject)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []ComparisonRequest{
		{Prompt: " ", Candidates: []ComparisonRuntime{a, b}},
		{Prompt: "review", Candidates: []ComparisonRuntime{a}},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, b, b, b, b}},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, b}, Mode: "worktree"},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, b}, StrictSandbox: true},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, b}, RequireDiverseFamilies: true},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, a}},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, {Driver: "codex", Model: "bad"}}},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, {Driver: "missing", Model: "model"}}},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, {Driver: "codex", Model: "gpt", Effort: "bad"}}},
		{Prompt: "review", Candidates: []ComparisonRuntime{a, {Driver: "codex", Model: "gpt", Bridge: "unknown"}}},
	} {
		if _, err := o.CompareWorkers(t.Context(), testProject, parent.ID, req); err == nil {
			t.Fatalf("accepted %+v", req)
		}
	}
	for _, name := range []string{"compare_workers", "get_comparison", "resolve_comparison"} {
		if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: testWorker, Role: "worker"}, name, nil); err == nil {
			t.Fatal(name)
		}
	}
	after, err := store.ListThreads(testProject)
	if err != nil || len(after) != len(before) {
		t.Fatal("invalid request created workers", err)
	}
	assertNoRun(t, driver)
	result := toolCall(t, o, parent.ID, parent.Role, "compare_workers", wire{"prompt": "review", "candidates": []ComparisonRuntime{a, b}})
	if result["blind"] != false || result["mode"] != "read_only" {
		t.Fatal(result)
	}
	for range 2 {
		run := receive(t, driver.runs)
		if !run.request.ReadOnly {
			t.Fatal("writable agy")
		}
	}
	id := result["comparison_id"].(string)
	if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: "missing", ThreadID: actor.ThreadID, Role: "coordinator"}, "get_comparison", wire{"comparison_id": id}); err == nil {
		t.Fatal("foreign read")
	}
	if _, err := o.CancelComparison(id); err != nil {
		t.Fatal(err)
	}
}

func TestComparisonFrozenSnapshotIsolationAndSingleWake(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	_, parent := coordinatorPair(t, store)
	repo := filepath.Dir(path)
	f := bridgeFixture{t: t, ctx: t.Context()}
	f.git(repo, "init", "-q", "-b", "main")
	f.git(repo, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-qm", "base")
	sha := f.git(repo, "rev-parse", "HEAD")
	_, err := store.UpsertMemory(testProject, "notes", "context", "shared evidence", parent.ID, model.MemoryPatch{})
	if err != nil {
		t.Fatal(err)
	}
	prompt := "Read the evidence.\nKeep whitespace.  "
	result := toolCall(t, o, parent.ID, parent.Role, "compare_workers", wire{"title": "Review", "prompt": prompt, "blind": true, "require_diverse_families": true, "candidates": []wire{
		{"driver": "codex", "model": "gpt-private"}, {"driver": "claude", "model": "opus-private"},
	}})
	id := result["comparison_id"].(string)
	if _, ok := result["candidates"].([]any)[0].(wire)["driver"]; ok {
		t.Fatal("blind creation revealed driver")
	}
	a, b := receive(t, driver.runs), receive(t, driver.runs)
	if a.request.Prompt != prompt || b.request.Prompt != prompt || !a.request.ReadOnly || !b.request.ReadOnly || a.request.TurnContext != b.request.TurnContext || !strings.Contains(a.request.TurnContext, "shared evidence") {
		t.Fatalf("different requests: %q %q, %q %q", a.request.Prompt, b.request.Prompt, a.request.TurnContext, b.request.TurnContext)
	}
	for _, run := range []driverRun{a, b} {
		w, err := store.GetThread(run.request.ThreadID)
		if err != nil || !w.PinRuntime || !w.ReadOnly() || w.BaseSHA != sha || result["base_sha"] != sha || w.WorkspaceMode != "shared" {
			t.Fatalf("placement: %+v %v", w, err)
		}
		_, err = store.UpsertMemory(testProject, "notes", "context", "changed context", parent.ID, model.MemoryPatch{})
		if err != nil {
			t.Fatal(err)
		}
		_, snap, err := o.turnSnapshot(model.Project{ID: testProject}, *w, turnInput{})
		if err != nil || !strings.Contains(snap, "shared evidence") || strings.Contains(snap, "changed context") {
			t.Fatal(snap, err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "changed"), []byte("dirty"), 0600); err != nil {
		t.Fatal(err)
	}
	a.finish <- "first answer"
	waitIdle(t, o, a.request.ThreadID)
	assertNoRun(t, driver)
	siblings := toolCall(t, o, b.request.ThreadID, "worker", "list_sibling_threads", nil)["threads"].([]wire)
	if len(siblings) == 0 {
		t.Fatal("ordinary siblings disappeared")
	}
	for _, s := range siblings {
		if s["id"] == a.request.ThreadID {
			t.Fatal("peer exposed")
		}
	}
	b.finish <- "second answer"
	waitIdle(t, o, b.request.ThreadID)
	report := receive(t, driver.runs)
	if report.request.ThreadID != parent.ID || !strings.Contains(report.request.Prompt, id) || !strings.Contains(report.request.Prompt, "get_comparison") || !strings.Contains(report.request.Prompt, "workspace_changed") || !strings.Contains(report.request.Prompt, "worked_ms=") || strings.Contains(report.request.Prompt+report.request.TurnContext, "-private") {
		t.Fatal(report.request.Prompt, report.request.TurnContext)
	}
	report.finish <- "received"
	waitIdle(t, o, parent.ID)
	assertNoRun(t, driver)
	got := toolCall(t, o, parent.ID, parent.Role, "get_comparison", wire{"comparison_id": id})
	if got["status"] != "ready" || got["notified_at"] == "" || got["prompt"] != prompt {
		t.Fatal(got)
	}
	for _, v := range got["candidates"].([]any) {
		c := v.(wire)
		messages, err := store.ListMessagesSummary(c["thread_id"].(string), 1)
		if err != nil || len(messages) != 1 || c["raw_output"] != messages[0].Content || c["input_tokens"] != float64(5) || c["output_tokens"] != float64(2) || c["model"] != nil {
			t.Fatal(c, err)
		}
	}
	detail := toolCall(t, o, parent.ID, parent.Role, "read_worker_thread", wire{"thread_id": a.request.ThreadID})
	for _, m := range detail["messages"].([]wire) {
		if m["role"] == "assistant" && m["author"] != nil {
			t.Fatal("assistant runtime leaked through Worker history")
		}
	}
	list := toolCall(t, o, parent.ID, parent.Role, "list_worker_threads", wire{"thread_ids": []string{a.request.ThreadID}})
	if list["workers"].([]wire)[0]["driver"] != nil || detail["thread"].(wire)["model"] != nil {
		t.Fatal("runtime leaked through Worker lookup")
	}
	revealed, err := o.RevealComparison(id)
	if err != nil || revealed.RevealedAt == "" || revealed.Candidates[0].Model == "" {
		t.Fatal(revealed, err)
	}
	winner := revealed.Candidates[0].ID
	resolved := toolCall(t, o, parent.ID, parent.Role, "resolve_comparison", wire{"comparison_id": id, "winner_candidate_id": winner, "summary": "clearer"})
	if resolved["status"] != "resolved" || resolved["winner_candidate_id"] != winner || resolved["winner_label"] != "Candidate A" {
		t.Fatal(resolved)
	}
	for _, c := range revealed.Candidates {
		w, err := store.GetThread(c.ThreadID)
		if err != nil || w.Status != "resolved" {
			t.Fatal(w, err)
		}
	}
}

func TestComparisonPinRuntime(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	policy := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "codex", Model: "backup"}}}
	if _, err := store.UpdateProject(testProject, model.ProjectPatch{WorkerFallback: &policy}); err != nil {
		t.Fatal(err)
	}
	var primary, backup, wakes atomic.Int32
	d := &quotaDriver{run: func(r model.TurnRequest, emit func(model.DriverEvent)) {
		if r.Role == "coordinator" {
			wakes.Add(1)
		} else if r.Model == "backup" {
			backup.Add(1)
		} else {
			primary.Add(1)
			emit(model.DriverEvent{Type: "error", Data: wire{"error": "limited", "quota_exhausted": true}})
			return
		}
		emit(model.DriverEvent{Type: "done", Data: wire{"response": "answer"}})
	}}
	o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
	g, err := o.CompareWorkers(t.Context(), testProject, parent.ID, ComparisonRequest{Prompt: "audit", Candidates: []ComparisonRuntime{{Driver: "claude", Model: "primary"}, {Driver: "codex", Model: "backup"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Candidates {
		waitIdle(t, o, c.ThreadID)
	}
	waitIdle(t, o, parent.ID)
	g, err = o.GetComparison(testProject, g.ID, true)
	if err != nil || g.Status != "ready" || primary.Load() != 1 || backup.Load() != 1 || wakes.Load() != 1 || g.Candidates[0].Status != "error" || g.Candidates[0].RuntimeNotice == nil || g.Candidates[0].RuntimeNotice.Reason != "pinned" {
		t.Fatalf("group %+v %v primary=%d backup=%d wakes=%d", g, err, primary.Load(), backup.Load(), wakes.Load())
	}
}

func TestComparisonBlindQuotaCooldown(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	const limitedDriver, limitedModel = "codex", "gpt-private"
	o.limits.record(model.Runtime{Driver: limitedDriver, Model: limitedModel}, usage.Exhaustion{Until: time.Now().Add(time.Hour)})
	blind := true
	g, err := o.CompareWorkers(t.Context(), testProject, parent.ID, ComparisonRequest{
		Prompt: "Review", Blind: &blind, Candidates: []ComparisonRuntime{
			{Driver: limitedDriver, Model: limitedModel}, {Driver: "claude", Model: "other"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	if run.request.Model != "other" {
		t.Fatal("a candidate in cooldown reached the driver")
	}
	run.finish <- "reviewed"
	for _, c := range g.Candidates {
		waitIdle(t, o, c.ThreadID)
	}
	report := receive(t, driver.runs)
	report.finish <- "received"
	waitIdle(t, o, parent.ID)
	got := toolCall(t, o, parent.ID, parent.Role, "get_comparison", wire{"comparison_id": g.ID})
	var id string
	for _, row := range got["candidates"].([]any) {
		c := row.(wire)
		if c["status"] == "error" {
			id = c["thread_id"].(string)
		}
	}
	if id == "" {
		t.Fatal("missing quota failure")
	}
	worker, err := store.GetThread(id)
	if err != nil {
		t.Fatal(err)
	}
	for name, view := range map[string]any{
		"comparison": got,
		"summary":    worker.LastSummary,
		"history":    toolCall(t, o, parent.ID, parent.Role, "read_worker_thread", wire{"thread_id": id}),
		"list":       toolCall(t, o, parent.ID, parent.Role, "list_worker_threads", wire{"thread_ids": []string{id}}),
	} {
		raw, err := json.Marshal(view)
		if err != nil || !strings.Contains(string(raw), "quota_exhausted") || strings.Contains(string(raw), limitedDriver) || strings.Contains(string(raw), limitedModel) {
			t.Errorf("%s did not preserve a blind quota error: %s (%v)", name, raw, err)
		}
	}
	revealed, err := o.RevealComparison(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range revealed.Candidates {
		if c.ThreadID == id && (c.Driver != limitedDriver || c.Model != limitedModel) {
			t.Fatal("reveal lost the requested runtime")
		}
	}
}

func TestComparisonBlockedCandidateSettlement(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	for _, action := range []string{"dismiss", "resolve_stale", "resolve", "delete", "delete_all", "dismiss_with_queue"} {
		t.Run(action, func(t *testing.T) {
			g, err := o.CompareWorkers(t.Context(), testProject, parent.ID, ComparisonRequest{
				Prompt: "Review", Candidates: []ComparisonRuntime{{Driver: "codex", Model: "a"}, {Driver: "codex", Model: "b"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			blocked, other := receive(t, driver.runs), receive(t, driver.runs)
			id := blocked.request.ThreadID
			request := toolCall(t, o, id, "worker", "report_to_coordinator", wire{
				"status": "blocked", "kind": "dependency", "summary": "Check the fixture.",
			})["pending_request"].(*model.ThreadRequest)
			notice := receive(t, driver.runs)
			notice.finish <- "checking"
			blocked.finish <- "Waiting on the fixture"
			other.finish <- "done"
			waitIdle(t, o, parent.ID)
			waitIdle(t, o, id)
			waitIdle(t, o, other.request.ThreadID)
			assertNoRun(t, driver)
			running, err := store.GetComparison(g.ID, false)
			if err != nil || running.Status != "running" || running.NotifiedAt != "" {
				t.Fatalf("group settled with an open request: %+v, %v", running, err)
			}
			switch action {
			case "dismiss":
				_, err = o.DismissRequest(t.Context(), id, request.ID)
			case "resolve_stale":
				toolCall(t, o, parent.ID, parent.Role, "resolve_worker_thread", wire{"thread_id": id, "dismiss_request_id": request.ID})
			case "resolve":
				// The request is already closed, but no new turn ran.
				if _, err := store.FinishPendingRequest(id, request.ID, "dismissed", "idle", ""); err != nil {
					t.Fatal(err)
				}
				_, err = o.ResolveThread(t.Context(), id, "closed")
			case "delete", "delete_all":
				if action == "delete_all" {
					if deleted, err := o.DeleteThreadAndCleanup(t.Context(), other.request.ThreadID); err != nil || !deleted {
						t.Fatalf("delete completed candidate: %v", err)
					}
					assertNoRun(t, driver)
				}
				var deleted bool
				deleted, err = o.DeleteThreadAndCleanup(t.Context(), id)
				if !deleted {
					t.Fatalf("delete failed: %v", err)
				}
			case "dismiss_with_queue":
				_, err = store.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: id, ProjectID: testProject, SenderRole: "user", Content: "Try again"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = o.DismissRequest(t.Context(), id, request.ID); err != nil {
					t.Fatal(err)
				}
				resumed := receive(t, driver.runs)
				if resumed.request.ThreadID != id {
					t.Fatal("expected queued worker turn")
				}
				inProgress, err := store.GetComparison(g.ID, false)
				if err != nil || inProgress.Status != "running" {
					t.Fatal("dismissal completed the group before the queued turn finished")
				}
				resumed.finish <- "verified"
				waitIdle(t, o, id)
			}
			if err != nil {
				t.Fatal(err)
			}
			ready, err := store.GetComparison(g.ID, true)
			if action == "delete_all" {
				if err != nil || ready.Status != "cancelled" || len(ready.Candidates) != 0 || ready.NotifiedAt != "" {
					t.Fatalf("empty group was not cancelled: %+v, %v", ready, err)
				}
				assertNoRun(t, driver)
				return
			}
			if err != nil || ready.Status != "ready" || ready.NotifiedAt == "" {
				t.Fatalf("group did not settle: %+v, %v", ready, err)
			}
			if action == "delete" && len(ready.Candidates) != 1 {
				t.Fatal("deleted candidate still present")
			}
			for _, c := range ready.Candidates {
				want := "done"
				if c.ThreadID == id && (action == "dismiss" || action == "resolve_stale") {
					want = "cancelled"
				}
				if c.Status != want || c.FinishedAt == "" {
					t.Fatalf("candidate %s: got %s, want %s with a finish time", c.ID, c.Status, want)
				}
			}
			report := receive(t, driver.runs)
			if report.request.ThreadID != parent.ID || !strings.Contains(report.request.Prompt, g.ID) {
				t.Fatal("missing consolidated comparison report")
			}
			report.finish <- "received"
			waitIdle(t, o, parent.ID)
			assertNoRun(t, driver)
		})
	}
}

func TestComparisonRecovery(t *testing.T) {
	_, store, _, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	w := model.Thread{ProjectID: testProject, ParentThreadID: &parent.ID, Role: "worker", Driver: "codex", Model: "a", WorkspaceMode: "shared", AccessMode: "read_only", PinRuntime: true}
	workers := []model.Thread{w, w}
	workers[1].Model = "b"
	g, err := store.CreateComparison(model.WorkerComparison{ProjectID: testProject, ParentThreadID: parent.ID, Prompt: "test"}, workers)
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range workers {
		_, err := store.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: []string{"done", "interrupted"}[i], Content: "before restart", WorkedMS: 20, Usage: wire{"input_tokens": 14, "cache_read_tokens": 4, "cache_creation_tokens": 1, "output_tokens": 3, "cost_usd": 0.2}}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	o, d := handoffRunner(t, store)
	if err := o.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	run := receive(t, d.runs)
	if !strings.Contains(run.request.Prompt, "cancelled") || !strings.Contains(run.request.Prompt, "input_tokens=9") || !strings.Contains(run.request.Prompt, "worked_ms=20") {
		t.Fatal(run.request.Prompt)
	}
	run.finish <- "read"
	waitIdle(t, o, parent.ID)
	stopHandoffRunner(t, o)
	next, driver := handoffRunner(t, store)
	if err := next.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	assertNoRun(t, driver)
	got, err := next.GetComparison(testProject, g.ID, true)
	if err != nil || got.NotifiedAt == "" || got.Status != "ready" || got.Candidates[1].Status != "cancelled" || *got.Candidates[0].RawOutput != "before restart" {
		t.Fatal(got, err)
	}
}

func TestComparisonAgentBridge(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	c, _ := f.connect("compare", 0)
	d := &testDriver{runs: make(chan driverRun, 4)}
	f.o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
	f.o.isDriverAvailable = func(name string) bool { return name == "codex" }
	f.o.validateWorkerModel = func(driver, name string) error {
		if driver != "codex" {
			return errors.New("local only")
		}
		return nil
	}
	req := ComparisonRequest{Prompt: "Review", Candidates: []ComparisonRuntime{{Driver: "codex", Model: "local", Bridge: "local"}, {Driver: "claude", Model: "example", Bridge: "Example", Effort: "unsupported"}}}
	if _, err := f.o.CompareWorkers(f.ctx, f.w.ProjectID, *f.w.ParentThreadID, req); !errors.Is(err, ErrInvalidEffort) {
		t.Fatal(err)
	}
	assertNoRun(t, d)
	req.Candidates[1].Effort = "high"
	g, err := f.o.CompareWorkers(f.ctx, f.w.ProjectID, *f.w.ParentThreadID, req)
	f.check(err)
	remote := f.read(c, "turn.offer")
	local := receive(t, d.runs)
	if remote["pin_runtime"] != true || remote["access_mode"] != "read_only" || remote["turn_context"] != local.request.TurnContext || remote["prompt"] != local.request.Prompt || g.Candidates[1].BridgeID != f.id {
		t.Fatal("different bridge inputs")
	}
	f.accept(c, remote)
	f.send(c, wire{"type": "turn.finished", "turn_id": remote["turn_id"]})
	waitIdle(t, f.o, g.Candidates[1].ThreadID)
	assertNoRun(t, d)
	local.finish <- "done"
	report := receive(t, d.runs)
	if !strings.Contains(report.request.Prompt, g.ID) {
		t.Fatal(report.request.Prompt)
	}
	report.finish <- "read"
	waitIdle(t, f.o, *f.w.ParentThreadID)
}

func TestComparisonRunnerOfferFailureAndCancellation(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	c, _ := f.connect("runner-compare", 0)
	f.check(f.d.UpdateBridge(f.id, "Example", nil, model.BridgePolicy{MaxTurns: 1}))
	repo, err := f.d.CreateProjectRepo(model.ProjectRepo{ProjectID: f.w.ProjectID, Name: "Sample", Path: f.w.Workdir})
	f.check(err)
	d := &testDriver{runs: make(chan driverRun, 4)}
	f.o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
	req := ComparisonRequest{Prompt: "Inspect", Repo: repo.ID, Candidates: []ComparisonRuntime{
		{Driver: "claude", Model: "example", Bridge: f.id},
		{Driver: "claude", Model: "example", Bridge: f.id, Effort: "high"},
	}}
	start := func() (*model.WorkerComparison, wire) {
		g, err := f.o.CompareWorkers(f.ctx, f.w.ProjectID, *f.w.ParentThreadID, req)
		f.check(err)
		offer := f.read(c, "turn.offer")
		if offer["workspace"].(wire)["mode"] != "local" || g.BaseSHA != "" || offer["access_mode"] != "read_only" {
			t.Fatal("expected local read-only workspace")
		}
		return g, offer
	}
	g, offer := start()
	f.send(c, wire{"type": "turn.reject", "turn_id": offer["turn_id"], "reason": "unavailable"})
	second := f.read(c, "turn.offer")
	f.accept(c, second)
	f.send(c, wire{"type": "turn.finished", "turn_id": second["turn_id"]})
	report := receive(t, d.runs)
	report.finish <- "received"
	waitIdle(t, f.o, g.ParentThreadID)
	ready, err := f.o.GetComparison(g.ProjectID, g.ID, true)
	f.check(err)
	if ready.Status != "ready" || ready.Candidates[0].Status != "error" || ready.Candidates[1].Status != "done" {
		t.Fatalf("rejected offer: %+v", ready)
	}
	next, pending := start()
	_, err = f.o.CancelComparison(next.ID)
	f.check(err)
	for _, candidate := range next.Candidates {
		waitIdle(t, f.o, candidate.ThreadID)
		queue, err := f.d.ListQueuedTurns(candidate.ThreadID)
		f.check(err)
		if len(queue) != 0 {
			t.Fatal("cancelled offer still queued")
		}
		if candidate.ThreadID == pending["thread_id"] {
			thread, err := f.d.GetThread(candidate.ThreadID)
			f.check(err)
			if thread.RuntimeNotice != nil {
				t.Fatalf("explicitly cancelled offer left a notice: %+v", thread.RuntimeNotice)
			}
		}
	}
	assertNoRun(t, d)
	f.git(repo.Path, "init", "-q", "-b", "main")
	f.git(repo.Path, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-qm", "base")
	if _, err := f.o.CompareWorkers(f.ctx, g.ProjectID, g.ParentThreadID, req); !errors.Is(err, model.ErrComparisonInvalid) || !strings.Contains(err.Error(), "pinned Git") {
		t.Fatalf("runner accepted pinned comparison: %v", err)
	}
}

func TestComparisonDetachedRecovery(t *testing.T) {
	o, store, d, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	w := model.Thread{ProjectID: testProject, ParentThreadID: &parent.ID, Role: "worker", Driver: "codex", Model: "a", WorkspaceMode: "shared", AccessMode: "read_only", PinRuntime: true}
	workers := []model.Thread{w, w}
	workers[1].Model = "b"
	group, err := store.CreateComparison(model.WorkerComparison{ProjectID: testProject, ParentThreadID: parent.ID, Prompt: "review"}, workers)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateMessage(model.Message{ThreadID: workers[0].ID, Role: "assistant", Status: "done", Content: "before restart"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	manager, id, files := detachedFixtureFiles(t)
	record := model.DetachedTurn{MessageID: id, ThreadID: workers[1].ID, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: `{"Notify":true}`}
	_, _, err = store.CreateDetachedMessage(model.Message{ID: id, ThreadID: workers[1].ID, Role: "assistant", Status: "streaming"}, record, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	spool := `{"seq":1,"start":{"pid":99999,"version":"fixture"}}
{"seq":2,"event":{"type":"done","data":{"response":"from spool"}}}
{"seq":3,"exit":{}}
`
	if err := os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
		t.Fatal(err)
	}
	o.runner = manager
	if err := o.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	report := receive(t, d.runs)
	if !strings.Contains(report.request.Prompt, group.ID) || strings.Contains(report.request.Prompt, "[Worker Update]") {
		t.Fatal("individual report delivered")
	}
	report.finish <- "received"
	waitIdle(t, o, parent.ID)
	assertNoRun(t, d)
	ready, err := o.GetComparison(testProject, group.ID, true)
	if err != nil || ready.Status != "ready" || ready.Candidates[1].RawOutput == nil || *ready.Candidates[1].RawOutput != "from spool" {
		t.Fatal(ready, err)
	}
}
