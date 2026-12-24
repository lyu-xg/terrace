package server

import (
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuardSettings(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:owner")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = "https://test.example"
	}, "")
	auth := map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:owner", "Origin": "https://test.example"}
	const path = "/api/settings/guardrails"
	f.raw("PUT", path, nil, nil, 403)
	f.raw("GET", path, nil, nil, 403)
	read := func() orchestrator.GuardStatus {
		b, h := f.raw(http.MethodGet, path, nil, auth, 200)
		eq(t, h.Get("Cache-Control"), "no-store")
		return decodeResponse[orchestrator.GuardStatus](t, b)
	}
	eq(t, read().Policy.Enabled, false)
	f.raw("PUT", path, strings.NewReader(`{"enabled":true,"stall_minutes":2}`), auth, 200)
	for _, bad := range []string{`{}`, `{"enabled":true}`, `{"enabled":true,"stall_minutes":2,"wall_minutes":1}`, `{"enabled":false,"thread_cost_usd":-1}`, `{"enabled":true,"extra":1}`, `{"enabled":null}`, `{"enabled":true,"enabled":false}`, `{"enabled":true,"project_tokens":4}`} {
		f.raw("PUT", path, strings.NewReader(bad), auth, 400)
	}
	eq(t, read().Policy.StallMinutes, 2)
	must(t, os.WriteFile(filepath.Join(f.cfg.DataDir, orchestrator.GuardFile), []byte("{"), 0600))
	f.s.orch.LoadGuards(f.cfg.DataDir)
	if s := read(); s.LastError == "" || s.Policy.StallMinutes != 2 {
		t.Fatal(s)
	}
}

func TestGuardIdleCompactSkip(t *testing.T) {
	f, _, now := idleFixture(t, 150000, 0)
	f.s.idleCompact.status.Policy.Enabled = true
	f.s.orch.ConfigureGuards(orchestrator.GuardPolicy{Enabled: true, ThreadTokens: 1, WindowMinutes: 60}, "")
	f.s.ScanIdleCompactOnce(t.Context(), now)
	s := f.idleStatus()
	if s.LastError != "" || s.ActiveCompacts != 0 || len(f.s.idleCompact.attempted) != 0 {
		t.Fatal(s)
	}
}
