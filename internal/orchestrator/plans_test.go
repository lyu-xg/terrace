package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func TestWorkerPlanReplacePatchBroadcastAndReplay(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	userSend(t, o, testWorker, "Prepare progress", "auto", "started")
	run := receive(t, driver.runs)
	bus := o.bus
	ch, cancel := bus.Subscribe()
	defer cancel()

	native := model.DriverEvent{Type: "plan", Data: map[string]any{"steps": []model.PlanStep{
		{ID: "native-1", Title: "Read", Status: "in_progress"},
	}}}
	emit := func(event model.DriverEvent) {
		o.mu.Lock()
		defer o.mu.Unlock()
		thread, err := store.GetThread(testWorker)
		if err != nil {
			t.Fatal(err)
		}
		o.driverEventLocked(*thread, o.threads[testWorker].active, &turnStream{}, event)
	}
	encoded, err := json.Marshal(native)
	if err != nil {
		t.Fatal(err)
	}
	var transported model.DriverEvent
	if err := json.Unmarshal(encoded, &transported); err != nil {
		t.Fatal(err)
	}
	emit(transported)
	first := receive(t, ch)
	assertPlanEvent(t, first, []model.PlanStep{{ID: "native-1", Title: "Read", Status: "in_progress"}})

	// An identical native snapshot and a later native snapshot after an explicit
	// plan must not overwrite or rebroadcast the worker's checklist.
	emit(native)
	want := []model.PlanStep{
		{ID: "read", Title: "Read", Status: "in_progress", Note: "Initial pass"},
		{ID: "write", Title: "Write", Status: "pending"},
	}
	result := toolCall(t, o, testWorker, "worker", "update_plan", map[string]any{"steps": want})
	second := receive(t, ch)
	assertPlanEvent(t, second, want)
	if second.Seq != first.Seq+1 || !reflect.DeepEqual(second.Data["plan"], result["plan"]) {
		t.Fatalf("unexpected replay sequence or plan result: %v", second)
	}
	emit(native)
	patched := toolCall(t, o, testWorker, "worker", "update_plan", map[string]any{
		"mode": "patch", "steps": []map[string]any{
			{"id": "write", "status": "in_progress"}, {"id": "read", "status": "done", "note": ""},
		},
	})
	third := receive(t, ch)
	want[0].Status, want[0].Note, want[1].Status = "done", "", "in_progress"
	assertPlanEvent(t, third, want)
	if third.Seq != second.Seq+1 || !reflect.DeepEqual(third.Data["plan"], patched["plan"]) {
		t.Fatalf("unexpected patched result: %v", third)
	}

	status, replay, _, stop := bus.SubscribeAfter(first.Epoch, first.Seq)
	defer stop()
	if status.ResyncRequired || !reflect.DeepEqual(replay, []model.Event{second, third}) {
		t.Fatalf("replay = %+v, %+v", status, replay)
	}
	thread, err := store.GetThread(testWorker)
	if err != nil || thread.Plan == nil || thread.Plan.UpdatedAt != thread.UpdatedAt || !slices.Equal(thread.Plan.Steps, want) {
		t.Fatalf("persisted thread = %+v, %v", thread, err)
	}

	run.finish <- "The worker reported its final status."
	waitIdle(t, o, testWorker)
	if _, err := o.ResolveThread(context.Background(), testWorker, "Accepted"); err != nil {
		t.Fatal(err)
	}
	reopened, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	resolved, err := reopened.GetThread(testWorker)
	if err != nil || resolved.Status != "resolved" || !reflect.DeepEqual(resolved.Plan, thread.Plan) {
		t.Fatalf("resolved thread reopened as %+v, %v", resolved, err)
	}
}

func assertPlanEvent(t *testing.T, event model.Event, want []model.PlanStep) {
	t.Helper()
	plan, _ := event.Data["plan"].(*model.ThreadPlan)
	if event.Type != "thread.plan" || event.Data["thread_id"] != testWorker || event.Data["project_id"] != testProject ||
		plan == nil || plan.UpdatedAt == "" || !slices.Equal(plan.Steps, want) {
		t.Fatalf("plan event = %+v, want steps %+v", event, want)
	}
}

type failOnePlanWrite struct {
	model.Store
	reject bool
}

func (s *failOnePlanWrite) UpdateThread(id string, patch model.ThreadPatch) (*model.Thread, error) {
	if patch.Plan != nil && s.reject {
		s.reject = false
		return nil, errors.New("temporary plan write failure")
	}
	return s.Store.UpdateThread(id, patch)
}

