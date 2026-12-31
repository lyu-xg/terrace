package orchestrator

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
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

func TestRunnerPolicyAdmission(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	id := *f.w.ParentThreadID
	_, err := f.d.UpdateThread(id, model.ThreadPatch{Driver: new("claude"), Model: new("example")})
	f.check(err)
	policy := &model.ExecutionPolicy{RunnerBridge: "Example", SandboxMode: "bwrap"}
	_, err = f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: policy})
	f.check(err)
	submit := func() error {
		_, err := f.o.SubmitUserMessageWithOptions(f.ctx, id, UserMessageOptions{Prompt: "hello"})
		return err
	}
	caps := model.BridgeCapabilities{SupportsLocalWorkspace: true, Drivers: []model.BridgeDriverCapability{{Name: "claude", LoggedIn: true, Models: []string{"example"}}}}
	for _, want := range []string{"exec_policy", "bwrap_sandbox", "coordinator"} {
		_, err = f.d.ConnectBridge(f.id, "test", caps)
		f.check(err)
		if err = submit(); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %s rejection, got %v", want, err)
		}
		switch want {
		case "exec_policy":
			caps.SupportsExecPolicy = true
		case "bwrap_sandbox":
			caps.SupportsBwrapSandbox = true
		case "coordinator":
			caps.SupportsCoordinator = true
		}
	}
	epoch, err := f.d.ConnectBridge(f.id, "test", caps)
	f.check(err)
	f.check(f.d.DisconnectBridge(f.id, epoch))
	if _, err = f.o.CompactThread(id, ""); err == nil {
		t.Fatal("local compact allowed")
	}
	if _, err = f.o.policyRunner(f.w.ProjectID, "other", policy); err == nil {
		t.Fatal("assignment conflict ignored")
	}
	f.check(submit())
	f.o.mu.Lock()
	wait := f.o.bridgeWaiting[id]
	f.o.mu.Unlock()
	if wait.owner != f.id || f.local.Load() != 0 {
		t.Fatal("offline turn escaped queue")
	}
	f.coordinator, f.bwrap, f.execPolicy = true, true, true
	c, _ := f.connect("policy", 0)
	offer := f.read(c, "turn.offer")
	if offer["role"] != "coordinator" || offer["thread_id"] != id {
		t.Fatal("invalid coordinator offer")
	}
	f.accept(c, offer)
	f.send(c, wire{"type": "mcp.call", "turn_id": offer["turn_id"], "token": "wrong", "call_id": "invalid", "tool": "project_memory_list"})
	if reply := f.read(c, "mcp.result"); reply["ok"] != false {
		t.Fatal("invalid token accepted")
	}
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	waitIdle(t, f.o, id)
	name := "example"
	w, err := f.o.SpawnWorker(f.ctx, f.w.ProjectID, "Child", "test", "shared", "claude", &name, id, false, WorkerPlacement{})
	f.check(err)
	if w.BridgeID != "" {
		t.Fatal("policy persisted as manual assignment")
	}
	_, err = f.o.SubmitUserMessageWithOptions(f.ctx, w.ID, UserMessageOptions{Prompt: "hello"})
	f.check(err)
	offer = f.read(c, "turn.offer")
	if offer["role"] != "worker" || offer["thread_id"] != w.ID {
		t.Fatal("invalid worker offer")
	}
	f.accept(c, offer)
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	waitIdle(t, f.o, w.ID)
	if f.local.Load() != 0 {
		t.Fatal("local driver invoked")
	}
}

func TestRunnerPolicyHostCommands(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	policy := &model.ExecutionPolicy{RunnerBridge: f.id}
	_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: policy})
	f.check(err)
	if err := prepareHostWorktree(nil, "", "", "", nil, "exit 0", policy); err == nil {
		t.Fatal("setup command admitted")
	}
	if _, err := f.o.runReviewCheck(f.ctx, f.w, "exit 0", "head", "", ""); err == nil || !strings.Contains(err.Error(), "local execution") {
		t.Fatalf("check command admitted: %v", err)
	}
}

