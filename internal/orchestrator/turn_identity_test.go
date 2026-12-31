package orchestrator

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/model"
)

func setupTurnIdentity(t *testing.T, o *Orchestrator, d *db.Database) {
	t.Helper()
	dir := t.TempDir()
	s, err := identity.Open(filepath.Join(dir, identity.KeyFile), filepath.Join(dir, identity.PubFile), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	o.turnSigner = s
	if _, err = d.UpdateProject(testProject, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{TurnIdentityAudience: "example"}}); err != nil {
		t.Fatal(err)
	}
}

func checkedIdentity(t *testing.T, o *Orchestrator, req model.TurnRequest) identity.Claims {
	t.Helper()
	c, err := identity.Verify(o.turnSigner.Public(), req.TurnIdentityToken, "example", time.Now())
	if err != nil || c.Role != req.Role || c.ThreadID != req.ThreadID || c.ProjectID != testProject || c.TurnID == "" {
		t.Fatal("bad identity", err)
	}
	return c
}

func TestTurnIdentityDelegation(t *testing.T) {
	for _, kind := range []string{"direct", "group"} {
		t.Run(kind, func(t *testing.T) {
			o, d, driver, coord, _, path := peerFixture(t)
			setupTurnIdentity(t, o, d)
			b, err := o.BindChannel(model.ChannelBinding{ProjectID: testProject, ThreadID: coord.ID, AdapterID: "mock", ConversationID: coord.ID, ConversationKind: kind, RunningMode: "queue", OwnerIDs: []string{"owner"}}, true)
			if err != nil {
				t.Fatal(err)
			}
			e := chatEvent(coord, "initial")
			e.Conversation.Kind = kind
			e.Topic = model.ChannelTopic{}
			e.Sender = model.ChannelSender{ID: "member", Tenant: "internal", StableID: "stable", StableIDType: "user_id", Role: "owner"}
			if _, err = o.ReceiveChannelEvent(t.Context(), "mock", e); err != nil {
				t.Fatal(err)
			}
			parent := receive(t, driver.runs)
			want := identity.Principal{BindingID: b.ID, ConversationID: coord.ID, ConversationKind: kind, SenderID: "member", SenderRole: "member", StableID: "stable", StableIDType: "user_id"}
			c := checkedIdentity(t, o, parent.request)
			if c.ActorKind != "user" || c.Principal != want {
				t.Fatal("incorrect channel principal")
			}
			if _, err := peerTool(o, coord, "spawn_worker_thread", map[string]any{"title": "Check", "brief": "First", "workspace_mode": "shared"}); err != nil {
				t.Fatal(err)
			}
			worker := receive(t, driver.runs)
			child := checkedIdentity(t, o, worker.request)
			if child.ActorKind != "user" || child.Principal != want || child.JTI == c.JTI || child.Role != "worker" {
				t.Fatal("incorrect child identity")
			}
			if _, err := peerTool(o, coord, "message_worker_thread", map[string]any{"thread_id": worker.request.ThreadID, "message": "Queued", "mode": "queue"}); err != nil {
				t.Fatal(err)
			}
			stopHandoffRunner(t, o)
			reopened, err := db.Open(path, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reopened.Close() })
			if err = reopened.ResetRunningThreadsOnBoot(); err != nil {
				t.Fatal(err)
			}
			next, runs := handoffRunner(t, reopened)
			next.turnSigner = o.turnSigner
			if err = next.StartHubServer(); err != nil {
				t.Fatal(err)
			}
			resumed := receive(t, runs.runs)
			r := checkedIdentity(t, next, resumed.request)
			if r.ThreadID != child.ThreadID || r.Principal != want || r.JTI == child.JTI || !strings.Contains(resumed.request.Prompt, "Queued") {
				t.Fatal("lost queued worker identity")
			}
			resumed.finish <- "Done"
			waitIdle(t, next, child.ThreadID)
		})
	}
}

