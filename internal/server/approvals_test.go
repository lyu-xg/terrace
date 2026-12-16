package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestApprovalDecisionRequiresDirectSSO(t *testing.T) {
	for _, requireSSO := range []bool{false, true} {
		t.Run(map[bool]string{false: "local-mode", true: "sso-mode"}[requireSSO], func(t *testing.T) {
			f := setup(t, func(conf *config.Config) {
				conf.RequireSSO = requireSSO
				conf.TrustedProxies = []string{"127.0.0.1/32"}
				conf.ExpectedOrigin = "https://test.example"
			}, "")
			project, thread, err := f.store.CreateProject(model.Project{
				Name: "Approval boundary", WorkspacePath: t.TempDir(), ApprovalMode: model.ApprovalModeStandard,
			})
			must(t, err)
			source, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant"}, nil)
			must(t, err)
			a, _, err := f.store.RequestApproval(model.Approval{
				ProjectID: project.ID, ThreadID: thread.ID, SourceMessageID: source.ID,
				ApprovalIntent: model.ApprovalIntent{Category: "external_message",
					Action: "Send external message", Target: "team@example.test", Scope: "once", Risk: "low"},
			}, model.PendingCoordinatorUpdate{}, nil, true)
			must(t, err)
			route := "/api/threads/" + thread.ID + "/approvals/" + a.ID + "/decision"
			ruleRoute := "/api/projects/" + project.ID + "/approval-rules"
			body := `{"decision":"approved","always_allow":true}`
			f.raw(http.MethodPost, route, strings.NewReader(body), nil, http.StatusForbidden)
			f.raw(http.MethodPost, ruleRoute, strings.NewReader(`{"category":"external_message","target_pattern":"*@example.test","match_mode":"glob"}`),
				nil, http.StatusForbidden)
			for _, role := range []string{"worker", "coordinator"} {
				for _, tool := range []string{"decide_approval", "approve_request", "create_approval_rule"} {
					if _, err := f.s.orch.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: project.ID, ThreadID: thread.ID, Role: role},
						tool, map[string]any{"request_id": a.ID, "decided_by": "Spoofed"}); err == nil {
						t.Fatalf("%s accepted approval tool %s", role, tool)
					}
				}
			}
			auth := map[string]string{"X-SSO-User": "Fixture%20User", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example"}
			if !requireSSO {
				f.raw(http.MethodPost, route, strings.NewReader(body), auth, http.StatusForbidden)
				return
			}
			f.raw(http.MethodPost, route, strings.NewReader(body),
				map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://other.example"}, http.StatusForbidden)
			f.raw(http.MethodPost, "/api/threads/"+thread.ID+"/approvals/stale/decision",
				strings.NewReader(body), auth, http.StatusConflict)
			data, _ := f.raw(http.MethodPost, route, strings.NewReader(body), auth, http.StatusOK)
			first := decodeResponse[struct{ Approval model.Approval }](t, data).Approval
			eq(t, first.DecidedBy, "Fixture User")
			eq(t, first.Decision, "approved")
			if strings.Contains(string(data), "sso:fixture") || first.RuleID == "" {
				t.Fatalf("missing rule or approval leaked actor subject: %+v", first)
			}
			data, _ = f.raw(http.MethodPost, route, strings.NewReader(body), auth, http.StatusOK)
			again := decodeResponse[struct{ Approval model.Approval }](t, data).Approval
			eq(t, again.RuleID, first.RuleID)
			eq(t, again.DecidedAt, first.DecidedAt)
			started := <-f.run.started
			if !strings.Contains(started.Prompt, "[Authenticated Terrace approval decision]") {
				t.Fatalf("unexpected resume prompt: %s", started.Prompt)
			}
			f.run.finish <- "Approved fixture complete."
		})
	}
}

func TestApprovalRejectsImplicitLoopbackProxy(t *testing.T) {
	f := setup(t, func(conf *config.Config) {
		conf.RequireSSO = true
	}, "")
	auth := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture"}
	metadata, _ := f.raw(http.MethodGet, "/api/meta", nil, auth, http.StatusOK)
	if decodeResponse[response](t, metadata)["approval_decisions"] != false {
		t.Fatal("implicit loopback can act as an approval proxy")
	}
	f.raw(http.MethodPost, "/api/threads/test/approvals/test/decision",
		strings.NewReader(`{"decision":"approved"}`), auth, http.StatusForbidden)
}