func TestRunnerPolicyChannelAndPipeline(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.coordinator, f.bwrap, f.execPolicy = true, true, true
	f.drivers = []model.BridgeDriverCapability{
		{Name: "claude", LoggedIn: true, Models: []string{"claude-sonnet-4"}},
		{Name: "codex", LoggedIn: true, Models: []string{"gpt-5"}},
	}
	project := f.w.ProjectID
	f.turnIdentity = true
	dir := t.TempDir()
	signer, err := identity.Open(filepath.Join(dir, identity.KeyFile), filepath.Join(dir, identity.PubFile), time.Minute)
	f.check(err)
	f.o.turnSigner = signer
	coord, err := f.d.UpdateThread(*f.w.ParentThreadID, model.ThreadPatch{Driver: new("claude"), Model: new("claude-sonnet-4")})
	f.check(err)
	b := bindTestChannel(t, f.o, coord, "queue")
	policy := &model.ExecutionPolicy{RunnerBridge: f.id, SandboxMode: "bwrap", TurnIdentityAudience: "pipeline"}
	f.check(f.o.ConfigureChannel(project, b.ID, nil, nil, nil, false, policy))
	c, _ := f.connect("bound", 0)
	channelSend(t, f.o, coord, "channel")
	offer := f.read(c, "turn.offer")
	if offer["role"] != "coordinator" || offer["channel_bound"] != true {
		t.Fatal("channel permissions missing")
	}
	f.accept(c, offer)
	req := TaskRequest{Title: "Pipeline", Brief: "Write a file", Writer: ComparisonRuntime{Driver: "codex", Model: "gpt-5"}, Reviewer: ComparisonRuntime{Driver: "claude", Model: "claude-sonnet-4"}}
	task, err := f.o.CreateProjectTask(f.ctx, project, coord.ID, req)
	f.check(err)
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	waitIdle(t, f.o, coord.ID)
	if _, _, err = f.o.ForkCoordinator(f.ctx, coord.ID, "peer", ""); err == nil {
		t.Fatal("binding isolation lost on fork")
	}
	p, err := f.d.UpdateProject(project, model.ProjectPatch{WorktreeCopyPaths: &[]string{}, CheckCmd: new("true"), AllowPipelineChecks: new(true)})
	f.check(err)
	repo := p.WorkspacePath
	f.git(repo, "init", "-q", "-b", "main")
	f.git(repo, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-qm", "base")
	m := &worktree.Manager{}
	f.o.worktrees, f.o.branchWorktrees = m, m
	f.o.dirs.WorktreesDir = t.TempDir()
	task, err = f.o.MutateProjectTask(f.ctx, project, task.ID, "start", task.Revision)
	f.check(err)
	for range 2 {
		f.o.reconcileTask(f.ctx, *task)
		task, err = f.d.GetProjectTask(project, task.ID)
		f.check(err)
		if task.State == "blocked" {
			t.Fatal(task.BlockedReason)
		}
	}
	if task.WorkerThreadID == "" {
		t.Fatal("stage missing")
	}
	offer = f.read(c, "turn.offer")
	if offer["thread_id"] != task.WorkerThreadID || offer["pin_runtime"] != true || offer["exec_policy"].(wire)["runner_bridge"] != f.id || f.local.Load() != 0 {
		t.Fatal("stage escaped placement")
	}
	token, _ := offer["turn_identity_token"].(string)
	claims, err := identity.Verify(signer.Public(), token, "pipeline", time.Now())
	f.check(err)
	if claims.ThreadID != task.WorkerThreadID || claims.Role != "worker" || claims.ActorKind != "user" || claims.SenderID != "owner" || claims.BindingID != b.ID || claims.ConversationKind != "group" || claims.ConversationID != coord.ID {
		t.Fatal("lost pipeline principal")
	}
	f.accept(c, offer)
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	waitIdle(t, f.o, task.WorkerThreadID)
}

func TestRunnerPolicyHeartbeat(t *testing.T) {
	o, d, driver, s := heartbeatFixture(t)
	if _, err := d.UpdateProject(testProject, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{RunnerBridge: "isolated"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.RunSchedule(*s); err != nil {
		t.Fatal(err)
	}
	heartbeatFailure(t, d)
	r, err := o.RunSchedule(*s)
	if err != nil || r.State != "blocked" || !strings.Contains(r.Error, "runner_bridge") {
		t.Fatalf("heartbeat did not fail closed: %+v %v", r, err)
	}
	assertNoRun(t, driver)
}

func TestRunnerPolicySteerAndBusyAdmission(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	_, err := f.o.AssignBridge(f.w.ID, "")
	f.check(err)
	f.execPolicy = true
	f.drivers = []model.BridgeDriverCapability{
		{Name: "claude", LoggedIn: true, Models: []string{"example"}},
		{Name: "codex", LoggedIn: true, Models: []string{"alternate"}, Efforts: []string{"high"}},
	}
	c, _ := f.connect("policy", 0)
	_, err = f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{RunnerBridge: f.id}})
	f.check(err)
	submit := func(opts UserMessageOptions) error {
		_, err := f.o.SubmitUserMessageWithOptions(f.ctx, f.w.ID, opts)
		return err
	}
	f.check(submit(UserMessageOptions{Prompt: "original", Driver: "codex", Model: "alternate", Effort: new("high")}))
	first := f.read(c, "turn.offer")
	for _, opts := range []UserMessageOptions{{Driver: "absent"}, {Model: "absent"}, {Effort: new("absent")}} {
		opts.Prompt, opts.Mode = "unsupported", "queue"
		if err := submit(opts); err != ErrBridgeRuntime {
			t.Fatalf("busy admission: %v", err)
		}
	}
	queue, err := f.d.ListQueuedTurns(f.w.ID)
	f.check(err)
	if len(queue) != 1 {
		t.Fatal("invalid turn reached queue")
	}
	f.check(submit(UserMessageOptions{Mode: "steer", Prompt: "correction"}))
	next := f.read(c, "turn.offer")
	if first["turn_id"] == next["turn_id"] || next["prompt"] != "original\n\ncorrection" || next["driver"] != "codex" || next["model"] != "alternate" || next["effort"] != "high" {
		t.Fatalf("replacement lost prompt or runtime: %q %v %v %v", next["prompt"], next["driver"], next["model"], next["effort"])
	}
	f.o.mu.Lock()
	ids := slices.Clone(f.o.threads[f.w.ID].active.input.queueIDs)
	f.o.mu.Unlock()
	if len(ids) != 2 || ids[0] != queue[0].ID {
		t.Fatal("lost original queue reservation")
	}
	f.accept(c, next)
	f.send(c, wire{"type": "turn.finished", "turn_id": next["turn_id"]})
	waitIdle(t, f.o, f.w.ID)
	queue, err = f.d.ListQueuedTurns(f.w.ID)
	f.check(err)
	if len(queue) != 0 || f.local.Load() != 0 {
		t.Fatal("steer did not commit on runner")
	}
}

func TestRunnerPolicyComparisonRecovery(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.execPolicy = true
	c, _ := f.connect("policy", 0)
	_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{RunnerBridge: f.id}})
	f.check(err)
	w := model.Thread{ProjectID: f.w.ProjectID, ParentThreadID: f.w.ParentThreadID, Role: "worker", Driver: "claude", Model: "example", WorkspaceMode: "shared", Workdir: f.w.Workdir, AccessMode: model.AccessReadOnly, PinRuntime: true}
	workers := []model.Thread{w}
	g, err := f.d.CreateComparison(model.WorkerComparison{ProjectID: w.ProjectID, ParentThreadID: *w.ParentThreadID, Prompt: "review"}, workers)
	f.check(err)
	id := workers[0].ID
	_, err = f.d.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: id, ProjectID: w.ProjectID, Content: "review"})
	f.check(err)
	f.o.mu.Lock()
	err = f.o.recoverComparisonsLocked(w.ProjectID)
	active := f.o.threads[id] != nil && f.o.threads[id].active != nil
	f.o.mu.Unlock()
	f.check(err)
	if !active {
		t.Fatal("queued candidate marked terminal on restart")
	}
	current, err := f.d.GetComparison(g.ID, false)
	f.check(err)
	if current.Candidates[0].Status != "running" {
		t.Fatal("unexpected terminal candidate")
	}
	offer := f.read(c, "turn.offer")
	if offer["thread_id"] != id || f.local.Load() != 0 {
		t.Fatal("candidate escaped policy")
	}
	f.accept(c, offer)
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	waitIdle(t, f.o, id)
}

func TestRunnerPolicySandboxResume(t *testing.T) {
	for _, persist := range []bool{false, true} {
		f := newBridgeFixture(t, "runner")
		f.execPolicy, f.bwrap = true, true
		f.drivers = []model.BridgeDriverCapability{{Name: "claude", LoggedIn: true, Models: []string{"example"}, PersistentSession: persist}}
		c, _ := f.connect("policy", 0)
		_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{RunnerBridge: f.id, SandboxMode: "bwrap"}})
		f.check(err)
		_, err = f.d.UpdateThread(f.w.ID, model.ThreadPatch{RemoteSessionID: new("previous")})
		f.check(err)
		_, err = f.o.SubmitUserMessageWithOptions(f.ctx, f.w.ID, UserMessageOptions{Prompt: "continue"})
		f.check(err)
		offer := f.read(c, "turn.offer")
		want := ""
		if persist {
			want = "previous"
		}
		if offer["remote_session_id"] != want {
			t.Fatalf("persistent=%v got %v", persist, offer["remote_session_id"])
		}
		f.accept(c, offer)
		f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
		waitIdle(t, f.o, f.w.ID)
	}
}
