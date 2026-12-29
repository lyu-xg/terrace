package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/webpush"
)

type sent struct {
	endpoint string
	msg      webpush.Message
	payload  payload
}

type fakeSender struct {
	mu   sync.Mutex
	sent []sent
	errs map[string]error // endpoint → error to return
}

func (f *fakeSender) Allowed(endpoint string) bool {
	if strings.HasPrefix(endpoint, "https://127.0.0.1/") {
		return true
	}
	return strings.HasPrefix(endpoint, "https://web.push.apple.com/") || strings.HasPrefix(endpoint, "https://fcm.googleapis.com/")
}

func (f *fakeSender) Send(_ context.Context, endpoint string, keys webpush.Keys, msg webpush.Message) error {
	if _, _, err := webpush.ParseKeys(keys); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[endpoint]; err != nil {
		return err
	}
	var p payload
	if err := json.Unmarshal(msg.Payload, &p); err != nil {
		return err
	}
	f.sent = append(f.sent, sent{endpoint, msg, p})
	return nil
}

func (f *fakeSender) take() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.sent
	f.sent = nil
	return out
}

type fixture struct {
	t      *testing.T
	store  *db.Database
	sender *fakeSender
	svc    *Service
	clock  time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, err := db.Open(filepath.Join(t.TempDir(), "terrace.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	f := &fixture{t: t, store: store, sender: &fakeSender{errs: map[string]error{}}, clock: time.Now()}
	f.svc = New(Options{Store: store, Sender: f.sender, PublicKey: "BPublic", Now: func() time.Time { return f.clock }})
	return f
}

func (f *fixture) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func keys(t *testing.T) webpush.Keys {
	t.Helper()
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return webpush.Keys{P256dh: base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes()), Auth: base64.RawURLEncoding.EncodeToString(auth)}
}

func (f *fixture) subscribe(subject, endpoint, locale string) model.PushSubscription {
	f.t.Helper()
	sub, err := f.svc.Subscribe(subject, endpoint, keys(f.t), "Synthetic phone", locale)
	f.check(err)
	// Requests raised in the same microsecond would count as older.
	time.Sleep(2 * time.Millisecond)
	return sub
}

func (f *fixture) project(name string) (*model.Project, *model.Thread) {
	f.t.Helper()
	p, coordinator, err := f.store.CreateProject(model.Project{Name: name, WorkspacePath: f.t.TempDir(), ApprovalMode: model.ApprovalModeStandard})
	f.check(err)
	return p, coordinator
}

func (f *fixture) worker(project *model.Project, title string) *model.Thread {
	f.t.Helper()
	w, err := f.store.CreateThread(model.Thread{ProjectID: project.ID, Title: title})
	f.check(err)
	return w
}

func (f *fixture) approval(thread *model.Thread, action string) *model.Approval {
	f.t.Helper()
	source, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Content: "fixture"}, nil)
	f.check(err)
	a, _, err := f.store.RequestApproval(model.Approval{
		ApprovalIntent: model.ApprovalIntent{Category: "external_message", Action: action, Target: "team@example.test", Scope: "once", Risk: "low"},
		ThreadID:       thread.ID, ProjectID: thread.ProjectID, SourceMessageID: source.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	f.check(err)
	return a
}

func (f *fixture) question(worker *model.Thread, question, status string) (*model.ThreadRequest, *model.Message) {
	f.t.Helper()
	source, err := f.store.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Status: status}, nil)
	f.check(err)
	t, err := f.store.UpsertThreadRequest(model.ThreadRequest{ProjectID: worker.ProjectID, ThreadID: worker.ID,
		Kind: "clarification", Owner: "user", Question: question, SourceMessageID: source.ID}, model.PendingCoordinatorUpdate{})
	f.check(err)
	return t.PendingRequest, source
}

func (f *fixture) reconcile() []sent {
	f.t.Helper()
	f.check(f.svc.Reconcile(context.Background()))
	return f.sender.take()
}

func (f *fixture) states() map[string]string {
	f.t.Helper()
	rows, err := f.store.ListOpenNotifications()
	f.check(err)
	out := map[string]string{}
	for _, n := range rows {
		out[n.RequestID] = n.State + "/" + n.Reason
	}
	return out
}