func TestApprovalRejectsSameUserUnixPeer(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "t-*")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	address := &net.UnixAddr{Name: filepath.Join(dir, "proxy.sock"), Net: "unix"}
	listener, err := net.ListenUnix("unix", address)
	must(t, err)
	defer listener.Close()
	client, err := net.DialUnix("unix", nil, address)
	must(t, err)
	defer client.Close()
	peer, err := listener.AcceptUnix()
	must(t, err)
	defer peer.Close()
	ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, peer.LocalAddr())
	request := httptest.NewRequestWithContext(ApprovalProxyContext(ctx, peer), "POST", "/approval", nil)
	if (security{}).trustedApprovalProxy(request) {
		t.Fatal("an agent sharing Terrace's UID can impersonate the SSO proxy")
	}
}

func TestProjectApprovalModePatchAndEvent(t *testing.T) {
	for _, requireSSO := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "sso"}[requireSSO], func(t *testing.T) {
			f := setup(t, func(cfg *config.Config) {
				cfg.RequireSSO = requireSSO
				cfg.TrustedProxies = []string{"127.0.0.1/32"}
			}, "")
			auth := http.Header{"X-Sso-User": {"Fixture"}, "X-Sso-Sub": {"sso:fixture"}}
			headers := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture"}
			created, _ := f.raw(http.MethodPost, "/api/projects", strings.NewReader(
				fmt.Sprintf(`{"name":"Mode fixture","workspace_path":%q,"approval_mode":"auto_all"}`, f.cfg.WorkspaceScanRoot)), headers, http.StatusOK)
			project := decodeResponse[projectResult](t, created).Project
			eq(t, project.ApprovalMode, model.ApprovalModeStandard)
			path := "/api/projects/" + project.ID
			if requireSSO {
				f.raw(http.MethodPatch, path, strings.NewReader(`{"approval_mode":"standard"}`), nil, http.StatusForbidden)
			}
			ws := f.ws(auth)
			for _, mode := range []string{model.ApprovalModeAutoLocal, model.ApprovalModeStandard, model.ApprovalModeAutoAll, model.ApprovalModeStandard} {
				data, _ := f.raw(http.MethodPatch, path, strings.NewReader(`{"approval_mode":"`+mode+`"}`), headers, http.StatusOK)
				eq(t, decodeResponse[projectResult](t, data).Project.ApprovalMode, mode)
				updated := event(t, ws, "project.updated", nil).Data["project"].(map[string]any)
				eq(t, updated["id"], any(project.ID))
				eq(t, updated["approval_mode"], any(mode))
			}
			for _, invalid := range []string{`"automatic"`, `"STANDARD"`, `""`, `null`, `false`} {
				f.raw(http.MethodPatch, path, strings.NewReader(`{"approval_mode":`+invalid+`}`), headers, http.StatusBadRequest)
			}
			f.raw(http.MethodPatch, path, strings.NewReader(`{"approval_mode":"auto_all"}`),
				map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://other.example"}, http.StatusForbidden)
			for _, role := range []string{"worker", "coordinator"} {
				for _, tool := range []string{"update_project", "update_project_settings", "set_approval_mode"} {
					if _, err := f.s.orch.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: project.ID, Role: role},
						tool, map[string]any{"approval_mode": "auto_all"}); err == nil {
						t.Fatalf("%s could mutate project approval via %s", role, tool)
					}
				}
			}
			data, _ := f.raw(http.MethodGet, path, nil, headers, http.StatusOK)
			eq(t, decodeResponse[projectResult](t, data).Project.ApprovalMode, model.ApprovalModeStandard)
		})
	}
}

func TestProjectApprovalModeRejectsImplicitSSOProxy(t *testing.T) {
	f := setup(t, func(cfg *config.Config) { cfg.RequireSSO = true }, "")
	project, _, err := f.store.CreateProject(model.Project{Name: "Fixture", WorkspacePath: t.TempDir()})
	must(t, err)
	auth := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture"}
	path := "/api/projects/" + project.ID
	f.raw(http.MethodPatch, path, strings.NewReader(`{"approval_mode":"standard"}`), auth, http.StatusForbidden)
	f.raw(http.MethodPut, "/api/projects/approval-mode", strings.NewReader(`{"approval_mode":"standard"}`), auth, http.StatusForbidden)
	f.raw(http.MethodPatch, path, strings.NewReader(`{"description":"ordinary project settings"}`), auth, http.StatusOK)
}