func TestNativePlanWriteRetriesOnTurnCompletion(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	o.store = &failOnePlanWrite{Store: store, reject: true}
	userSend(t, o, testWorker, "Check progress", "auto", "started")
	run := receive(t, driver.runs)
	ch, cancel := o.bus.Subscribe()
	defer cancel()
	want := []model.PlanStep{{ID: "check", Title: "Check", Status: "done"}}
	run.emit(model.DriverEvent{Type: "plan", Data: map[string]any{"steps": want}})
	thread, err := store.GetThread(testWorker)
	if err != nil || thread.Plan != nil {
		t.Fatalf("unexpected plan after the failed write: %+v, %v", thread, err)
	}
	run.finish <- "Checked."
	waitIdle(t, o, testWorker)
	for {
		event := receive(t, ch)
		if event.Type == "thread.plan" {
			assertPlanEvent(t, event, want)
			break
		}
		if event.Type == "message.done" {
			t.Fatal("turn completed before the latest plan was saved")
		}
	}
	thread, err = store.GetThread(testWorker)
	if err != nil || thread.Plan == nil || !slices.Equal(thread.Plan.Steps, want) {
		t.Fatalf("retry did not persist the final plan: %+v, %v", thread, err)
	}
}

func TestWorkerPlanValidationAndScope(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	bus := o.bus
	before, _, _, cancel := bus.SubscribeAfter("", 0)
	defer cancel()
	id := mcp.Identity{ProjectID: testProject, ThreadID: testWorker, Role: "worker"}
	valid := []model.PlanStep{{ID: "1", Title: strings.Repeat("步", 120), Status: "in_progress"}}
	toolCall(t, o, testWorker, "worker", "update_plan", map[string]any{"steps": valid})

	for _, tc := range []struct {
		name string
		id   mcp.Identity
		args map[string]any
		msg  string
	}{
		{"two active", id, map[string]any{"steps": append(slices.Clone(valid), model.PlanStep{ID: "2", Title: "Two", Status: "in_progress"})}, "only one"},
		{"limit", id, map[string]any{"steps": make([]model.PlanStep, 31)}, "at most 30"},
		{"long unicode title", id, map[string]any{"steps": []model.PlanStep{{ID: "2", Title: strings.Repeat("步", 121), Status: "pending"}}}, "title"},
		{"bad status", id, map[string]any{"steps": []model.PlanStep{{ID: "1", Title: "Read", Status: "complete"}}}, "status"},
		{"repeated ids", id, map[string]any{"steps": []model.PlanStep{valid[0], valid[0]}}, "duplicate"},
		{"no steps", id, nil, "array"},
		{"null mode", id, map[string]any{"mode": nil, "steps": []model.PlanStep{}}, "mode"},
		{"empty mode", id, map[string]any{"mode": "", "steps": []model.PlanStep{}}, "mode"},
		{"unknown patch id", id, map[string]any{"mode": "patch", "steps": []map[string]any{{"id": "missing", "status": "blocked"}}}, "unknown"},
		{"coordinator", mcp.Identity{ProjectID: testProject, Role: "coordinator"}, map[string]any{"steps": valid}, "only workers"},
		{"missing worker", mcp.Identity{ProjectID: testProject, Role: "worker", ThreadID: "other"}, map[string]any{"steps": valid}, "open worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := o.DispatchMCPTool(context.Background(), tc.id, "update_plan", tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.msg) {
				t.Fatalf("got %v, want %q", err, tc.msg)
			}
		})
	}
	thread, err := store.GetThread(testWorker)
	if err != nil || thread.Plan == nil || !slices.Equal(thread.Plan.Steps, valid) {
		t.Fatalf("failed validation changed the plan: %+v, %v", thread, err)
	}
	status, replay, _, stop := bus.SubscribeAfter(before.Epoch, before.LatestSeq)
	defer stop()
	if status.Replayed != 1 || len(replay) != 1 {
		t.Fatalf("invalid updates emitted events: %+v", replay)
	}
	toolCall(t, o, testWorker, "worker", "update_plan", map[string]any{"steps": []model.PlanStep{}})
	updated, err := store.GetThread(testWorker)
	if err != nil || updated.Plan.Steps == nil || len(updated.Plan.Steps) != 0 {
		t.Fatalf("empty replacement did not clear the plan: %+v, %v", updated, err)
	}
}

