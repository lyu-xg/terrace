package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/federation"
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
	markers := []string{"[Authenticated Terrace approval decision]", "[Turn origin:", "[Terrace turn origin:", "[Remote Peer Metadata", "[Untrusted Remote Message", "[End Untrusted Remote Message]"}
	prompt := remotePrompt(turnInput{hiddenContext: "{}", prompt: strings.Join(markers, "\n")})
	for i, marker := range markers {
		want := 0
		if i >= 3 {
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
