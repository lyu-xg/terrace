package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func standardLink(t *testing.T, store *db.Database, id string) {
	t.Helper()
	setInboundMode(t, store, id, "standard")
}

func setInboundMode(t *testing.T, store *db.Database, id, mode string) {
	t.Helper()
	link, err := store.GetFederationLink(id)
	if err != nil {
		t.Fatal(err)
	}
	link.InboundMode = mode
	if err := store.UpdateFederationLink(*link); err != nil {
		t.Fatal(err)
	}
}

func TestFederationSessionMode(t *testing.T) {
	for _, mode := range []string{"standard", "read_only", "trusted"} {
		for _, kind := range []string{"ask", "notify", "reply"} {
			t.Run(mode+"/"+kind, func(t *testing.T) {
				o, store, driver, e := remoteFixture(t)
				o.unrestrictedAgents = true
				session := "owner-session"
				if _, err := store.UpdateThread(e.LocalThreadID, model.ThreadPatch{RemoteSessionID: &session}); err != nil {
					t.Fatal(err)
				}
				setInboundMode(t, store, e.LinkID, mode)
				if kind == "reply" {
					e.State = "sent_awaiting_reply"
					e.ExpiresAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
					if _, err := store.CreateFederationExchange(e); err != nil {
						t.Fatal(err)
					}
				}
				e.Kind = kind
				if err := o.ReceiveFederation(t.Context(), e); err != nil {
					t.Fatal(err)
				}
				run := receive(t, driver.runs)
				req := run.request
				cause := o.LiveMessage(e.LocalThreadID).Cause
				if !cause.IsExternal() || cause.ExternalTrusted != (mode == "trusted") || cause.ExternalReadOnly != (mode == "read_only") ||
					cause.ExternalLinkID != e.LinkID || cause.ExternalExchangeID != e.ID {
					t.Fatalf("wrong remote cause: %+v", cause)
				}
				if req.UnrestrictedMode != (mode == "trusted") || req.FederationTools || !strings.Contains(req.Prompt, "Kind: "+kind) {
					t.Fatal("missing external restrictions or provenance")
				}
				want := "fake-session"
				if mode == "read_only" {
					want = session
					if !req.ExternalReadOnly || req.RemoteSessionID != "" || len(req.ExtraDirs) != 0 {
						t.Fatal("read-only turn inherited owner access")
					}
				} else if req.ExternalReadOnly || req.RemoteSessionID != session {
					t.Fatal("standard turn lost the owner session")
				}
				run.finish <- "Reviewed"
				waitIdle(t, o, e.LocalThreadID)
				current, err := store.GetThread(e.LocalThreadID)
				if err != nil || current.RemoteSessionID != want {
					t.Fatalf("saved session: %+v, %v", current, err)
				}
			})
		}
	}
}

func TestFederationSteerBoundaries(t *testing.T) {
	thread := &model.Thread{Role: "coordinator"}
	turn := &activeTurn{live: &model.Message{}, driver: &testDriver{}, input: turnInput{senderRole: "user"}}
	state := &threadState{active: turn}
	cause := model.NewRoutingCause().WithExternalOrigin("federation:peer/research")
	msg := &model.Message{Role: model.RoleRemotePeerNotify, Cause: cause}
	if !canSteerFederation(thread, state, msg) {
		t.Fatal("standard notification should steer owner work")
	}
	cause.ExternalReadOnly = true
	if canSteerFederation(thread, state, msg) {
		t.Fatal("read-only input reached the running owner turn")
	}
	cause.ExternalReadOnly = false
	for _, active := range []turnInput{
		{senderRole: model.RoleRemotePeerRequest, cause: cause},
		{senderRole: "user", approvalReply: true},
		{senderRole: "user", hiddenContext: dailyBrief},
		{senderRole: "user", peer: &model.PeerDelivery{}},
		{senderRole: "user", origin: &model.ChannelOrigin{}},
	} {
		turn.input = active
		if canSteerFederation(thread, state, msg) {
			t.Fatalf("unexpected steer into %+v", active)
		}
	}
}

