package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/remote"
)

func TestRunnerManagementBoundary(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.TrustedProxies = []string{"127.0.0.1/32"}
		cfg.ExpectedOrigin = "https://test.example"
	}, "")
	master, err := remote.New(f.store, t.TempDir(), "127.0.0.1:8443", "fixture-build")
	must(t, err)
	enabled, err := New(Options{Config: f.cfg, Store: f.store, Orchestrator: f.s.orch, Worktrees: f.wm, Bus: f.bus, Remote: master, Version: "v9.9.9"})
	must(t, err)
	defer enabled.Shutdown(t.Context())
	for _, tc := range []struct {
		server               *Server
		action, addr, origin string
		want                 int
		body                 string
	}{
		// With the listener off an operator can read setup guidance and nothing else.
		{f.s, "status", "127.0.0.1:1234", "https://test.example", 200, `"enabled":false`},
		{f.s, "pair", "127.0.0.1:1234", "https://test.example", 409, "Remote runners are off"},
		{f.s, "status", "192.0.2.1:1234", "https://test.example", 403, ""},
		{f.s, "status", "127.0.0.1:1234", "https://other.example", 403, ""},
		{enabled, "pair", "127.0.0.1:1234", "https://test.example", 200, `"expires":`},
		{enabled, "status", "127.0.0.1:1234", "https://test.example", 200, `"pending":[{"name":"fixture"`},
		// A release build tells the dialog to offer the release installer.
		{enabled, "status", "127.0.0.1:1234", "https://test.example", 200, `"release":true`},
		{enabled, "pair", "127.0.0.1:1234", "https://other.example", 403, ""},
		{enabled, "pair", "127.0.0.1:1234", "", 403, ""},
		{enabled, "pair", "192.0.2.1:1234", "https://test.example", 403, ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "https://test.example/api/runners/"+tc.action, strings.NewReader(`{"name":"fixture"}`))
		req.RemoteAddr = tc.addr
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("X-SSO-User", "test")
		req.Header.Set("X-SSO-Sub", "sso:fixture")
		out := httptest.NewRecorder()
		tc.server.ServeHTTP(out, req)
		if out.Code != tc.want || !strings.Contains(out.Body.String(), tc.body) {
			t.Fatalf("%s: got %d %s, want %d containing %s", tc.action, out.Code, out.Body.String(), tc.want, tc.body)
		}
		if tc.action == "status" && tc.want == 200 && strings.Contains(out.Body.String(), "hash") {
			t.Fatal("status leaked a pairing hash")
		}
	}
}
