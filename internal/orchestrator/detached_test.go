package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func TestWorkerMessageModesOnDetachedTurn(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	_, id, files := detachedFixtureFiles(t)
	// Stand in for a running supervisor. Dispatch uses the real control
	// directory and database, and its acknowledgement is checkpointed below.
	userSend(t, o, coord.ID, "Dispatch work", "auto", "started")
	parent := receive(t, driver.runs)
	o.mu.Lock()
	cause := o.activeCauseLocked(coord.ID)
	o.mu.Unlock()
	record := model.DetachedTurn{MessageID: id, ThreadID: thread.ID, NativeSteer: true,
		ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: "{}"}
	live, _, err := store.CreateDetachedMessage(model.Message{
		ID: id, ThreadID: thread.ID, Role: "assistant", Status: "streaming",
	}, record, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	detached := &detachedTurn{started: true, record: record, files: files,
		snapshot: detachedState{Driver: thread.Driver, Model: thread.Model}}
	turn := &activeTurn{input: turnInput{cause: cause}, live: live, recorded: true, detached: detached}
	o.mu.Lock()
	o.stateLocked(thread.ID).active = turn
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.threads, thread.ID)
		o.mu.Unlock()
	}()

	queued := forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": thread.ID, "mode": "queue", "message": "Verify later", "context": "Check the release notes.",
	})
	if queued["mode"] != "queue" || queued["action"] != "queued" || queued["status"] != "queued" || detached.snapshot.NativeID != "" {
		t.Fatalf("queue interrupted the detached turn: %+v", queued)
	}
	steered := forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{
		"thread_id": thread.ID, "user_message": "Review the draft", "context": "Only review section four.",
	})
	steerID := detached.snapshot.NativeID
	if steered["mode"] != "steer" || steered["action"] != "steered" || steered["status"] != "steered" || steerID == "" {
		t.Fatalf("default detached steer returned %+v", steered)
	}
	prompt, err := os.ReadFile(filepath.Join(files.ControlPath(), "steer-"+steerID))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(prompt), "[New instruction from the Coordinator]\n") ||
		!strings.Contains(string(prompt), "[Visible message forwarded by the Coordinator]\nReview the draft") ||
		!strings.Contains(string(prompt), "[Coordinator-authored context]\nOnly review section four.") {
		t.Fatalf("detached steer lost provenance or context: %q", prompt)
	}
	o.mu.Lock()
	err = o.checkpointDetachedLocked(*thread, turn, runner.Record{
		Seq: 1, Steer: &runner.SteerResult{ID: steerID, Delivered: true},
	}, 1)
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	messages, err := store.ListMessages(thread.ID, 20)
	// The empty live row moves after the accepted input.
	if err != nil || len(messages) != 2 || messages[0].Role != "coordinator" || messages[0].Content != "Review the draft" ||
		messages[0].HiddenContext != "Only review section four." ||
		messages[0].ForwardedUserIntent == nil || !*messages[0].ForwardedUserIntent || messages[1].ID != id {
		t.Fatalf("detached steer transcript mismatch: %+v, %v", messages, err)
	}
	queue, err := store.ListQueuedTurns(thread.ID)
	if err != nil || len(queue) != 1 || queue[0].SenderRole != "coordinator" || queue[0].Mode != "queue" ||
		queue[0].Content != "Verify later" || queue[0].HiddenContext != "Check the release notes." {
		t.Fatalf("detached queue lost the pending follow-up: %+v, %v", queue, err)
	}
	assertNoRun(t, driver)
	parent.finish <- "Done"
}

func TestReattachedDetachedTurnPreservesCoordinatorOrigin(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	manager, id, files := detachedFixtureFiles(t)
	if err := os.WriteFile(files.SpoolPath(), []byte("{\"seq\":1,\"exit\":{}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	record := model.DetachedTurn{
		MessageID: id, ThreadID: testWorker, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(),
		State: `{"Prompt":"Review the draft","SenderRole":"coordinator","HiddenContext":"Check section four.","ForwardedUserIntent":false,"Cause":{"root_cause_id":"reattached-root","ancestry":["first","second"],"depth":1}}`,
	}
	if _, _, err := store.CreateDetachedMessage(model.Message{
		ID: id, ThreadID: testWorker, Role: "assistant", Status: "streaming",
	}, record, nil, nil); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.runner = manager
	err := o.reattachTurnLocked(record)
	var original string
	if err == nil {
		turn := o.threads[testWorker].active
		original = interruptedContext(turn.input, turn.live)
		if !turn.input.cause.SameCause(&model.RoutingCause{RootID: "reattached-root", Ancestry: []string{"first", "second"}, Depth: 1}) {
			t.Errorf("reattached cause: %+v", turn.input.cause)
		}
	}
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, testWorker)
	if !strings.Contains(original, "Original sender: Coordinator assignment") ||
		!strings.Contains(original, "[Coordinator-authored context]") ||
		strings.Contains(original, "[Visible message forwarded by the Coordinator]") {
		t.Fatalf("reattached interruption changed the original provenance: %q", original)
	}
}

