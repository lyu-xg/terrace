package server

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/notify"
	"github.com/lyu-xg/terrace/internal/webpush"
)

type recordingSender struct{ sent chan string }

func (recordingSender) Allowed(endpoint string) bool {
	return strings.HasPrefix(endpoint, "https://web.push.apple.com/")
}

func (r recordingSender) Send(_ context.Context, endpoint string, _ webpush.Keys, msg webpush.Message) error {
	r.sent <- string(msg.Payload)
	return nil
}

func pushFixture(t *testing.T, sso bool, proxies []string) (*fixture, recordingSender) {
	t.Helper()
	f := setup(t, func(conf *config.Config) {
		conf.RequireSSO = sso
		conf.TrustedProxies = proxies
		conf.ExpectedOrigin = "https://test.example"
	}, "")
	sender := recordingSender{sent: make(chan string, 8)}
	f.s.notify = notify.New(notify.Options{Store: f.store, Sender: sender, PublicKey: "BSyntheticPublicKey"})
	return f, sender
}

func subscriptionBody(t *testing.T, endpoint string) string {
	t.Helper()
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	must(t, err)
	auth := make([]byte, 16)
	rand.Read(auth)
	return `{"endpoint":"` + endpoint + `","keys":{"p256dh":"` + base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes()) +
		`","auth":"` + base64.RawURLEncoding.EncodeToString(auth) + `"},"label":"Synthetic phone","locale":"zh-CN"}`
}

func TestPushRoutesRequireDirectSSO(t *testing.T) {
	// No service: the routes say so.
	plain := setup(t, nil, "")
	plain.raw(http.MethodGet, "/api/notify", nil, nil, http.StatusNotFound)
	meta := decodeResponse[map[string]any](t, plain.request("GET", "/api/meta", nil, http.StatusOK))
	eq(t, meta["web_push"], any(false))

	// Local mode, and SSO behind a proxy that cannot vouch for a direct user,
	// both refuse: an agent on the host must not register a device.
	local, _ := pushFixture(t, false, []string{"127.0.0.1/32"})
	local.raw(http.MethodGet, "/api/notify", nil, nil, http.StatusForbidden)
	untrusted, _ := pushFixture(t, true, nil)
	headers := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example"}
	untrusted.raw(http.MethodGet, "/api/notify", nil, headers, http.StatusForbidden)
	untrusted.raw(http.MethodPost, "/api/notify/subscriptions", strings.NewReader(subscriptionBody(t, "https://web.push.apple.com/QSynthetic")), headers, http.StatusForbidden)
	data, _ := untrusted.raw(http.MethodGet, "/api/meta", nil, headers, http.StatusOK)
	if !strings.Contains(string(data), `"web_push":false`) {
		t.Fatalf("meta = %s", data)
	}
}