func TestApprovalPushAndRetire(t *testing.T) {
	f := newFixture(t)
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("no devices, got %d sends", len(got))
	}
	phone := f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "zh")
	if phone.Service != "apple" || phone.Locale != "zh" {
		t.Fatalf("device = %+v", phone)
	}
	project, coordinator := f.project("Example project")
	a := f.approval(coordinator, "May I send the example update (one message, low risk)?")

	got := f.reconcile()
	if len(got) != 1 {
		t.Fatalf("sends = %d", len(got))
	}
	p := got[0].payload
	if p.V != 1 || p.Type != "ask" || p.ID == "" || p.RequestID != a.ID || p.ThreadID != coordinator.ID || p.ProjectID != project.ID {
		t.Fatalf("payload = %+v", p)
	}
	if p.Title != "Example project · "+coordinator.Title && !strings.HasPrefix(p.Title, "Example project") {
		t.Fatalf("title = %q", p.Title)
	}
	if p.Body != "May I send the example update (one message, low risk)?" {
		t.Fatalf("body = %q", p.Body)
	}
	if p.Tag != "terrace:"+coordinator.ID || got[0].msg.Topic != p.Tag || got[0].msg.Urgency != webpush.UrgencyHigh || got[0].msg.TTL != 4*time.Hour {
		t.Fatalf("message = %+v", got[0].msg)
	}
	if p.URL != "./?project="+project.ID+"#thread/"+coordinator.ID {
		t.Fatalf("url = %q", p.URL)
	}
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "web.push.apple.com") {
		t.Fatal("payload must not carry the endpoint")
	}
	// One notification per item, across reconciles.
	if again := f.reconcile(); len(again) != 0 {
		t.Fatalf("duplicate send: %+v", again)
	}

	// Deciding elsewhere replaces the notification with a quiet "handled" one.
	_, _, _, err := f.store.DecideApproval(coordinator.ID, a.ID, "approved", false, model.ApprovalActor{Name: "Alice", Subject: "sso:alice"})
	f.check(err)
	got = f.reconcile()
	if len(got) != 1 || got[0].payload.Type != "resolved" || got[0].payload.Tag != p.Tag ||
		got[0].payload.Body != "已处理，无需操作。" || got[0].msg.Urgency != webpush.UrgencyLow || got[0].payload.ID != "" {
		t.Fatalf("resolve = %+v", got)
	}
	if len(f.states()) != 0 {
		t.Fatalf("open rows = %v", f.states())
	}
	if again := f.reconcile(); len(again) != 0 {
		t.Fatalf("resolve repeated: %+v", again)
	}
}

func TestOpenedNotificationNeedsNoRetirement(t *testing.T) {
	f := newFixture(t)
	f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "en")
	_, coordinator := f.project("Example project")
	a := f.approval(coordinator, "May I run the example job?")
	got := f.reconcile()
	if len(got) != 1 {
		t.Fatalf("sends = %d", len(got))
	}
	if opened, err := f.svc.Opened("sso:bob", got[0].payload.ID); err != nil || opened {
		t.Fatalf("another user's tap recorded: %v %v", opened, err)
	}
	if opened, err := f.svc.Opened("sso:alice", got[0].payload.ID); err != nil || !opened {
		t.Fatalf("tap not recorded: %v %v", opened, err)
	}
	_, _, _, err := f.store.DecideApproval(coordinator.ID, a.ID, "denied", false, model.ApprovalActor{Name: "Alice", Subject: "sso:alice"})
	f.check(err)
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("a tapped notification is already gone, got %+v", got)
	}
}

func TestSuppressionRules(t *testing.T) {
	f := newFixture(t)
	project, coordinator := f.project("Example project")
	early := f.approval(coordinator, "Raised before any device")
	time.Sleep(2 * time.Millisecond)
	f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "en")
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("a request older than the subscription was sent: %+v", got)
	}
	if f.states()[early.ID] != "suppressed/before_subscription" {
		t.Fatalf("states = %v", f.states())
	}

	// Present: a visible, focused tab with recent input.
	presence := f.svc.Presence()
	presence.Update("conn-1", "sso:alice", PresenceReport{Visible: true, Focused: true, IdleMS: 1000}, f.clock)
	w1 := f.worker(project, "Present worker")
	r1, _ := f.question(w1, "Should the export use JSON?", "done")
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("sent while present: %+v", got)
	}
	if f.states()[r1.ID] != "suppressed/present" {
		t.Fatalf("states = %v", f.states())
	}

	// Another user is not present just because Alice is.
	f.subscribe("sso:bob", "https://fcm.googleapis.com/fcm/send/synthetic-bob", "en")
	w2 := f.worker(project, "Second worker")
	r2, _ := f.question(w2, "Archive the example table?", "done")
	got := f.reconcile()
	if len(got) != 1 || got[0].endpoint != "https://fcm.googleapis.com/fcm/send/synthetic-bob" || got[0].payload.RequestID != r2.ID {
		t.Fatalf("bob's send = %+v", got)
	}
	seen := map[string]string{}
	for _, n := range mustOpen(t, f) {
		if n.RequestID == r2.ID {
			seen[n.Subject] = n.State + "/" + n.Reason
		}
	}
	if seen["sso:alice"] != "suppressed/present" || seen["sso:bob"] != "sent/" {
		t.Fatalf("rows for r2 = %v", seen)
	}

	// Idle for 180 s counts as away, and so does a page that stopped reporting.
	// The page keeps reporting; its last input was 1 s before the first report.
	f.clock = f.clock.Add(170 * time.Second)
	presence.Update("conn-1", "sso:alice", PresenceReport{Visible: true, Focused: true, IdleMS: 171000}, f.clock)
	if !presence.Present("sso:alice", f.clock.Add(8*time.Second)) {
		t.Fatal("179 s since input should still be present")
	}
	f.clock = f.clock.Add(10 * time.Second)
	if presence.Present("sso:alice", f.clock) {
		t.Fatal("181 s since input should be away")
	}
	presence.Update("conn-1", "sso:alice", PresenceReport{Visible: true, Focused: true}, f.clock)
	if !presence.Present("sso:alice", f.clock.Add(74*time.Second)) || presence.Present("sso:alice", f.clock.Add(76*time.Second)) {
		t.Fatal("a page that stops reporting must turn away after 75 s")
	}
	presence.Update("conn-1", "sso:alice", PresenceReport{Visible: true, Focused: false}, f.clock)
	if presence.Present("sso:alice", f.clock) {
		t.Fatal("an unfocused tab is not presence")
	}
	presence.Update("conn-1", "sso:alice", PresenceReport{Visible: false, Focused: true}, f.clock)
	if presence.Present("sso:alice", f.clock) {
		t.Fatal("a hidden tab is not presence")
	}
	presence.Update("conn-1", "sso:alice", PresenceReport{Visible: true, Focused: true}, f.clock)
	presence.Drop("conn-1")
	if presence.Present("sso:alice", f.clock) {
		t.Fatal("a closed connection is not presence")
	}

	// A muted project is suppressed; others still notify.
	if _, err := f.svc.SetMuted("sso:alice", project.ID, true); err != nil {
		t.Fatal(err)
	}
	w3 := f.worker(project, "Muted worker")
	r3, _ := f.question(w3, "Muted ask?", "done")
	other, otherCoordinator := f.project("Other project")
	a4 := f.approval(otherCoordinator, "Unmuted ask?")
	got = f.reconcile()
	aliceSends := 0
	for _, s := range got {
		if s.endpoint == "https://web.push.apple.com/QSynthetic" {
			aliceSends++
			if s.payload.RequestID != a4.ID || s.payload.ProjectID != other.ID {
				t.Fatalf("alice got %+v", s.payload)
			}
		}
	}
	if aliceSends != 1 {
		t.Fatalf("alice sends = %d (%+v)", aliceSends, got)
	}
	rows, _ := f.store.ListOpenNotifications()
	for _, n := range rows {
		if n.Subject == "sso:alice" && n.RequestID == r3.ID && (n.State != "suppressed" || n.Reason != "muted") {
			t.Fatalf("muted row = %+v", n)
		}
	}
}

