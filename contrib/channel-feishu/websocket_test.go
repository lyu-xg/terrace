package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	ws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

// Exercise the executable's run path, including the real SDK's bootstrap,
// protobuf frames, application callback, acknowledgement and reconnect.
func TestRunReceivesAcrossDisconnect(t *testing.T) {
	conns := make(chan *websocket.Conn, 4)
	var connects atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case ws.GenEndpointUri:
			connects.Add(1)
			jsonReply(w, ws.EndpointResp{Data: &ws.Endpoint{Url: "ws://" + r.Host + "/gateway?service_id=1", ClientConfig: &ws.ClientConfig{ReconnectCount: -1, PingInterval: 600}}})
		case "/gateway":
			upgrader := websocket.Upgrader{}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			conns <- conn
		case "/open-apis/auth/v3/tenant_access_token/internal":
			io.WriteString(w, `{"code":0,"tenant_access_token":"fictional","expire":1000}`)
		case "/open-apis/contact/v3/users/fake-person":
			io.WriteString(w, `{"code":0,"data":{"user":{"name":"Example"}}}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	var coreReady atomic.Bool
	events := make(chan event, 8)
	socket := testSocket(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/v1/bindings":
			if !coreReady.Load() {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `{"bindings":[{"conversation_id":"example-chat","topic_mode":"shared"}]}`)
		case "/channel/v1/outbox":
			io.WriteString(w, `{"items":[]}`)
		case "/channel/v1/events":
			var ev event
			if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
				t.Error(err)
			}
			events <- ev
			io.WriteString(w, `{"status":"accepted"}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	})
	dir := t.TempDir()
	cfg := config{socket: socket, tenant: "app-tenant", app: "example-app", bot: "example-bot", spool: filepath.Join(dir, "state"), secretFile: filepath.Join(dir, "secret"), tokenFile: filepath.Join(dir, "token")}
	check(t, os.WriteFile(cfg.secretFile, []byte("test-only"), 0600))
	check(t, os.WriteFile(cfg.tokenFile, []byte("fake-token"), 0600))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, srv.URL) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			check(t, err)
		case <-time.After(4 * time.Second):
			t.Error("adapter did not stop")
		}
	}()
	connection := func() *websocket.Conn {
		t.Helper()
		select {
		case c := <-conns:
			return c
		case <-time.After(5 * time.Second):
			t.Fatal("waiting for SDK connection")
			return nil
		}
	}
	send := func(c *websocket.Conn, id, tenant string) {
		t.Helper()
		msg := fmt.Sprintf(`{"schema":"2.0","header":{"event_type":"im.message.receive_v1","event_id":"delivery-%s"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"fake-person","union_id":"group-wide-person","user_id":"tenant-person"},"tenant_key":%q},"message":{"message_id":%q,"chat_id":"example-chat","chat_type":"p2p","message_type":"text","content":"{\"text\":\"@_user_1 hello @_user_10\"}","mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"example-bot"}},{"key":"@_user_10","name":"Test User","id":{"open_id":"example-user"}}]}}}`, id, tenant, id)
		headers := ws.Headers{}
		headers.Add(ws.HeaderType, "event")
		headers.Add(ws.HeaderMessageID, id)
		frame := ws.Frame{Method: int32(ws.FrameTypeData), Headers: headers, Payload: []byte(msg)}
		b, err := frame.Marshal()
		check(t, err)
		check(t, c.WriteMessage(websocket.BinaryMessage, b))
		check(t, c.SetReadDeadline(time.Now().Add(3*time.Second)))
		for {
			_, b, err := c.ReadMessage()
			check(t, err)
			var reply ws.Frame
			check(t, reply.Unmarshal(b))
			if reply.Method != int32(ws.FrameTypeData) {
				continue
			}
			var ack ws.Response
			check(t, json.Unmarshal(reply.Payload, &ack))
			if ack.StatusCode != 200 {
				t.Fatal("callback did not acknowledge persisted event", ack.StatusCode)
			}
			break
		}
	}
	first := connection()
	send(first, "m-one", "app-tenant")
	check(t, first.Close())
	second := connection()
	defer second.Close()
	send(second, "m-one", "app-tenant")
	send(second, "m-two", "elsewhere")
	coreReady.Store(true)
	got := map[string]string{}
	for len(got) < 2 {
		select {
		case ev := <-events:
			if len(ev.Messages) != 1 || ev.Chat.Kind != "direct" || ev.MentionedBot == nil || !*ev.MentionedBot || ev.Text != "@Bot hello @Test User" {
				t.Fatal(ev)
			}
			if ev.Sender.Name != "Example" || ev.Sender.ID != "fake-person" || ev.Sender.StableID != "group-wide-person" || ev.Sender.StableIDType != "union_id" {
				t.Fatal(ev.Sender)
			}
			if _, dup := got[ev.Reply]; dup {
				t.Fatal("duplicate event")
			}
			got[ev.Reply] = ev.Sender.Tenant
		case <-time.After(7 * time.Second):
			t.Fatal("missing durable event", got)
		}
	}
	if got["m-one"] != "internal" || got["m-two"] != "external" || connects.Load() < 2 {
		t.Fatal(got, connects.Load())
	}
}

func TestLeaseExpiresDuringPlatformSend(t *testing.T) {
	var sends, acks atomic.Int32
	p := testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
		}
		w.WriteHeader(503)
	})
	c := channelClient(testSocket(t, func(w http.ResponseWriter, r *http.Request) { acks.Add(1); w.WriteHeader(200) }), "fake-token")
	a := adapter{s: storeFor(t, filepath.Join(t.TempDir(), "state")), c: c, p: p}
	// Acquire the token first so the clock is measuring a platform send.
	_, err := p.access(t.Context())
	check(t, err)
	i := item{ID: "lease-example", Lease: "short", Until: time.Now().Add(time.Second), Kind: "reply", Content: strings.Repeat("x", segmentBytes+1), Target: target{Chat: "example-chat"}}
	check(t, a.deliver(t.Context(), i))
	if sends.Load() != 1 || acks.Load() != 0 {
		t.Fatal("sent past lease or acked stale ownership", sends.Load(), acks.Load())
	}
}