func TestPushRoutes(t *testing.T) {
	f, sender := pushFixture(t, true, []string{"127.0.0.1/32"})
	alice := map[string]string{"X-SSO-User": "Alice", "X-SSO-Sub": "sso:alice", "Origin": "https://test.example"}
	bob := map[string]string{"X-SSO-User": "Bob", "X-SSO-Sub": "sso:bob", "Origin": "https://test.example"}

	data, _ := f.raw(http.MethodGet, "/api/meta", nil, alice, http.StatusOK)
	if !strings.Contains(string(data), `"web_push":true`) {
		t.Fatalf("meta = %s", data)
	}
	type state struct {
		PublicKey string                   `json:"public_key"`
		Devices   []model.PushSubscription `json:"devices"`
		Settings  model.NotifySettings     `json:"settings"`
	}
	data, _ = f.raw(http.MethodGet, "/api/notify", nil, alice, http.StatusOK)
	initial := decodeResponse[state](t, data)
	eq(t, initial.PublicKey, "BSyntheticPublicKey")
	eq(t, len(initial.Devices), 0)
	if !strings.Contains(string(data), `"devices":[]`) || !strings.Contains(string(data), `"projects":{}`) {
		t.Fatalf("empty state must use empty collections: %s", data)
	}

	f.raw(http.MethodPost, "/api/notify/subscriptions", strings.NewReader(subscriptionBody(t, "https://attacker.example/push")), alice, http.StatusBadRequest)
	f.raw(http.MethodPost, "/api/notify/subscriptions", strings.NewReader(`{"endpoint":"https://web.push.apple.com/Q","keys":{"p256dh":"x","auth":"y"}}`), alice, http.StatusBadRequest)
	f.raw(http.MethodPost, "/api/notify/subscriptions", strings.NewReader(subscriptionBody(t, "https://web.push.apple.com/QSynthetic")),
		map[string]string{"X-SSO-User": "Alice", "X-SSO-Sub": "sso:alice", "Origin": "https://other.example"}, http.StatusForbidden)
	data, _ = f.raw(http.MethodPost, "/api/notify/subscriptions", strings.NewReader(subscriptionBody(t, "https://web.push.apple.com/QSynthetic")), alice, http.StatusOK)
	if strings.Contains(string(data), "web.push.apple.com") || strings.Contains(string(data), "p256dh") || strings.Contains(string(data), "sso:alice") {
		t.Fatalf("subscription response leaks secrets: %s", data)
	}
	device := decodeResponse[struct{ Device model.PushSubscription }](t, data).Device
	eq(t, device.Service, "apple")
	eq(t, device.Locale, "zh")
	eq(t, device.Label, "Synthetic phone")

	data, _ = f.raw(http.MethodGet, "/api/notify", nil, alice, http.StatusOK)
	if listed := decodeResponse[state](t, data); len(listed.Devices) != 1 || listed.Devices[0].ID != device.ID {
		t.Fatalf("devices = %s", data)
	}
	if strings.Contains(string(data), "web.push.apple.com") {
		t.Fatalf("device list leaks the endpoint: %s", data)
	}
	data, _ = f.raw(http.MethodGet, "/api/notify", nil, bob, http.StatusOK)
	eq(t, len(decodeResponse[state](t, data).Devices), 0)
	f.raw(http.MethodDelete, "/api/notify/subscriptions/"+device.ID, nil, bob, http.StatusNotFound)

	// Test notification, with its short rate limit.
	data, _ = f.raw(http.MethodPost, "/api/notify/test", strings.NewReader(`{}`), alice, http.StatusOK)
	if !strings.Contains(string(data), `"ok":true`) {
		t.Fatalf("test = %s", data)
	}
	if payload := <-sender.sent; !strings.Contains(payload, `"type":"test"`) {
		t.Fatalf("payload = %s", payload)
	}
	f.raw(http.MethodPost, "/api/notify/test", nil, alice, http.StatusTooManyRequests)
	f.raw(http.MethodPost, "/api/notify/test", strings.NewReader(`{}`), bob, http.StatusNotFound)

	project, _, err := f.store.CreateProject(model.Project{Name: "Push project", WorkspacePath: t.TempDir()})
	must(t, err)
	data, _ = f.raw(http.MethodPut, "/api/notify/projects/"+project.ID, strings.NewReader(`{"muted":true}`), alice, http.StatusOK)
	if !strings.Contains(string(data), `"`+project.ID+`":{"muted":true}`) {
		t.Fatalf("mute = %s", data)
	}
	f.raw(http.MethodPut, "/api/notify/projects/"+project.ID, strings.NewReader(`{}`), alice, http.StatusBadRequest)
	f.raw(http.MethodPut, "/api/notify/projects/proj_missing", strings.NewReader(`{"muted":true}`), alice, http.StatusNotFound)
	data, _ = f.raw(http.MethodGet, "/api/notify", nil, bob, http.StatusOK)
	if len(decodeResponse[state](t, data).Settings.Projects) != 0 {
		t.Fatalf("mutes are per user: %s", data)
	}

	data, _ = f.raw(http.MethodPost, "/api/notify/notifications/ntf_unknown/opened", strings.NewReader(`{}`), alice, http.StatusOK)
	if !strings.Contains(string(data), `"opened":false`) {
		t.Fatalf("opened = %s", data)
	}

	// A browser's rotated subscription replaces the device in place, and only
	// while the device is still its user's.
	rotate := func(oldEndpoint, endpoint string, headers map[string]string, status int) []byte {
		t.Helper()
		body := `{"old_endpoint":"` + oldEndpoint + `",` + strings.TrimPrefix(subscriptionBody(t, endpoint), "{")
		data, _ := f.raw(http.MethodPost, "/api/notify/subscriptions/rotate", strings.NewReader(body), headers, status)
		return data
	}
	rotate("https://web.push.apple.com/QSynthetic", "https://web.push.apple.com/QRotated", bob, http.StatusNotFound)
	rotate("https://web.push.apple.com/QUnknown", "https://web.push.apple.com/QRotated", alice, http.StatusNotFound)
	rotate("", "https://web.push.apple.com/QRotated", alice, http.StatusBadRequest)
	rotate("https://web.push.apple.com/QSynthetic", "https://attacker.example/push", alice, http.StatusBadRequest)
	data = rotate("https://web.push.apple.com/QSynthetic", "https://web.push.apple.com/QRotated", alice, http.StatusOK)
	rotated := decodeResponse[struct{ Device model.PushSubscription }](t, data).Device
	eq(t, rotated.ID, device.ID)
	eq(t, rotated.Label, "Synthetic phone")
	eq(t, rotated.Locale, "zh")
	if strings.Contains(string(data), "QRotated") {
		t.Fatalf("rotation response leaks the endpoint: %s", data)
	}
	data, _ = f.raw(http.MethodGet, "/api/notify", nil, alice, http.StatusOK)
	if listed := decodeResponse[state](t, data); len(listed.Devices) != 1 || listed.Devices[0].ID != device.ID {
		t.Fatalf("devices after rotation = %s", data)
	}

	f.raw(http.MethodDelete, "/api/notify/subscriptions/"+device.ID, nil, alice, http.StatusOK)
	f.raw(http.MethodDelete, "/api/notify/subscriptions/"+device.ID, nil, alice, http.StatusNotFound)
	// A rotation that arrives after the device was removed does not bring it back.
	rotate("https://web.push.apple.com/QRotated", "https://web.push.apple.com/QRotatedAgain", alice, http.StatusNotFound)
	data, _ = f.raw(http.MethodGet, "/api/notify", nil, alice, http.StatusOK)
	eq(t, len(decodeResponse[state](t, data).Devices), 0)
}

