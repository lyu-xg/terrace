package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func choiceArgs() map[string]any {
	return map[string]any{"question": "Choose a format", "options": []any{
		map[string]any{"label": "Table", "description": "Compare rows", "recommended": true}, map[string]any{"label": "List"},
	}}
}

func TestChoiceToolAndWake(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	if _, err := peerTool(o, c, "ask_user", choiceArgs()); err == nil {
		t.Fatal("inactive tool")
	}
	userSend(t, o, c.ID, "Prepare report", "auto", "started")
	run := receive(t, driver.runs)
	res := toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
	p := res["choice"].(*model.ChoicePrompt)
	if res["status"] != "pending" || p.AllowMultiple || !p.AllowOther || !p.Options[0].Recommended {
		t.Fatal(res)
	}
	asks, err := d.ListPendingAsks()
	if err != nil || len(asks) != 1 || !asks[0].HasChoices || !asks[0].Settled || asks[0].RequestID != res["request_id"] {
		t.Fatal("choice not ready during the turn", asks, err)
	}
	run.finish <- "Choose a format."
	waitIdle(t, o, c.ID)
	thread, err := d.GetThread(c.ID)
	if err != nil || thread.Status != "waiting_user" || !thread.PendingRequest.NeedsUserInput() {
		t.Fatal(thread, err)
	}
	asks, err = d.ListPendingAsks()
	if err != nil || len(asks) != 1 {
		t.Fatal(asks, err)
	}
	a := model.ChoiceAnswer{SelectedIDs: []string{"opt_2"}, AnsweredBy: "User"}
	for range 2 {
		if _, err = o.AnswerChoice(t.Context(), c.ID, res["request_id"].(string), a); err != nil {
			t.Fatal(err)
		}
	}
	next := receive(t, driver.runs)
	if !strings.HasPrefix(next.request.Prompt, "List\n") || !strings.Contains(next.request.Prompt, "[Choice answer]") || strings.Contains(next.request.Prompt, "blocker") {
		t.Fatal(next.request.Prompt)
	}
	next.finish <- "Done"
	waitIdle(t, o, c.ID)
	assertNoRun(t, driver)
}

func TestChoiceQueuedDuringRun(t *testing.T) {
	o, _, driver, c, _, _ := peerFixture(t)
	userSend(t, o, c.ID, "Prepare report", "auto", "started")
	run := receive(t, driver.runs)
	res := toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
	id := res["request_id"].(string)
	_, err := o.AnswerChoice(t.Context(), c.ID, id, model.ChoiceAnswer{OtherText: "Chart", AnsweredBy: "User"})
	if err != nil {
		t.Fatal(err)
	}
	queue, err := o.ListQueuePublic(c.ID)
	if err != nil || len(queue) != 1 || queue[0].ChoiceRequestID != id || queue[0].Content != "Chart" {
		t.Fatal(queue, err)
	}
	run.finish <- "Ready"
	next := receive(t, driver.runs)
	next.finish <- "Done"
	waitIdle(t, o, c.ID)
}

func TestChoiceOrdinaryReply(t *testing.T) {
	for _, mode := range []string{"queue", "steer", "auto"} {
		t.Run(mode, func(t *testing.T) {
			o, d, driver, c, _, _ := peerFixture(t)
			userSend(t, o, c.ID, "Prepare report", "auto", "started")
			run := receive(t, driver.runs)
			res := toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
			if mode != "steer" {
				run.finish <- "Ready"
				waitIdle(t, o, c.ID)
			}
			_, err := o.SubmitUserMessage(t.Context(), c.ID, "Change topic", "", nil, "", "", mode)
			if err != nil {
				t.Fatal(err)
			}
			next := receive(t, driver.runs)
			if !strings.Contains(next.request.Prompt, "Change topic") || strings.Contains(next.request.Prompt, "Re-check the blocker") {
				t.Fatal(next.request.Prompt)
			}
			next.finish <- "Done"
			waitIdle(t, o, c.ID)
			cards, err := d.ListThreadChoices(c.ID)
			if err != nil || len(cards) != 1 || cards[0].Status != "dismissed" || cards[0].ResolutionSummary != model.ChoiceSuperseded {
				t.Fatal(cards, err)
			}
			if _, err = o.AnswerChoice(t.Context(), c.ID, res["request_id"].(string), model.ChoiceAnswer{OtherText: "Late"}); !errors.Is(err, model.ErrRequestUnavailable) {
				t.Fatal(err)
			}
		})
	}
}

func TestChannelChoiceDelivery(t *testing.T) {
	for _, final := range []string{"", "Ready", "Table or List?"} {
		t.Run("final="+final, func(t *testing.T) {
			o, d, driver, c, _, _ := peerFixture(t)
			bindTestChannel(t, o, c, "queue")
			e := chatEvent(c, "initial")
			e.Sender.ID = "member"
			if _, err := o.ReceiveChannelEvent(t.Context(), "mock", e); err != nil {
				t.Fatal(err)
			}
			run := receive(t, driver.runs)
			toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
			run.finish <- final
			waitIdle(t, o, c.ID)
			item := outItems(t, d, 1)[0]
			if item.Kind != "reply" || !strings.HasPrefix(item.Content, final) || strings.Count(item.Content, "List") != 1 || (final != "Table or List?" && !strings.Contains(item.Content, "1. **Table** (Recommended) — Compare rows\n2. **List**")) {
				t.Fatal(item.Content)
			}
			asks, err := d.ListPendingAsks()
			if err != nil || len(asks) != 0 {
				t.Fatal(asks, err)
			}
			cards, err := d.ListThreadChoices(c.ID)
			if err != nil || len(cards) != 1 {
				t.Fatal(cards, err)
			}
			m, err := d.GetThreadMessage(c.ID, cards[0].SourceMessageID)
			if err != nil || strings.Contains(m.Content, "**Table**") {
				t.Fatal(m, err)
			}
			e = chatEvent(c, "reply")
			e.Sender.ID = "member"
			r, err := o.ReceiveChannelEvent(t.Context(), "mock", e)
			if err != nil || r.DismissedChoice == nil {
				t.Fatal(r, err)
			}
			receive(t, driver.runs).finish <- "Done"
			waitIdle(t, o, c.ID)
		})
	}
}

