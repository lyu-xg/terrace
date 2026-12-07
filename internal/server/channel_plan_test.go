package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestChannelOperatorSocketAndIdentity(t *testing.T) {
	for _, sso := range []bool{false, true} {
		f := setup(t, func(c *config.Config) { c.RequireSSO = sso }, "")
		f.raw("GET", "/api/channel-bindings", nil, nil, 403)
		f.raw("POST", "/api/channel-bindings/apply", strings.NewReader("{}"), nil, 403)
		adapter := fakeAdapter{f.s.ChannelHandler(map[string]string{"fixture": "token"}), "token"}
		adapter.expect(t, "GET", "/api/channel-bindings", nil, 404)
		adapter.expect(t, "POST", "/api/channel-bindings/apply", map[string]any{}, 404)

		unixRequest := func(method, path, body string, want int) {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.UnixAddr{Net: "unix", Name: "web.sock"}))
			w := httptest.NewRecorder()
			f.s.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("SSO=%t %s %s: %d %s", sso, method, path, w.Code, w.Body.String())
			}
		}
		if sso {
			unixRequest("GET", "/api/channel-bindings", "", 403)
			unixRequest("POST", "/api/channel-bindings/apply", "{}", 403)
		} else {
			unixRequest("GET", "/api/channel-bindings", "", 200)
			unixRequest("HEAD", "/api/channel-bindings", "", 200)
			unixRequest("POST", "/api/channel-bindings/apply", `{"dryRun":true,"bindings":[]}`, 400)
		}
	}
}

func TestChannelPlanThroughAuthenticatedWebProxy(t *testing.T) {
	f := setup(t, func(c *config.Config) { c.RequireSSO = true }, "")
	p, _, err := f.store.CreateProject(model.Project{Name: "Test project", WorkspacePath: t.TempDir()})
	must(t, err)
	entry := model.ChannelBindEntry{ProjectID: p.ID, AdapterID: "example", ConversationID: "room", ConversationKind: "group"}
	for _, tc := range []struct {
		trustedPeer, dryRun bool
		wantCode            int
		wantStatus          string
	}{
		{false, false, 403, ""},
		{true, true, 200, "would_create"},
		{true, false, 200, "created"},
	} {
		body, err := json.Marshal(response{"bindings": []model.ChannelBindEntry{entry}, "dry_run": tc.dryRun})
		must(t, err)
		r := httptest.NewRequest("POST", "/api/channel-bindings/apply", strings.NewReader(string(body)))
		ctx := context.WithValue(r.Context(), http.LocalAddrContextKey, &net.UnixAddr{Net: "unix", Name: "web.sock"})
		r = r.WithContext(context.WithValue(ctx, approvalProxyKey{}, tc.trustedPeer))
		r.Header.Set("X-SSO-User", "Example operator")
		r.Header.Set("X-SSO-Sub", "sso:example")
		r.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		eq(t, w.Code, tc.wantCode)
		if tc.wantStatus != "" {
			report := decodeResponse[struct{ Results []model.ChannelPlanResult }](t, w.Body.Bytes())
			eq(t, len(report.Results), 1)
			eq(t, report.Results[0].Status, tc.wantStatus)
		}
	}
}