func TestWorkerListingSizeAndFilters(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	brief := strings.Repeat("The worker brief includes detailed assignment context. ", 80)
	var legacy []model.Thread
	for i := range 10 {
		id := fmt.Sprintf("fixture-worker-%02d", i)
		worker, err := store.CreateThread(model.Thread{ID: id, ProjectID: testProject, Title: "Worker " + id, Brief: brief, BranchName: "feature/" + id})
		if err != nil {
			t.Fatal(err)
		}
		legacy = append(legacy, *worker)
	}
	ids := make([]string, 0, len(legacy))
	for _, thread := range legacy {
		ids = append(ids, thread.ID)
	}
	toolCall(t, o, ids[0], "worker", "update_plan", map[string]any{"steps": []model.PlanStep{
		{ID: "one", Title: "Read", Status: "done"}, {ID: "two", Title: "Write", Status: "in_progress"},
	}})
	before, err := json.Marshal(map[string]any{"workers": legacy})
	if err != nil {
		t.Fatal(err)
	}
	scoped := toolCall(t, o, coord.ID, "coordinator", "list_worker_threads", map[string]any{"thread_ids": ids})
	after, err := json.Marshal(scoped)
	if err != nil {
		t.Fatal(err)
	}
	workers := scoped["workers"].([]map[string]any)
	if len(workers) != 10 || len(after) >= len(before)/4 || strings.Contains(string(after), `"brief":`) {
		t.Fatalf("unexpected projection: %d workers and %d bytes", len(workers), len(after))
	}
	t.Logf("fixture: %d threads, %d brief bytes per thread, %d bytes before, %d bytes after",
		len(workers), len(brief), len(before), len(after))

	defaultList := toolCall(t, o, coord.ID, "coordinator", "list_worker_threads", nil)["workers"].([]map[string]any)
	if len(defaultList) != 11 {
		t.Fatalf("unfiltered worker count = %d", len(defaultList))
	}
	for _, worker := range defaultList {
		if _, ok := worker["brief"]; ok || worker["id"] == coord.ID {
			t.Fatalf("default leaked unexpected data: %+v", worker)
		}
	}
	one := toolCall(t, o, coord.ID, "coordinator", "list_worker_threads", map[string]any{
		"thread_ids": []any{ids[0], coord.ID, "unknown"}, "include_brief": true,
	})["workers"].([]map[string]any)
	if len(one) != 1 || one[0]["id"] != ids[0] || one[0]["brief"] != brief {
		t.Fatalf("filtered listing = %+v", one)
	}
	progress := one[0]["plan_progress"].(*workerPlanProgress)
	if progress.Done != 1 || progress.Total != 2 || progress.CurrentStep == nil ||
		progress.CurrentStep.ID != "two" || progress.CurrentStep.Position != 2 || progress.CurrentStep.Title != "Write" {
		t.Fatalf("projected progress = %+v", progress)
	}
	empty := toolCall(t, o, coord.ID, "coordinator", "list_worker_threads", map[string]any{"thread_ids": []string{}})
	if len(empty["workers"].([]map[string]any)) != 0 {
		t.Fatalf("explicit empty filter matched threads: %+v", empty)
	}
}

func TestReadWorkerThreadToolCallLimit(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	calls := []model.ToolCall{{Name: "inspect", Status: "done", Output: "summary"}}
	var ids []string
	for range 7 {
		message, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", ToolCalls: calls}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, message.ID)
	}
	read := func(args map[string]any) []map[string]any {
		args["thread_id"] = testWorker
		return toolCall(t, o, testCoord, "coordinator", "read_worker_thread", args)["messages"].([]map[string]any)
	}
	messages := read(map[string]any{})
	if len(messages) != 7 {
		t.Fatalf("messages = %+v", messages)
	}
	for i, msg := range messages {
		tools, included := msg["tool_calls"].([]map[string]any)
		if msg["id"] != ids[i] || included != (i >= 2) {
			t.Fatalf("unexpected message or tool visibility at %d: %+v", i, msg)
		}
		if included && (len(tools) != 1 || tools[0]["name"] != "inspect") || !included && msg["tool_calls_omitted"] != 1 {
			t.Fatalf("unexpected tool preview at %d: %+v", i, msg)
		}
	}
	for _, msg := range read(map[string]any{"include_tool_calls": true}) {
		if len(msg["tool_calls"].([]map[string]any)) != 1 {
			t.Fatalf("missing full tool preview: %+v", msg)
		}
	}
	targeted := read(map[string]any{"message_id": ids[0]})
	if len(targeted) != 1 || len(targeted[0]["tool_calls"].([]map[string]any)) != 1 {
		t.Fatalf("missing targeted tool preview: %+v", targeted)
	}
}