func TestChannelChoiceProtectsWebPrompt(t *testing.T) {
	o, _, driver, c, _, _ := peerFixture(t)
	bindTestChannel(t, o, c, "queue")
	userSend(t, o, c.ID, "Prepare report", "auto", "started")
	run := receive(t, driver.runs)
	toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
	run.finish <- "Ready"
	waitIdle(t, o, c.ID)
	e := chatEvent(c, "member-reply")
	e.Sender.ID = "member"
	r, err := o.ReceiveChannelEvent(t.Context(), "mock", e)
	if err != nil || r.DismissedChoice != nil {
		t.Fatal(r, err)
	}
	assertNoRun(t, driver)
	r, err = o.ReceiveChannelEvent(t.Context(), "mock", chatEvent(c, "owner-reply"))
	if err != nil || r.DismissedChoice == nil {
		t.Fatal(r, err)
	}
	receive(t, driver.runs).finish <- "Done"
	receive(t, driver.runs).finish <- "Done"
	waitIdle(t, o, c.ID)
}

func TestChoicePromoteWebSteer(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	userSend(t, o, c.ID, "Start", "auto", "started")
	receive(t, driver.runs)
	userSend(t, o, c.ID, "Queued update", "queue", "queued")
	toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
	items, err := d.ListQueuedTurns(c.ID)
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	if _, err := o.PromoteQueuedItemToSteer(t.Context(), c.ID, items[0].ID); err != nil {
		t.Fatal(err)
	}
	next := receive(t, driver.runs)
	if !strings.Contains(next.request.Prompt, "Queued update") {
		t.Fatal(next.request.Prompt)
	}
	next.finish <- "Done"
	waitIdle(t, o, c.ID)
	cards, err := d.ListThreadChoices(c.ID)
	if err != nil || cards[0].Status != "dismissed" {
		t.Fatal(cards, err)
	}
}

func TestChoiceRejectedDuringPeerAsk(t *testing.T) {
	o, _, driver, a, b, _ := peerFixture(t)
	if _, err := sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	if _, err := peerTool(o, b, "ask_user", choiceArgs()); err == nil {
		t.Fatal("peer asked the user")
	}
	run.finish <- "Done"
	receive(t, driver.runs).finish <- "Thanks"
	waitIdle(t, o, a.ID)
}

func TestAnswerChoiceDuringSessionReset(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	o.drivers = func(string) (model.AgentDriver, error) { return delayedChannelStop{driver, release}, nil }
	userSend(t, o, c.ID, "Prepare report", "auto", "started")
	receive(t, driver.runs)
	toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
	before, err := d.GetThread(c.ID)
	if err != nil || !before.PendingRequest.NeedsUserInput() {
		t.Fatal(before, err)
	}

	// Hold the driver after cancellation, while reset owns the lifecycle
	// reservation and has released the scheduler lock.
	o.mu.Lock()
	cancelled := o.threads[c.ID].active.ctx.Done()
	o.mu.Unlock()
	reset := make(chan error, 1)
	go func() {
		_, err := o.ResetThreadSession(t.Context(), c.ID)
		reset <- err
	}()
	receive(t, cancelled)
	_, answerErr := o.AnswerChoice(t.Context(), c.ID, before.PendingRequest.ID,
		model.ChoiceAnswer{SelectedIDs: []string{"opt_1"}, AnsweredBy: "User"})
	resume()
	if err := receive(t, reset); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(answerErr, ErrOpenRequest) {
		t.Errorf("answer during reset returned %v, want ErrOpenRequest", answerErr)
	}
	after, err := d.GetThread(c.ID)
	if err != nil || after.Status != "waiting_user" || !reflect.DeepEqual(after.PendingRequest, before.PendingRequest) {
		t.Errorf("reset changed the pending choice: %+v, %v", after, err)
	}
	if items, err := d.ListQueuedTurns(c.ID); err != nil || len(items) != 0 {
		t.Errorf("answer left queued turns after reset: %+v, %v", items, err)
	}
}

func TestNativeSteerSupersedesChoiceSummary(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	driver.steer = func(context.Context, string, string) (bool, error) { return true, nil }
	userSend(t, o, c.ID, "Prepare report", "auto", "started")
	run := receive(t, driver.runs)
	toolCall(t, o, c.ID, "coordinator", "ask_user", choiceArgs())
	userSend(t, o, c.ID, "Use a chart", "steer", "steered")
	run.finish <- "Chart ready."
	waitIdle(t, o, c.ID)
	thread, err := d.GetThread(c.ID)
	if err != nil || thread.PendingRequest != nil || thread.LastSummary != "Chart ready." {
		t.Fatalf("stale summary after native steer: %+v, %v", thread, err)
	}
}