func TestQuestionWaitsForReportAndRateLimit(t *testing.T) {
	f := newFixture(t)
	f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "en")
	project, _ := f.project("Example project")
	worker := f.worker(project, "Example worker")
	req, source := f.question(worker, "Status: I checked the logs and the cache is full.", "streaming")
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("a question was sent before its turn ended: %+v", got)
	}
	// The turn ends and the report header's decision line becomes the ask.
	done := "done"
	f.check(f.store.UpdateMessage(source.ID, model.MessagePatch{Status: &done, RequestAsk: "May I restart the example server (about 1 minute of downtime)?"}))
	got := f.reconcile()
	if len(got) != 1 || got[0].payload.Body != "May I restart the example server (about 1 minute of downtime)?" {
		t.Fatalf("settled send = %+v", got)
	}

	// A replacement ask in the same thread within 60 s waits for the limit.
	f.clock = f.clock.Add(10 * time.Second)
	replacement, _ := f.question(worker, "Actually, may I restart it twice?", "done")
	if replacement.ID == req.ID {
		t.Fatal("expected a new request")
	}
	if got := f.reconcile(); len(got) != 0 {
		// The old one is retired without a "handled" push, because a newer
		// ask for the thread replaces it by tag; the new one is held.
		t.Fatalf("rate limit or retire failed: %+v", got)
	}
	f.clock = f.clock.Add(61 * time.Second)
	got = f.reconcile()
	if len(got) != 1 || got[0].payload.RequestID != replacement.ID {
		t.Fatalf("held ask not sent after the limit: %+v", got)
	}

	// A turn that never ends still notifies after SettleWait.
	stuck := f.worker(project, "Stuck worker")
	f.question(stuck, "Status: still running.", "streaming")
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("unsettled ask sent early: %+v", got)
	}
	f.clock = f.clock.Add(SettleWait + time.Second)
	if got := f.reconcile(); len(got) != 1 || got[0].payload.Body != "Status: still running." {
		t.Fatalf("unsettled ask after SettleWait: %+v", got)
	}
}

