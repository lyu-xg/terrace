package server

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestBridgeUnknownBlocksLand(t *testing.T) {
	f, _, worker := reviewFixture(t, "")
	f.request("GET", "/api/bridges", nil, 403)
	f.branchRequest("/api/bridges/pairings", response{"name": "fixture", "mode": "runner"}, 403)
	must(t, f.store.CreateBridgePairing("sample", model.BridgePairing{Name: "example", AllowedMode: "runner"}))
	id, err := f.store.RedeemBridgePairing("sample", "runner", "fixture")
	must(t, err)
	_, err = f.store.ConnectBridge(id, "test", model.BridgeCapabilities{SupportsGitSync: true})
	must(t, err)
	_, err = f.s.orch.AssignBridge(worker.ID, id, false)
	must(t, err)
	for _, state := range []string{"pending", "unknown", "unsynced"} {
		must(t, f.store.SetBridgeSync(worker.ID, id, state, "", ""))
		hash := strings.Repeat("a", 40)
		data := f.branchRequest("/api/threads/"+worker.ID+"/land", response{"mode": "ff", "expected_head": hash, "expected_base": hash}, 409)
		eq(t, decodeResponse[map[string]string](t, data)["code"], "bridge_not_synced")
		if _, err = f.s.orch.AssignBridge(worker.ID, "", false); err == nil {
			t.Fatal("clearing must not bypass sync state")
		}
	}
	w, err := f.s.orch.AssignBridge(worker.ID, id, true)
	must(t, err)
	eq(t, w.SyncState, "synced")
}

func TestBridgeAdminHTTP(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.TrustedProxies = []string{"127.0.0.1/32"}
		cfg.ExpectedOrigin = "https://test.example"
	}, "")
	srv, err := bridge.New(f.store, f.s.orch, f.cfg.DataDir, "127.0.0.1:0", "")
	must(t, err)
	defer srv.Close()
	f.s.bridges = srv
	f.s.orch.SetBridgeServer(srv)
	auth := map[string]string{"Content-Type": "application/json", "X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example", "Sec-Fetch-Site": "same-origin"}
	data, _ := f.raw("POST", "/api/bridges/pairings", strings.NewReader(`{"name":"example","mode":"agent"}`), auth, 200)
	if decodeResponse[map[string]string](t, data)["ticket"] == "" {
		t.Fatal("missing ticket")
	}
	must(t, f.store.CreateBridgePairing("hash", model.BridgePairing{Name: "example", AllowedMode: "agent"}))
	id, err := f.store.RedeemBridgePairing("hash", "agent", "public")
	must(t, err)
	p, _, err := f.store.CreateProject(model.Project{Name: "Test", WorkspacePath: t.TempDir()})
	must(t, err)
	w, err := f.store.CreateThread(model.Thread{ProjectID: p.ID})
	must(t, err)
	f.raw("PATCH", "/api/bridges/"+id, strings.NewReader(`{"name":"new","policy":{"max_turns":2}}`), auth, 200)
	f.raw("PATCH", "/api/projects/"+p.ID, strings.NewReader(`{"default_bridge_id":"`+id+`"}`), auth, 200)
	p, err = f.store.GetProject(p.ID)
	must(t, err)
	eq(t, p.DefaultBridgeID, id)
	f.raw("PATCH", "/api/threads/"+w.ID+"/bridge", strings.NewReader(`{"bridge_id":"`+id+`"}`), auth, 200)
	f.raw("POST", "/api/bridges/"+id+"/revoke", nil, auth, 200)
	b, err := f.store.GetBridge(id)
	must(t, err)
	eq(t, b.Status, "revoked")
	eq(t, b.Policy.MaxTurns, 2)
}