func TestFederationRestrictedRestart(t *testing.T) {
	for _, unrestricted := range []bool{false, true} {
		o, store, driver, e := remoteFixture(t)
		standardLink(t, store, e.LinkID)
		o.unrestrictedAgents = unrestricted
		called := false
		driver.steer = func(context.Context, string, string) (bool, error) {
			called = true
			return false, nil
		}
		userSend(t, o, e.LocalThreadID, "Owner work", "auto", "started")
		receive(t, driver.runs)
		e.Kind = "notify"
		if err := o.ReceiveFederation(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		restart := receive(t, driver.runs)
		req := restart.request
		if called == unrestricted || req.RemoteSessionID != "fake-session" || req.UnrestrictedMode || req.FederationTools ||
			!strings.Contains(req.Prompt, "[Remote Peer Metadata") || !strings.Contains(req.Prompt, "Kind: notify") ||
			!strings.Contains(req.Prompt, "Owner work") || strings.Contains(req.Prompt, "[New instruction") {
			t.Fatalf("unsafe restart, unrestricted=%t, native=%t, prompt=%q", unrestricted, called, req.Prompt)
		}
		restart.finish <- "Received"
		waitIdle(t, o, e.LocalThreadID)
	}
}

func TestFederationDetachedSteer(t *testing.T) {
	for _, action := range []string{"deliver", "revoke", "downgrade", "restart", "owner"} {
		t.Run(action, func(t *testing.T) {
			o, store, _, e := remoteFixture(t)
			standardLink(t, store, e.LinkID)
			thread, err := store.GetThread(e.LocalThreadID)
			if err != nil {
				t.Fatal(err)
			}
			_, id, files := detachedFixtureFiles(t)
			record := model.DetachedTurn{MessageID: id, ThreadID: thread.ID, NativeSteer: true,
				ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: "{}"}
			live, _, err := store.CreateDetachedMessage(model.Message{
				ID: id, ThreadID: thread.ID, Role: "assistant", Status: "streaming", Cause: model.NewRoutingCause(),
				Content: "Owner draft",
			}, record, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			d := &detachedTurn{started: true, record: record, files: files, snapshot: detachedState{
				Driver: thread.Driver, Model: thread.Model, Effort: thread.Effort, Restricted: true, SenderRole: "user", Cause: live.Cause,
			}}
			live.WaitedMS = 200
			d.snapshot.Clock = live.WorkClock
			if action == "restart" {
				d.snapshot.Model = "previous-model"
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			turn := &activeTurn{input: turnInput{senderRole: "user", cause: live.Cause}, live: live, recorded: true, detached: d,
				ctx: ctx, cancel: cancel, done: make(chan struct{})}
			o.mu.Lock()
			state := o.stateLocked(thread.ID)
			state.active = turn
			o.mu.Unlock()
			defer func() {
				o.mu.Lock()
				delete(o.threads, thread.ID)
				o.mu.Unlock()
			}()
			if action == "owner" {
				o.unrestrictedAgents = true
				userSend(t, o, thread.ID, "Resume locally", "steer", "steered")
				if turn.reason != "steer" || len(state.steers) != 1 || d.snapshot.NativeID != "" {
					t.Fatal("restricted local snapshot did not schedule an owner restart")
				}
				item, err := store.GetQueuedTurn(thread.ID, state.steers[0])
				if err != nil || item == nil || item.Cause == nil || item.Cause.SameCause(live.Cause) || item.Cause.RestrictsUnrestricted() {
					t.Fatalf("expected fresh owner cause: %+v, %v", item, err)
				}
				return
			}
			e.Kind = "notify"
			if err = o.ReceiveFederation(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			if action == "restart" {
				if turn.reason != "steer" || len(state.steers) != 1 || d.snapshot.NativeID != "" {
					t.Fatal("model change did not schedule a restart")
				}
				old, err := store.GetThreadMessage(thread.ID, id)
				if err != nil {
					t.Fatal(err)
				}
				if old.Cause.IsExternal() || turn.input.cause.IsExternal() || d.snapshot.Cause.IsExternal() {
					t.Error("undelivered steer changed the interrupted owner's cause")
				}
				// The remote steer is now invalid. Its discard must let the next
				// local input run and consume the persisted continuation.
				setInboundMode(t, store, e.LinkID, "read_only")
				userSend(t, o, thread.ID, "Local follow-up", "queue", "queued")
				o.runner, o.launchDetached = exitingSupervisor(t), true
				o.completeTurn(*thread, state, turn, &turnStream{}, context.Canceled)
				waitIdle(t, o, thread.ID)
				if q, err := store.ListQueuedTurns(thread.ID); err != nil || len(q) != 0 {
					t.Fatalf("stalled FIFO: %+v %v", q, err)
				}
				if next, err := store.ListDetachedContinuations(); err != nil || len(next) != 0 {
					t.Fatalf("stale continuation: %+v %v", next, err)
				}
				rows, err := store.ListMessages(thread.ID, 2)
				if err != nil || len(rows) != 2 || rows[0].Content != "Local follow-up" || rows[1].Role != "assistant" || rows[1].Cause.IsExternal() || rows[1].Status != "done" {
					t.Fatalf("local follow-up: %+v %v", rows, err)
				}
				return
			}
			var saved detachedState
			if err = json.Unmarshal([]byte(d.record.State), &saved); err != nil || !saved.Cause.IsExternal() || saved.NativeID == "" {
				t.Fatalf("missing persisted cause: %+v %v", saved, err)
			}
			path := filepath.Join(files.ControlPath(), "steer-"+saved.NativeID)
			body, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(body), "[Untrusted Remote Message") {
				t.Fatalf("detached control: %s %v", body, err)
			}
			switch action {
			case "downgrade":
				setInboundMode(t, store, e.LinkID, "read_only")
			case "revoke":
				if err := store.RevokeFederationLink(e.LinkID, "owner"); err != nil {
					t.Fatal(err)
				}
			}
			o.mu.Lock()
			err = o.checkpointDetachedLocked(*thread, turn, runner.Record{Seq: 1, Steer: &runner.SteerResult{ID: saved.NativeID, Delivered: true}}, 1)
			if err == nil {
				err = o.checkpointDetachedLocked(*thread, turn, runner.Record{Seq: 2, Event: &model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "new-session"}}}, 2)
			}
			o.mu.Unlock()
			if err != nil || d.snapshot.NativeID != "" {
				t.Fatalf("detached receipt failed: %v", err)
			}
			rows, err := store.ListDetachedTurns()
			if err != nil || len(rows) != 1 || rows[0].State != d.record.State {
				t.Fatalf("detached record mismatch: %+v %v", rows, err)
			}
			var persisted detachedState
			if err := json.Unmarshal([]byte(rows[0].State), &persisted); err != nil {
				t.Fatal(err)
			}
			wantClock, wantContent := model.WorkClock{WaitedMS: 200}, "Owner draft"
			var wantPrefix []string
			if action == "deliver" {
				wantClock, wantContent, wantPrefix = model.WorkClock{}, "", []string{"Owner draft"}
			}
			for _, snapshot := range []detachedState{persisted, d.snapshot} {
				if snapshot.NativeID != "" || snapshot.Clock != wantClock || !slices.Equal(snapshot.TranscriptPrefix, wantPrefix) {
					t.Fatalf("snapshot after %s: %+v", action, snapshot)
				}
			}
			if turn.live.Content != wantContent || turn.live.WorkClock != wantClock || !slices.Equal(turn.transcriptPrefix, wantPrefix) {
				t.Fatalf("unexpected live split after %s: %+v", action, turn.live)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("steer file remained after receipt")
			}
			current, err := store.GetThread(thread.ID)
			if err != nil || current.RemoteSessionID != "new-session" {
				t.Fatalf("detached session: %+v %v", current, err)
			}
			if action == "deliver" {
				done := model.DriverEvent{Type: "done", Data: map[string]any{"response": "Owner draft\n\nUpdated answer"}}
				o.mu.Lock()
				err = o.checkpointDetachedLocked(*thread, turn, runner.Record{Seq: 3, Event: &done}, 3)
				o.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				o.completeTurn(*thread, state, turn, &turnStream{finalReply: d.snapshot.FinalReply}, nil)
				row, err := store.GetThreadMessage(thread.ID, id)
				if err != nil || row.Content != "Updated answer" {
					t.Fatalf("detached reply repeated the draft: %+v %v", row, err)
				}
				current, err = store.GetThread(thread.ID)
				if err != nil || current.LastSummary != "Updated answer" {
					t.Fatalf("detached summary repeated the draft: %+v %v", current, err)
				}
			}
		})
	}
}

func TestFederationOwnerSteer(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		unrestricted, scheduled bool
	}{
		{"native", false, false},
		{"restart", true, false},
		{"scheduled", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, store, driver, e := remoteFixture(t)
			o.unrestrictedAgents = tc.unrestricted
			standardLink(t, store, e.LinkID)
			native := false
			driver.steer = func(context.Context, string, string) (bool, error) {
				native = true
				return true, nil
			}
			if tc.scheduled {
				_, err := o.submit(t.Context(), e.LocalThreadID, turnInput{senderRole: "user", prompt: "Scheduled task", cause: model.NewRoutingCause().WithApprovalFloor(model.ApprovalFloorScheduled)}, "queue")
				if err != nil {
					t.Fatal(err)
				}
			} else if err := o.ReceiveFederation(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			first := receive(t, driver.runs)
			old := o.LiveMessage(e.LocalThreadID)
			if first.request.UnrestrictedMode || !old.Cause.RestrictsUnrestricted() {
				t.Fatal(old.Cause)
			}
			userSend(t, o, e.LocalThreadID, "Owner task", "steer", "steered")
			if !tc.unrestricted {
				if !native || !old.Cause.SameCause(o.LiveMessage(e.LocalThreadID).Cause) {
					t.Fatal("expected native steer retaining remote cause")
				}
				assertNoRun(t, driver)
				return
			}
			if native {
				t.Fatal("steered restricted process")
			}
			next := receive(t, driver.runs)
			live := o.LiveMessage(e.LocalThreadID)
			if !next.request.UnrestrictedMode || live.ID == old.ID || live.Cause == nil || live.Cause.IsExternal() || live.Cause.ApprovalFloor != "" ||
				live.Cause.RootID == old.Cause.RootID || !strings.Contains(next.request.Prompt, "Owner task") {
				t.Fatalf("expected fresh owner turn: %+v", live.Cause)
			}
			checkUnrestrictedWorker(t, o, driver, e.LocalThreadID, live.Cause)
		})
	}
}

