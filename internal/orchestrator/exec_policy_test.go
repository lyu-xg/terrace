package orchestrator

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestExecPolicyWorkerAndCompactWithoutDelivery(t *testing.T) {
	o, store, _, c, _, _ := peerFixture(t)
	requests := make(chan model.TurnRequest, 1)
	driver := &quotaDriver{run: func(req model.TurnRequest, emit func(model.DriverEvent)) {
		requests <- req
		emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Done"}})
	}}
	o.drivers = func(string) (model.AgentDriver, error) { return driver, nil }
	b := bindTestChannel(t, o, c, "queue")
	p := &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"A", "B"}}
	if _, err := store.UpdateProject(c.ProjectID, model.ProjectPatch{ExecPolicy: p}); err != nil {
		t.Fatal(err)
	}
	q := &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"B", "C"}, Unrestricted: new(false)}
	if err := o.ConfigureChannel(c.ProjectID, b.ID, nil, nil, nil, false, q); err != nil {
		t.Fatal(err)
	}
	check := func(id string, compact bool) {
		t.Helper()
		r := receive(t, requests)
		if r.ThreadID != id || r.Compact != compact || !r.ExecPolicy.RestrictsExecution() || !slices.Equal(r.ExecPolicy.EnvAllowlist, []string{"B"}) {
			t.Fatal("lost parent binding or project restriction")
		}
		waitIdle(t, o, id)
		if compact {
			thread, err := store.GetThread(id)
			if err != nil || thread.HistoryAfter == "" {
				t.Fatal("missing compact handoff")
			}
		}
	}
	w, err := o.SpawnWorker(t.Context(), c.ProjectID, "Worker", "Check", "shared", "codex", nil, c.ID, false, WorkerPlacement{})
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, w.ID, "Direct request", "auto", "started")
	check(w.ID, false)
	if _, err := o.CompactThread(w.ID, ""); err != nil {
		t.Fatal(err)
	}
	check(w.ID, true)
	if _, err := store.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "prior"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new("warm"), ContextTokens: new(150000)}); err != nil {
		t.Fatal(err)
	}
	guard := model.IdleCompactGuard{IdleBefore: time.Now().Add(time.Minute), MinTokens: 150000, MinRatio: .4}
	if err := o.StartIdleCompact(t.Context(), c.ID, guard, nil); err != nil {
		t.Fatal(err)
	}
	check(c.ID, true)
}

func TestExecPolicyQueuedDeliveryAfterDisable(t *testing.T) {
	o, _, driver, c, _, _ := peerFixture(t)
	b := bindTestChannel(t, o, c, "queue")
	q := &model.ExecutionPolicy{EnvMode: "allowlist", Unrestricted: new(false)}
	if err := o.ConfigureChannel(c.ProjectID, b.ID, nil, nil, nil, false, q); err != nil {
		t.Fatal(err)
	}
	channelSend(t, o, c, "first")
	first := receive(t, driver.runs)
	channelSend(t, o, c, "queued")
	if err := o.ConfigureChannel(c.ProjectID, b.ID, nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	first.finish <- "Done"
	next := receive(t, driver.runs)
	if !next.request.ExecPolicy.RestrictsExecution() || next.request.ExecPolicy.EnvMode != "allowlist" {
		t.Fatal("queued delivery lost disabled binding")
	}
	next.finish <- "Done"
	waitIdle(t, o, c.ID)
}

func TestExecPolicyPendingSteerAfterTightening(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	w, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	cause := model.NewRoutingCause()
	item, err := store.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: w.ProjectID, ThreadID: w.ID, Mode: "steer", Content: "pending", Cause: cause})
	if err != nil {
		t.Fatal(err)
	}
	_, _, files := detachedFixtureFiles(t)
	d := &detachedTurn{files: files, snapshot: detachedState{NativeID: item.ID, Restricted: true}}
	turn := &activeTurn{input: turnInput{cause: cause}, detached: d}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.canElevateSnapshot(*w, d, turnInput{}) {
		t.Fatal("unexpected restriction before change")
	}
	if _, err := store.UpdateProject(w.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist", Unrestricted: new(false)}}); err != nil {
		t.Fatal(err)
	}
	if o.canElevateSnapshot(*w, d, turnInput{}) {
		t.Fatal("restart cannot lift current restriction")
	}
	if err := o.sendPendingSteerLocked(*w, turn); err == nil || !strings.Contains(err.Error(), "execution policy") {
		t.Fatalf("pending steer was not rejected for stale policy: %v", err)
	}
	if _, err := os.Stat(filepath.Join(files.ControlPath(), "steer-"+item.ID)); !os.IsNotExist(err) {
		t.Fatal("wrote a control file to the old process")
	}
}