func TestDeliveryFailures(t *testing.T) {
	f := newFixture(t)
	phone := f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "en")
	f.sender.errs[phone.Endpoint] = &webpush.Error{Status: 500, Reason: "temporary"}
	_, coordinator := f.project("Example project")
	a := f.approval(coordinator, "May I run the example job?")
	f.reconcile()
	rows, _ := f.store.ListOpenNotifications()
	if len(rows) != 1 || rows[0].State != "pending" || rows[0].Attempts != 1 || rows[0].Reason != "push service returned 500: temporary" {
		t.Fatalf("rows = %+v", rows)
	}
	// Retries wait retryInterval.
	f.reconcile()
	rows, _ = f.store.ListOpenNotifications()
	if rows[0].Attempts != 1 {
		t.Fatalf("retried too soon: %+v", rows[0])
	}
	delete(f.sender.errs, phone.Endpoint)
	f.clock = f.clock.Add(retryInterval)
	// A different thread came into focus while delivery was pending.
	f.svc.Presence().Update("tab", phone.Subject, PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{"thr_other"}}, f.clock)
	if got := f.reconcile(); len(got) != 1 || got[0].payload.RequestID != a.ID {
		t.Fatalf("retry = %+v", got)
	}
	f.svc.Presence().Drop("tab")
	devices, _ := f.svc.Devices("sso:alice")
	if devices[0].Failures != 0 || devices[0].LastSuccessAt == "" {
		t.Fatalf("device = %+v", devices[0])
	}

	// A push service's Retry-After defers the next attempt past retryInterval.
	f.sender.errs[phone.Endpoint] = &webpush.Error{Status: 429, RetryAfter: 2 * time.Minute}
	c, _ := f.question(f.worker(&model.Project{ID: coordinator.ProjectID}, "Throttled"), "Throttled ask?", "done")
	f.clock = f.clock.Add(ThreadInterval)
	f.reconcile()
	delete(f.sender.errs, phone.Endpoint)
	f.clock = f.clock.Add(retryInterval)
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("retried before Retry-After: %+v", got)
	}
	f.clock = f.clock.Add(2 * time.Minute)
	if got := f.reconcile(); len(got) != 1 || got[0].payload.RequestID != c.ID {
		t.Fatalf("retry after Retry-After = %+v", got)
	}

	// A retry is dropped when the project was muted meanwhile.
	f.sender.errs[phone.Endpoint] = &webpush.Error{Status: 503}
	muted, _ := f.question(f.worker(&model.Project{ID: coordinator.ProjectID}, "Muted later"), "Muted later?", "done")
	f.clock = f.clock.Add(ThreadInterval)
	f.reconcile()
	_, err := f.svc.SetMuted("sso:alice", coordinator.ProjectID, true)
	f.check(err)
	delete(f.sender.errs, phone.Endpoint)
	f.clock = f.clock.Add(retryInterval)
	if got := f.reconcile(); len(got) != 0 {
		t.Fatalf("a muted project's retry was sent: %+v", got)
	}
	for _, n := range mustOpen(t, f) {
		if n.RequestID == muted.ID {
			t.Fatalf("muted retry still open: %+v", n)
		}
	}
	_, err = f.svc.SetMuted("sso:alice", coordinator.ProjectID, false)
	f.check(err)

	// A gone subscription is deleted, and with no device left the row fails.
	f.sender.errs[phone.Endpoint] = webpush.ErrGone
	b, _ := f.question(f.worker(&model.Project{ID: coordinator.ProjectID}, "Second"), "Second ask?", "done")
	f.clock = f.clock.Add(ThreadInterval)
	f.reconcile()
	devices, _ = f.svc.Devices("sso:alice")
	if len(devices) != 0 {
		t.Fatalf("gone device kept: %+v", devices)
	}
	f.clock = f.clock.Add(retryInterval)
	f.reconcile()
	for _, n := range mustOpen(t, f) {
		if n.RequestID == b.ID {
			t.Fatalf("row with no devices still open: %+v", n)
		}
	}
	if left := retryCount(f); left != 0 {
		t.Fatalf("%d retry entries outlived their rows", left)
	}
}

func retryCount(f *fixture) int {
	f.svc.reconcileMu.Lock()
	defer f.svc.reconcileMu.Unlock()
	return len(f.svc.retryAfter)
}

func TestAttemptLimitEndsRetries(t *testing.T) {
	f := newFixture(t)
	phone := f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "en")
	f.sender.errs[phone.Endpoint] = &webpush.Error{Status: 500}
	_, coordinator := f.project("Example project")
	f.approval(coordinator, "May I run the example job?")
	for range attemptLimit {
		f.reconcile()
		f.clock = f.clock.Add(retryInterval)
	}
	if rows := mustOpen(t, f); len(rows) != 0 {
		t.Fatalf("row still open after %d attempts: %+v", attemptLimit, rows)
	}
	if left := retryCount(f); left != 0 {
		t.Fatalf("%d retry entries outlived the failed row", left)
	}
}

// Request rows store RFC 3339 with trimmed fractions and push rows a fixed
// six digits; as strings ".1Z" sorts after ".150000Z".
func TestDecideComparesTimesNotStrings(t *testing.T) {
	f := newFixture(t)
	devices := []model.PushSubscription{{Subject: "sso:alice", CreatedAt: "2026-01-02T03:04:05.150000Z"}}
	asks := []model.PendingAsk{
		{RequestID: "req-before", ProjectID: "proj-a", ThreadID: "thr-a", Kind: "authorization", Ask: "Before?", CreatedAt: "2026-01-02T03:04:05.1Z", Settled: true},
		{RequestID: "req-after", ProjectID: "proj-b", ThreadID: "thr-b", Kind: "authorization", Ask: "After?", CreatedAt: "2026-01-02T03:04:05.150000123Z", Settled: true},
		{RequestID: "req-whole", ProjectID: "proj-c", ThreadID: "thr-c", Kind: "authorization", Ask: "Whole?", CreatedAt: "2026-01-02T03:04:06Z", Settled: true},
	}
	f.check(f.svc.decide("sso:alice", devices, asks, time.Date(2026, 1, 2, 3, 30, 0, 0, time.UTC)))
	got := map[string]string{}
	for _, n := range mustOpen(t, f) {
		got[n.RequestID] = n.State + "/" + n.Reason
	}
	want := map[string]string{"req-before": "suppressed/before_subscription", "req-after": "pending/", "req-whole": "pending/"}
	if !maps.Equal(got, want) {
		t.Fatalf("decisions = %v, want %v", got, want)
	}
}

