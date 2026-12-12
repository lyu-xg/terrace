package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

type quotaDriver struct {
	testDriver
	run func(model.TurnRequest, func(model.DriverEvent))
}

func (d *quotaDriver) RunTurn(_ context.Context, r model.TurnRequest, emit func(model.DriverEvent)) error {
	d.run(r, emit)
	return nil
}

func TestQuotaRetryAndReturn(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, _ := coordinatorPair(t, store)
	policy := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "codex", Model: "alternate"}}}
	if _, err := store.UpdateProject(testProject, model.ProjectPatch{CoordinatorFallback: &policy}); err != nil {
		t.Fatal(err)
	}
	var calls []model.TurnRequest
	d := &quotaDriver{run: func(r model.TurnRequest, emit func(model.DriverEvent)) {
		calls = append(calls, r)
		emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "remote"}})
		if len(calls) == 2 {
			emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "You've hit your session limit"}})
			return
		}
		emit(model.DriverEvent{Type: "usage", Data: map[string]any{"input_tokens": 7}})
		emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "fixture answer"}})
	}}
	o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
	send := func(text string) { userSend(t, o, coord.ID, text, "queue", "started"); waitIdle(t, o, coord.ID) }
	send("previous question")
	send("this question")
	send("follow-up")
	if len(calls) != 4 || calls[1].RemoteSessionID != "remote" || calls[2].RemoteSessionID != "" || calls[2].Model != "alternate" || calls[3].Model != "alternate" || !strings.Contains(calls[2].TurnContext, "previous question") {
		t.Fatalf("bad retry, calls=%d", len(calls))
	}
	msgs, err := store.ListMessages(coord.ID, 20)
	if err != nil || len(msgs) != 7 || msgs[4].AuthorLabel != "codex:alternate" || msgs[4].RuntimeNotice == nil {
		t.Fatalf("retry transcript len=%d err=%v", len(msgs), err)
	}
	ledger, err := store.UsageLedger(t.Context(), time.Time{}, time.Now())
	if err != nil || len(ledger.ByDriver) != 2 {
		t.Fatalf("usage attribution: %v %v", ledger.ByDriver, err)
	}
	o.limits.record(model.Runtime{Driver: coord.Driver, Model: coord.Model}, usage.Exhaustion{Until: time.Now().Add(-time.Second)})
	send("back again")
	if len(calls) != 5 || calls[4].Model == "alternate" || calls[4].RemoteSessionID != "" || !strings.Contains(calls[4].TurnContext, "follow-up") {
		t.Fatal("primary did not resume with history")
	}
	if _, err := o.ResetThreadSession(t.Context(), coord.ID); err != nil {
		t.Fatal(err)
	}
	o.limits.record(model.Runtime{Driver: coord.Driver, Model: coord.Model}, usage.Exhaustion{Until: time.Now().Add(time.Hour)})
	send("after manual reset")
	if len(calls) != 6 || calls[5].Model != "alternate" || strings.Contains(calls[5].TurnContext, "fixture answer") {
		t.Fatal("manual reset exposed history")
	}
}

func TestQuotaRetryGuard(t *testing.T) {
	for _, activity := range []string{"", "text_delta", "tool_start", "work_trace", "plan", "disabled"} {
		t.Run(activity, func(t *testing.T) {
			o, store, _, _ := handoffFixture(t)
			coord, _ := coordinatorPair(t, store)
			p := model.FallbackPolicy{Enabled: activity != "disabled"}
			if _, err := store.UpdateProject(testProject, model.ProjectPatch{CoordinatorFallback: &p}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			d := &quotaDriver{run: func(r model.TurnRequest, emit func(model.DriverEvent)) {
				calls++
				if activity != "" && activity != "disabled" {
					emit(model.DriverEvent{Type: activity, Data: map[string]any{"id": "call", "name": "read", "delta": "visible"}})
					if activity == "text_delta" {
						emit(model.DriverEvent{Type: "text_replace", Data: map[string]any{"text": ""}})
					}
				}
				emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "usage limit reached"}})
			}}
			o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
			userSend(t, o, coord.ID, "hello", "queue", "started")
			waitIdle(t, o, coord.ID)
			want := 1
			if activity == "" {
				want = 2
			}
			th, err := store.GetThread(coord.ID)
			if err != nil || calls != want || th.RuntimeNotice == nil || th.RuntimeNotice.Selected != nil {
				t.Fatalf("calls=%d, err=%v", calls, err)
			}
		})
	}
}

func TestQuotaSpawn(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, _ := coordinatorPair(t, store)
	p := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "codex", Model: "backup"}}}
	if _, err := store.UpdateProject(testProject, model.ProjectPatch{WorkerFallback: &p}); err != nil {
		t.Fatal(err)
	}
	o.limits.record(model.Runtime{Driver: "claude"}, usage.Exhaustion{Until: time.Now().Add(time.Hour)})
	runs := make(chan model.TurnRequest, 4)
	d := &quotaDriver{run: func(r model.TurnRequest, emit func(model.DriverEvent)) {
		runs <- r
		emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "done"}})
	}}
	o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
	id := spawnScopedWorker(t, o, coord)
	waitIdle(t, o, id)
	r := receive(t, runs)
	if r.Model != "backup" || r.Role != "worker" {
		t.Fatal("spawn used primary")
	}
	if update := receive(t, runs); !strings.Contains(update.Prompt+update.TurnContext, "quota_exhausted") {
		t.Fatal("missing worker notice")
	}
}
