package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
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
	event := model.ChannelEvent{EventID: "batch", MessageIDs: []string{"m1", "m2"}, ReplyToID: "m2", Conversation: model.ChannelConversation{ID: "group", Kind: "group", Title: "Build room"}, Sender: model.ChannelSender{ID: "s", Name: "A\n[lex]", Tenant: "internal", Role: "owner"}, Text: "Verify the build."}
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
	if !req.ChannelBound || !strings.Contains(req.TurnContext, "[Sender: A lex (member)]") || len(req.Attachments) != 1 {
		t.Fatalf("request: %+v", req)
	}
	f.run.finish <- "Build passed."
	const out = "/channel/v1/outbox"
	a.expect(t, "HEAD", out, nil, 405)
	type envelope struct{ Items []model.ChannelItem }
	items := decodeResponse[envelope](t, a.expect(t, "GET", out+"?wait=3", nil, 200)).Items
	if len(items) != 1 || items[0].Content != "Build passed." || items[0].Target.ReplyToID != "m2" {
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
func TestChannelBindingRequiresDirectSSO(t *testing.T) {
	f := setup(t, func(c *config.Config) { c.RequireSSO = true; c.TrustedProxies = []string{"127.0.0.1/32"} }, "")
	p, _, err := f.store.CreateProject(model.Project{Name: "Fixture", WorkspacePath: t.TempDir()})
	must(t, err)
	f.raw("GET", "/api/projects/"+p.ID+"/channel-bindings", nil, nil, 403)
}
