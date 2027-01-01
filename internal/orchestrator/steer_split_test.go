package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

type transcriptRow struct{ role, content, status string }

func transcript(t *testing.T, messages []model.Message) []transcriptRow {
	t.Helper()
	rows := make([]transcriptRow, 0, len(messages))
	for _, m := range messages {
		rows = append(rows, transcriptRow{m.Role, m.Content, m.Status})
	}
	return rows
}

// A native steer used to land after the assistant row created at turn start,
// so the reply to the steer rendered above the question it answers.
func TestNativeSteerKeepsTranscriptChronological(t *testing.T) {
	for _, promoted := range []bool{false, true} {
		name := "steer"
		if promoted {
			name = "promoted_queue"
		}
		t.Run(name, func(t *testing.T) {
			o, store, driver, _ := handoffFixture(t)
			driver.steer = func(context.Context, string, string) (bool, error) { return true, nil }
			events, unsubscribe := o.bus.Subscribe()
			defer unsubscribe()
			inputRole := "user"
			var run driverRun
			if promoted {
				// Coordinator input shares the running turn's cause, so a
				// promoted queue item is delivered natively.
				inputRole = "coordinator"
				coord, err := store.GetCoordinatorThread(testProject)
				if err != nil {
					t.Fatal(err)
				}
				userSend(t, o, coord.ID, "Dispatch work", "auto", "started")
				parent := receive(t, driver.runs)
				defer func() { parent.finish <- "Dispatched" }()
				forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{"thread_id": testWorker, "message": "Opening"})
				run = receive(t, driver.runs)
				forwardHandoff(t, o, coord.ID, "message_worker_thread", map[string]any{"thread_id": testWorker, "mode": "queue", "message": "New input"})
			} else {
				userSend(t, o, testWorker, "Opening", "auto", "started")
				run = receive(t, driver.runs)
			}
			live := o.LiveMessage(testWorker)
			if live == nil {
				t.Fatal("missing live message")
			}
			var userMessageID any
			if promoted {
				queue, _ := store.ListQueuedTurns(testWorker)
				if len(queue) != 1 {
					t.Fatalf("queue = %+v", queue)
				}
				result, err := o.PromoteQueuedItemToSteer(context.Background(), testWorker, queue[0].ID)
				if err != nil || result["action"] != "steered" {
					t.Fatalf("promotion = %v, %v", result, err)
				}
				userMessageID = result["user_message_id"]
			} else {
				userMessageID = userSend(t, o, testWorker, "New input", "steer", "steered")["user_message_id"]
			}
			if queue, _ := store.ListQueuedTurns(testWorker); len(queue) != 0 {
				t.Fatalf("delivered steer stayed queued: %+v", queue)
			}
			// A driver that repeats the earlier output must not duplicate it.
			run.emit(model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": "Preparing results\n\nAnswer to the new input"}})
			run.finish <- "Preparing results\n\nAnswer to the new input"
			waitIdle(t, o, testWorker)

			messages, err := store.ListMessages(testWorker, 50)
			if err != nil {
				t.Fatal(err)
			}
			want := []transcriptRow{
				{inputRole, "Opening", "done"},
				{"assistant", "Preparing results", "done"},
				{inputRole, "New input", "done"},
				{"assistant", "Answer to the new input", "done"},
			}
			if got := transcript(t, messages); !slices.Equal(got, want) {
				t.Fatalf("transcript = %+v, want %+v", got, want)
			}
			before, steer, final := messages[1], messages[2], messages[3]
			if steer.ID != userMessageID {
				t.Fatalf("steer response user_message_id = %v, transcript has %s", userMessageID, steer.ID)
			}
			// The live row keeps its ID, so stop, detached and channel references stay valid.
			if final.ID != live.ID || before.ID == live.ID {
				t.Fatalf("live row moved IDs: live %s, before %s, final %s", live.ID, before.ID, final.ID)
			}
			if !(before.CreatedAt <= steer.CreatedAt && steer.CreatedAt < final.CreatedAt) {
				t.Fatalf("timestamps out of order: %s %s %s", before.CreatedAt, steer.CreatedAt, final.CreatedAt)
			}
			// The tool that was running at the steer finishes with the live row.
			if len(before.ToolCalls) != 0 || len(final.ToolCalls) != 1 || final.ToolCalls[0].Status != "done" {
				t.Fatalf("tool calls split wrong: before %+v, final %+v", before.ToolCalls, final.ToolCalls)
			}
			// Usage stays on one row so the ledger counts the turn once.
			if len(before.Usage) != 0 || len(final.Usage) == 0 {
				t.Fatalf("usage split wrong: before %v, final %v", before.Usage, final.Usage)
			}
			thread, _ := store.GetThread(testWorker)
			if thread.TotalInputTokens != 5 || thread.TotalOutputTokens != 2 {
				t.Fatalf("thread tokens = %d/%d", thread.TotalInputTokens, thread.TotalOutputTokens)
			}

			var split map[string]any
			for split == nil {
				event := receive(t, events)
				if event.Type == "message.split" {
					split = event.Data
				}
			}
			moved := split["message"].(model.Message)
			published := split["before"].(model.Message)
			if moved.ID != live.ID || moved.Content != "" || published.ID != before.ID || split["after_id"] != steer.ID {
				t.Fatalf("message.split payload = %+v", split)
			}
		})
	}
}

