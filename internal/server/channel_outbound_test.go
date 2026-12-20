package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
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
	a.expect(t, "POST", "/channel/v1/outbound/send", in, 404)
	a.expect(t, "POST", send, in, 404)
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
