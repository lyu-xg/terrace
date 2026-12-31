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
	if _, err := store.UpdateProject(testProject, model.ProjectPatch{CoordinatorFallback: &policy, ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist"}}); err != nil {
		t.Fatal(err)
	}
	var calls []model.TurnRequest
	d := &quotaDriver{run: func(r model.TurnRequest, emit func(model.DriverEvent)) {
		calls = append(calls, r)
		emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "remote"}})
		if len(calls) == 2 {
			emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "Request declined", "quota_exhausted": true}})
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
	if len(calls) != 4 || !calls[2].ExecPolicy.ConfiguresEnv() || calls[1].RemoteSessionID != "remote" || calls[2].RemoteSessionID != "" || calls[2].Model != "alternate" || calls[3].Model != "alternate" || !strings.Contains(calls[2].TurnContext, "previous question") {
		t.Fatalf("bad retry, calls=%d", len(calls))
	}
	msgs, err := store.ListMessages(coord.ID, 20)
	if err != nil || len(msgs) != 7 || msgs[4].AuthorLabel != "codex:alternate" || msgs[4].RuntimeNotice == nil || !msgs[4].RuntimeNotice.Retry || msgs[6].RuntimeNotice == nil || msgs[6].RuntimeNotice.Retry {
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
				diagnostic := "You've hit your session limit"
				if calls == 2 {
					diagnostic = "You've hit your usage limit"
				}
				emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": diagnostic}})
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
				t.Fatalf("calls=%d, err=%v, thread=%+v", calls, err, th)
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

func TestQuotaCooldownScope(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		driver, first, second string
		shared                bool
	}{
		{"codex", "model-a", "model-b", true},
		{"claude", "sonnet", "opus", true},
		{"agy", "gemini-a", "gemini-b", false},
		{"pi", "one/model-a", "one/model-b", true},
		{"pi", "one/model-a", "two/model-a", false},
	} {
		var q quotaRegistry
		first := model.Runtime{Driver: tc.driver, Model: tc.first}
		q.record(first, usage.Exhaustion{Until: now.Add(time.Hour)})
		if !q.lookup(first, nil, now).Until.After(now) {
			t.Fatalf("missed cooldown for %v", first)
		}
		other := model.Runtime{Driver: tc.driver, Model: tc.second}
		if blocked := q.lookup(other, nil, now).Until.After(now); blocked != tc.shared {
			t.Errorf("%s %s -> %s: blocked=%t", tc.driver, tc.first, tc.second, blocked)
		}
		if !q.lookup(first, nil, now.Add(time.Hour)).Until.IsZero() {
			t.Fatal("expired cooldown still active")
		}
	}
}

func TestQuotaSubscriptionDefaults(t *testing.T) {
	o, _, driver, _ := handoffFixture(t)
	o.drivers = func(string) (model.AgentDriver, error) { return driver, nil }
	primary := model.Runtime{Driver: "codex", Model: "one"}
	now := time.Now()
	l := usage.Exhaustion{Until: now.Add(time.Hour)}
	o.limits.record(primary, l)
	p := model.FallbackPolicy{Enabled: true}
	for _, want := range []string{"claude", "agy"} {
		got := o.alternative(primary, p, nil, now)
		if got == nil || got.Driver != want {
			t.Fatalf("expected %s, got %v", want, got)
		}
		o.limits.record(*got, l)
	}
	if got := o.alternative(primary, p, nil, now); got != nil {
		t.Fatalf("unexpected implicit fallback: %+v", got)
	}
	p.Runtimes = []model.Runtime{{Driver: "codex", Model: "two"}, {Driver: "pi", Model: "fixture/model"}}
	if got := o.alternative(primary, p, nil, now); got == nil || *got != p.Runtimes[1] {
		t.Fatalf("explicit Pi selection: %+v", got)
	}
}