func TestProjectApprovalModeRejectsRemoteWithoutSSO(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("Fixture", f.cfg.WorkspaceScanRoot).Project
	eq(t, project.ApprovalMode, model.ApprovalModeStandard)
	for _, tc := range []struct {
		method, url string
	}{
		{http.MethodPatch, "http://localhost/api/projects/" + project.ID},
		{http.MethodPut, "http://localhost/api/projects/approval-mode"},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(`{"approval_mode":"auto_all"}`))
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		res := httptest.NewRecorder()
		f.s.ServeHTTP(res, req)
		eq(t, res.Code, http.StatusForbidden)
	}
	saved, err := f.store.GetProject(project.ID)
	must(t, err)
	eq(t, saved.ApprovalMode, model.ApprovalModeStandard)
}

func TestUpdateAllProjectsApprovalMode(t *testing.T) {
	for _, requireSSO := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "sso"}[requireSSO], func(t *testing.T) {
			f := setup(t, func(cfg *config.Config) {
				cfg.RequireSSO = requireSSO
				cfg.TrustedProxies = []string{"127.0.0.1/32"}
			}, "")
			auth := http.Header{"X-Sso-User": {"Fixture"}, "X-Sso-Sub": {"sso:fixture"}}
			headers := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture"}
			p1, _, err := f.store.CreateProject(model.Project{Name: "One", WorkspacePath: f.cfg.WorkspaceScanRoot, ApprovalMode: model.ApprovalModeStandard})
			must(t, err)
			p2, _, err := f.store.CreateProject(model.Project{Name: "Two", WorkspacePath: f.cfg.WorkspaceScanRoot, ApprovalMode: model.ApprovalModeAutoLocal})
			must(t, err)
			p3, _, err := f.store.CreateProject(model.Project{Name: "Three", WorkspacePath: f.cfg.WorkspaceScanRoot})
			must(t, err)
			eq(t, p3.ApprovalMode, model.ApprovalModeStandard)

			const route = "/api/projects/approval-mode"
			if requireSSO {
				f.raw(http.MethodPut, route, strings.NewReader(`{"approval_mode":"auto_all"}`), nil, http.StatusForbidden)
			}
			f.raw(http.MethodPut, route, strings.NewReader(`{"approval_mode":"auto_all"}`),
				map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://other.example"}, http.StatusForbidden)
			for _, invalid := range []string{`{}`, `{"approval_mode":"automatic"}`, `{"approval_mode":"STANDARD"}`, `{"approval_mode":""}`, `{"approval_mode":null}`, `{"approval_mode":false}`} {
				f.raw(http.MethodPut, route, strings.NewReader(invalid), headers, http.StatusBadRequest)
			}

			ws := f.ws(auth)
			type bulkResult struct {
				Projects     []model.Project `json:"projects"`
				ApprovalMode string          `json:"approval_mode"`
				UpdatedCount int             `json:"updated_count"`
			}
			for _, mode := range []string{model.ApprovalModeStandard, model.ApprovalModeAutoLocal, model.ApprovalModeAutoAll} {
				data, _ := f.raw(http.MethodPut, route, strings.NewReader(`{"approval_mode":"`+mode+`"}`), headers, http.StatusOK)
				res := decodeResponse[bulkResult](t, data)
				eq(t, res.ApprovalMode, mode)
				eq(t, res.UpdatedCount, 3)
				eq(t, len(res.Projects), 3)
				for _, proj := range res.Projects {
					eq(t, proj.ApprovalMode, mode)
				}
				evt := event(t, ws, "projects.updated", nil)
				eq(t, evt.Data["approval_mode"], any(mode))
				evtProjects := evt.Data["projects"].([]any)
				eq(t, len(evtProjects), 3)
				for _, raw := range evtProjects {
					eq(t, raw.(map[string]any)["approval_mode"], any(mode))
				}
			}
			for _, id := range []string{p1.ID, p2.ID, p3.ID} {
				saved, err := f.store.GetProject(id)
				must(t, err)
				eq(t, saved.ApprovalMode, model.ApprovalModeAutoAll)
			}
		})
	}
}