func detachedFixtureFiles(t *testing.T) (*runner.Manager, string, runner.Turn) {
	t.Helper()
	manager, err := runner.New(t.TempDir(), "", "fixture", time.Minute)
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
	return manager, id, files
}

func TestDetachedCheckpointSeparatesBillingFromContextTokens(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	drv, mdl := "agy", "gemini-2.5-pro-high"
	thread, err := store.UpdateThread(testWorker, model.ThreadPatch{Driver: &drv, Model: &mdl})
	if err != nil {
		t.Fatal(err)
	}
	_, id, files := detachedFixtureFiles(t)
	record := model.DetachedTurn{
		MessageID: id, ThreadID: thread.ID,
		ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: "{}",
	}
	live, _, err := store.CreateDetachedMessage(model.Message{
		ID: id, ThreadID: thread.ID, Role: "assistant", Status: "streaming",
	}, record, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	detached := &detachedTurn{
		started: true, record: record, files: files,
		snapshot: detachedState{Driver: thread.Driver, Model: thread.Model},
	}
	turn := &activeTurn{live: live, recorded: true, detached: detached}
	o.mu.Lock()
	o.stateLocked(thread.ID).active = turn
	err = o.checkpointDetachedLocked(*thread, turn, runner.Record{
		Seq: 1,
		Event: &model.DriverEvent{
			Type: "usage",
			Data: map[string]any{
				"input_tokens":      65620987,
				"cache_read_tokens": 137737454,
				"output_tokens":     900594,
				"context_tokens":    180000,
			},
		},
	}, 100)
	if err == nil {
		err = o.checkpointDetachedLocked(*thread, turn, runner.Record{
			Seq: 2,
			Event: &model.DriverEvent{
				Type: "usage",
				Data: map[string]any{
					"input_tokens":      203400000,
					"cache_read_tokens": 139000000,
					"output_tokens":     1000,
				},
			},
		}, 200)
	}
	delete(o.threads, thread.ID)
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.GetThread(thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalInputTokens != 65620987+203400000 || got.TotalOutputTokens != 901594 {
		t.Fatalf("detached billing totals = (%d, %d)", got.TotalInputTokens, got.TotalOutputTokens)
	}
	if got.ContextTokens != 180000 || got.ContextWindow != 1_000_000 {
		t.Fatalf("detached context usage = (%d / %d), want (180000 / 1000000)", got.ContextTokens, got.ContextWindow)
	}
}

func TestDetachedTurnReplyToStartSteerAndReattach(t *testing.T) {
	t.Run("detached start injects reply_to into run-turn launch request and preserves clean Message.Content", func(t *testing.T) {
		o, store, _, _ := handoffFixture(t)
		capturePath := filepath.Join(t.TempDir(), "launch.json")
		scriptPath := filepath.Join(t.TempDir(), "fake-terrace.sh")
		script := "#!/bin/sh\nset -e\ncat > " + capturePath + "\n" +
			"printf '{\"seq\":1,\"start\":{\"pid\":%d,\"version\":\"fixture\"}}\\n' \"$$\" > \"$2/events.ndjson\"\n" +
			"printf '{\"seq\":2,\"event\":{\"type\":\"done\",\"data\":{\"response\":\"Detached reply\"}}}\\n' >> \"$2/events.ndjson\"\n" +
			"printf '{\"seq\":3,\"exit\":{}}\\n' >> \"$2/events.ndjson\"\n"
		if err := os.WriteFile(scriptPath, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		manager, err := runner.New(t.TempDir(), scriptPath, "fixture", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		o.mu.Lock()
		o.runner = manager
		o.launchDetached = true
		o.mu.Unlock()

		events, unsubscribe := o.bus.Subscribe()
		defer unsubscribe()

		idx := 1
		ref := &model.ReplyRef{
			MessageID:   "msg_detached_src",
			BlockIndex:  &idx,
			Excerpt:     "Keep migration idempotent",
			AuthorLabel: "Assistant",
		}
		res, err := o.SubmitUserMessageWithOptions(context.Background(), testWorker, UserMessageOptions{
			Prompt:  "同意",
			Mode:    "auto",
			ReplyTo: ref,
		})
		if err != nil || res["action"] != "started" {
			t.Fatalf("detached submit = %v, %v", res, err)
		}
		userMsg, ok := res["user_message"].(model.Message)
		if !ok || userMsg.ID == "" || userMsg.ID != res["user_message_id"] || userMsg.Content != "同意" || !reflect.DeepEqual(userMsg.ReplyTo, ref) {
			t.Fatalf("detached started response missing authoritative user_message: %+v", res)
		}
		asstMsg, ok := res["assistant_message"].(model.Message)
		if !ok || asstMsg.ID == "" || asstMsg.Role != "assistant" || asstMsg.Status != "streaming" {
			t.Fatalf("detached started response missing streaming assistant_message: %+v", res)
		}
		waitIdle(t, o, testWorker)

		rawLaunch, err := os.ReadFile(capturePath)
		if err != nil {
			t.Fatalf("read run-turn launch payload: %v", err)
		}
		var launched struct {
			Driver  string            `json:"Driver"`
			Request model.TurnRequest `json:"Request"`
		}
		if err := json.Unmarshal(rawLaunch, &launched); err != nil {
			t.Fatalf("decode launch payload: %v", err)
		}
		wantPrompt := "[Replying to a user-quoted excerpt from Assistant (message msg_detached_src):\n> Keep migration idempotent\n]\n\n同意"
		if launched.Request.Prompt != wantPrompt {
			t.Fatalf("detached run-turn prompt = %q, want %q", launched.Request.Prompt, wantPrompt)
		}

		// Verify user message persisted cleanly with reply_to and pure content.
		messages, err := store.ListMessagesSummary(testWorker, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) < 2 || messages[0].Role != "user" || messages[0].Content != "同意" || !reflect.DeepEqual(messages[0].ReplyTo, ref) {
			t.Fatalf("detached transcript mismatch: %+v", messages)
		}

		// Confirm message.created broadcast included reply_to.
		var sawCreated bool
		for !sawCreated {
			ev := receive(t, events)
			if ev.Type == "message.created" {
				if msg, ok := ev.Data["message"].(*model.Message); ok && msg.Role == "user" && msg.Content == "同意" && reflect.DeepEqual(msg.ReplyTo, ref) {
					sawCreated = true
				}
			}
		}
	})

	t.Run("detached native steer writes injected prompt and checkpoints reply_to onto user message", func(t *testing.T) {
		o, store, driver, _ := handoffFixture(t)
		thread, err := store.GetThread(testWorker)
		if err != nil {
			t.Fatal(err)
		}
		_, id, files := detachedFixtureFiles(t)
		record := model.DetachedTurn{
			MessageID: id, ThreadID: thread.ID, NativeSteer: true,
			ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: "{}",
		}
		live, _, err := store.CreateDetachedMessage(model.Message{
			ID: id, ThreadID: thread.ID, Role: "assistant", Status: "streaming",
		}, record, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		detached := &detachedTurn{
			started: true, record: record, files: files,
			snapshot: detachedState{Driver: thread.Driver, Model: thread.Model},
		}
		turn := &activeTurn{input: turnInput{cause: model.NewRoutingCause()}, live: live, recorded: true, detached: detached}
		o.mu.Lock()
		o.stateLocked(thread.ID).active = turn
		o.mu.Unlock()
		defer func() {
			o.mu.Lock()
			delete(o.threads, thread.ID)
			o.mu.Unlock()
		}()

		events, unsubscribe := o.bus.Subscribe()
		defer unsubscribe()

		idx := 0
		ref := &model.ReplyRef{
			MessageID:   live.ID,
			BlockIndex:  &idx,
			Excerpt:     "Draft step 1",
			AuthorLabel: "Assistant",
		}
		steered, err := o.SubmitUserMessageWithOptions(context.Background(), thread.ID, UserMessageOptions{
			Prompt:  "这里改成同步写",
			Mode:    "steer",
			ReplyTo: ref,
		})
		if err != nil || steered["action"] != "steered" {
			t.Fatalf("detached steer = %v, %v", steered, err)
		}
		steerID := detached.snapshot.NativeID
		if steerID == "" {
			t.Fatal("expected detached NativeID to be populated")
		}
		steerItem, ok := steered["steer_item"].(model.PublicQueuedTurn)
		if !ok || steerItem.ID != steerID || steerItem.Content != "这里改成同步写" || !reflect.DeepEqual(steerItem.ReplyTo, ref) {
			t.Fatalf("detached steer response missing steer_item: %+v", steered)
		}
		promptBytes, err := os.ReadFile(filepath.Join(files.ControlPath(), "steer-"+steerID))
		if err != nil {
			t.Fatal(err)
		}
		wantSteer := "[New instruction from the user]\n" +
			"[Replying to a user-quoted excerpt from Assistant (message " + live.ID + "):\n" +
			"> Draft step 1\n]\n\n这里改成同步写"
		if string(promptBytes) != wantSteer {
			t.Fatalf("detached steer file = %q, want %q", string(promptBytes), wantSteer)
		}

		o.mu.Lock()
		err = o.checkpointDetachedLocked(*thread, turn, runner.Record{
			Seq: 1, Steer: &runner.SteerResult{ID: steerID, Delivered: true},
		}, 1)
		o.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		messages, err := store.ListMessages(thread.ID, 20)
		// The empty live row moves after the accepted input.
		if err != nil || len(messages) != 2 || messages[0].Role != "user" || messages[1].ID != id ||
			messages[0].Content != "这里改成同步写" || !reflect.DeepEqual(messages[0].ReplyTo, ref) {
			t.Fatalf("detached checkpoint user message mismatch: %+v, %v", messages, err)
		}

		var sawSteerCreated bool
		for !sawSteerCreated {
			ev := receive(t, events)
			if ev.Type == "message.created" {
				if msg, ok := ev.Data["message"].(*model.Message); ok && msg.ID == messages[0].ID && reflect.DeepEqual(msg.ReplyTo, ref) {
					qids, _ := ev.Data["queue_ids"].([]string)
					if len(qids) != 1 || qids[0] != steerID {
						t.Fatalf("detached native steer message.created queue_ids = %+v, want [%s]", ev.Data["queue_ids"], steerID)
					}
					sawSteerCreated = true
				}
			}
		}
		assertNoRun(t, driver)
	})

	t.Run("reattached detached turn preserves reply_to in interruptedContext", func(t *testing.T) {
		o, store, _, _ := handoffFixture(t)
		manager, id, files := detachedFixtureFiles(t)
		if err := os.WriteFile(files.SpoolPath(), []byte("{\"seq\":1,\"exit\":{}}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		record := model.DetachedTurn{
			MessageID: id, ThreadID: testWorker, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(),
			State: `{"Prompt":"确认","SenderRole":"user","ReplyTo":{"message_id":"msg_reattach","block_index":2,"excerpt":"Stage C","author_label":"Worker"}}`,
		}
		if _, _, err := store.CreateDetachedMessage(model.Message{
			ID: id, ThreadID: testWorker, Role: "assistant", Status: "streaming",
		}, record, nil, nil); err != nil {
			t.Fatal(err)
		}
		o.mu.Lock()
		o.runner = manager
		err := o.reattachTurnLocked(record)
		var original string
		if err == nil {
			turn := o.threads[testWorker].active
			original = interruptedContext(turn.input, turn.live)
		}
		o.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		waitIdle(t, o, testWorker)
		if !strings.Contains(original, "[Replying to a user-quoted excerpt from Worker (message msg_reattach):") ||
			!strings.Contains(original, "> Stage C") {
			t.Fatalf("reattached detached turn lost reply_to context: %q", original)
		}
	})
}

func TestDetachedWorkTraceAndDurationReplay(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	manager, id, files := detachedFixtureFiles(t)
	spool := strings.Join([]string{
		`{"seq":1,"start":{"pid":99999,"version":"fixture"}}`,
		`{"seq":2,"event":{"type":"work_trace","data":{"id":"r1","kind":"thinking","text":"Inspecting node status."}}}`,
		`{"seq":3,"event":{"type":"work_trace","data":{"id":"c1","kind":"commentary","text":"Checking port 443 now."}}}`,
		`{"seq":4,"event":{"type":"tool_start","data":{"id":"t1","name":"run_command","parameters":{"command":"nc -zv host 443"}}}}`,
		`{"seq":5,"event":{"type":"tool_done","data":{"id":"t1","name":"run_command","output":"succeeded"}}}`,
		`{"seq":6,"event":{"type":"work_trace","data":{"id":"c2","kind":"commentary","text":"Port recovered; verifying."}}}`,
		`{"seq":7,"event":{"type":"text_replace","data":{"text":"Node is back online."}}}`,
		`{"seq":8,"event":{"type":"done","data":{"response":"Node is back online."}}}`,
		`{"seq":9,"exit":{}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
		t.Fatal(err)
	}
	record := model.DetachedTurn{
		MessageID: id, ThreadID: testWorker, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(),
		State: `{"Prompt":"Check node","SenderRole":"user","Driver":"codex","Model":"gpt-5.4"}`,
	}
	if _, _, err := store.CreateDetachedMessage(model.Message{
		ID: id, ThreadID: testWorker, Role: "assistant", Status: "streaming",
	}, record, nil, nil); err != nil {
		t.Fatal(err)
	}
	events, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()

	o.mu.Lock()
	o.runner = manager
	err := o.reattachTurnLocked(record)
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, testWorker)

	var sawTraceEvent bool
	for done := false; !done; {
		ev := receive(t, events)
		if ev.Type == "message.trace" {
			sawTraceEvent = true
		}
		if ev.Type == "message.done" {
			done = true
		}
	}
	if !sawTraceEvent {
		t.Fatal("expected message.trace event during detached replay")
	}

	msg, err := store.GetThreadMessage(testWorker, id)
	if err != nil || msg == nil {
		t.Fatalf("load finalized message: %+v, %v", msg, err)
	}
	if msg.Content != "Node is back online." {
		t.Fatalf("final content = %q, want clean final answer", msg.Content)
	}
	wantTrace := []model.WorkTraceItem{
		{ID: "r1", Kind: "thinking", Text: "Inspecting node status."},
		{ID: "c1", Kind: "commentary", Text: "Checking port 443 now."},
		{Kind: "tool", ToolID: "t1", ToolName: "run_command"},
		{ID: "c2", Kind: "commentary", Text: "Port recovered; verifying."},
	}
	if !reflect.DeepEqual(msg.WorkTrace, wantTrace) {
		t.Fatalf("final work_trace = %+v, want %+v", msg.WorkTrace, wantTrace)
	}
}

func exitingSupervisor(t *testing.T) *runner.Manager {
	t.Helper()
	script := filepath.Join(t.TempDir(), "supervisor.sh")
	const body = `#!/bin/sh
set -e
cat >/dev/null
printf '{"seq":1,"start":{"pid":%d,"version":"test"}}\n' "$$" > "$2/events.ndjson"
printf '{"seq":2,"exit":{}}\n' >> "$2/events.ndjson"
`
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	manager, err := runner.New(t.TempDir(), script, "test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestDetachedSplitSteerSnapshotKeepsTailAndCause(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	thread, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	manager := exitingSupervisor(t)
	root := &model.RoutingCause{RootID: "persisted", Ancestry: []string{"A", "B"}, Depth: 1}
	add := func(mode string, cause *model.RoutingCause) string {
		t.Helper()
		q, err := store.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: thread.ProjectID, ThreadID: thread.ID, SenderRole: "coordinator", Mode: mode, Content: "task", Cause: cause})
		if err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	add("queue", model.NewRoutingCause())
	first, tail := add("steer", root), add("steer", model.NewRoutingCause())
	o.mu.Lock()
	o.runner, o.launchDetached = manager, true
	state := o.stateLocked(thread.ID)
	state.steers = []string{first, tail}
	started, err := o.startNextLocked(thread, state, nil)
	var snapshot detachedState
	if started && err == nil {
		rows, readErr := store.ListDetachedTurns()
		if readErr != nil {
			err = readErr
		} else if len(rows) == 1 {
			err = json.Unmarshal([]byte(rows[0].State), &snapshot)
		}
	}
	o.mu.Unlock()
	if err != nil || !started || !root.SameCause(snapshot.Cause) || !reflect.DeepEqual(snapshot.Steers, []string{tail}) {
		t.Fatalf("snapshot before reattachment: %+v %v", snapshot, err)
	}
	waitIdle(t, o, testWorker)
}

func TestWaitClockSplitAndStop(t *testing.T) {
	start := time.UnixMilli(1000000)
	live := model.Message{CreatedAt: start.UTC().Format(time.RFC3339Nano), Content: "Choose a color.", Status: "streaming"}
	change := func(waiting bool, seconds int64) {
		event := model.DriverEvent{Type: "work_wait", Data: map[string]any{"waiting": waiting, "at_ms": float64(start.UnixMilli() + seconds*1000)}}
		name, data := applyDriverEvent(model.Thread{}, &live, &turnStream{}, "", event)
		if name != "message.wait" || data["wait_started_ms"] != live.WaitStartedMS {
			t.Fatalf("clock event %v: %v", name, data)
		}
	}
	change(true, 3)
	change(false, 303)
	change(true, 310)
	if got := activeWorkMS(start, start.Add(12*time.Minute), live.WorkClock); got != 10000 {
		t.Fatalf("stopped during sleep: %d", got)
	}
	mark := markLive(&live, start.Add(510*time.Second))
	change(false, 510)
	change(true, 513)
	split, _ := steerSplit(&live, mark, false)
	if split.Before.WorkedMS != 10000 || split.Live.WaitedMS != 0 || split.Live.WaitStartedMS != live.WaitStartedMS {
		t.Fatalf("split: %+v", split)
	}
	if got := activeWorkMS(mark.At, start.Add(12*time.Minute), split.Live.WorkClock); got != 3000 {
		t.Fatalf("post-steer: %d", got)
	}
}

func TestDetachedWaitClockReattach(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	thread, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	manager, id, files := detachedFixtureFiles(t)
	record := model.DetachedTurn{MessageID: id, ThreadID: testWorker, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: "{}"}
	live, _, err := store.CreateDetachedMessage(model.Message{ID: id, ThreadID: testWorker, Role: "assistant", Status: "streaming"}, record, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	start, err := parseMessageTime(live.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	turn := &activeTurn{live: live, recorded: true, detached: &detachedTurn{record: record, files: files, started: true}}
	event := model.DriverEvent{Type: "work_wait", Data: map[string]any{"waiting": true, "at_ms": start.UnixMilli() + 5000}}
	o.mu.Lock()
	o.runner = manager
	err = o.checkpointDetachedLocked(*thread, turn, runner.Record{Seq: 1, Event: &event}, 0)
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListDetachedTurns()
	if err != nil || len(rows) != 1 {
		t.Fatalf("checkpoint: %v %v", rows, err)
	}
	spool := `{"seq":2,"event":{"type":"done","data":{"response":"Choose a color."}}}
{"seq":3,"exit":{}}
`
	if err := os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
		t.Fatal(err)
	}
	finish := start.Add(10 * time.Minute)
	if err := os.Chtimes(files.SpoolPath(), finish, finish); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	err = o.reattachTurnLocked(rows[0])
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, testWorker)
	msg, err := store.GetThreadMessage(testWorker, id)
	if err != nil || msg == nil || msg.WorkedMS < 4999 || msg.WorkedMS > 5000 || msg.WaitStartedMS != 0 {
		t.Fatalf("settled: %+v %v", msg, err)
	}
}

func TestUsageAgyDirectAndDetached(t *testing.T) {
	for _, mode := range []string{"direct", "detached"} {
		t.Run(mode, func(t *testing.T) {
			o, store, _, _ := handoffFixture(t)
			driver := "agy"
			thread, err := store.UpdateThread(testWorker, model.ThreadPatch{Driver: &driver})
			if err != nil {
				t.Fatal(err)
			}
			for i, step := range []struct {
				session                        string
				input, output, wantIn, wantOut int
			}{
				{"a", 100, 10, 100, 10}, {"a", 125, 13, 25, 3}, {"b", 200, 30, 200, 30}, {"b", 15, 4, 15, 4},
			} {
				_, id, files := detachedFixtureFiles(t)
				m := model.Message{ID: id, ThreadID: thread.ID, Role: "assistant", AuthorLabel: "agy:model", Status: "streaming"}
				turn := &activeTurn{recorded: true}
				if mode == "detached" {
					record := model.DetachedTurn{MessageID: id, ThreadID: thread.ID, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: "{}"}
					turn.live, _, err = store.CreateDetachedMessage(m, record, nil, nil)
					turn.detached = &detachedTurn{started: true, record: record, files: files, snapshot: detachedState{Driver: driver}}
				} else {
					turn.live, err = store.CreateMessage(m, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				event := model.DriverEvent{Type: "usage", Data: map[string]any{"input_tokens": step.input, "output_tokens": step.output, "cache_read_tokens": step.input * 4, "thinking_tokens": step.output, "session_id": step.session, "usage_scope": "session", "session_resumed": i%2 == 1, "context_tokens": 42}}
				o.mu.Lock()
				o.stateLocked(thread.ID).active = turn
				if mode == "detached" {
					r := runner.Record{Seq: 1, Event: &event}
					err = o.checkpointDetachedLocked(*thread, turn, r, 100)
					if err == nil {
						err = o.checkpointDetachedLocked(*thread, turn, r, 100)
					}
				} else {
					o.driverEventLocked(*thread, turn, &turnStream{}, event)
				}
				delete(o.threads, thread.ID)
				o.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				patch := messagePatch(turn.live)
				if mode == "detached" {
					patch.DetachedFinish = &model.DetachedFinish{ThreadID: thread.ID, Status: "idle"}
				}
				if err := store.UpdateMessage(id, patch); err != nil {
					t.Fatal(err)
				}
				got, err := store.GetThreadMessage(thread.ID, id)
				if err != nil {
					t.Fatal(err)
				}
				u := got.Usage
				if u["accounting"] != "delta" || eventCount(u["input_tokens"]) != step.wantIn || eventCount(u["output_tokens"]) != step.wantOut || eventCount(u["cache_read_tokens"]) != 4*step.wantIn || eventCount(u["thinking_tokens"]) != step.wantOut {
					t.Fatalf("turn %d: %+v", i, u)
				}
			}
			got, err := store.GetThread(thread.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.TotalInputTokens != 340 || got.TotalOutputTokens != 47 || got.ContextTokens != 42 {
				t.Fatalf("totals %d/%d, context %d", got.TotalInputTokens, got.TotalOutputTokens, got.ContextTokens)
			}
		})
	}
}

func detachedChoiceFixture(t *testing.T, o *Orchestrator, c *model.Thread) (*runner.Manager, *threadState) {
	t.Helper()
	manager, id, files := detachedFixtureFiles(t)
	record := model.DetachedTurn{MessageID: id, ThreadID: c.ID, NativeSteer: true,
		ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: "{}"}
	cause := model.NewRoutingCause()
	live, _, err := o.detachedStore.CreateDetachedMessage(model.Message{
		ID: id, ThreadID: c.ID, Role: "assistant", Status: "streaming", Cause: cause,
	}, record, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := &detachedTurn{started: true, record: record, files: files,
		snapshot: detachedState{Driver: c.Driver, Model: c.Model, Effort: c.Effort, Cause: cause, SenderRole: "user"}}
	ctx, cancel := context.WithCancel(t.Context())
	turn := &activeTurn{ctx: ctx, cancel: cancel, input: turnInput{cause: cause, senderRole: "user"}, live: live, recorded: true, detached: d}
	o.mu.Lock()
	state := o.stateLocked(c.ID)
	state.active = turn
	o.mu.Unlock()
	t.Cleanup(func() {
		cancel()
		o.mu.Lock()
		delete(o.threads, c.ID)
		o.mu.Unlock()
	})
	return manager, state
}

func TestDetachedChoiceRestartAfterNativeSteer(t *testing.T) {
	for _, scenario := range []string{"pending", "answered"} {
		t.Run(scenario, func(t *testing.T) {
			o, store, _, c, _, _ := peerFixture(t)
			manager, state := detachedChoiceFixture(t, o, c)
			turn := state.active
			files := turn.detached.files

			// Ask while delivery is in flight. The saved signal still predates
			// the question, so reattachment must recover it from the pending row.
			userSend(t, o, c.ID, "Keep it brief", "steer", "steered")
			req := toolCall(t, o, c.ID, c.Role, "ask_user", choiceArgs())["request_id"].(string)
			o.mu.Lock()
			err := o.checkpointDetachedLocked(*c, turn, runner.Record{Seq: 1,
				Steer: &runner.SteerResult{ID: turn.detached.snapshot.NativeID, Delivered: true}}, 0)
			delete(o.threads, c.ID)
			o.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			records, err := store.ListDetachedTurns()
			if err != nil || len(records) != 1 {
				t.Fatal(records, err)
			}
			cards, err := store.ListThreadChoices(c.ID)
			if err != nil || len(cards) != 1 || cards[0].SourceMessageID == turn.live.ID || cards[0].SourceMessageID == "" {
				t.Fatal(cards, err)
			}
			var saved detachedState
			if err := json.Unmarshal([]byte(records[0].State), &saved); err != nil ||
				saved.RequestAnchors[req] != cards[0].SourceMessageID || saved.Signal != "" {
				t.Fatalf("split checkpoint = %+v, err = %v", saved, err)
			}

			// Hold the supervisor lease until the answer (if any) is delivered.
			lease, err := os.Create(filepath.Join(files.ControlPath(), "lease"))
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			if err := unix.Flock(int(lease.Fd()), unix.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			spool, err := os.Create(files.SpoolPath())
			if err != nil {
				t.Fatal(err)
			}
			defer spool.Close()
			next, _ := handoffRunner(t, store)
			next.mu.Lock()
			next.runner = manager
			err = next.reattachTurnLocked(records[0])
			restored := next.stateLocked(c.ID).active
			pending := restored != nil && restored.signal == "needs_user"
			next.mu.Unlock()
			if err != nil || !pending {
				t.Fatal("lost needs_user after restart", err)
			}
			seq := records[0].Sequence
			write := func(event runner.Record) {
				t.Helper()
				seq++
				event.Seq = seq
				if err := json.NewEncoder(spool).Encode(event); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "answered" {
				if _, err := next.AnswerChoice(t.Context(), c.ID, req, model.ChoiceAnswer{SelectedIDs: []string{"opt_2"}, AnsweredBy: "User"}); err != nil {
					t.Fatal(err)
				}
				next.mu.Lock()
				signal, steer := restored.signal, restored.detached.snapshot.NativeID
				next.mu.Unlock()
				if signal != "" || steer == "" {
					t.Fatalf("answer left signal %q, steer %q", signal, steer)
				}
				write(runner.Record{Steer: &runner.SteerResult{ID: steer, Delivered: true}})
			}
			write(runner.Record{Event: &model.DriverEvent{Type: "done", Data: map[string]any{"response": "List ready."}}})
			write(runner.Record{Exit: &runner.Exit{}})
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			waitIdle(t, next, c.ID)
			thread, err := store.GetThread(c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "answered" {
				if thread.PendingRequest != nil || thread.LastSummary != "List ready." {
					t.Fatal(thread)
				}
			} else if thread.PendingRequest == nil || thread.PendingRequest.ID != req || thread.Status != "waiting_user" {
				t.Fatal(thread)
			}
		})
	}
}

func TestChoiceDetachedNativeSteer(t *testing.T) {
	for _, outcome := range []string{"delivered", "unknown", "rejected"} {
		t.Run(outcome, func(t *testing.T) {
			o, store, driver, c, _, _ := peerFixture(t)
			_, state := detachedChoiceFixture(t, o, c)
			turn := state.active
			d, ctx, id := turn.detached, turn.ctx, turn.live.ID

			req := toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())["request_id"].(string)
			if _, err := o.AnswerChoice(t.Context(), c.ID, req, model.ChoiceAnswer{SelectedIDs: []string{"opt_2"}, AnsweredBy: "User"}); err != nil {
				t.Fatal(err)
			}
			queueID := d.snapshot.NativeID
			prompt, err := os.ReadFile(filepath.Join(d.files.ControlPath(), "steer-"+queueID))
			if err != nil || d.steerWait == nil || !d.snapshot.SoftOnly || d.snapshot.Signal != "" {
				t.Fatal("missing detached choice steer", queueID, err)
			}
			o.mu.Lock()
			err = o.checkpointDetachedLocked(*c, turn, runner.Record{Seq: 1, Steer: &runner.SteerResult{
				ID: queueID, Delivered: outcome == "delivered", Indeterminate: outcome == "unknown",
			}}, 1)
			o.mu.Unlock()
			if err != nil || d.steerWait != nil || d.snapshot.NativeID != "" || d.snapshot.SoftOnly ||
				turn.signal != "" || turn.reason != "" || ctx.Err() != nil || len(state.steers) != 0 {
				t.Fatal("detached steer did not settle cleanly", err, turn.reason)
			}
			if outcome == "rejected" {
				q, err := o.ListQueuePublic(c.ID)
				if err != nil || len(q) != 1 || !q[0].IsRequestReply || q[0].ChoiceRequestID != req {
					t.Fatal(q, err)
				}
			} else {
				checkChoiceSteer(t, o, c.ID, req, string(prompt))
				o.mu.Lock()
				err = o.checkpointDetachedLocked(*c, turn, runner.Record{Seq: 2, Event: &model.DriverEvent{
					Type: "text_delta", Data: map[string]any{"delta": "List ready."},
				}}, 2)
				o.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				rows, err := store.ListMessages(c.ID, 10)
				if err != nil || len(rows) != 3 || rows[0].Role != "assistant" || rows[0].Status != "done" ||
					rows[0].Content != "" || rows[1].ChoiceRequestID != req || rows[2].ID != id || rows[2].Content != "List ready." {
					t.Fatal(rows, err)
				}
				cards, err := store.ListThreadChoices(c.ID)
				if err != nil || len(cards) != 1 || cards[0].SourceMessageID != rows[0].ID {
					t.Fatal(cards, err)
				}
			}
			assertNoRun(t, driver)
		})
	}
}