func TestQuotaApprovalNeverSwitches(t *testing.T) {
	for _, known := range []bool{true, false} {
		name := "terminal"
		if known {
			name = "preflight"
		}
		t.Run(name, func(t *testing.T) {
			o, store, driver, _ := standardApprovalFixture(t)
			coord, err := store.GetCoordinatorThread(testProject)
			if err != nil {
				t.Fatal(err)
			}
			p := model.FallbackPolicy{Enabled: true}
			if _, err = store.UpdateProject(testProject, model.ProjectPatch{CoordinatorFallback: &p}); err != nil {
				t.Fatal(err)
			}
			userSend(t, o, coord.ID, "Review fixture", "auto", "started")
			ask := receive(t, driver.runs)
			res := toolCall(t, o, coord.ID, "coordinator", "request_approval", map[string]any{
				"category": "production_restart", "action": "Restart example", "target": "example-service", "risk": "medium",
			})
			approval := res["approval"].(*model.Approval)
			ask.finish <- "Please decide."
			waitIdle(t, o, coord.ID)
			if known {
				o.limits.record(model.Runtime{Driver: coord.Driver}, usage.Exhaustion{Until: time.Now().Add(time.Hour)})
			}
			var calls int
			d := &quotaDriver{run: func(r model.TurnRequest, emit func(model.DriverEvent)) {
				calls++
				emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "You've hit your session limit"}})
			}}
			o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
			if _, err = o.DecideApproval(t.Context(), coord.ID, approval.ID, "approved", false, model.ApprovalActor{Name: "User", Subject: "test:user"}); err != nil {
				t.Fatal(err)
			}
			waitIdle(t, o, coord.ID)
			want := 1
			if known {
				want = 0
			}
			msgs, err := store.ListMessages(coord.ID, 1)
			if err != nil || len(msgs) != 1 || calls != want {
				t.Fatalf("got %d calls, want %d, err=%v", calls, want, err)
			}
			m := msgs[0]
			if m.Status != "error" || m.RuntimeNotice == nil || m.RuntimeNotice.Selected != nil || m.RuntimeNotice.Reason != "approval" {
				t.Fatalf("approval failure: %s %+v", m.Status, m.RuntimeNotice)
			}
		})
	}
}