func TestApprovalPreviewHTTPSerializationAndDirectSSO(t *testing.T) {
	f := setup(t, func(conf *config.Config) {
		conf.RequireSSO = true
		conf.TrustedProxies = []string{"127.0.0.1/32"}
		conf.ExpectedOrigin = "https://test.example"
	}, "")
	project, thread, err := f.store.CreateProject(model.Project{
		Name: "Preview HTTP", WorkspacePath: t.TempDir(), ApprovalMode: model.ApprovalModeStandard,
	})
	must(t, err)
	auth := map[string]string{"X-SSO-User": "Fixture%20User", "X-SSO-Sub": "sso:fixture", "Origin": "https://test.example"}
	ws := f.ws(http.Header{"X-Sso-User": {"Fixture%20User"}, "X-Sso-Sub": {"sso:fixture"}, "Origin": {"https://test.example"}})

	// Legacy approval without preview omits the "preview" key in JSON.
	legacyMsg, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant"}, nil)
	must(t, err)
	legacy, _, err := f.store.RequestApproval(model.Approval{
		ProjectID: project.ID, ThreadID: thread.ID, SourceMessageID: legacyMsg.ID,
		ApprovalIntent: model.ApprovalIntent{
			Category: "other", Action: "Run fixture check", Target: "fixture-legacy", Scope: "once", Risk: "low",
		},
	}, model.PendingCoordinatorUpdate{}, nil, true)
	must(t, err)
	f.raw(http.MethodPost, "/api/threads/"+thread.ID+"/approvals/"+legacy.ID+"/decision",
		strings.NewReader(`{"decision":"approved"}`), auth, http.StatusOK)
	<-f.run.started
	f.run.finish <- "Legacy done."
	event(t, ws, "thread.updated", func(data response) bool {
		th, _ := data["thread"].(map[string]any)
		return th["id"] == thread.ID && th["pending_request"] == nil && th["is_running"] != true
	})

	// Structured preview approval serializes preview in both thread detail and decision response.
	previewMsg, err := f.store.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant"}, nil)
	must(t, err)
	withPreview, _, err := f.store.RequestApproval(model.Approval{
		ProjectID: project.ID, ThreadID: thread.ID, SourceMessageID: previewMsg.ID,
		ApprovalIntent: model.ApprovalIntent{
			Category: "production_change",
			Action:   "Update demo config",
			Target:   "demo.example.invalid/config.yaml",
			Scope:    "once",
			Risk:     "high",
			Preview: &model.ApprovalPreview{
				Title:  "Config patch <script>x</script>",
				Fields: []model.ApprovalPreviewField{{Label: "Service", Value: "demo-web"}},
				Body:   "Roll out updated timeout setting.",
				Diff:   "@@ -1 +1 @@\n-timeout: 5s\n+timeout: 15s",
			},
		},
	}, model.PendingCoordinatorUpdate{}, nil, true)
	must(t, err)

	// Non-SSO and cross-origin requests are still rejected even with preview present.
	route := "/api/threads/" + thread.ID + "/approvals/" + withPreview.ID + "/decision"
	f.raw(http.MethodPost, route, strings.NewReader(`{"decision":"approved"}`), nil, http.StatusForbidden)
	f.raw(http.MethodPost, route, strings.NewReader(`{"decision":"approved"}`),
		map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Origin": "https://other.example"}, http.StatusForbidden)

	detailRaw, _ := f.raw(http.MethodGet, "/api/threads/"+thread.ID, nil, auth, http.StatusOK)
	var detail struct {
		Thread    map[string]any   `json:"thread"`
		Approvals []map[string]any `json:"approvals"`
	}
	must(t, json.Unmarshal(detailRaw, &detail))
	eq(t, len(detail.Approvals), 2)
	if _, hasPreview := detail.Approvals[0]["preview"]; hasPreview {
		t.Fatalf("legacy approval unexpectedly serialized preview key: %v", detail.Approvals[0])
	}
	serializedPreview, ok := detail.Approvals[1]["preview"].(map[string]any)
	if !ok || serializedPreview["title"] != "Config patch <script>x</script>" {
		t.Fatalf("missing preview in GET /api/threads/{id}: %v", detail.Approvals[1])
	}
	pendingApproval := detail.Thread["pending_request"].(map[string]any)["approval"].(map[string]any)
	if pendingApproval["preview"].(map[string]any)["diff"] != "@@ -1 +1 @@\n-timeout: 5s\n+timeout: 15s" {
		t.Fatalf("missing preview on pending_request.approval: %v", pendingApproval)
	}

	decidedRaw, _ := f.raw(http.MethodPost, route, strings.NewReader(`{"decision":"denied"}`), auth, http.StatusOK)
	decided := decodeResponse[struct{ Approval model.Approval }](t, decidedRaw).Approval
	eq(t, decided.Decision, "denied")
	if !withPreview.Preview.Equal(decided.Preview) {
		t.Fatalf("decision response lost preview: %+v", decided.Preview)
	}
	started := <-f.run.started
	if !strings.Contains(started.Prompt, "Config patch") {
		t.Fatalf("resume prompt lost preview: %s", started.Prompt)
	}
	f.run.finish <- "Skipped config patch."
}