func TestNativeSteerDropsEmptyLiveOutput(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	driver.steer = func(context.Context, string, string) (bool, error) { return true, nil }
	userSend(t, o, testWorker, "Opening", "auto", "started")
	run := receive(t, driver.runs)
	run.emit(model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": ""}})
	userSend(t, o, testWorker, "New input", "steer", "steered")
	run.finish <- "Answer"
	waitIdle(t, o, testWorker)
	messages, err := store.ListMessages(testWorker, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []transcriptRow{
		{"user", "Opening", "done"},
		{"user", "New input", "done"},
		{"assistant", "Answer", "done"},
	}
	if got := transcript(t, messages); !slices.Equal(got, want) {
		t.Fatalf("transcript = %+v, want %+v", got, want)
	}
}

func TestDetachedNativeSteerSplitsLiveMessage(t *testing.T) {
	// marked: the supervisor recorded the reply to the steer before its
	// delivery record, and the driver's acceptance mark shows where it began.
	for _, marked := range []bool{false, true} {
		t.Run(map[bool]string{false: "record_first", true: "output_first"}[marked], func(t *testing.T) {
			testDetachedNativeSteerSplit(t, marked)
		})
	}
}

func testDetachedNativeSteerSplit(t *testing.T, marked bool) {
	o, store, driver, _ := handoffFixture(t)
	thread, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user", Content: "Opening"}, nil); err != nil {
		t.Fatal(err)
	}
	_, id, files := detachedFixtureFiles(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	turn := &activeTurn{input: turnInput{cause: model.NewRoutingCause()}, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), live: live, recorded: true, detached: detached}
	o.mu.Lock()
	o.stateLocked(thread.ID).active = turn
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.threads, thread.ID)
		o.mu.Unlock()
	}()
	checkpoint := func(record runner.Record) {
		t.Helper()
		o.mu.Lock()
		defer o.mu.Unlock()
		if err := o.checkpointDetachedLocked(*thread, turn, record, record.Seq); err != nil {
			t.Fatal(err)
		}
	}
	checkpoint(runner.Record{Seq: 1, Event: &model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "Looking"}}})
	userSend(t, o, testWorker, "New input", "steer", "steered")
	steerID := detached.snapshot.NativeID
	if steerID == "" {
		t.Fatal("steer was not sent to the supervisor")
	}
	if marked {
		checkpoint(runner.Record{Seq: 2, Event: &model.DriverEvent{Type: model.SteerAcceptedEvent, Data: map[string]any{}}})
		checkpoint(runner.Record{Seq: 3, Event: &model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "\n\nAnswer"}}})
		if detached.snapshot.SteerMark == nil {
			t.Fatal("acceptance mark was not persisted")
		}
		checkpoint(runner.Record{Seq: 4, Steer: &runner.SteerResult{ID: steerID, Delivered: true}})
	} else {
		checkpoint(runner.Record{Seq: 2, Steer: &runner.SteerResult{ID: steerID, Delivered: true}})
		checkpoint(runner.Record{Seq: 3, Event: &model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": "Looking\n\nAnswer"}}})
	}
	if detached.snapshot.SteerMark != nil {
		t.Fatal("acceptance mark outlived the delivery record")
	}

	messages, err := store.ListMessages(thread.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []transcriptRow{
		{"user", "Opening", "done"},
		{"assistant", "Looking", "done"},
		{"user", "New input", "done"},
		{"assistant", "Answer", "streaming"},
	}
	if got := transcript(t, messages); !slices.Equal(got, want) {
		t.Fatalf("transcript = %+v, want %+v", got, want)
	}
	if messages[3].ID != id || turn.live.ID != id || turn.live.CreatedAt != messages[3].CreatedAt {
		t.Fatalf("detached live row lost its identity: %+v, %+v", messages[3], turn.live)
	}
	records, err := store.ListDetachedTurns()
	if err != nil || len(records) != 1 || records[0].MessageID != id {
		t.Fatalf("detached record = %+v, %v", records, err)
	}
	if !slices.Equal(detached.snapshot.TranscriptPrefix, []string{"Looking"}) {
		t.Fatalf("snapshot prefix = %q", detached.snapshot.TranscriptPrefix)
	}
	assertNoRun(t, driver)
}

// A queue item with its own cause interrupts the turn and starts a new one;
// the transcript must stay chronological on that path too.
func TestPromotedUserQueueItemRestartsInOrder(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	driver.steer = func(context.Context, string, string) (bool, error) { return true, nil }
	userSend(t, o, testWorker, "Opening", "auto", "started")
	receive(t, driver.runs)
	item := userSend(t, o, testWorker, "New input", "queue", "queued")["queued_item"].(model.PublicQueuedTurn)
	if result, err := o.PromoteQueuedItemToSteer(context.Background(), testWorker, item.ID); err != nil || result["action"] != "steered" {
		t.Fatalf("promotion = %v, %v", result, err)
	}
	next := receive(t, driver.runs)
	next.finish <- "Answer"
	waitIdle(t, o, testWorker)
	messages, err := store.ListMessages(testWorker, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []transcriptRow{
		{"user", "Opening", "done"},
		{"assistant", "Preparing results", "interrupted"},
		{"user", "New input", "done"},
		{"assistant", "Preparing results\n\nAnswer", "done"}, // the test driver streams this prefix every turn
	}
	if got := transcript(t, messages); !slices.Equal(got, want) {
		t.Fatalf("transcript = %+v, want %+v", got, want)
	}
}

// The driver can stream the reply to a steer before SteerActiveTurn returns.
// Its acceptance mark keeps that reply below the steer.
func TestNativeSteerSplitsAtDriverAcceptanceMark(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	runs := make(chan driverRun, 1)
	driver.steer = func(context.Context, string, string) (bool, error) {
		run := <-runs
		run.emit(model.DriverEvent{Type: model.SteerAcceptedEvent, Data: map[string]any{}})
		run.emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "\n\nAnswer to the new input"}})
		return true, nil
	}
	userSend(t, o, testWorker, "Opening", "auto", "started")
	run := receive(t, driver.runs)
	runs <- run
	userSend(t, o, testWorker, "New input", "steer", "steered")
	run.finish <- "Preparing results\n\nAnswer to the new input"
	waitIdle(t, o, testWorker)
	messages, err := store.ListMessages(testWorker, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []transcriptRow{
		{"user", "Opening", "done"},
		{"assistant", "Preparing results", "done"},
		{"user", "New input", "done"},
		{"assistant", "Answer to the new input", "done"},
	}
	if got := transcript(t, messages); !slices.Equal(got, want) {
		t.Fatalf("transcript = %+v, want %+v", got, want)
	}
}

// Two quick steers in one turn. Pi repeats all earlier text, joined by blank
// lines, in its replacements; only the reply to the last steer may remain.
func TestTwoNativeSteersKeepEachReplyBelowItsSteer(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	runs := make(chan driverRun, 1)
	answers := []string{"Answer one", "Answer two"}
	steers := 0
	driver.steer = func(context.Context, string, string) (bool, error) {
		run := <-runs
		run.emit(model.DriverEvent{Type: model.SteerAcceptedEvent, Data: map[string]any{}})
		run.emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "\n\n" + answers[steers]}})
		steers++
		runs <- run
		return true, nil
	}
	userSend(t, o, testWorker, "Opening", "auto", "started")
	run := receive(t, driver.runs)
	runs <- run
	userSend(t, o, testWorker, "Steer one", "steer", "steered")
	userSend(t, o, testWorker, "Steer two", "steer", "steered")
	joined := "Preparing results\n\nAnswer one\n\nAnswer two"
	run.emit(model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": joined}})
	run.finish <- joined
	waitIdle(t, o, testWorker)
	messages, err := store.ListMessages(testWorker, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []transcriptRow{
		{"user", "Opening", "done"},
		{"assistant", "Preparing results", "done"},
		{"user", "Steer one", "done"},
		{"assistant", "Answer one", "done"},
		{"user", "Steer two", "done"},
		{"assistant", "Answer two", "done"},
	}
	if got := transcript(t, messages); !slices.Equal(got, want) {
		t.Fatalf("transcript = %+v, want %+v", got, want)
	}
}

func TestDetachedTwoNativeSteersKeepEachReplyBelowItsSteer(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	thread, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	_, id, files := detachedFixtureFiles(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	turn := &activeTurn{input: turnInput{cause: model.NewRoutingCause()}, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), live: live, recorded: true, detached: detached}
	o.mu.Lock()
	o.stateLocked(thread.ID).active = turn
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.threads, thread.ID)
		o.mu.Unlock()
	}()
	seq := int64(0)
	checkpoint := func(record runner.Record) {
		t.Helper()
		seq++
		record.Seq = seq
		o.mu.Lock()
		defer o.mu.Unlock()
		if err := o.checkpointDetachedLocked(*thread, turn, record, seq); err != nil {
			t.Fatal(err)
		}
	}
	delta := func(text string) runner.Record {
		return runner.Record{Event: &model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": text}}}
	}
	checkpoint(delta("Looking"))
	for _, step := range []struct{ steer, answer string }{{"Steer one", "Answer one"}, {"Steer two", "Answer two"}} {
		userSend(t, o, testWorker, step.steer, "steer", "steered")
		steerID := detached.snapshot.NativeID
		checkpoint(runner.Record{Event: &model.DriverEvent{Type: model.SteerAcceptedEvent, Data: map[string]any{}}})
		checkpoint(delta("\n\n" + step.answer))
		checkpoint(runner.Record{Steer: &runner.SteerResult{ID: steerID, Delivered: true}})
	}
	checkpoint(runner.Record{Event: &model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": "Looking\n\nAnswer one\n\nAnswer two"}}})
	messages, err := store.ListMessages(thread.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []transcriptRow{
		{"assistant", "Looking", "done"},
		{"user", "Steer one", "done"},
		{"assistant", "Answer one", "done"},
		{"user", "Steer two", "done"},
		{"assistant", "Answer two", "streaming"},
	}
	if got := transcript(t, messages); !slices.Equal(got, want) {
		t.Fatalf("transcript = %+v, want %+v", got, want)
	}
	if !slices.Equal(detached.snapshot.TranscriptPrefix, []string{"Looking", "Answer one"}) {
		t.Fatalf("snapshot prefix = %q", detached.snapshot.TranscriptPrefix)
	}
}

func TestSteerUnknownDeliveryDoesNotRestart(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	driver.steer = func(context.Context, string, string) (bool, error) { return false, model.ErrSteerDeliveryUnknown }
	userSend(t, o, testWorker, "Opening", "auto", "started")
	run := receive(t, driver.runs)
	_, err := o.SubmitUserMessage(t.Context(), testWorker, "Correction", "", nil, "", "", "steer")
	if err != model.ErrSteerDeliveryUnknown {
		t.Fatal(err)
	}
	run.emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": err.Error()}})
	run.finish <- ""
	waitIdle(t, o, testWorker)
	rows, err := store.ListMessages(testWorker, 10)
	if err != nil || len(rows) != 4 || rows[2].Content != "Correction" || rows[3].Status != "error" {
		t.Fatal(rows, err)
	}
	if q, err := store.ListQueuedTurns(testWorker); err != nil || len(q) != 0 {
		t.Fatal(q, err)
	}
}

func TestDetachedSteerUnknownDeliveryDoesNotRestart(t *testing.T) {
	o, d, _, c, _, _ := peerFixture(t)
	name := "agy"
	c, err := d.UpdateThread(c.ID, model.ThreadPatch{Driver: &name})
	if err != nil {
		t.Fatal(err)
	}
	bindTestChannel(t, o, c, "steer")
	turn, checkpoint := detachedChannelTurn(t, o, d, c, true)
	checkpoint(runner.Record{Event: &model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "Incomplete"}}})
	channelSend(t, o, c, "next")
	id := turn.detached.snapshot.NativeID
	if id == "" {
		t.Fatal("missing steer request")
	}
	checkpoint(runner.Record{Steer: &runner.SteerResult{ID: id, Indeterminate: true, Error: model.ErrSteerDeliveryUnknown.Error()}})
	if turn.detached.snapshot.NativeID != "" || turn.detached.files.StopReason() != "" || turn.ctx.Err() != nil {
		t.Fatal("unexpected restart")
	}
	if q, err := d.ListQueuedTurns(c.ID); err != nil || len(q) != 0 {
		t.Fatal(q, err)
	}
	outItems(t, d, 0)
}

func TestChoiceAnchorAcrossNativeSteers(t *testing.T) {
	for _, scenario := range []string{"answer", "text_then_answer"} {
		t.Run(scenario, func(t *testing.T) {
			o, store, driver, c, _, _ := peerFixture(t)
			events, unsubscribe := o.bus.Subscribe()
			defer unsubscribe()
			var id string
			ask := func() {
				id = toolCall(t, o, c.ID, c.Role, "ask_user", choiceArgs())["request_id"].(string)
			}
			driver.steer = func(context.Context, string, string) (bool, error) {
				if id == "" {
					// An ordinary reply to an open card supersedes it. Open
					// the choice while the first steer awaits acceptance.
					ask()
				}
				return true, nil
			}
			userSend(t, o, c.ID, "Prepare report", "auto", "started")
			run := receive(t, driver.runs)
			live := o.LiveMessage(c.ID)
			want := []transcriptRow{{"user", "Prepare report", "done"}}
			if scenario == "text_then_answer" {
				run.emit(model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": ""}})
				userSend(t, o, c.ID, "Keep it brief", "steer", "steered")
				want = append(want, transcriptRow{"assistant", "", "done"}, transcriptRow{"user", "Keep it brief", "done"})
			} else {
				ask()
				want = append(want, transcriptRow{"assistant", "Preparing results", "done"})
			}
			answer, err := o.AnswerChoice(t.Context(), c.ID, id, model.ChoiceAnswer{SelectedIDs: []string{"opt_2"}, AnsweredBy: "User"})
			if err != nil {
				t.Fatal(err)
			}
			run.finish <- "List ready."
			waitIdle(t, o, c.ID)
			want = append(want, transcriptRow{"user", "List", "done"}, transcriptRow{"assistant", "List ready.", "done"})
			rows, err := store.ListMessages(c.ID, 10)
			if err != nil || !slices.Equal(transcript(t, rows), want) {
				t.Fatalf("transcript = %+v, want %+v, err = %v", transcript(t, rows), want, err)
			}
			anchor := rows[1].ID
			cards, err := store.ListThreadChoices(c.ID)
			if err != nil || len(cards) != 1 || cards[0].SourceMessageID != anchor || cards[0].Status != "completed" ||
				answer.SourceMessageID != anchor || rows[len(rows)-2].ChoiceRequestID != id || rows[len(rows)-1].ID != live.ID || anchor == live.ID {
				t.Fatalf("cards = %+v, answer = %+v, transcript = %+v, err = %v", cards, answer, rows, err)
			}
			thread, err := store.GetThread(c.ID)
			if err != nil || thread.LastSummary != "List ready." {
				t.Fatal(thread, err)
			}
			for {
				event := receive(t, events)
				if event.Type == "message.split" {
					if event.Data["before"].(model.Message).ID != anchor || !slices.Equal(event.Data["request_ids"].([]string), []string{id}) {
						t.Fatalf("wrong split event: %+v", event.Data)
					}
					break
				}
			}
		})
	}
}

func TestChannelChoiceAfterNativeSteer(t *testing.T) {
	o, store, driver, c, _, _ := peerFixture(t)
	bindTestChannel(t, o, c, "steer")
	driver.steer = func(context.Context, string, string) (bool, error) {
		toolCall(t, o, c.ID, c.Role, "ask_user", choiceArgs())
		return true, nil
	}
	channelSend(t, o, c, "original")
	run := receive(t, driver.runs)
	run.emit(model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": ""}})
	channelSend(t, o, c, "next")
	run.finish <- "Ready"
	waitIdle(t, o, c.ID)
	item := outItems(t, store, 1)[0]
	if item.Target.ReplyToID != "next" || !strings.Contains(item.Content, "1. **Table**") || !strings.Contains(item.Content, "2. **List**") {
		t.Fatal(item)
	}
}

func TestWorkerClarificationAfterNativeSteer(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	driver.steer = func(context.Context, string, string) (bool, error) {
		toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
			"status": "blocked", "kind": "clarification", "summary": "Which format?",
		})
		return true, nil
	}
	userSend(t, o, testWorker, "Prepare report", "auto", "started")
	run := receive(t, driver.runs)
	userSend(t, o, testWorker, "Use a table", "steer", "steered")
	thread, err := store.GetThread(testWorker)
	if err != nil || thread.PendingRequest == nil || thread.PendingRequest.SourceMessageID == o.LiveMessage(testWorker).ID {
		t.Fatal(thread, err)
	}
	toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{"status": "done", "summary": "Table ready."})
	thread, err = store.GetThread(testWorker)
	if err != nil || thread.PendingRequest != nil {
		t.Fatal(thread, err)
	}
	run.finish <- "Table ready."
	waitIdle(t, o, testWorker)
}