func TestDelayedTestEndsWithService(t *testing.T) {
	f := newFixture(t)
	sub := f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "en")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.svc.Run(ctx, &fakeBus{ch: make(chan model.Event)})
	}()
	// Run returns only once the pending test has been dropped.
	_, err := f.svc.SendTest(context.Background(), "sso:alice", sub.ID, time.Hour)
	f.check(err)
	cancel()
	<-done
	if got := f.sender.take(); len(got) != 0 {
		t.Fatalf("a delayed test fired after shutdown: %+v", got)
	}
	f.clock = f.clock.Add(testInterval)
	if _, err := f.svc.SendTest(context.Background(), "sso:alice", sub.ID, time.Second); !errors.Is(err, ErrStopped) {
		t.Fatalf("delayed test after shutdown = %v, want ErrStopped", err)
	}
}

func mustOpen(t *testing.T, f *fixture) []model.Notification {
	rows, err := f.store.ListOpenNotifications()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestSubscribeValidationAndTest(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Subscribe("sso:alice", "https://attacker.example/push", keys(t), "", "en"); !errors.Is(err, ErrEndpointNotAllowed) {
		t.Fatalf("endpoint err = %v", err)
	}
	if _, err := f.svc.Subscribe("sso:alice", "https://web.push.apple.com/Q", webpush.Keys{P256dh: "x", Auth: "y"}, "", "en"); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("keys err = %v", err)
	}
	if _, err := f.svc.SendTest(context.Background(), "sso:alice", "", 0); !errors.Is(err, ErrNoDevices) {
		t.Fatalf("no devices err = %v", err)
	}
	f.clock = f.clock.Add(time.Minute)
	long := strings.Repeat("Phone ", 30) + "‮\x07"
	sub, err := f.svc.Subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", keys(t), long, "zh-CN")
	f.check(err)
	if sub.Locale != "zh" || len([]rune(sub.Label)) > labelLimit || strings.ContainsAny(sub.Label, "‮\x07") {
		t.Fatalf("sub = %+v", sub)
	}
	results, err := f.svc.SendTest(context.Background(), "sso:alice", "", 0)
	f.check(err)
	if len(results) != 1 || !results[0].OK || results[0].ID != sub.ID || results[0].Service != "apple" {
		t.Fatalf("results = %+v", results)
	}
	got := f.sender.take()
	if len(got) != 1 || got[0].payload.Type != "test" || got[0].payload.Body != "测试通知：这台设备已开启通知。" || got[0].payload.URL != "./" {
		t.Fatalf("test send = %+v", got)
	}
	if _, err := f.svc.SendTest(context.Background(), "sso:alice", "", 0); !errors.Is(err, ErrTestTooSoon) {
		t.Fatalf("rate limit err = %v", err)
	}
	f.clock = f.clock.Add(testInterval)
	f.sender.errs[sub.Endpoint] = &webpush.Error{Status: 403, Reason: `{"reason":"BadJwtToken"}`}
	results, err = f.svc.SendTest(context.Background(), "sso:alice", sub.ID, 0)
	f.check(err)
	if results[0].OK || results[0].Error != `push service returned 403: {"reason":"BadJwtToken"}` {
		t.Fatalf("failed test = %+v", results)
	}
	if strings.Contains(results[0].Error, "web.push.apple.com") {
		t.Fatal("results must not reveal the endpoint")
	}

	// A delayed test returns at once and sends later.
	delete(f.sender.errs, sub.Endpoint)
	f.clock = f.clock.Add(testInterval)
	results, err = f.svc.SendTest(context.Background(), "sso:alice", sub.ID, 50*time.Millisecond)
	f.check(err)
	if len(results) != 0 || len(f.sender.take()) != 0 {
		t.Fatalf("delayed test sent at once: %+v", results)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := f.sender.take(); len(got) == 1 && got[0].payload.Type == "test" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("delayed test never sent")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A device removed before a delayed test fires gets nothing.
	f.clock = f.clock.Add(testInterval)
	_, err = f.svc.SendTest(context.Background(), "sso:alice", sub.ID, 100*time.Millisecond)
	f.check(err)
	if removed, err := f.svc.Unsubscribe("sso:alice", sub.ID); err != nil || !removed {
		t.Fatalf("unsubscribe = %v, %v", removed, err)
	}
	time.Sleep(400 * time.Millisecond)
	if got := f.sender.take(); len(got) != 0 {
		t.Fatalf("a removed device got the delayed test: %+v", got)
	}
}

func TestTextHelpers(t *testing.T) {
	if text("en", "choice") != "Choose an option" || text("zh-CN", "choice") != "需要你选择" {
		t.Fatal("missing choice notification fallback")
	}
	if got := title("Example project", ""); got != "Example project" {
		t.Fatalf("title = %q", got)
	}
	if got := title("A\nB", "C‮D\tE"); got != "A B · CD E" {
		t.Fatalf("title = %q", got)
	}
	long := strings.Repeat("长", 200)
	if got := clip(long, bodyLimit); len([]rune(got)) != bodyLimit || !strings.HasSuffix(got, "…") {
		t.Fatalf("clip = %d runes", len([]rune(got)))
	}
	if got := threadURL("proj_1", "thr_2"); got != "./?project=proj_1#thread/thr_2" {
		t.Fatalf("url = %q", got)
	}
	if got := threadURL("a&b=c", "x/y?z"); got != "./?project=a%26b%3Dc#thread/x%2Fy%3Fz" {
		t.Fatalf("escaped url = %q", got)
	}
	for endpoint, want := range map[string]string{
		"https://web.push.apple.com/Q":                  "apple",
		"https://fcm.googleapis.com/fcm/send/x":         "fcm",
		"https://updates.push.services.mozilla.com/w/x": "mozilla",
		"https://db5.notify.windows.com/w/?token=x":     "windows",
		"http://127.0.0.1:1/push":                       "other",
	} {
		if got := ServiceName(endpoint); got != want {
			t.Errorf("ServiceName(%q) = %q", endpoint, got)
		}
	}
}

type fakeBus struct{ ch chan model.Event }

func (b *fakeBus) Subscribe() (<-chan model.Event, func()) { return b.ch, func() {} }

// TestRunWakesOnEvents checks that the run loop reconciles on a relevant
// event without waiting for its periodic tick.
func TestRunWakesOnEvents(t *testing.T) {
	f := newFixture(t)
	f.subscribe("sso:alice", "https://web.push.apple.com/QSynthetic", "en")
	bus := &fakeBus{ch: make(chan model.Event, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.svc.Run(ctx, bus)
	}()
	defer func() {
		cancel()
		<-done
	}()
	_, coordinator := f.project("Example project")
	a := f.approval(coordinator, "May I run the example job?")
	bus.ch <- model.Event{Type: "message.delta"}
	bus.ch <- model.Event{Type: "approval.updated"}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.sender.mu.Lock()
		n := len(f.sender.sent)
		f.sender.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) || n > 1 {
			t.Fatalf("sends = %d", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.sender.take(); got[0].payload.RequestID != a.ID {
		t.Fatalf("send = %+v", got)
	}
}

func TestPresenceInThread(t *testing.T) {
	p := NewPresence()
	now := time.Now()
	present := func(id string) bool { return p.PresentInThread("alice", id, now) }
	report := PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{"a", "b"}}
	p.Update("split", "alice", report, now)
	report.ThreadIDs[0] = "c"
	p.Update("chat", "alice", PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{}}, now)
	p.Update("other", "bob", report, now)
	if !present("a") || !present("b") || present("c") || present("") {
		t.Fatal("only Alice's visible threads should count")
	}
	p.Update("split", "alice", report, now)
	if present("a") || !present("c") {
		t.Fatal("switching threads must replace the previous list")
	}
	report.IdleMS = defaultAwayAfter.Milliseconds()
	p.Update("split", "alice", report, now)
	if present("c") || !p.Present("alice", now) {
		t.Fatal("an idle split and active Chat should only count for global notifications")
	}
	p.Update("legacy", "alice", PresenceReport{Visible: true, Focused: true}, now)
	if !present("a") || !present("c") || p.PresentInThread("alice", "a", now.Add(defaultStaleness)) {
		t.Fatal("legacy presence should cover all threads until stale")
	}
}

func TestPresencePrunesSilentConnections(t *testing.T) {
	p := NewPresence()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p.Update("conn-old", "sso:alice", PresenceReport{Visible: true, Focused: true}, start)
	p.Update("conn-new", "sso:bob", PresenceReport{Visible: true, Focused: true}, start.Add(80*time.Second))
	p.mu.Lock()
	_, kept := p.conns["conn-old"]
	p.mu.Unlock()
	if kept {
		t.Fatal("Update kept a connection that stopped reporting 80 s ago")
	}
	p.Update("conn-old", "sso:alice", PresenceReport{Visible: true, Focused: true}, start.Add(80*time.Second))
	if p.Present("sso:alice", start.Add(160*time.Second)) {
		t.Fatal("a silent connection still counts as present")
	}
	p.mu.Lock()
	left := len(p.conns)
	p.mu.Unlock()
	if left != 0 {
		t.Fatalf("Present left %d stale connections", left)
	}
}

func TestSVPBriefPush(t *testing.T) {
	f := newFixture(t)
	f.subscribe("sso:sample", "https://web.push.apple.com/QSynthetic", "zh")
	p, c := f.project("Sample")
	t.Setenv("TERRACE_SVP_THREAD", c.ID)
	event := model.Event{Type: "svp.ready", Data: map[string]any{"project_id": p.ID, "thread_id": c.ID}}
	f.svc.briefReady(context.Background(), event)
	got := f.sender.take()
	if len(got) != 1 || got[0].payload.Type != "brief" || got[0].payload.URL != threadURL(p.ID, c.ID) || got[0].payload.RequestID != "" {
		t.Fatal("invalid briefing notification")
	}
	f.svc.Presence().Update("chat", "sso:sample", PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{}}, f.clock)
	f.svc.briefReady(t.Context(), event)
	if len(f.sender.take()) != 0 {
		t.Fatal("brief should respect global presence")
	}
	f.svc.Presence().Drop("chat")
	if _, err := f.store.SetProjectMuted("sso:sample", p.ID, true); err != nil {
		t.Fatal(err)
	}
	f.svc.briefReady(context.Background(), event)
	if len(f.sender.take()) != 0 {
		t.Fatal("muted brief sent")
	}
}