func TestDetachedPlanPatchDuringReplay(t *testing.T) {
	for _, name := range []string{"live", "after restart"} {
		t.Run(name, func(t *testing.T) {
			_, store, _, path := handoffFixture(t)
			manager, err := runner.New(filepath.Dir(path), "", "test", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			id, err := manager.Allocate()
			if err != nil {
				t.Fatal(err)
			}
			files, err := manager.Turn(id)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(files.ControlPath(), 0700); err != nil {
				t.Fatal(err)
			}
			record := model.DetachedTurn{MessageID: id, ThreadID: testWorker, State: `{"Driver":"codex"}`,
				ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), Version: "test"}
			msg, _, err := store.CreateDetachedMessage(model.Message{
				ID: id, ThreadID: testWorker, Role: "assistant", Status: "streaming",
			}, record, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			start := runner.Record{Seq: 1, Start: &runner.Start{PID: 1, Version: "test"}}
			native := func(seq int64, steps ...model.PlanStep) runner.Record {
				return runner.Record{Seq: seq, Event: &model.DriverEvent{Type: "plan", Data: map[string]any{"steps": steps}}}
			}
			first := native(2, model.PlanStep{ID: "initial", Title: "Initial plan", Status: "in_progress"})
			second := native(3, model.PlanStep{ID: "read", Title: "Read", Status: "in_progress"},
				model.PlanStep{ID: "write", Title: "Write", Status: "pending"})
			var spool bytes.Buffer
			encode := func(event runner.Record) int64 {
				t.Helper()
				if err := json.NewEncoder(&spool).Encode(event); err != nil {
					t.Fatal(err)
				}
				return int64(spool.Len())
			}
			startOffset, firstOffset, secondOffset := encode(start), encode(first), encode(second)
			if err := os.WriteFile(files.SpoolPath(), spool.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			o, _ := handoffRunner(t, store)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			turn := &activeTurn{ctx: ctx, live: msg, detached: &detachedTurn{record: record, files: files, started: true}}
			o.stateLocked(testWorker).active = turn
			defer func(current *Orchestrator) { current.stateLocked(testWorker).active = nil }(o)
			thread, err := store.GetThread(testWorker)
			if err != nil {
				t.Fatal(err)
			}
			checkpoint := func(event runner.Record, offset int64) {
				t.Helper()
				if err := o.applyDetachedRecord(*thread, turn, event, offset); err != nil {
					t.Fatal(err)
				}
			}
			checkpoint(start, startOffset)
			checkpoint(first, firstOffset)
			if name == "live" {
				checkpoint(second, secondOffset)
			} else {
				reopened, err := db.Open(path, "")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { reopened.Close() })
				records, err := reopened.ListDetachedTurns()
				if err != nil || len(records) != 1 || records[0].Sequence != first.Seq {
					t.Fatalf("expected a checkpoint before the pending native plan: %v %v", records, err)
				}
				o = New(Options{Store: reopened})
				o.stateLocked(testWorker).active = turn
				turn.detached.record = records[0]
				if err := json.Unmarshal([]byte(records[0].State), &turn.detached.snapshot); err != nil {
					t.Fatal(err)
				}
			}
			toolCall(t, o, testWorker, "worker", "update_plan", map[string]any{
				"mode": "patch", "steps": []map[string]any{
					{"id": "read", "status": "done"}, {"id": "write", "status": "in_progress", "note": "Explicit"},
				},
			})
			// The ordinary tail can still hold the record consumed by the patch.
			if name != "live" {
				checkpoint(second, secondOffset)
			}
			later := native(4, model.PlanStep{ID: "later", Title: "Later native plan", Status: "in_progress"})
			checkpoint(later, encode(later))
			thread, err = o.store.GetThread(testWorker)
			want := []model.PlanStep{
				{ID: "read", Title: "Read", Status: "done"},
				{ID: "write", Title: "Write", Status: "in_progress", Note: "Explicit"},
			}
			if err != nil || thread.Plan == nil || !slices.Equal(thread.Plan.Steps, want) {
				t.Fatalf("final plan = %+v, want %+v (%v)", thread.Plan, want, err)
			}
			o.stateLocked(testWorker).active = nil
		})
	}
}
