package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/remote"
)

func runnerTestServers(t *testing.T) (*fixture, *Server) {
	t.Helper()
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.TrustedProxies = []string{"127.0.0.1/32"}
		cfg.ExpectedOrigin = "https://test.example"
	}, "")
	master, err := remote.New(f.store, t.TempDir(), "127.0.0.1:8443", "fixture-build")
	must(t, err)
	orch := orchestrator.New(orchestrator.Options{Store: f.store, Worktrees: f.wm, Bus: f.bus, Remote: master})
	enabled, err := New(Options{Config: f.cfg, Store: f.store, Orchestrator: orch, Worktrees: f.wm, Bus: f.bus, Remote: master, Version: "v9.9.9"})
	must(t, err)
	return f, enabled
}

func TestRunnerManagementBoundary(t *testing.T) {
	f, enabled := runnerTestServers(t)
	defer enabled.Shutdown(t.Context())
	for _, tc := range []struct {
		server               *Server
		action, addr, origin string
		want                 int
		body                 string
	}{
		// The listener may be off during recovery. Both paths still require direct SSO.
		{f.s, "status", "127.0.0.1:1234", "https://test.example", 200, `"enabled":false`},
		{f.s, "pair", "127.0.0.1:1234", "https://test.example", 409, "Remote runners are off"},
		{f.s, "place", "192.0.2.1:1234", "https://test.example", 403, ""},
		{enabled, "place", "127.0.0.1:1234", "https://other.example", 403, ""},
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

func TestRunnerPlacementRecovery(t *testing.T) {
	f, enabled := runnerTestServers(t)
	defer enabled.Shutdown(t.Context())
	p, _, err := f.store.CreateProject(model.Project{Name: "Sample"})
	must(t, err)
	w, err := f.store.CreateThread(model.Thread{ProjectID: p.ID, WorkspaceMode: "worktree", BranchName: "sample", BaseBranch: "main"})
	must(t, err)
	must(t, f.store.AddPairing("fixture", "Sample laptop", time.Now().Add(time.Minute)))
	id, _, err := f.store.PairRunner("fixture", "sample-key")
	must(t, err)

	request := func(s *Server, action, fields string, want int, contains string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://test.example/api/runners/"+action, strings.NewReader(`{"thread":"`+w.ID+`",`+fields+`}`))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://test.example")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("X-SSO-User", "test")
		req.Header.Set("X-SSO-Sub", "sso:fixture")
		out := httptest.NewRecorder()
		s.ServeHTTP(out, req)
		if out.Code != want || !strings.Contains(out.Body.String(), contains) {
			t.Fatalf("%s: got %d %s, want %d containing %s", action, out.Code, out.Body.String(), want, contains)
		}
	}
	remoteHost := `"runner":"` + id + `","source":""`
	local := `"runner":"","source":"` + id + `"`
	request(f.s, "place", remoteHost, 409, "Remote runners are off")
	request(enabled, "place", remoteHost, 200, `"runner":"`+id+`"`)
	request(enabled, "place", `"runner":""`, 400, "Refresh")
	request(enabled, "place", `"runner":"","source":""`, 409, "runner_changed")
	must(t, f.store.SetRunnerUnsynced(w.ID, id, true))
	request(enabled, "place", local, 409, "runner_changed")
	request(enabled, "place", local+`,"ack_unsynced":true`, 200, `"runner":""`)

	request(enabled, "place", remoteHost, 200, `"runner":"`+id+`"`)
	must(t, f.store.SetRunnerUnsynced(w.ID, id, true))
	must(t, enabled.remote.Revoke(id))
	request(enabled, "status", `"runner":""`, 200, `"runner_name":"Sample laptop"`)
	request(f.s, "status", `"runner":""`, 200, `"name":"Sample laptop"`)
	request(f.s, "place", local, 409, "runner_changed")
	request(f.s, "place", local+`,"ack_unsynced":true`, 200, `"enabled":false`)
	placed, dirty, err := f.store.RunnerPlacement(w.ID)
	must(t, err)
	eq(t, placed, "")
	eq(t, dirty, false)
}
