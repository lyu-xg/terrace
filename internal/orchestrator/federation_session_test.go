package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func standardLink(t *testing.T, store *db.Database, id string) {
	t.Helper()
	link, err := store.GetFederationLink(id)
	if err != nil {
		t.Fatal(err)
	}
	link.InboundMode = "standard"
	if err := store.UpdateFederationLink(*link); err != nil {
		t.Fatal(err)
	}
}

func TestFederationSessionMode(t *testing.T) {
	for _, mode := range []string{"standard", "read_only"} {
		for _, kind := range []string{"ask", "notify", "reply"} {
			t.Run(mode+"/"+kind, func(t *testing.T) {
				o, store, driver, e := remoteFixture(t)
				o.unrestrictedAgents = true
				session := "owner-session"
				if _, err := store.UpdateThread(e.LocalThreadID, model.ThreadPatch{RemoteSessionID: &session}); err != nil {
					t.Fatal(err)
				}
				if mode == "standard" {
					standardLink(t, store, e.LinkID)
				}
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
				if req.UnrestrictedMode || req.FederationTools || !strings.Contains(req.Prompt, "Kind: "+kind) {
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
	for _, revoke := range []bool{false, true} {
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
		}, record, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		d := &detachedTurn{started: true, record: record, files: files, snapshot: detachedState{
			Driver: thread.Driver, Model: thread.Model, Effort: thread.Effort, Restricted: true, SenderRole: "user", Cause: live.Cause,
		}}
		turn := &activeTurn{input: turnInput{senderRole: "user", cause: live.Cause}, live: live, recorded: true, detached: d}
		o.mu.Lock()
		o.stateLocked(thread.ID).active = turn
		o.mu.Unlock()
		defer func() {
			o.mu.Lock()
			delete(o.threads, thread.ID)
			o.mu.Unlock()
		}()
		e.Kind = "notify"
		if err = o.ReceiveFederation(t.Context(), e); err != nil {
			t.Fatal(err)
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
		if revoke {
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
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("steer file remained after receipt")
		}
		current, err := store.GetThread(thread.ID)
		if err != nil || current.RemoteSessionID != "new-session" {
			t.Fatalf("detached session: %+v %v", current, err)
		}
	}
}
