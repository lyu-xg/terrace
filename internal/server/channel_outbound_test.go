package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestChannelOutboundListeners(t *testing.T) {
	for _, sso := range []bool{false, true} {
		f := setup(t, func(c *config.Config) { c.RequireSSO = sso }, "")
		p, c, err := f.store.CreateProject(model.Project{Name: "Build", WorkspacePath: t.TempDir()})
		must(t, err)
		b, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "example", ConversationID: "build", ConversationKind: "group"}, false)
		must(t, err)
		for _, method := range []string{"send", "record"} {
			path := "/api/channels/outbound/" + method
			data := model.ChannelOutboundInput{ThreadID: c.ID, Content: "Fixture", IdempotencyKey: method}
			raw, err := json.Marshal(data)
			must(t, err)
			f.raw("POST", path, strings.NewReader(string(raw)), nil, 403)
			web := func(unix, trusted bool, want int) {
				t.Helper()
				r := httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
				if unix {
					r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.UnixAddr{Net: "unix", Name: "web.sock"}))
				}
				if trusted {
					r = r.WithContext(context.WithValue(r.Context(), approvalProxyKey{}, true))
					r.Header.Set("X-SSO-User", "Example operator")
					r.Header.Set("X-SSO-Sub", "sso:example")
					r.Header.Set("Origin", "http://example.com")
				}
				w := httptest.NewRecorder()
				f.s.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("SSO=%v %s: %d %s", sso, path, w.Code, w.Body.String())
				}
			}
			if sso {
				web(true, false, 403)
				web(true, true, 200)
			} else {
				web(true, false, 200)
			}
			op := fakeAdapter{f.s.OperatorHandler(), ""}
			r := decodeResponse[model.ChannelOutboundResult](t, op.expect(t, "POST", path, data, 200))
			eq(t, r.Status, "duplicate")
			eq(t, r.BindingID, b.ID)
			if method == "send" {
				t.Setenv("TERRACE_CHANNEL_SECRET_GUARD", "block")
				data.IdempotencyKey = "blocked"
				data.Content = "gho_" + strings.Repeat("a", 36)
				body := string(op.expect(t, "POST", path, data, 400))
				if !strings.Contains(body, model.ErrChannelSecretBlocked.Error()) || strings.Contains(body, data.Content) {
					t.Fatal("expected safe rejection detail")
				}
			}
		}
	}
}