func TestApprovalAnchorBeforeNativeSteer(t *testing.T) {
	o, store, driver, _ := standardApprovalFixture(t)
	c, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	var approval *model.Approval
	driver.steer = func(context.Context, string, string) (bool, error) {
		// A pending approval blocks fresh input, but not an in-flight steer.
		approval = toolCall(t, o, c.ID, c.Role, "request_approval", map[string]any{
			"category": "external_message", "action": "Send notes", "target": "notes@example.test", "risk": "low",
		})["approval"].(*model.Approval)
		return true, nil
	}
	userSend(t, o, c.ID, "Prepare notes", "auto", "started")
	run := receive(t, driver.runs)
	run.emit(model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": ""}})
	userSend(t, o, c.ID, "Revise notes", "steer", "steered")
	run.finish <- "Revised."
	waitIdle(t, o, c.ID)
	rows, err := store.ListMessages(c.ID, 10)
	if err != nil || len(rows) != 4 || rows[1].Role != "assistant" || rows[1].Content != "" || rows[1].Status != "done" ||
		rows[2].Content != "Revise notes" || rows[3].Content != "Revised." || rows[3].ID != approval.SourceMessageID {
		t.Fatal(rows, err)
	}
	cards, err := store.ListThreadApprovals(c.ID)
	if err != nil || len(cards) != 1 || cards[0].ID != approval.ID || cards[0].SourceMessageID != rows[1].ID {
		t.Fatal(cards, err)
	}
	_, err = o.DecideApproval(t.Context(), c.ID, approval.ID, "approved", false, model.ApprovalActor{Name: "Reviewer", Subject: "fixture"})
	var stale *model.ApprovalStaleError
	if !errors.As(err, &stale) || stale.LatestMessageID != rows[2].ID {
		t.Fatalf("newer user input must require acknowledgement: %v", err)
	}
}
