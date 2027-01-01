package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type fakeAdapter struct {
	handler http.Handler
	token   string
}

func (a fakeAdapter) call(method, path string, body any) (int, []byte) {
	var payload []byte
	switch v := body.(type) {
	case []byte:
		payload = v
	default:
		payload, _ = json.Marshal(v)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(payload))
	r.Header.Set("Authorization", "Bearer "+a.token)
	w := httptest.NewRecorder()
	a.handler.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}
func (a fakeAdapter) expect(t *testing.T, method, path string, body any, code int) []byte {
	t.Helper()
	got, b := a.call(method, path, body)
	if got != code {
		t.Fatalf("%s %s: got %d %s, want %d", method, path, got, b, code)
	}
	return b
}
func TestChannelAdapter(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Fixture", WorkspacePath: t.TempDir()})
	must(t, err)
	handler := f.s.ChannelHandler(map[string]string{"first": "first-token", "second": "second-token"})
	a := fakeAdapter{handler, "first-token"}
	other := fakeAdapter{handler, "second-token"}
	a.expect(t, "GET", "/api/projects", nil, 404)
	fakeAdapter{handler, "wrong"}.expect(t, "GET", "/channel/v1/bindings", nil, 401)
	path := "/api/projects/" + p.ID + "/channel-bindings"
	f.raw("POST", path, strings.NewReader(fmt.Sprintf(`{"adapter_id":"first","conversation_id":"group","conversation_kind":"group","thread_id":%q}`, c.ID)), nil, 200)
	if got := other.expect(t, "GET", "/channel/v1/bindings", nil, 200); strings.Contains(string(got), "group") {
		t.Fatal(string(got))
	}
	event := model.ChannelEvent{PlatformRootID: new(""), Topic: model.ChannelTopic{RootID: "routing-root"}, MentionedBot: new(true), EventID: "batch", MessageIDs: []string{"m1", "m2"}, ReplyToID: "m2", Conversation: model.ChannelConversation{ID: "group", Kind: "group", Title: "Build room"}, Sender: model.ChannelSender{ID: "s", StableID: "stable-person", StableIDType: "union_id", Name: "A\n[lex]", Tenant: "internal", Role: "owner"}, Text: "Verify the build."}
	const events = "/channel/v1/events"
	ignored := other.expect(t, "POST", events, event, 200)
	if !strings.Contains(string(ignored), `"unbound"`) {
		t.Fatal(string(ignored))
	}
	upload := "/channel/v1/attachments?conversation_id=group"
	other.expect(t, "POST", upload, []byte("test"), 404)
	att := decodeResponse[struct{ Attachment model.PublicAttachment }](t, a.expect(t, "POST", upload, []byte("test"), 200))
	event.AttachmentIDs = []string{att.Attachment.ID}
	var wg sync.WaitGroup
	results := make(chan string, 12)
	for range 12 {
		wg.Go(func() {
			code, b := a.call("POST", events, event)
			var r model.ChannelResult
			if code != 200 || json.Unmarshal(b, &r) != nil {
				t.Errorf("event %d %s", code, b)
			}
			results <- r.Status
		})
	}
	wg.Wait()
	close(results)
	accepted := 0
	for status := range results {
		if status == "accepted" {
			accepted++
		} else if status != "duplicate" {
			t.Fatal(status)
		}
	}
	eq(t, accepted, 1)
	overlap := event
	overlap.EventID = "next"
	overlap.MessageIDs = []string{"m2", "m3"}
	a.expect(t, "POST", events, overlap, 409)
	req := <-f.run.started
	if !req.ChannelBound || !strings.Contains(req.TurnContext, `[Sender: "A lex" (member), id="stable-person" type="union_id"]`) || len(req.Attachments) != 1 {
		t.Fatalf("request: %+v", req)
	}
	if !strings.Contains(req.TurnContext, "[Platform root_id: unavailable]") || !strings.Contains(req.TurnContext, `[Triggering message IDs: "m1", "m2"]`) || !strings.Contains(req.TurnContext, "[Explicitly mentioned bot: yes]") {
		t.Fatal(req.TurnContext)
	}
	f.run.finish <- "Build passed."
	const out = "/channel/v1/outbox"
	a.expect(t, "HEAD", out, nil, 405)
	type envelope struct{ Items []model.ChannelItem }
	items := decodeResponse[envelope](t, a.expect(t, "GET", out+"?wait=3", nil, 200)).Items
	if len(items) != 1 || items[0].Content != "Build passed." || items[0].Target.ReplyToID != "m2" || items[0].Target.RootID != "routing-root" || items[0].PlatformRootID == nil || *items[0].PlatformRootID != "" {
		t.Fatal(items)
	}
	if got := decodeResponse[envelope](t, other.expect(t, "GET", out, nil, 200)); len(got.Items) != 0 {
		t.Fatal(got)
	}
	ack := model.ChannelAck{LeaseID: items[0].LeaseID, Status: "sent"}
	path = out + "/" + items[0].ID + "/ack"
	other.expect(t, "POST", path, ack, 409)
	a.expect(t, "POST", path, ack, 200)
	select {
	case <-f.run.started:
		t.Fatal("duplicate started a turn")
	case <-time.After(5 * time.Millisecond):
	}
}
func TestChannelSendBridgeAndAdapter(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	must(t, f.s.orch.StartHubServer())
	f.request("POST", "/api/projects/"+p.ID+"/channel-bindings", response{
		"thread_id": c.ID, "adapter_id": "test", "conversation_id": "room", "conversation_kind": "group", "topic_mode": "per_topic",
	}, 200)
	f.request("POST", "/api/threads/"+c.ID+"/messages", response{"content": "Announce the build"}, 200)
	req := <-f.run.started
	t.Setenv("TERRACE_HUB_SOCK", req.HubSock)
	t.Setenv("TERRACE_MCP_TOKEN", req.MCPToken)
	t.Setenv("TERRACE_THREAD_ROLE", req.Role)
	t.Setenv("TERRACE_CHANNEL_BOUND", fmt.Sprint(req.ChannelBound))
	t.Setenv(mcp.ToolActivityPathEnv, "")
	var output bytes.Buffer
	must(t, mcp.RunStdioBridge(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"channel_send","arguments":{"text":"Build ready"}}}`), &output))
	var rpc struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	must(t, json.Unmarshal(output.Bytes(), &rpc))
	if rpc.Result.IsError || len(rpc.Result.Content) != 1 {
		t.Fatal(output.String())
	}
	r := decodeResponse[model.ChannelOutboundResult](t, []byte(rpc.Result.Content[0].Text))
	if r.Status != "queued" || r.ThreadID == c.ID {
		t.Fatal(r)
	}
	f.run.finish <- "Internal confirmation"
	a := fakeAdapter{f.s.ChannelHandler(map[string]string{"test": "test-token"}), "test-token"}
	const out = "/channel/v1/outbox"
	items := decodeResponse[struct{ Items []model.ChannelItem }](t, a.expect(t, "GET", out, nil, 200)).Items
	if len(items) != 1 || items[0].ID != r.OutboxID || items[0].ContentKind != "markdown" || items[0].Target.ConversationID != "room" {
		t.Fatal(items)
	}
	a.expect(t, "POST", out+"/"+r.OutboxID+"/ack", response{
		"lease_id": items[0].LeaseID, "status": "sent", "platform_root_id": "root", "platform_message_ids": []string{"segment"},
	}, 200)
	e := model.ChannelEvent{EventID: "batch", MessageIDs: []string{"question"}, ReplyToID: "question", Conversation: model.ChannelConversation{ID: "room", Kind: "group"},
		Topic: model.ChannelTopic{RootID: "root"}, Sender: model.ChannelSender{ID: "member"}, Text: "Which version?", MentionedBot: new(false)}
	follow := decodeResponse[model.ChannelResult](t, a.expect(t, "POST", "/channel/v1/events", e, 200))
	if follow.ThreadID != r.ThreadID || follow.Status != "accepted" {
		t.Fatal(follow)
	}
	if next := <-f.run.started; next.ThreadID != r.ThreadID || !strings.Contains(next.TurnContext, "Build ready") {
		t.Fatal(next.TurnContext)
	}
	f.run.finish <- "Version 2"
}

func TestChannelBindingRequiresDirectSSO(t *testing.T) {
	f := setup(t, func(c *config.Config) { c.RequireSSO = true; c.TrustedProxies = []string{"127.0.0.1/32"} }, "")
	p, _, err := f.store.CreateProject(model.Project{Name: "Fixture", WorkspacePath: t.TempDir()})
	must(t, err)
	f.raw("GET", "/api/projects/"+p.ID+"/channel-bindings", nil, nil, 403)
}

func TestChannelExhaustedLeaseUnblocksFIFO(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Lease fixture", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "first", ConversationID: "room", ConversationKind: "group"}, false)
	must(t, err)
	for _, body := range []string{"first reply", "second reply"} {
		origin := &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: b.ID, CausalID: body, ChannelTarget: model.ChannelTarget{ConversationID: "room", ReplyToID: body}}}
		m, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", ChannelOrigin: origin}, nil)
		must(t, err)
		must(t, f.store.UpdateMessage(m.ID, model.MessagePatch{ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: body}}))
	}
	handler := f.s.ChannelHandler(map[string]string{"first": "a", "second": "b"})
	a := fakeAdapter{handler, "a"}
	poll := func(adapter fakeAdapter) []model.ChannelItem {
		return decodeResponse[struct{ Items []model.ChannelItem }](t, adapter.expect(t, "GET", "/channel/v1/outbox", nil, 200)).Items
	}
	clock, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer clock.Close()
	var last model.ChannelItem
	for attempt := 1; attempt <= 8; attempt++ {
		items := poll(a)
		if len(items) != 1 || items[0].Content != "first reply" || items[0].LeaseID == last.LeaseID {
			t.Fatalf("attempt %d: %+v", attempt, items)
		}
		last = items[0]
		if len(poll(a)) != 0 {
			t.Fatal("live lease allowed another claim")
		}
		_, err = clock.Exec("UPDATE channel_outbox SET available_at=? WHERE id=?", time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), last.ID)
		must(t, err)
	}
	if items := poll(fakeAdapter{handler, "b"}); len(items) != 0 {
		t.Fatal(items)
	}
	thread, err := f.store.GetThread(c.ID)
	must(t, err)
	eq(t, thread.ChannelDead, 0)
	ws := f.ws(nil)
	items := poll(a)
	if len(items) != 1 || items[0].Content != "second reply" {
		t.Fatalf("after eighth expiry: %+v", items)
	}
	delivery := event(t, ws, "message.updated", nil).Data["message"].(map[string]any)
	origin := delivery["channel_origin"].(map[string]any)
	eq(t, origin["outbound"].(map[string]any)["delivery_status"], any("dead"))
	updated := event(t, ws, "thread.updated", nil).Data["thread"].(map[string]any)
	eq(t, updated["id"], any(c.ID))
	eq(t, updated["channel_dead_items"], any(float64(1)))
	a.expect(t, "POST", "/channel/v1/outbox/"+last.ID+"/ack", model.ChannelAck{LeaseID: last.LeaseID, Status: "sent"}, 409)
	const notices = "/channel/v1/outbox/dead/claim"
	claimNotice := func(adapter fakeAdapter) *model.ChannelDeadNotice {
		t.Helper()
		return decodeResponse[struct{ Notice *model.ChannelDeadNotice }](t, adapter.expect(t, "POST", notices, nil, 200)).Notice
	}
	other := fakeAdapter{handler, "b"}
	if claimNotice(other) != nil {
		t.Fatal("another adapter could claim the notice")
	}
	want := model.ChannelDeadNotice{OutboxID: last.ID, ConversationID: "room", Kind: "reply", Attempts: 8, LastError: "Delivery lease expired"}
	if got := claimNotice(a); got == nil || *got != want {
		t.Fatal(got)
	}
	a.expect(t, "POST", "/channel/v1/outbox/"+items[0].ID+"/ack", model.ChannelAck{LeaseID: items[0].LeaseID, Status: "failed", Retryable: true, Error: "temporary"}, 200)
	if claimNotice(a) != nil {
		t.Fatal("notice repeated or produced for pending retry")
	}
	_, err = clock.Exec("UPDATE channel_outbox SET available_at='' WHERE id=?", items[0].ID)
	must(t, err)
	retry := poll(a)[0]
	a.expect(t, "POST", "/channel/v1/outbox/"+retry.ID+"/ack", model.ChannelAck{LeaseID: retry.LeaseID, Status: "failed", Error: "platform rejected"}, 200)
	want.OutboxID, want.Attempts, want.LastError = retry.ID, 2, "platform rejected"
	if got := claimNotice(a); got == nil || *got != want || claimNotice(a) != nil {
		t.Fatal(got)
	}

	if items := poll(a); len(items) != 0 {
		t.Fatal(items)
	}
}

func TestChannelBindingListChecksProject(t *testing.T) {
	f := setup(t, nil, "")
	p, _, err := f.store.CreateProject(model.Project{Name: "Empty bindings", WorkspacePath: t.TempDir()})
	must(t, err)
	body := f.request("GET", "/api/projects/"+p.ID+"/channel-bindings", nil, 200)
	got := decodeResponse[struct{ Bindings []model.ChannelBinding }](t, body)
	if got.Bindings == nil || len(got.Bindings) != 0 {
		t.Fatal(got)
	}
	f.request("GET", "/api/projects/nonexistent/channel-bindings", nil, 404)
}

func TestChannelDiscoveryAPI(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Fixture", WorkspacePath: t.TempDir()})
	must(t, err)
	handler := f.s.ChannelHandler(map[string]string{"adapter": "token"})
	a := fakeAdapter{handler, "token"}
	const discover = "/channel/v1/discoveries"
	path := "/api/projects/" + p.ID + "/channel-bindings"
	body := model.ChannelConversation{ID: "room", Kind: "group"}
	fakeAdapter{handler, "wrong"}.expect(t, "POST", discover, body, 401)
	a.expect(t, "DELETE", discover, nil, 405)
	empty := decodeResponse[struct{ Discoveries []model.AdapterDiscovery }](t, a.expect(t, "GET", discover, nil, 200))
	eq(t, len(empty.Discoveries), 0)
	a.expect(t, "GET", path, nil, 404)
	a.expect(t, "POST", discover, model.ChannelConversation{ID: "room", Kind: "other"}, 400)
	a.expect(t, "POST", discover, body, 200)
	if got := a.expect(t, "GET", "/channel/v1/bindings", nil, 200); bytes.Contains(got, []byte("room")) {
		t.Fatal(string(got))
	}
	type listing struct{ Discoveries []model.ChannelDiscovery }
	result := decodeResponse[listing](t, f.request("GET", path, nil, 200))
	eq(t, len(result.Discoveries), 1)
	eq(t, result.Discoveries[0].AdapterID, "adapter")
	f.request("POST", path, model.ChannelBinding{AdapterID: "adapter", ConversationID: "room", ConversationKind: "group", ThreadID: c.ID}, 200)
	a.expect(t, "POST", discover, body, 200) // delayed signal after bind
	result = decodeResponse[listing](t, f.request("GET", path, nil, 200))
	eq(t, len(result.Discoveries), 0)
}

func TestChannelAutoBindRunningMode(t *testing.T) {
	f := setup(t, nil, "")
	p, _, err := f.store.CreateProject(model.Project{Name: "Template", WorkspacePath: t.TempDir()})
	must(t, err)
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	const path = "/api/channel-autobind/mock"
	policy := map[string]any{
		"template_project": p.ID, "name": "dm:{conversation_id}",
		"tenant_keys": []string{"tenant"}, "hourly_limit": 5,
	}
	modes := func() model.AutoBindPolicy {
		t.Helper()
		data := op.expect(t, "GET", path, nil, 200)
		return decodeResponse[struct{ Policy model.AutoBindPolicy }](t, data).Policy
	}
	op.expect(t, "PUT", path, policy, 200)
	eq(t, modes().RunningMode, "queue")
	eq(t, modes().TopicMode, "shared")
	for _, mode := range []any{nil, "invalid", "legacy"} {
		policy["outbound_mode"] = mode
		op.expect(t, "PUT", path, policy, 400)
	}
	policy["outbound_mode"] = "explicit"
	policy["exec_policy"] = response{"sandbox_mode": "unknown"}
	op.expect(t, "PUT", path, policy, 400)
	policy["exec_policy"] = response{"runner_bridge": "isolated"}
	op.expect(t, "PUT", "/ops/channel-autobind/mock", policy, 200)
	eq(t, modes().OutboundMode, "explicit")
	eq(t, modes().ExecPolicy.RunnerBridge, "isolated")
	policy["topic_mode"] = "per_topic"
	policy["running_mode"] = "steer"
	op.expect(t, "PUT", path, policy, 200)
	eq(t, modes().RunningMode, "steer")
	eq(t, modes().TopicMode, "per_topic")
	policy["running_mode"] = "invalid"
	op.expect(t, "PUT", path, policy, 400)
	eq(t, modes().RunningMode, "steer")
	eq(t, modes().TopicMode, "per_topic")
	delete(policy, "running_mode")
	policy["topic_mode"] = "invalid"
	op.expect(t, "PUT", path, policy, 400)
	delete(policy, "topic_mode")
	op.expect(t, "PUT", path, policy, 200)
	eq(t, modes().RunningMode, "queue")
	eq(t, modes().TopicMode, "shared")
}

func TestAdapterDiscoveryProjection(t *testing.T) {
	f := setup(t, nil, "")
	handler := f.s.ChannelHandler(map[string]string{"one": "first", "two": "second"})
	one, two := fakeAdapter{handler, "first"}, fakeAdapter{handler, "second"}
	for _, chat := range []struct {
		a  fakeAdapter
		id string
	}{{one, "mine"}, {two, "other"}} {
		chat.a.expect(t, "POST", "/channel/v1/discoveries", model.ChannelConversation{ID: chat.id, Kind: "group", Title: "Title"}, 200)
	}
	data := one.expect(t, "GET", "/channel/v1/discoveries?adapter=two", nil, 200)
	var res struct{ Discoveries []map[string]any }
	must(t, json.Unmarshal(data, &res))
	if len(res.Discoveries) != 1 {
		t.Fatal(string(data))
	}
	item := res.Discoveries[0]
	lastSeen, _ := item["last_seen"].(string)
	if len(item) != 4 || item["id"] != "mine" || item["kind"] != "group" || item["title"] != "Title" || lastSeen == "" {
		t.Fatal(item)
	}
	fakeAdapter{handler, "wrong"}.expect(t, "GET", "/channel/v1/discoveries", nil, 401)
	one.expect(t, "PUT", "/api/channel-autobind/one", nil, 404)
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	op.expect(t, "GET", "/api/projects", nil, 404)
	op.expect(t, "GET", "/channel/v1/bindings", nil, 404)
}

func TestExplicitOutboundOwner(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:owner")
	headers := map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:other", "Origin": "https://test.example"}
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = headers["Origin"]
	}, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "mock", ConversationID: "room", ConversationKind: "group"}, false)
	must(t, err)
	base := "/api/projects/" + p.ID
	bindings := base + "/channel-bindings"
	alerts := base + "/channel-ops-alerts"
	patch := func(body string, code int) {
		t.Helper()
		f.raw("PATCH", bindings+"/"+b.ID, strings.NewReader(body), headers, code)
	}
	const enable = `{"outbound_mode":"explicit"}`
	patch(enable, 403)
	patch(`{"outbound_mode":""}`, 403)
	patch(`{"outbound_mode":"legacy"}`, 403)
	f.raw("POST", bindings, strings.NewReader(enable), headers, 403)
	f.raw("GET", alerts, nil, headers, 403)
	f.raw("POST", alerts+"/unknown/ack", strings.NewReader("{}"), headers, 403)
	adapter := fakeAdapter{f.s.ChannelHandler(map[string]string{"mock": "test-token"}), "test-token"}
	adapter.expect(t, "GET", alerts, nil, 404)
	adapter.expect(t, "PATCH", bindings+"/"+b.ID, response{"outbound_mode": "explicit"}, 404)
	headers["X-SSO-Sub"] = "sso:owner"
	for _, bad := range []string{`null`, `"automatic"`, `true`} {
		patch(`{"outbound_mode":`+bad+`}`, 400)
	}
	for _, mode := range []string{"legacy", "", "explicit"} {
		patch(`{"outbound_mode":"`+mode+`"}`, 200)
		patch(`{"running_mode":"steer"}`, 200)
		data, _ := f.raw("GET", bindings, nil, headers, 200)
		inv := decodeResponse[model.ChannelInventory](t, data)
		if len(inv.Bindings) != 1 || inv.Bindings[0].OutboundMode != mode {
			t.Fatal(inv.Bindings)
		}
	}
	m, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "streaming", ChannelOrigin: &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: b.ID, CausalID: "delivery"}}}, nil)
	must(t, err)
	must(t, f.store.UpdateMessage(m.ID, model.MessagePatch{Status: new("error"), ChannelFinish: &model.ChannelFinish{Kind: "turn_failed"}}))
	read := func() []model.ChannelOpsAlert {
		data, _ := f.raw("GET", alerts+"?unacked=true", nil, headers, 200)
		return decodeResponse[struct{ Alerts []model.ChannelOpsAlert }](t, data).Alerts
	}
	list := read()
	if len(list) != 1 || list[0].DeliveryID != "delivery" {
		t.Fatal(list)
	}
	f.raw("POST", alerts+"/"+list[0].ID+"/ack", strings.NewReader("{}"), headers, 200)
	if len(read()) != 0 {
		t.Fatal("alert still open")
	}
}

func TestChannelSchedulingAck(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Fixture", WorkspacePath: t.TempDir(), CoordinatorDriver: "agy", CoordinatorModel: "missing"})
	must(t, err)
	must(t, f.store.CreateBridgePairing("runner", model.BridgePairing{Name: "Device", AllowedMode: "runner"}))
	id, err := f.store.RedeemBridgePairing("runner", "runner", "key")
	must(t, err)
	_, err = f.store.ConnectBridge(id, "test", model.BridgeCapabilities{SupportsCoordinator: true, SupportsExecPolicy: true, SupportsLocalWorkspace: true})
	must(t, err)
	b, err := f.s.orch.BindChannel(model.ChannelBinding{AdapterID: "mock", ProjectID: p.ID, ThreadID: c.ID, ConversationID: "room", ConversationKind: "group", OutboundMode: "explicit", ExecPolicy: &model.ExecutionPolicy{RunnerBridge: id}}, true)
	must(t, err)
	adapter := fakeAdapter{f.s.ChannelHandler(map[string]string{"mock": "token"}), "token"}
	post := func(id string, code int) string {
		e := model.ChannelEvent{EventID: id, MessageIDs: []string{id}, ReplyToID: id, Conversation: model.ChannelConversation{Kind: "group", ID: "room"}, Sender: model.ChannelSender{ID: "member", Tenant: "internal"}, Text: "Start"}
		data := adapter.expect(t, "POST", "/channel/v1/events", e, code)
		if code != 200 {
			return ""
		}
		return decodeResponse[model.ChannelResult](t, data).Status
	}
	queue := func(n int) { q, err := f.store.ListQueuedTurns(c.ID); must(t, err); eq(t, len(q), n) }
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer conn.Close()
	_, err = conn.Exec("CREATE TRIGGER fail_alert BEFORE INSERT ON channel_ops_alerts BEGIN SELECT RAISE(ABORT,'storage unavailable'); END")
	must(t, err)
	post("first", 503)
	queue(1)
	_, err = conn.Exec("DROP TRIGGER fail_alert")
	must(t, err)
	eq(t, post("first", 200), "duplicate")
	queue(0)
	eq(t, post("second", 200), "accepted")
	eq(t, post("second", 200), "duplicate")
	queue(0)
	alerts, err := f.store.ListChannelOpsAlerts(p.ID, true)
	must(t, err)
	eq(t, len(alerts), 2)
	eq(t, alerts[0].Kind, "turn_failed")
	messages, err := f.store.ListMessages(c.ID, 10)
	must(t, err)
	eq(t, len(messages), 4)
	eq(t, messages[3].Status, "error")
	if !strings.Contains(messages[3].Content, "not advertised") {
		t.Fatal(messages[3].Content)
	}
	must(t, f.s.orch.PatchChannel(p.ID, b.ID, model.ChannelBindingPatch{ExecPolicy: &model.ExecutionPolicy{}}))
	eq(t, post("third", 200), "accepted")
	select {
	case <-f.run.started:
		f.run.finish <- "Done"
	case <-time.After(5 * time.Second):
		t.Fatal("queue wedged")
	}
}