func checkUnrestrictedWorker(t *testing.T, o *Orchestrator, driver *testDriver, id string, cause *model.RoutingCause) {
	t.Helper()
	toolCall(t, o, id, "coordinator", "spawn_worker_thread", map[string]any{"title": "Research", "brief": "Check project status", "workspace_mode": "shared"})
	work := receive(t, driver.runs)
	worker := o.LiveMessage(work.request.ThreadID)
	if work.request.Role != "worker" || !work.request.UnrestrictedMode || !worker.Cause.SameCause(cause) {
		t.Fatalf("worker lost permissions or cause: %+v", worker.Cause)
	}
}

func TestFederationTrustedWorkerAndSteer(t *testing.T) {
	for _, kind := range []string{"ask", "notify"} {
		t.Run(kind, func(t *testing.T) {
			o, store, driver, e := remoteFixture(t)
			o.unrestrictedAgents = true
			setInboundMode(t, store, e.LinkID, "trusted")
			mode := model.ApprovalModeAutoAll
			if _, err := o.UpdateProjectSettings(testProject, model.ProjectPatch{ApprovalMode: &mode}); err != nil {
				t.Fatal(err)
			}
			var prompt string
			driver.steer = func(_ context.Context, _ string, p string) (bool, error) { prompt = p; return true, nil }
			e.Kind = kind
			if kind == "notify" {
				userSend(t, o, e.LocalThreadID, "Owner work", "auto", "started")
				if !receive(t, driver.runs).request.UnrestrictedMode {
					t.Fatal("restricted owner")
				}
			}
			if err := o.ReceiveFederation(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			if kind == "ask" {
				in := receive(t, driver.runs)
				if !in.request.UnrestrictedMode || in.request.ExternalReadOnly {
					t.Fatal("restricted trusted ask")
				}
				prompt = in.request.Prompt
			}
			cause := o.LiveMessage(e.LocalThreadID).Cause
			if !cause.IsExternal() || !cause.ExternalTrusted || cause.ExternalReadOnly || cause.ExternalExchangeID != e.ID || !strings.Contains(prompt, "[Trusted Remote Message") {
				t.Fatalf("missing trusted metadata: %+v", cause)
			}
			result := toolCall(t, o, e.LocalThreadID, "coordinator", "request_approval", map[string]any{"category": "git_push", "target": "origin release", "action": "Push release", "risk": "high"})
			if result["decision"] != "approved" {
				t.Fatal(result)
			}
			checkUnrestrictedWorker(t, o, driver, e.LocalThreadID, cause)
		})
	}
}

func TestFederationPromoteQueuedSteer(t *testing.T) {
	for _, tc := range []struct {
		active, kind, mode string
	}{
		{"ask", "notify", "standard"},
		{"ask", "reply", "standard"},
		{"ask", "ask", "standard"},
		{"owner", "ask", "standard"},
		{"peer", "notify", "standard"},
		{"owner", "notify", "read_only"},
		{"ask", "notify", "read_only"},
	} {
		t.Run(tc.active+"/"+tc.kind+"/"+tc.mode, func(t *testing.T) {
			o, store, driver, e := remoteFixture(t)
			standardLink(t, store, e.LinkID)
			driver.steer = func(context.Context, string, string) (bool, error) {
				t.Fatal("ineligible promotion reached native steer")
				return false, nil
			}
			id := e.LocalThreadID
			if tc.active == "ask" {
				if err := o.ReceiveFederation(t.Context(), e); err != nil {
					t.Fatal(err)
				}
			} else if tc.active == "peer" {
				_, asker, err := store.CreateProject(model.Project{Name: "Asker", WorkspacePath: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				target, err := store.GetThread(id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := sendQuestion(o, asker, target); err != nil {
					t.Fatal(err)
				}
			} else {
				userSend(t, o, id, "Owner work", "auto", "started")
			}
			receive(t, driver.runs)
			old := o.LiveMessage(id)
			setInboundMode(t, store, e.LinkID, tc.mode)
			next := e
			next.ID, next.RootCorrelationID = "second", "second-root"
			if tc.kind == "reply" {
				next.State = "sent_awaiting_reply"
				next.ExpiresAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
				if _, err := store.CreateFederationExchange(next); err != nil {
					t.Fatal(err)
				}
			}
			next.Kind = tc.kind
			msg, err := store.ReceiveFederationMessage(next)
			if err != nil || msg == nil {
				t.Fatalf("queue input: %v", err)
			}
			if _, err := o.UpdateQueuedItem(t.Context(), id, msg.ID, "changed"); err != ErrQueueNotFound {
				t.Fatalf("remote edit: %v", err)
			}
			if _, err := o.DeleteQueuedItem(t.Context(), id, msg.ID); err != ErrQueueNotFound {
				t.Fatalf("remote delete: %v", err)
			}
			res, err := o.PromoteQueuedItemToSteer(t.Context(), id, msg.ID)
			if err != nil || res["action"] != "steered" {
				t.Fatalf("promotion: %v %v", res, err)
			}
			run := receive(t, driver.runs)
			live := o.LiveMessage(id)
			if live.ID == old.ID || !msg.Cause.SameCause(live.Cause) || run.request.ExternalReadOnly != (tc.mode == "read_only") {
				t.Fatalf("wrong replacement turn: %+v", live.Cause)
			}
			saved, err := store.GetThreadMessage(id, old.ID)
			if err != nil || saved == nil || !old.Cause.SameCause(saved.Cause) {
				t.Fatalf("interrupted assistant lost its original cause: %+v %v", saved, err)
			}
			if tc.active == "ask" {
				exchange, err := store.GetFederationExchange(e.PeerID, e.ID)
				if err != nil || exchange.State != "failed" {
					t.Fatalf("interrupted ask: %+v %v", exchange, err)
				}
			}
			wantOpen := 0
			if tc.kind == "ask" {
				wantOpen = 1
			}
			if count, err := store.CountOpenFederationExchanges(e.LinkID); err != nil || count != wantOpen {
				t.Fatalf("open asks: %d, want %d, %v", count, wantOpen, err)
			}
			if tc.active == "peer" {
				if strings.Contains(run.request.Prompt, "Which version ships?") || strings.Contains(run.request.Prompt, "Preparing results") {
					t.Fatal("remote steer received private peer context")
				}
				run.finish <- "Received"
				retry := receive(t, driver.runs)
				if retry.request.ThreadID != id || !old.Cause.SameCause(o.LiveMessage(id).Cause) {
					t.Fatal("peer retry lost its original cause")
				}
				retry.finish <- "Version 2"
				receive(t, driver.runs).finish <- "Received"
			} else {
				run.finish <- "Received"
			}
			waitIdle(t, o, id)
		})
	}
}

func TestReadOnlyWorkerOwnerSteer(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	o.unrestrictedAgents = true
	mode := model.AccessReadOnly
	worker, err := store.UpdateThread(testWorker, model.ThreadPatch{AccessMode: &mode})
	if err != nil || !worker.ReadOnly() {
		t.Fatalf("read-only worker: %v", err)
	}
	native := false
	driver.steer = func(context.Context, string, string) (bool, error) {
		native = true
		return true, nil
	}
	cause := model.NewRoutingCause().WithApprovalFloor(model.ApprovalFloorScheduled)
	if _, err := o.submit(t.Context(), testWorker, turnInput{senderRole: "user", prompt: "Inspect project", cause: cause}, "queue"); err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	if !run.request.ReadOnly || run.request.UnrestrictedMode {
		t.Fatal("worker started without read-only enforcement")
	}
	userSend(t, o, testWorker, "Check the docs", "steer", "steered")
	if !native || !cause.SameCause(o.LiveMessage(testWorker).Cause) {
		t.Fatal("read-only steer restarted or lost its approval floor")
	}
	assertNoRun(t, driver)
	run.finish <- "Checked"
	waitIdle(t, o, testWorker)
}