func TestLowDisk(t *testing.T) {
	f := newFixture(t)
	f.subscribe("sso:fixture", "https://web.push.apple.com/Synthetic", "zh")
	if !f.svc.LowDisk(t.Context(), 10) {
		t.Fatal("warning not sent")
	}
	got := f.sender.take()
	if len(got) != 1 || got[0].payload.Type != "disk" || got[0].payload.Body != "根分区可用空间低于 10%，请查看设置中的磁盘用量。" {
		t.Fatal("incorrect warning")
	}
}

func TestPressureOnlyReachesOwnerOncePerDay(t *testing.T) {
	f := newFixture(t)
	p, coord := f.project("Example")
	coord.Pressure = model.PressureCritical
	const owner = "https://fcm.googleapis.com/owner"
	f.subscribe("owner", owner, "en")
	f.subscribe("other", "https://fcm.googleapis.com/other", "en")
	alert := func(want int) {
		t.Helper()
		f.check(f.svc.pressureAlert(t.Context(), *coord))
		got := f.sender.take()
		if len(got) != want || want > 0 && (got[0].endpoint != owner || got[0].payload.Type != "context_pressure") {
			t.Fatalf("unexpected deliveries: %v", got)
		}
	}
	alert(0)
	f.svc.ownerSubject = "owner"
	f.svc.Presence().Update("tab", "owner", PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{coord.ID}}, f.clock)
	alert(0)
	f.svc.Presence().Update("tab", "owner", PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{"thr_other"}}, f.clock)
	alert(1)
	f.svc = New(Options{Store: f.store, Sender: f.sender, OwnerSubject: "owner", Now: func() time.Time { return f.clock }})
	f.clock = f.clock.Add(23 * time.Hour)
	alert(0)
	f.clock = f.clock.Add(time.Hour)
	alert(1)
	f.clock = f.clock.Add(24 * time.Hour)
	_, err := f.svc.SetMuted("owner", p.ID, true)
	f.check(err)
	alert(0)
	f.check(f.svc.Reconcile(t.Context()))
	if len(f.sender.take()) != 0 {
		t.Fatal("pressure treated as a pending request")
	}
}