func TestQuotaHistoryExcludesOnlyRecordedInput(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, _ := coordinatorPair(t, store)
	add := func(role, content string) string {
		m, err := store.CreateMessage(model.Message{ThreadID: coord.ID, Role: role, Content: content, Status: "done"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	add("user", "earlier question")
	add("assistant", "keep this answer")
	current := add("user", "current question")
	history, _, err := o.recentHistory(*coord, current, "")
	if err != nil || !strings.Contains(history, "keep this answer") {
		t.Fatalf("continuation lost assistant row: %q, %v", history, err)
	}
	before := add("assistant", "placeholder")
	history, _, err = o.recentHistory(*coord, before, current)
	if err != nil || strings.Contains(history, "current question") || !strings.Contains(history, "keep this answer") {
		t.Fatalf("wrong history cut: %q, %v", history, err)
	}
}

func TestSVPBriefNeverSwitchesProvider(t *testing.T) {
	for _, kind := range []string{"scheduled", "direct"} {
		for _, stage := range []string{"preflight", "terminal"} {
			t.Run(kind+"/"+stage, func(t *testing.T) {
				o, store, _, _ := handoffFixture(t)
				coord, _ := coordinatorPair(t, store)
				t.Setenv("TERRACE_SVP_THREAD", coord.ID)
				policy := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "codex", Model: "alternate"}}}
				if _, err := store.UpdateProject(testProject, model.ProjectPatch{CoordinatorFallback: &policy}); err != nil {
					t.Fatal(err)
				}
				var calls []model.TurnRequest
				o.drivers = func(name string) (model.AgentDriver, error) {
					return &quotaDriver{run: func(req model.TurnRequest, emit func(model.DriverEvent)) {
						if name != coord.Driver {
							t.Errorf("brief routed to %s", name)
						}
						calls = append(calls, req)
						emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "Request declined", "quota_exhausted": true}})
					}}, nil
				}
				want := 1
				if stage == "preflight" {
					o.limits.record(model.Runtime{Driver: coord.Driver, Model: coord.Model}, usage.Exhaustion{Until: time.Now().Add(time.Hour)})
					want = 0
				}
				if kind == "scheduled" {
					_, err := o.submit(t.Context(), coord.ID, turnInput{cause: model.NewRoutingCause(), senderRole: "user", authorLabel: "SVP", hiddenContext: dailyBrief, prompt: "Daily briefing"}, "queue")
					if err != nil {
						t.Fatal(err)
					}
				} else {
					userSend(t, o, coord.ID, "Brief me", "queue", "started")
				}
				waitIdle(t, o, coord.ID)
				if len(calls) != want {
					t.Fatalf("got %d provider calls, want %d", len(calls), want)
				}
				if want == 1 && (!calls[0].SVP || calls[0].ScheduledBrief != (kind == "scheduled")) {
					t.Fatal("wrong brief flags")
				}
				msgs, err := store.ListMessages(coord.ID, 1)
				if err != nil || len(msgs) != 1 {
					t.Fatalf("missing failure result: %v", err)
				}
				m := msgs[0]
				if m.Status != "error" || m.RuntimeNotice == nil || m.RuntimeNotice.Selected != nil || m.RuntimeNotice.Reason != "svp" {
					t.Fatalf("unexpected routing result: %s %+v", m.Status, m.RuntimeNotice)
				}
			})
		}
	}
}

func TestWorkerFallbackPinRuntime(t *testing.T) {
	for _, preflight := range []bool{false, true} {
		for _, pin := range []bool{false, true} {
			name := "retry"
			if preflight {
				name = "preflight"
			}
			if pin {
				name += "/pinned"
			} else {
				name += "/fallback"
			}
			t.Run(name, func(t *testing.T) {
				o, store, _, _ := handoffFixture(t)
				policy := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "codex", Model: "backup"}}}
				if _, err := store.UpdateProject(testProject, model.ProjectPatch{WorkerFallback: &policy}); err != nil {
					t.Fatal(err)
				}
				if preflight {
					o.limits.record(model.Runtime{Driver: "claude"}, usage.Exhaustion{Until: time.Now().Add(time.Hour)})
				}
				var calls []string
				d := &quotaDriver{run: func(r model.TurnRequest, emit func(model.DriverEvent)) {
					calls = append(calls, r.Model)
					if r.Model != "backup" {
						emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "Request declined", "quota_exhausted": true}})
						return
					}
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "answer"}})
				}}
				o.drivers = func(string) (model.AgentDriver, error) { return d, nil }
				w, err := o.SpawnWorker(t.Context(), testProject, "Quota", "Check", "shared", "claude", nil, "", true, WorkerPlacement{PinRuntime: pin})
				if err != nil {
					t.Fatal(err)
				}
				waitIdle(t, o, w.ID)
				got, err := store.GetThread(w.ID)
				if err != nil || got.RuntimeNotice == nil {
					t.Fatalf("missing quota notice: %v, calls %v", err, calls)
				}
				n := got.RuntimeNotice
				expected := 1
				if preflight {
					expected = 0
				}
				if pin {
					if len(calls) != expected || n.Selected != nil || n.Reason != "pinned" || got.Status != "error" {
						t.Fatalf("pin failed: calls %v notice %+v status %s", calls, n, got.Status)
					}
				} else if len(calls) != expected+1 || calls[expected] != "backup" || n.Selected == nil || got.Status != "done" {
					t.Fatalf("fallback failed: calls %v notice %+v status %s", calls, n, got.Status)
				}
			})
		}
	}
}