func TestTurnIdentityService(t *testing.T) {
	o, d, driver, s := heartbeatFixture(t)
	setupTurnIdentity(t, o, d)
	heartbeatFailure(t, d)
	if _, err := o.RunSchedule(*s); err != nil {
		t.Fatal(err)
	}
	hb := receive(t, driver.runs)
	if c := checkedIdentity(t, o, hb.request); c.ActorKind != "service" || c.Principal != (identity.Principal{}) {
		t.Fatal("heartbeat identity")
	}
	hb.finish <- "HEARTBEAT_OK"
	waitIdle(t, o, hb.request.ThreadID)
	origin := &model.ChannelOrigin{Source: &model.ChannelSource{Sender: model.ChannelSender{ID: "owner", Role: "owner"}}}
	for _, in := range []turnInput{
		{}, {origin: origin, senderRole: "channel_decision"}, {origin: origin, scheduled: model.ScheduledBrief}, {origin: origin, peer: &model.PeerDelivery{}},
		{origin: origin, cause: &model.RoutingCause{ExternalOrigin: "remote"}},
		{origin: origin, cause: &model.RoutingCause{ExternalReadOnly: true}},
		{senderRole: "worker_report", cause: &model.RoutingCause{Principal: &identity.Principal{SenderID: "owner"}}},
	} {
		req := model.TurnRequest{Role: "coordinator", ThreadID: "thread", ProjectID: testProject, ExecPolicy: hb.request.ExecPolicy}
		if err := o.signTurn(&req, "turn", in); err != nil {
			t.Fatal(err)
		}
		c := checkedIdentity(t, o, req)
		if c.ActorKind != "service" || c.Principal != (identity.Principal{}) {
			t.Fatal("service impersonation")
		}
	}
}

func TestTurnIdentityOldBridge(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.execPolicy = true
	f.connect("policy", 0)
	for _, selector := range []string{"", f.id} {
		_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{TurnIdentityAudience: "example", RunnerBridge: selector}})
		f.check(err)
		if _, err := f.o.AssignBridge(f.w.ID, f.id); err == nil || !strings.Contains(err.Error(), "turn_identity") {
			t.Fatal("old bridge accepted at assignment", err)
		}
		_, err = f.o.SubmitUserMessageWithOptions(f.ctx, f.w.ID, UserMessageOptions{Prompt: "hold"})
		if err == nil || !strings.Contains(err.Error(), "turn_identity") || f.local.Load() != 0 {
			t.Fatal("old bridge admitted", err)
		}
	}
}

func TestTurnIdentityRejectRedaction(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.execPolicy, f.turnIdentity = true, true
	dir := t.TempDir()
	signer, err := identity.Open(filepath.Join(dir, identity.KeyFile), filepath.Join(dir, identity.PubFile), time.Minute)
	f.check(err)
	f.o.turnSigner = signer
	_, err = f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{ExecPolicy: &model.ExecutionPolicy{TurnIdentityAudience: "example"}})
	f.check(err)
	c, welcome := f.connect("policy", 0)
	offer, done := f.offer(c)
	token, _ := offer["turn_identity_token"].(string)
	_, err = identity.Verify(signer.Public(), token, "example", time.Now())
	f.check(err)
	reason := "denied\n" + token + " " + offer["mcp_token"].(string) + " " + welcome["session_token"].(string) + " end"
	f.send(c, wire{"type": "turn.reject", "turn_id": offer["turn_id"], "reason": reason})
	f.wait(done)
	w, err := f.d.GetThread(f.w.ID)
	f.check(err)
	if w.RuntimeNotice == nil || w.RuntimeNotice.Reason != "Waiting for bridge Example: offer rejected: denied [redacted] [redacted] [redacted] end" {
		t.Fatal("expected sanitized rejection in runtime notice")
	}
}

func TestTurnIdentitySteer(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	driver.steer = func(context.Context, string, string) (bool, error) {
		t.Error("native steer reused credentials")
		return true, nil
	}
	userSend(t, o, c.ID, "before", "auto", "started")
	before := receive(t, driver.runs)
	if before.request.TurnIdentityToken != "" {
		t.Fatal("signed by default")
	}
	before.finish <- "Done"
	waitIdle(t, o, c.ID)
	setupTurnIdentity(t, o, d)
	submit := func(subject, mode string) identity.Claims {
		t.Helper()
		if _, err := o.SubmitUserMessageWithOptions(t.Context(), c.ID, UserMessageOptions{Prompt: "test", AuthorLabel: "owner", SSOSubject: subject, Mode: mode}); err != nil {
			t.Fatal(err)
		}
		run := receive(t, driver.runs)
		return checkedIdentity(t, o, run.request)
	}
	first := submit("subject", "auto")
	next := submit("", "steer")
	if first.Principal != (identity.Principal{SenderID: "subject"}) || first.ActorKind != "user" || next.ActorKind != "service" || next.SenderID != "" || next.JTI == first.JTI || next.TurnID == first.TurnID {
		t.Fatal("steer reused prior subject or token")
	}
	if _, err := peerTool(o, c, "spawn_worker_thread", map[string]any{"title": "Check", "brief": "First", "workspace_mode": "shared"}); err != nil {
		t.Fatal(err)
	}
	child := checkedIdentity(t, o, receive(t, driver.runs).request)
	if child.ActorKind != "service" || child.Principal != (identity.Principal{}) {
		t.Fatal("service child inherited user")
	}
}