func TestChoicePushAcrossThreads(t *testing.T) {
	f := newFixture(t)
	f.subscribe("alice", "https://web.push.apple.com/QSynthetic", "en")
	project, current := f.project("Current")
	sibling, err := f.store.CreateThread(model.Thread{ProjectID: project.ID, Role: "coordinator", Title: "Sibling"})
	f.check(err)
	_, other := f.project("Other")
	choice := func(c *model.Thread) string {
		t.Helper()
		source, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "streaming"}, nil)
		f.check(err)
		thread, err := f.store.CreateChoiceRequest(model.ThreadRequest{
			ThreadID: c.ID, ProjectID: c.ProjectID, SourceMessageID: source.ID, Question: "Format?",
			Choice: &model.ChoicePrompt{Options: []model.ChoiceOption{{Label: "List"}, {Label: "Table"}}},
		})
		f.check(err)
		return thread.PendingRequest.ID
	}
	f.svc.Presence().Update("tab", "alice", PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{current.ID}}, f.clock)
	seen, sameProject, otherProject := choice(current), choice(sibling), choice(other)
	_, publisher := f.project("Publishing")
	approval := f.approval(publisher, "Publish?")
	if got := f.reconcile(); len(got) != 3 {
		t.Fatalf("expected two choices and one approval, got %d pushes, states = %v", len(got), f.states())
	}
	want := map[string]string{seen: "suppressed/present", sameProject: "sent/", otherProject: "sent/", approval.ID: "sent/"}
	if got := f.states(); !maps.Equal(got, want) {
		t.Fatalf("states = %v, want %v", got, want)
	}
	f.svc.Presence().Update("tab", "alice", PresenceReport{Visible: true, Focused: true, ThreadIDs: []string{}}, f.clock)
	if got := f.reconcile(); len(got) != 0 || !maps.Equal(f.states(), want) {
		t.Fatal("leaving a thread must not replay a suppressed request", got)
	}
	_, err = f.store.FinishPendingRequest(other.ID, otherProject, "dismissed", "idle", "")
	f.check(err)
	if got := f.reconcile(); len(got) != 1 || got[0].payload.Type != "resolved" || got[0].payload.RequestID != otherProject {
		t.Fatal("dismissed choice was not retired", got)
	}
	replacement := choice(current)
	if got := f.reconcile(); len(got) != 1 || got[0].payload.RequestID != replacement {
		t.Fatal("empty thread list suppressed a new choice", got)
	}
}

