package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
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