func TestServiceWorkerAtRoot(t *testing.T) {
	f := setup(t, nil, "")
	data, headers := f.raw(http.MethodGet, "/sw.js", nil, nil, http.StatusOK)
	if !strings.HasPrefix(headers.Get("Content-Type"), "text/javascript") || headers.Get("Cache-Control") != "no-cache" {
		t.Fatalf("headers = %v", headers)
	}
	for _, want := range []string{`addEventListener("push"`, `addEventListener("notificationclick"`, "terrace.notification-open"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("sw.js lacks %q", want)
		}
	}
	if strings.Contains(string(data), `addEventListener("fetch"`) {
		t.Fatal("the service worker must not intercept fetches")
	}
}

func TestPresenceReportThreadIDs(t *testing.T) {
	report, ok := presenceReport(websocket.MessageText, []byte(`{"type":"presence","thread_ids":[
		"", "   ", "chat_other", "thr_bad/id", "thr_good", "thr_good", "thr_0002", "thr_0003",
		"thr_0004", "thr_0005", "thr_0006", "thr_0007", "thr_0008", "thr_0009"]}`))
	want := []string{"thr_good", "thr_0002", "thr_0003", "thr_0004", "thr_0005", "thr_0006", "thr_0007", "thr_0008"}
	if !ok || !slices.Equal(report.ThreadIDs, want) {
		t.Fatalf("filtered thread IDs = %v", report.ThreadIDs)
	}
	report, ok = presenceReport(websocket.MessageText, []byte(`{"type":"presence","thread_ids":[""]}`))
	if !ok || report.ThreadIDs == nil || len(report.ThreadIDs) != 0 {
		t.Fatal("filtered IDs must not imply legacy presence")
	}
}

func TestPresenceOverWebSocket(t *testing.T) {
	f, _ := pushFixture(t, true, []string{"127.0.0.1/32"})
	presence := f.s.notify.Presence()
	headers := http.Header{"X-Sso-User": {"Alice"}, "X-Sso-Sub": {"sso:alice"}, "Origin": {"https://test.example"}}
	conn := f.dialWS("", headers)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"presence","visible":true,"focused":true,"idle_ms":500}`)))
	waitFor(t, func() bool { return presence.Present("sso:alice", time.Now()) })
	if presence.Present("sso:bob", time.Now()) {
		t.Fatal("presence leaked to another subject")
	}
	present := func(thread string) bool { return presence.PresentInThread("sso:alice", thread, time.Now()) }
	if !present("thr_other") {
		t.Fatal("a legacy frame must cover every thread")
	}
	must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"presence","visible":true,"focused":true,"thread_ids":["thr_main","thr_worker"]}`)))
	waitFor(t, func() bool { return present("thr_main") && present("thr_worker") && !present("thr_other") })
	must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"presence","visible":true,"focused":true,"thread_ids":[]}`)))
	waitFor(t, func() bool {
		return presence.Present("sso:alice", time.Now()) && !present("thr_main") && !present("thr_worker")
	})
	must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"presence","visible":false,"focused":false,"idle_ms":0}`)))
	waitFor(t, func() bool { return !presence.Present("sso:alice", time.Now()) })
	must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"presence","visible":true,"focused":true,"idle_ms":0}`)))
	waitFor(t, func() bool { return presence.Present("sso:alice", time.Now()) })
	conn.Close(websocket.StatusNormalClosure, "")
	waitFor(t, func() bool { return !presence.Present("sso:alice", time.Now()) })
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in 5 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