func TestChannelOutboundAdapterAndReceipts(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "bot", ConversationID: "room", ConversationKind: "group"}, false)
	must(t, err)
	handler := f.s.ChannelHandler(map[string]string{"bot": "fixture", "other": "different"})
	a, other, op := fakeAdapter{handler, "fixture"}, fakeAdapter{handler, "different"}, fakeAdapter{f.s.OperatorHandler(), ""}
	const record = "/channel/v1/outbound/record"
	const send = "/api/channels/outbound/send"
	in := model.ChannelOutboundInput{BindingID: b.ID, Content: "Update", PlatformMessageID: "one"}
	fakeAdapter{handler, "bad"}.expect(t, "POST", record, in, 401)
	a.expect(t, "POST", send, in, 404)
	a.expect(t, "GET", "/healthz", nil, 404)
	a.expect(t, "POST", "/api/threads/"+c.ID+"/approvals/request/decision", nil, 404)
	other.expect(t, "POST", record, in, 404)
	in.AdapterID = b.AdapterID
	other.expect(t, "POST", record, in, 403)
	in.AdapterID = ""
	a.expect(t, "POST", record, model.ChannelOutboundInput{ConversationID: "unbound", Content: "ignore", PlatformMessageID: "skip"}, 404)
	op.expect(t, "POST", send, model.ChannelOutboundInput{BindingID: b.ID, TopicID: "missing", Content: "skip"}, 400)
	in.BindingID = "missing"
	a.expect(t, "POST", record, in, 404)
	in.BindingID = b.ID
	in.SentAt = "yesterday"
	a.expect(t, "POST", record, in, 400)
	in.SentAt = ""
	in.ContentKind = "unknown"
	a.expect(t, "POST", record, in, 400)
	in.ContentKind = "mixed"
	for _, bad := range []model.ChannelOutboundInput{
		{BindingID: b.ID, Content: "skip", PlatformMessageID: "one"},
		{BindingID: b.ID, Content: "skip", PlatformMessageIDs: []string{"one"}},
		{BindingID: b.ID, Content: "skip", SentAt: "2026-04-01T12:00:00Z"},
		{BindingID: b.ID, Content: strings.Repeat("界", 5462)},
	} {
		op.expect(t, "POST", send, bad, 400)
		a.expect(t, "POST", "/channel/v1/outbound/send", bad, 400)
	}
	in.Content = strings.Repeat("界", 10922) + "ab"
	a.expect(t, "POST", record, in, 200)
	in.Content += "c"
	a.expect(t, "POST", record, in, 400)
	in.Content = "next"
	in.PlatformMessageID = "two"
	a.expect(t, "POST", record, in, 200)
	in.PlatformMessageID = ""
	in.PlatformMessageIDs = []string{"one", "two"}
	a.expect(t, "POST", record, in, 409)
	in.PlatformMessageIDs = nil
	in.IdempotencyKey = "key"
	r := decodeResponse[model.ChannelOutboundResult](t, op.expect(t, "POST", send, in, 200))
	eq(t, r.Status, "queued")
	items := decodeResponse[struct{ Items []model.ChannelItem }](t, a.expect(t, "GET", "/channel/v1/outbox", nil, 200)).Items
	eq(t, len(items), 1)
	eq(t, items[0].ID, r.OutboxID)
	a.expect(t, "POST", "/channel/v1/outbox/"+r.OutboxID+"/ack", model.ChannelAck{Status: "sent", LeaseID: items[0].LeaseID, PlatformMessageIDs: []string{"one", "one"}}, 400)
	events, stop := f.bus.Subscribe()
	defer stop()
	a.expect(t, "POST", "/channel/v1/outbox/"+r.OutboxID+"/ack", model.ChannelAck{Status: "sent", LeaseID: items[0].LeaseID, PlatformMessageIDs: []string{"three", "four"}}, 200)
	select {
	case event := <-events:
		eq(t, event.Type, "message.updated")
		m := event.Data["message"].(model.Message)
		eq(t, m.ID, r.MessageID)
		eq(t, m.ChannelOrigin.Outbound.DeliveryStatus, "sent")
	case <-time.After(time.Second):
		t.Fatal("missing delivery update")
	}
	echo := decodeResponse[model.ChannelOutboundResult](t, a.expect(t, "POST", record, model.ChannelOutboundInput{ConversationID: "room", Content: "echo", PlatformMessageID: "four"}, 200))
	eq(t, echo.Status, "duplicate")
	eq(t, echo.MessageID, r.MessageID)
	discoveries, err := f.store.ListChannelDiscoveries()
	must(t, err)
	eq(t, len(discoveries), 0)
}

func TestChannelOutboundAdapterScope(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "bot", ConversationID: "room", ConversationKind: "group"}, false)
	must(t, err)
	handler := f.s.ChannelHandler(map[string]string{"bot": "fixture", "other": "different"})
	a, other := fakeAdapter{handler, "fixture"}, fakeAdapter{handler, "different"}
	const send = "/channel/v1/outbound/send"
	fakeAdapter{handler, "bad"}.expect(t, "POST", send, nil, 401)
	for _, in := range []model.ChannelOutboundInput{
		{BindingID: b.ID, Content: "By binding"},
		{ThreadID: c.ID, Content: "By thread"},
		{ConversationID: b.ConversationID, Content: "By conversation"},
	} {
		other.expect(t, "POST", send, in, 404)
		in.AdapterID = "other"
		other.expect(t, "POST", send, in, 404)
		in.AdapterID = b.AdapterID
		if body := other.expect(t, "POST", send, in, 403); !strings.Contains(string(body), "Adapter identity mismatch") {
			t.Fatal(string(body))
		}
		got := decodeResponse[model.ChannelOutboundResult](t, a.expect(t, "POST", send, in, 200))
		eq(t, got.Status, "queued")
		eq(t, got.BindingID, b.ID)
		eq(t, got.ThreadID, c.ID)
	}
	t.Setenv("TERRACE_CHANNEL_SECRET_GUARD", "block")
	blocked := model.ChannelOutboundInput{BindingID: b.ID, Content: "gho_" + strings.Repeat("a", 36)}
	body := string(a.expect(t, "POST", send, blocked, 400))
	if !strings.Contains(body, model.ErrChannelSecretBlocked.Error()) || strings.Contains(body, blocked.Content) {
		t.Fatal("expected safe secret guard rejection")
	}
}

