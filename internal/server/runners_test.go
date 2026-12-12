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
	master, err := remote.New(f.store, t.TempDir(), "127.0.0.1:8443")
	must(t, err)
	enabled, err := New(Options{Config: f.cfg, Store: f.store, Orchestrator: f.s.orch, Worktrees: f.wm, Bus: f.bus, Remote: master})
	must(t, err)
	defer enabled.Shutdown(t.Context())
	for _, tc := range []struct {
		server       *Server
		addr, origin string
		want         int
	}{
		{f.s, "127.0.0.1:1234", "https://test.example", 404},
		{enabled, "127.0.0.1:1234", "https://test.example", 200},
		{enabled, "127.0.0.1:1234", "https://other.example", 403},
		{enabled, "127.0.0.1:1234", "", 403},
		{enabled, "192.0.2.1:1234", "https://test.example", 403},
	} {
		req := httptest.NewRequest(http.MethodPost, "https://test.example/api/runners/pair", strings.NewReader(`{"name":"fixture"}`))
		req.RemoteAddr = tc.addr
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("X-SSO-User", "test")
		req.Header.Set("X-SSO-Sub", "sso:fixture")
		out := httptest.NewRecorder()
		tc.server.ServeHTTP(out, req)
		if out.Code != tc.want {
			t.Fatalf("got %d want %d", out.Code, tc.want)
		}
	}
}
