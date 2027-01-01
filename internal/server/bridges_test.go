package server

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestBridgeReassignment(t *testing.T) {
	f, _, worker := reviewFixture(t, "")
	f.request("GET", "/api/bridges", nil, 403)
	f.branchRequest("/api/bridges/pairings", response{"name": "fixture", "mode": "runner"}, 403)
	must(t, f.store.CreateBridgePairing("sample", model.BridgePairing{Name: "example", AllowedMode: "runner"}))
	id, err := f.store.RedeemBridgePairing("sample", "runner", "fixture")
	must(t, err)
	_, err = f.store.ConnectBridge(id, "test", model.BridgeCapabilities{SupportsLocalWorkspace: true})
	must(t, err)
	_, err = f.s.orch.AssignBridge(worker.ID, id)
	must(t, err)
	w, err := f.s.orch.AssignBridge(worker.ID, "")
	must(t, err)
	if w != nil {
		t.Fatal("assignment still present")
	}
}

func TestBridgeAdminHTTP(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.DisabledDrivers = []string{"pi"}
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
	must(t, f.store.CreateBridgePairing("runner", model.BridgePairing{Name: "Device", AllowedMode: "runner"}))
	device, err := f.store.RedeemBridgePairing("runner", "runner", "device-key")
	must(t, err)
	_, err = f.store.ConnectBridge(device, "v1.4.0", model.BridgeCapabilities{
		SupportsLocalWorkspace: true, Drivers: []model.BridgeDriverCapability{{Name: "claude", LoggedIn: true}, {Name: "pi", LoggedIn: true}},
	})
	must(t, err)
	for _, path := range []string{"/api/bridges", "/api/bridges/" + device} {
		raw, _ := f.raw("GET", path, nil, auth, 200)
		if strings.Contains(string(raw), "\"pi\"") || !strings.Contains(string(raw), "\"claude\"") {
			t.Fatalf("unexpected bridge options on %s", path)
		}
	}
	f.raw("POST", "/api/projects/"+p.ID+"/threads", strings.NewReader(`{"title":"Blocked","driver":"pi","auto_start":false,"bridge_id":"`+device+`"}`), auth, 400)
	data, _ = f.raw("POST", "/api/projects/"+p.ID+"/threads", strings.NewReader(`{"title":"Remote","driver":"claude","auto_start":false,"bridge_id":"`+device+`"}`), auth, 200)
	remote := decodeResponse[reviewThreadResult](t, data).Thread
	eq(t, remote.BridgeID, device)
	eq(t, remote.WorkspaceMode, "shared")
	eq(t, remote.CheckoutPath, "")
	eq(t, remote.BranchName, "")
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

func TestCreateWorkerWithProjectRunner(t *testing.T) {
	f := setup(t, func(cfg *config.Config) { cfg.ClaudeBin = "/missing/claude" }, "")
	must(t, f.store.CreateBridgePairing("runner", model.BridgePairing{Name: "Device", AllowedMode: "runner"}))
	id, err := f.store.RedeemBridgePairing("runner", "runner", "device-key")
	must(t, err)
	_, err = f.store.ConnectBridge(id, "test", model.BridgeCapabilities{SupportsExecPolicy: true, SupportsLocalWorkspace: true, Drivers: []model.BridgeDriverCapability{{Name: "claude", LoggedIn: true, Models: []string{"remote"}, Efforts: []string{"custom"}}}})
	must(t, err)
	p, _, err := f.store.CreateProject(model.Project{Name: "Remote", WorkspacePath: t.TempDir(), ExecPolicy: &model.ExecutionPolicy{RunnerBridge: id}})
	must(t, err)
	path := "/api/projects/" + p.ID + "/threads"
	body := response{"title": "Remote", "driver": "claude", "model": "remote", "effort": "custom", "auto_start": false}
	w := decodeResponse[reviewThreadResult](t, f.request("POST", path, body, 200)).Thread
	eq(t, w.BridgeID, "")
	eq(t, w.WorkspaceMode, "shared")
	eq(t, w.Effort, "custom")
	for key, value := range map[string]string{"driver": "codex", "model": "unsupported", "effort": "invalid"} {
		prev := body[key]
		body[key] = value
		f.request("POST", path, body, 400)
		body[key] = prev
	}
}

func TestOperatorPolicies(t *testing.T) {
	f := setup(t, nil, "")
	op := fakeAdapter{f.s.OperatorHandler(), ""}
	must(t, f.store.CreateBridgePairing("hash", model.BridgePairing{Name: "Test", AllowedMode: "runner"}))
	id, err := f.store.RedeemBridgePairing("hash", "runner", "key")
	must(t, err)
	path := "/ops/bridges/" + id
	op.expect(t, "PATCH", path, response{"policy": response{"max_turns": -1}}, 400)
	op.expect(t, "PATCH", path, response{"policy": response{"max_turns": 3}}, 200)
	eq(t, decodeResponse[struct{ Bridge model.AgentBridge }](t, op.expect(t, "GET", path, nil, 200)).Bridge.Policy.MaxTurns, 3)
	p, _, err := f.store.CreateProject(model.Project{Name: "Test", WorkspacePath: t.TempDir()})
	must(t, err)
	path = "/ops/projects/" + p.ID
	for _, bad := range []response{{}, {"name": "other"}, {"approval_mode": "auto_all", "exec_policy": nil}, {"exec_policy": response{"unknown": true}}, {"exec_policy": response{"sandbox_mode": "invalid"}}} {
		op.expect(t, "PATCH", path, bad, 400)
	}
	op.expect(t, "PATCH", path, response{"exec_policy": response{"runner_bridge": "test"}}, 200)
	eq(t, decodeResponse[struct{ Project model.Project }](t, op.expect(t, "GET", path, nil, 200)).Project.ExecPolicy.RunnerBridge, "test")
	op.expect(t, "PATCH", path, response{"exec_policy": nil}, 200)
	got, err := f.store.GetProject(p.ID)
	must(t, err)
	eq(t, got.ExecPolicy == nil, true)
}
