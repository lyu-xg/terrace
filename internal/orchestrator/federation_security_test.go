package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

func remoteFixture(t *testing.T) (*Orchestrator, *db.Database, *testDriver, model.FederationExchange) {
	t.Helper()
	o, store, driver, _ := handoffFixture(t)
	coordinator, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	id, err := federation.LoadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateFederationPeer(model.FederationPeer{Slug: "bob", InstanceID: id.InstanceID(), PublicKeyB64: id.PublicKeyBase64(), EndpointURL: "https://host.example/bob", State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	l, err := store.CreateFederationLink(model.FederationLink{PeerID: p.ID, ProjectID: testProject, ThreadID: coordinator.ID, LocalAlias: "research-collab", RemoteAlias: "research-collab"})
	if err != nil {
		t.Fatal(err)
	}
	o.StartFederation(store, "inst_1000000000000000", func(context.Context, model.FederationPeer, model.FederationLink, model.FederationExchange) error {
		t.Error("unexpected delivery")
		return errors.New("unexpected delivery")
	})
	return o, store, driver, model.FederationExchange{ID: "ask", LinkID: l.ID, PeerID: p.ID, LocalThreadID: l.ThreadID, RootCorrelationID: "root", Hop: 1, MaxHops: 3, Kind: "ask", PayloadBody: "Question"}
}

func checkRemotePolicies(t *testing.T, result any, outbound, reply string) {
	t.Helper()
	peers := result.(map[string]any)["peers"].([]map[string]any)
	if len(peers) != 1 || peers[0]["outbound_policy"] != outbound || peers[0]["reply_policy"] != reply {
		t.Fatalf("want outbound_policy %q and reply_policy %q, got %v", outbound, reply, peers)
	}
}

func TestFederationListRemotePeerPolicies(t *testing.T) {
	o, store, driver, ask := remoteFixture(t)
	coord, err := store.GetThread(ask.LocalThreadID)
	if err != nil {
		t.Fatal(err)
	}
	list := func() any {
		t.Helper()
		result, err := peerTool(o, coord, "list_remote_peers", nil)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	checkRemotePolicies(t, list(), "require_approval", "require_approval")
	if _, err := o.UpdateProjectSettings(coord.ProjectID, model.ProjectPatch{ApprovalMode: new(model.ApprovalModeAutoAll)}); err != nil {
		t.Fatal(err)
	}
	checkRemotePolicies(t, list(), "auto_all", "auto_all")
	if _, err := o.UpdateProjectSettings(coord.ProjectID, model.ProjectPatch{ApprovalMode: new(model.ApprovalModeStandard)}); err != nil {
		t.Fatal(err)
	}
	link, err := store.GetFederationLink(ask.LinkID)
	if err != nil {
		t.Fatal(err)
	}
	link.ReplyPolicy = "auto_allow_replies"
	if err := store.UpdateFederationLink(*link); err != nil {
		t.Fatal(err)
	}
	checkRemotePolicies(t, list(), "require_approval", "auto_allow_replies")
	link.InboundMode, link.ReplyPolicy = "trusted", "auto_allow_all"
	if err := store.UpdateFederationLink(*link); err != nil {
		t.Fatal(err)
	}
	trusted := list()
	checkRemotePolicies(t, trusted, "auto_allow_all", "auto_allow_all")
	if trusted.(map[string]any)["peers"].([]map[string]any)[0]["inbound_mode"] != "trusted" {
		t.Fatal(trusted)
	}
	link.ReplyPolicy = "auto_allow_replies"
	allow := true
	actor := model.ApprovalActor{Name: "Reviewer", Subject: "sso:fixture", FederationEnabled: true}
	link.InboundMode = "standard"
	if err := store.UpdateFederationLinkWithPolicy(*link, &allow, actor); err != nil {
		t.Fatal(err)
	}
	checkRemotePolicies(t, list(), "allow_ordinary_text", "auto_allow_replies")

	if err := o.ReceiveFederation(t.Context(), ask); err != nil {
		t.Fatal(err)
	}
	receive(t, driver.runs)
	// External turns cannot enumerate peers. Check the effective policies
	// behind the dispatch guard while this incoming ask is active.
	if _, err := peerTool(o, coord, "list_remote_peers", nil); !errors.Is(err, errExternalRestricted) {
		t.Fatalf("external list_remote_peers: %v", err)
	}
	id := mcp.Identity{ProjectID: coord.ProjectID, ThreadID: coord.ID, Role: coord.Role}
	result, err := o.remoteTool(t.Context(), id, "list_remote_peers", nil)
	if err != nil {
		t.Fatal(err)
	}
	checkRemotePolicies(t, result, "require_approval", "auto_allow_replies")
	if _, err := o.CancelThread(t.Context(), coord.ID); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, coord.ID)
}

func TestFederationChannelApprovalFloor(t *testing.T) {
	for _, cards := range []bool{false, true} {
		t.Run(map[bool]string{false: "headless", true: "interactive"}[cards], func(t *testing.T) {
			o, store, driver, exchange := remoteFixture(t)
			o.approvalCards = cards
			coord, err := store.GetThread(exchange.LocalThreadID)
			if err != nil {
				t.Fatal(err)
			}
			link, err := store.GetFederationLink(exchange.LinkID)
			if err != nil {
				t.Fatal(err)
			}
			link.ReplyPolicy = "auto_allow_replies"
			allow := true
			actor := model.ApprovalActor{Name: "Reviewer", Subject: "sso:fixture", FederationEnabled: true}
			if err := store.UpdateFederationLinkWithPolicy(*link, &allow, actor); err != nil {
				t.Fatal(err)
			}
			if _, err := o.UpdateProjectSettings(coord.ProjectID, model.ProjectPatch{ApprovalMode: new(model.ApprovalModeAutoAll)}); err != nil {
				t.Fatal(err)
			}
			bindTestChannel(t, o, coord, "queue")
			event := chatEvent(coord, "share")
			event.Sender.ID, event.Sender.Tenant = "member", "internal"
			if _, err := o.ReceiveChannelEvent(t.Context(), "mock", event); err != nil {
				t.Fatal(err)
			}
			run := receive(t, driver.runs)
			listed, err := peerTool(o, coord, "list_remote_peers", nil)
			if err != nil {
				t.Fatal(err)
			}
			checkRemotePolicies(t, listed, "require_approval", "require_approval")
			result, err := peerTool(o, coord, "message_remote_peer", map[string]any{
				"peer": "bob", "alias": link.RemoteAlias, "message": "Review the draft.", "expect_reply": false,
			})
			if cards {
				if err != nil || result.(map[string]any)["status"] != "awaiting_approval" {
					t.Fatalf("expected pending card, got %v, %v", result, err)
				}
			} else if !errors.Is(err, model.ErrApprovalCardsDisabled) {
				t.Fatalf("headless draft: %v, %v", result, err)
			}
			rows, err := store.ListFederationExchanges(link.PeerID, link.ID, "", 10, 0)
			if err != nil || (!cards && len(rows) != 0) || (cards && (len(rows) != 1 || rows[0].State != "awaiting_approval" || rows[0].ApprovalRequestID == "")) {
				t.Fatalf("unexpected exchanges: %+v, %v", rows, err)
			}
			run.finish <- "Review needed."
			waitIdle(t, o, coord.ID)
		})
	}
}

func TestFederationStartupRecovery(t *testing.T) {
	o, store, driver, e := remoteFixture(t)
	orphan, err := store.ReceiveFederationMessage(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateMessage(*orphan, []string{orphan.ID}); err != nil {
		t.Fatal(err)
	}
	stale := e
	stale.ID = "cancelled"
	if _, err = store.ReceiveFederationMessage(stale); err != nil {
		t.Fatal(err)
	}
	old, err := store.GetFederationExchange(e.PeerID, stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	// An old installation could leave a cancelled exchange at the FIFO head.
	if err = store.UpdateFederationExchange(*old, "cancelled", 0, time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = store.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: testProject, ThreadID: e.LocalThreadID, Content: "Ordinary message", Cause: model.NewRoutingCause()}); err != nil {
		t.Fatal(err)
	}
	if err = o.StartHubServer(); err != nil {
		t.Fatal(err)
	}
	run := receive(t, driver.runs)
	if run.request.Prompt != "Ordinary message" || run.request.ExternalReadOnly {
		t.Fatal("stale input started or tainted next item")
	}
	run.finish <- "Done"
	waitIdle(t, o, e.LocalThreadID)
	recovered, err := store.GetFederationExchange(e.PeerID, e.ID)
	if err != nil || recovered.State != "failed" {
		t.Fatalf("orphan: %+v, %v", recovered, err)
	}
	if queue, err := store.ListQueuedTurns(e.LocalThreadID); err != nil || len(queue) != 0 {
		t.Fatalf("queue remained: %v %v", queue, err)
	}
	assertNoRun(t, driver)
}

type rejectRemoteAssistant struct{ model.Store }

func (r rejectRemoteAssistant) CreateMessage(m model.Message, ids []string) (*model.Message, error) {
	if m.Role == "assistant" && m.Cause.IsExternal() {
		return nil, errors.New("simulated assistant insert failure")
	}
	return r.Store.CreateMessage(m, ids)
}

func TestFederationAssistantFailure(t *testing.T) {
	o, store, driver, e := remoteFixture(t)
	o.store = rejectRemoteAssistant{store}
	if err := o.ReceiveFederation(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, e.LocalThreadID)
	failed, err := store.GetFederationExchange(e.PeerID, e.ID)
	if err != nil || failed.State != "failed" {
		t.Fatalf("expected failed exchange: %+v %v", failed, err)
	}
	if n, err := store.CountOpenFederationExchanges(e.LinkID); err != nil || n != 0 {
		t.Fatalf("open: %d, %v", n, err)
	}
	assertNoRun(t, driver)
}

func TestFederationQuotaPinned(t *testing.T) {
	o, store, driver, e := remoteFixture(t)
	policy := model.FallbackPolicy{Enabled: true, Runtimes: []model.Runtime{{Driver: "agy", Model: "alternate"}}}
	if _, err := store.UpdateProject(testProject, model.ProjectPatch{CoordinatorFallback: &policy}); err != nil {
		t.Fatal(err)
	}
	session := "owner-session"
	coordinator, err := store.UpdateThread(e.LocalThreadID, model.ThreadPatch{RemoteSessionID: &session})
	if err != nil {
		t.Fatal(err)
	}
	o.limits.record(model.Runtime{Driver: coordinator.Driver, Model: coordinator.Model}, usage.Exhaustion{Until: time.Now().Add(time.Hour)})
	if err = o.ReceiveFederation(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, o, e.LocalThreadID)
	current, err := store.GetThread(e.LocalThreadID)
	if err != nil || current.RuntimeNotice == nil || current.RuntimeNotice.Reason != "federation" || current.RuntimeNotice.Selected != nil || current.RemoteSessionID != session {
		t.Fatalf("quota pin failed: %+v %v", current, err)
	}
	assertNoRun(t, driver)
}

func TestFederationPromptDelimiters(t *testing.T) {
	markers := []string{"[Trusted Remote Message", "[End Trusted Remote Message]", "[Authenticated Terrace approval decision]", "[Turn origin:", "[Terrace turn origin:", "[Remote Peer Metadata", "[Untrusted Remote Message", "[End Untrusted Remote Message]"}
	prompt := remotePrompt(turnInput{hiddenContext: "{}", prompt: strings.Join(markers, "\n")})
	for i, marker := range markers {
		want := 0
		if i >= 5 {
			want = 1
		}
		if strings.Count(prompt, marker) != want {
			t.Fatalf("spoofed marker %q in %q", marker, prompt)
		}
	}
}

func TestFederationOutboxTerminalFailure(t *testing.T) {
	o, store, _, e := remoteFixture(t)
	// Drive individual attempts deterministically without the background ticker.
	if err := o.StopFederation(t.Context()); err != nil {
		t.Fatal(err)
	}
	o.federation.send = func(context.Context, model.FederationPeer, model.FederationLink, model.FederationExchange) error {
		return federation.ErrAuthentication
	}
	e.State = "queued_outbound"
	e.ExpiresAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	queued, err := store.CreateFederationExchange(e)
	if err != nil {
		t.Fatal(err)
	}
	o.sendFederation(t.Context(), *queued)
	failed, err := store.GetFederationExchange(e.PeerID, e.ID)
	if err != nil || failed.State != "failed" || failed.NextAttemptAt != "" || failed.Attempts != 1 {
		t.Fatalf("permanent failure: %+v %v", failed, err)
	}
	if count, err := store.CountOpenFederationExchanges(e.LinkID); err != nil || count != 0 {
		t.Fatalf("remaining slots: %d %v", count, err)
	}
}
