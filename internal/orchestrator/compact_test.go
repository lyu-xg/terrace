package orchestrator

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCompactSnapshotAndSettling(t *testing.T) {
	o, store, _ := testOrchestrator(t, nil)
	worker := store.threads[testWorker]
	worker.HistoryAfter = "boundary"
	store.messages[testWorker] = []model.Message{{ID: "boundary", ThreadID: testWorker, Role: model.RoleHandoff, Content: "Keep details", CreatedAt: "2025-01-01"}}
	for _, name := range []string{"agy", "codex", "claude", "pi"} {
		worker.Driver = name
		for _, session := range []string{"", "captured", ""} {
			worker.RemoteSessionID = session
			_, snapshot, err := o.turnSnapshot(store.project, worker, turnInput{})
			if err != nil {
				t.Fatal(err)
			}
			req := model.TurnRequest{TurnContext: turnContext(turnInput{}, worker, "", false, snapshot)}
			if strings.Contains(req.Instruction(), "### Session handoff (compacted 2025-01-01)\nKeep details") != (session == "") {
				t.Fatal(name, session)
			}
		}
	}
	o.threads[testWorker] = &threadState{settling: make(chan struct{})}
	if _, err := o.CompactThread(testWorker, ""); !errors.Is(err, model.ErrCompactConflict) {
		t.Fatal(err)
	}
}

func TestIdleCompactLiveGuards(t *testing.T) {
	o, _, _ := testOrchestrator(t, nil)
	for _, state := range []*threadState{
		{active: &activeTurn{}}, {settling: make(chan struct{})}, {branchAction: true},
		{steers: []string{"steer"}}, {delivered: &turnInput{}},
	} {
		o.threads[testCoord] = state
		err := o.StartIdleCompact(t.Context(), testCoord, model.IdleCompactGuard{}, nil)
		delete(o.threads, testCoord)
		if !errors.Is(err, model.ErrCompactConflict) {
			t.Fatal(err)
		}
	}
}

func TestIdleCompactWebSteerKeepsRoutingCause(t *testing.T) {
	o, store, driver, c, _, _ := peerFixture(t)
	if _, err := store.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "prior"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new("warm"), ContextTokens: new(150000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateProject(c.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist"}}); err != nil {
		t.Fatal(err)
	}
	guard := model.IdleCompactGuard{IdleBefore: time.Now().Add(time.Minute), MinTokens: 150000, MinRatio: .4}
	if err := o.StartIdleCompact(t.Context(), c.ID, guard, nil); err != nil {
		t.Fatal(err)
	}
	if q := receive(t, driver.runs).request; !q.Compact || !q.ExecPolicy.ConfiguresEnv() {
		t.Fatal("expected background compact")
	}

	root := model.NewRoutingCause()
	result, err := o.submit(t.Context(), c.ID, turnInput{
		senderRole: "user", authorLabel: "Web", prompt: "Continue", cause: root,
	}, "auto")
	if err != nil || result["action"] != "steered" {
		t.Fatalf("Web steer: %v %v", result, err)
	}
	web := receive(t, driver.runs)
	if got := steerTestCause(t, o, c.ID); !got.SameCause(root.AtSender(c.ID)) {
		t.Fatalf("Web steer lost its incoming cause: %+v", got)
	}
	web.finish <- "answer"
	waitIdle(t, o, c.ID)
}