func TestChannelOutboundSocket(t *testing.T) {
	f := setup(t, func(c *config.Config) { c.RequireSSO = true }, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "bot", ConversationID: "room", ConversationKind: "direct", TopicMode: "on_reply"}, false)
	must(t, err)

	// Exercise a same-UID client on the adapter socket with no Web proxy identity.
	socket, err := net.Listen("unix", filepath.Join(t.TempDir(), "channel.sock"))
	must(t, err)
	srv := &http.Server{Handler: f.s.ChannelHandler(map[string]string{"bot": "fixture"})}
	go srv.Serve(socket)
	defer srv.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket.Addr().String())
	}}
	defer transport.CloseIdleConnections()
	const payload = `{"conversation_id":"room","content":"Update","open_topic":true,"thread_context":"Internal note","idempotency_key":"update"}`
	send := func(token string, want int) response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", "http://localhost/channel/v1/outbound/send", strings.NewReader(payload))
		must(t, err)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := transport.RoundTrip(req)
		must(t, err)
		defer res.Body.Close()
		eq(t, res.StatusCode, want)
		var result response
		must(t, json.NewDecoder(res.Body).Decode(&result))
		return result
	}
	send("", 401)
	first := send("fixture", 200)
	if first["status"] != "queued" || first["created_thread"] != true || first["binding_id"] != b.ID || first["thread_id"] == c.ID {
		t.Fatal(first)
	}
	retry := send("fixture", 200)
	if retry["status"] != "duplicate" || retry["created_thread"] != false || retry["thread_id"] != first["thread_id"] || retry["message_id"] != first["message_id"] || retry["outbox_id"] != first["outbox_id"] {
		t.Fatal(retry)
	}
	conn, err := sql.Open("sqlite", f.cfg.DBPath)
	must(t, err)
	defer conn.Close()
	var content, origin, note string
	must(t, conn.QueryRow(`SELECT o.content,o.origin_json,json_extract(m.channel_origin_json,'$.outbound.thread_context')
 FROM channel_outbox o JOIN messages m ON m.id=o.message_id WHERE o.id=? AND o.thread_id=? AND m.id=?`,
		first["outbox_id"], first["thread_id"], first["message_id"]).Scan(&content, &origin, &note))
	eq(t, note, "Internal note")
	eq(t, content, "Update")
	if strings.Contains(origin, "thread_context") || strings.Contains(origin, note) {
		t.Fatal("internal context in delivery metadata")
	}
}

func TestExplicitProactiveSend(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "bot", ConversationID: "room", ConversationKind: "group", TopicMode: "on_reply"}, false)
	must(t, err)
	must(t, f.s.orch.PatchChannel(p.ID, b.ID, model.ChannelBindingPatch{Outbound: new("explicit")}))
	handler := f.s.ChannelHandler(map[string]string{"bot": "fixture", "other": "other-token"})
	a := fakeAdapter{handler, "fixture"}
	const send = "/channel/v1/outbound/send"
	const out = "/channel/v1/outbox"
	in := model.ChannelOutboundInput{BindingID: b.ID, Content: "Public update"}
	fakeAdapter{handler, "invalid"}.expect(t, "POST", send, in, 401)
	fakeAdapter{handler, "other-token"}.expect(t, "POST", send, in, 404)
	for _, endpoint := range []struct {
		client fakeAdapter
		path   string
	}{{a, send}, {fakeAdapter{f.s.OperatorHandler(), ""}, "/api/channels/outbound/send"}} {
		for _, open := range []bool{false, true} {
			in.OpenTopic = open
			r := decodeResponse[model.ChannelOutboundResult](t, endpoint.client.expect(t, "POST", endpoint.path, in, 200))
			if r.Status != "queued" || r.Created != open || (r.ThreadID != c.ID) != open {
				t.Fatal(r)
			}
			items := decodeResponse[struct{ Items []model.ChannelItem }](t, a.expect(t, "GET", out, nil, 200)).Items
			if len(items) != 1 || items[0].ID != r.OutboxID || items[0].ThreadID != r.ThreadID || items[0].Content != in.Content {
				t.Fatal(items)
			}
			a.expect(t, "POST", out+"/"+r.OutboxID+"/ack", model.ChannelAck{Status: "sent", LeaseID: items[0].LeaseID, PlatformMessageIDs: []string{"platform-" + r.OutboxID}}, 200)
		}
	}
}

