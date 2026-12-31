package server

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestExecPolicyOwnerAPI(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:owner")
	headers := map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:owner", "Origin": "https://test.example"}
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = headers["Origin"]
	}, "")
	p, c, err := f.store.CreateProject(model.Project{Name: "Policy", WorkspacePath: t.TempDir(), CoordinatorDriver: "codex", WorkerDriver: "codex"})
	must(t, err)
	b, err := f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "test", ConversationID: "test", ConversationKind: "direct"}, false)
	must(t, err)
	base := "/api/projects/" + p.ID
	for _, path := range []string{base, base + "/channel-bindings/" + b.ID} {
		read := func() *model.ExecutionPolicy {
			if path == base {
				got, err := f.store.GetProject(p.ID)
				must(t, err)
				return got.ExecPolicy
			}
			got, err := f.store.GetChannelBinding(p.ID, b.ID)
			must(t, err)
			return got.ExecPolicy
		}
		patch := func(body string, status int) {
			t.Helper()
			f.raw("PATCH", path, strings.NewReader(body), headers, status)
		}
		const policy = `{"exec_policy":{"env_mode":"allowlist","env_allowlist":["B","A","B"],"unrestricted":false}}`
		for _, clear := range []string{`{"exec_policy":null}`, `{"exec_policy":{}}`} {
			headers["X-SSO-Sub"] = "sso:other"
			patch(policy, 403)
			headers["X-SSO-Sub"] = "sso:owner"
			patch(policy, 200)
			patch(`{}`, 200)
			patch(`{"exec_policy":{"env_set":{"LD_PRELOAD":"blocked"}}}`, 400)
			patch(`{"exec_policy":{"env_mod":"typo"}}`, 400)
			headers["X-SSO-Sub"] = "sso:other"
			patch(clear, 403)
			headers["X-SSO-Sub"] = "sso:owner"
			got := read()
			if !got.RestrictsExecution() || strings.Join(got.EnvAllowlist, ",") != "A,B" {
				t.Fatal("policy lost")
			}
			patch(clear, 200)
			if read() != nil {
				t.Fatal("failed to clear")
			}
		}
	}
}