func TestChoicePushAndRetire(t *testing.T) {
	if !relevantEvent("choice.updated") {
		t.Fatal("choice update must wake reconciliation")
	}
	f := newFixture(t)
	f.subscribe("sso:fixture", "https://web.push.apple.com/QSynthetic", "en")
	_, c := f.project("Reports")
	source, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "streaming"}, nil)
	f.check(err)
	r := model.ThreadRequest{ThreadID: c.ID, ProjectID: c.ProjectID, SourceMessageID: source.ID, Question: "Format?", Choice: &model.ChoicePrompt{Options: []model.ChoiceOption{{Label: "List"}, {Label: "Table"}}}}
	thread, err := f.store.CreateChoiceRequest(r)
	f.check(err)
	got := f.reconcile()
	if len(got) != 1 || got[0].payload.Body != r.Question || got[0].payload.RequestID != thread.PendingRequest.ID || got[0].msg.Urgency != webpush.UrgencyHigh {
		t.Fatal("expected immediate push while streaming", got)
	}
	if rows := mustOpen(t, f); len(rows) != 1 || rows[0].Kind != "choice" || rows[0].State != "sent" {
		t.Fatal(rows)
	}
	done := "done"
	f.check(f.store.UpdateMessage(source.ID, model.MessagePatch{Status: &done}))
	if got := f.reconcile(); len(got) != 0 {
		t.Fatal("duplicate push", got)
	}
	_, _, err = f.store.AnswerChoiceRequest(c.ID, thread.PendingRequest.ID, model.ChoiceAnswer{SelectedIDs: []string{"opt_1"}, AnsweredBy: "User"})
	f.check(err)
	if got := f.reconcile(); len(got) != 1 || got[0].payload.Type != "resolved" {
		t.Fatal("choice not retired", got)
	}
	f.clock = f.clock.Add(2 * time.Minute)
	source, err = f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "done", ChannelOrigin: &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: "mock"}}}, nil)
	f.check(err)
	r.SourceMessageID = source.ID
	_, err = f.store.CreateChoiceRequest(r)
	f.check(err)
	if got := f.reconcile(); len(got) != 0 {
		t.Fatal("channel choice pushed", got)
	}
}

func TestGuardPushReconciliation(t *testing.T) {
	f := newFixture(t)
	p, c := f.project("Example")
	f.subscribe("owner", "https://fcm.googleapis.com/owner", "zh")
	trip := &model.GuardTrip{Kind: "stall", Scope: "thread", ScopeID: c.ID, Incident: "example", At: f.clock}
	_, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "interrupted", Content: "sensitive", RuntimeNotice: &model.RuntimeNotice{Guardrail: trip}}, nil)
	f.check(err)
	if len(f.reconcile()) != 0 {
		t.Fatal("missing owner")
	}
	f.svc.ownerSubject = "owner"
	_, err = f.svc.SetMuted("owner", p.ID, true)
	f.check(err)
	if len(f.reconcile()) != 0 {
		t.Fatal("muted")
	}
	_, err = f.svc.SetMuted("owner", p.ID, false)
	f.check(err)
	if got := f.reconcile(); len(got) != 1 || got[0].payload.Type != "guardrail" || got[0].payload.Body != trip.Alert(true) {
		t.Fatal(got)
	}
	if len(f.reconcile()) != 0 {
		t.Fatal("duplicate")
	}
	f.check(f.store.AcknowledgeGuard(trip.Incident))
	if len(f.reconcile()) != 0 {
		t.Fatal("acknowledged")
	}
}

type guardReadCounter struct {
	Store
	reads int
}

func (s *guardReadCounter) GuardIncidents() ([]model.GuardIncident, error) {
	s.reads++
	return s.Store.GuardIncidents()
}

func TestGuardAvoidIdleReconciliation(t *testing.T) {
	f := newFixture(t)
	f.subscribe("owner", "https://fcm.googleapis.com/owner", "en")
	f.svc.ownerSubject = "owner"
	counter := &guardReadCounter{Store: f.store}
	f.svc.store = counter
	f.reconcile()
	f.reconcile()
	if counter.reads != 1 {
		t.Fatal(counter.reads)
	}
	f.svc.invalidateGuards()
	f.reconcile()
	if counter.reads != 2 {
		t.Fatal(counter.reads)
	}
}

func TestHeartbeatDeliveryMuteAndDedup(t *testing.T) {
	f := newFixture(t)
	p, thread := f.project("Heartbeat")
	f.svc.ownerSubject = "owner"
	f.subscribe("owner", "https://127.0.0.1/owner", "en")
	f.subscribe("other", "https://127.0.0.1/other", "en")
	interval := 300
	s, err := f.store.SaveSchedule(p.ID, "", 0, model.ScheduleConfig{Name: "monitor", Trigger: "interval", Enabled: true, Interval: &interval}, f.clock)
	f.check(err)
	delta := func() {
		c, err := f.store.StartThreadCheck(model.ThreadCheck{ThreadID: thread.ID, HeadSHA: "abc", Command: "test"})
		f.check(err)
		c.Status = "failed"
		f.check(f.store.FinishThreadCheck(*c))
		r, err := f.store.ClaimSchedule(*s, f.clock, true)
		f.check(err)
		f.check(f.store.FinishSchedule(*r, "delta", "check.failed "+c.ID, "", f.clock))
	}
	_, err = f.svc.SetMuted("owner", p.ID, true)
	f.check(err)
	delta()
	if len(f.reconcile()) != 0 {
		t.Fatal("muted alert")
	}
	_, err = f.svc.SetMuted("owner", p.ID, false)
	f.check(err)
	if len(f.reconcile()) != 0 {
		t.Fatal("replayed muted alert")
	}
	delta()
	if got := f.reconcile(); len(got) != 1 || got[0].payload.Type != "heartbeat" || got[0].payload.ProjectID != p.ID {
		t.Fatal(got)
	}
	if len(f.reconcile()) != 0 {
		t.Fatal("duplicate")
	}
}