func TestChannelOutboundOpenTopic(t *testing.T) {
	for _, quote := range []bool{false, true} {
		f := setup(t, nil, "")
		p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
		must(t, err)
		b, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "bot", ConversationID: "chat", ConversationKind: "direct"}, false)
		must(t, err)
		op := fakeAdapter{f.s.OperatorHandler(), ""}
		const send = "/api/channels/outbound/send"
		note := strings.Repeat("界", 10922) + "ok"
		in := response{"binding_id": b.ID, "content": "Public update", "open_topic": true, "idempotency_key": "update", "thread_context": note}
		op.expect(t, "POST", send, in, 400)
		mode := "on_reply"
		must(t, f.s.orch.ConfigureChannel(p.ID, b.ID, &mode, nil, nil, false))
		op.expect(t, "POST", "/api/channels/outbound/record", in, 400)
		for _, key := range []string{"root_id", "topic_id", "thread_id"} {
			in[key] = "other"
			op.expect(t, "POST", send, in, 400)
			delete(in, key)
		}
		in["thread_context"] = note + "!"
		op.expect(t, "POST", send, in, 400)
		in["thread_context"], in["thread_id"] = note, c.ID
		raw := op.expect(t, "POST", send, in, 200)
		r := decodeResponse[model.ChannelOutboundResult](t, raw)
		if r.ThreadID == c.ID || !r.Created || r.Status != "queued" || !strings.Contains(string(raw), `"created_thread":true`) {
			t.Fatal(r)
		}
		replay := decodeResponse[response](t, op.expect(t, "POST", send, in, 200))
		if replay["status"] != "duplicate" || replay["created_thread"] != false || replay["thread_id"] != r.ThreadID || replay["message_id"] != r.MessageID {
			t.Fatal(replay)
		}
		a := fakeAdapter{f.s.ChannelHandler(map[string]string{"bot": "fixture"}), "fixture"}
		const out = "/channel/v1/outbox"
		items := decodeResponse[struct{ Items []model.ChannelItem }](t, a.expect(t, "GET", out, nil, 200)).Items
		if len(items) != 1 || items[0].Target != (model.ChannelTarget{ConversationID: "chat"}) || items[0].Content != "Public update" || items[0].ThreadID != r.ThreadID {
			t.Fatal(items)
		}
		a.expect(t, "POST", out+"/"+r.OutboxID+"/ack", model.ChannelAck{Status: "sent", LeaseID: items[0].LeaseID, PlatformMessageIDs: []string{"opening"}}, 200)
		e := model.ChannelEvent{EventID: "reply", MessageIDs: []string{"reply"}, ReplyToID: "reply", Conversation: model.ChannelConversation{ID: "chat", Kind: "direct"}, Sender: model.ChannelSender{ID: "member"}, Text: "What changed?", Topic: model.ChannelTopic{RootID: "opening", QuoteChain: quote}}
		if !quote {
			e.Topic.ID = "topic"
		}
		follow := decodeResponse[model.ChannelResult](t, a.expect(t, "POST", "/channel/v1/events", e, 200))
		eq(t, follow.ThreadID, r.ThreadID)
		select {
		case turn := <-f.run.started:
			if turn.ThreadID != r.ThreadID || !strings.Contains(turn.TurnContext, "Public update\nInternal context (not sent to chat): "+note) {
				t.Fatal("missing opening message or complete note", quote, len(turn.TurnContext))
			}
			f.run.finish <- "Answer"
		case <-time.After(10 * time.Second):
			t.Fatal("no reply turn")
		}
	}
}

func TestChannelRecorderScope(t *testing.T) {
	f := setup(t, nil, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	b, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "bot", ConversationID: "room", ConversationKind: "group"}, false)
	must(t, err)
	full := map[string]string{"bot": "full"}
	h := f.s.ChannelHandlerWithRecorders(full, map[string]string{"bot": "rec", "other": "separate"})
	rec := fakeAdapter{h, "rec"}
	const record = "/channel/v1/outbound/record"
	in := model.ChannelOutboundInput{BindingID: b.ID, Content: "notice", PlatformMessageID: "m1"}
	for _, route := range []string{
		"POST outbound/send", "GET outbound/record", "POST events", "GET outbox",
		"POST outbox/x/ack", "POST outbox/dead/claim", "GET bindings", "POST discoveries",
		"GET discoveries", "POST resolve", "POST attachments", "GET unknown",
	} {
		method, path, _ := strings.Cut(route, " ")
		rec.expect(t, method, "/channel/v1/"+path, nil, 403)
	}
	fakeAdapter{h, "bad"}.expect(t, "POST", record, in, 401)
	fakeAdapter{h, "separate"}.expect(t, "POST", record, in, 404)
	in.AdapterID = "other"
	rec.expect(t, "POST", record, in, 403)
	in.AdapterID = ""
	rec.expect(t, "POST", record, in, 200)
	fakeAdapter{h, "full"}.expect(t, "GET", "/channel/v1/bindings", nil, 200)
	ambiguous := f.s.ChannelHandlerWithRecorders(full, map[string]string{"other": "full"})
	fakeAdapter{ambiguous, "full"}.expect(t, "POST", record, in, 401)
	inv := decodeResponse[model.ChannelInventory](t, f.request("GET", "/api/projects/"+p.ID+"/channel-bindings", nil, 200))
	eq(t, len(inv.Outbound), 1)
	eq(t, inv.Outbound[0], model.ChannelOutboundProgress{ThreadID: c.ID, BindingID: b.ID, Unseen: 1})
}