func TestExecPolicyChannelTurn(t *testing.T) {
	o, store, driver, c, _, _ := peerFixture(t)
	o.unrestrictedAgents = true
	p := &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"A", "B"}, Unrestricted: new(false)}
	if _, err := o.UpdateProjectSettings(c.ProjectID, model.ProjectPatch{ExecPolicy: p}); err != nil {
		t.Fatal(err)
	}
	b := bindTestChannel(t, o, c, "queue")
	q := &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"B", "C"}, Unrestricted: new(true)}
	if err := o.ConfigureChannel(c.ProjectID, b.ID, nil, nil, nil, false, q); err != nil {
		t.Fatal(err)
	}
	e := chatEvent(c, "policy")
	e.Sender.ID, e.Sender.Tenant = "member", "internal"
	if _, err := o.ReceiveChannelEvent(t.Context(), "mock", e); err != nil {
		t.Fatal(err)
	}
	check := func(req model.TurnRequest) {
		t.Helper()
		if req.UnrestrictedMode || !req.ExecPolicy.RestrictsExecution() || !slices.Equal(req.ExecPolicy.EnvAllowlist, []string{"B"}) {
			t.Fatal("channel policy widened")
		}
	}
	parent := receive(t, driver.runs)
	check(parent.request)
	bound, err := store.GetThread(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	threadOnly, err := o.threadExecutionPolicy(*bound)
	if err != nil {
		t.Fatal(err)
	}
	check(model.TurnRequest{ExecPolicy: threadOnly})
	// A pre-upgrade supervisor or a running turn launched with another
	// policy must restart instead of accepting a native correction.
	for _, active := range []*activeTurn{{}, {detached: &detachedTurn{}}} {
		if o.compatibleExecutionPolicy(*bound, active, turnInput{}) {
			t.Fatal("accepted stale execution environment")
		}
	}
	for _, name := range []string{"update_project", "configure_channel", "set_exec_policy"} {
		if _, err := peerTool(o, c, name, map[string]any{"exec_policy": nil}); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
	toolCall(t, o, c.ID, c.Role, "spawn_worker_thread", map[string]any{"title": "Test", "brief": "Check", "workspace_mode": "shared"})
	worker := receive(t, driver.runs)
	check(worker.request)
	worker.finish <- "Done"
	parent.finish <- "Done"
	waitIdle(t, o, worker.request.ThreadID)
}

func TestExecPolicyNeverElevates(t *testing.T) {
	o := &Orchestrator{}
	p := &model.ExecutionPolicy{Unrestricted: new(true)}
	thread := model.Thread{Role: "worker"}
	if o.allowUnrestricted(thread, turnInput{}, p) {
		t.Fatal("server override")
	}
	o.unrestrictedAgents = true
	external := model.NewRoutingCause().WithExternalOrigin("remote")
	external.ExternalTrusted = true
	for _, cause := range []*model.RoutingCause{external, model.NewRoutingCause().WithApprovalFloor(model.ApprovalFloorChannelNonOwner)} {
		if o.allowUnrestricted(thread, turnInput{cause: cause}, p) {
			t.Fatal("cause override")
		}
	}
	thread.AccessMode = model.AccessReadOnly
	if o.allowUnrestricted(thread, turnInput{}, p) {
		t.Fatal("read-only override")
	}
}

func TestExecPolicyBridgeSteerReplay(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	f.nativeSteer = true
	c, _ := f.connect("test", 0)
	offer, _ := f.offer(c)
	id := offer["turn_id"].(string)
	f.accept(c, offer)
	userSend(t, f.o, f.w.ID, "Keep working", "steer", "steered")
	if f.read(c, "turn.control")["kind"] != "steer" {
		t.Fatal("missing initial steer")
	}
	_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist"}})
	f.check(err)
	// Replay the unacknowledged control through the reconnect handler.
	f.check(f.o.BridgeFrame(f.o.bridges.Session(f.id), bridge.Frame{Type: "bridge.inventory", Active: []bridge.Inventory{{TurnID: id, LastSeq: 1, LeaseHeld: true}}}))
	f.read(c, "bridge.resume")
	if f.read(c, "turn.control")["kind"] != "stop" {
		t.Fatal("replayed a steer into the stale remote environment")
	}
	f.read(c, "bridge.retain")
}

func TestExecPolicyBridge(t *testing.T) {
	for _, tc := range []struct {
		supported bool
		policy    *model.ExecutionPolicy
	}{
		{false, &model.ExecutionPolicy{EnvMode: "allowlist"}},
		{false, &model.ExecutionPolicy{EnvSet: map[string]string{"MODE": "test"}}},
		{true, &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"PROXY"}, Unrestricted: new(false)}},
	} {
		f := newBridgeFixture(t, "runner")
		f.execPolicy = tc.supported
		policy := tc.policy
		_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: policy})
		f.check(err)
		c, _ := f.connect("policy", 0)
		if tc.supported {
			offer, done := f.offer(c)
			p, ok := offer["exec_policy"].(map[string]any)
			if !ok || p["env_mode"] != "allowlist" || p["unrestricted"] != false || offer["unrestricted_mode"] != false {
				t.Fatal("missing remote policy")
			}
			f.send(c, wire{"type": "turn.reject", "turn_id": offer["turn_id"], "reason": "test"})
			f.wait(done)
			continue
		}
		_, err = f.o.SubmitUserMessageWithOptions(f.ctx, f.w.ID, UserMessageOptions{Prompt: "must stay queued"})
		f.check(err)
		waitIdle(t, f.o, f.w.ID)
		w, err := f.d.GetThread(f.w.ID)
		f.check(err)
		if w.RuntimeNotice == nil || !strings.Contains(w.RuntimeNotice.Reason, "exec_policy") || f.local.Load() != 0 {
			t.Fatal("missing fail-closed notice")
		}
	}
}
