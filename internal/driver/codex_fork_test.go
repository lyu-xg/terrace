package driver

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCodexForkSession(t *testing.T) {
	t.Setenv("FAKE_SECRET_TOKEN", "topsecret")
	const initScript = `
[ -z "${FAKE_SECRET_TOKEN+x}" ] || exit 2
IFS= read -r init
printf '%s\n' "$init" > rpc.jsonl
printf '%s\n' '{"id":1,"result":{"userAgent":"fixture"}}'
IFS= read -r notification
IFS= read -r fork
printf '%s\n' "$notification" "$fork" >> rpc.jsonl
printf '%s\n' '{"method":"thread/started","params":{"thread":{"id":"ignore"}}}'
`
	for _, tc := range []struct{ name, reply, want string }{
		{"success", `{"id":2,"result":{"thread":{"id":"copy","forkedFromId":"original"}}}`, "copy"},
		{"unsupported", `{"id":2,"error":{"code":-32601,"message":"unsupported"}}`, ""},
		{"same", `{"id":2,"result":{"thread":{"id":"original"}}}`, ""},
		{"unrelated", `{"id":2,"result":{"thread":{"id":"copy","forkedFromId":"elsewhere"}}}`, ""},
		{"missing", `{"id":2,"result":{}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			req.ExecPolicy = &model.ExecutionPolicy{EnvMode: "allowlist"}
			d := mockCLI(t, req, "codex", initScript+"printf '%s\\n' '"+tc.reply+"'\nif IFS= read -r extra; then exit 2; fi").(codexDriver)
			id, err := d.ForkSession(t.Context(), "original", req.Workdir, req.ExecPolicy)
			if id != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("fork returned %q, %v", id, err)
			}
			rpcs := readRPCMessages(t, filepath.Join(req.Workdir, "rpc.jsonl"))
			if len(rpcs) != 3 || rpcs[0]["method"] != "initialize" || rpcs[1]["method"] != "initialized" || rpcs[2]["method"] != "thread/fork" {
				t.Fatalf("unexpected calls: %v", rpcs)
			}
			if asObject(asObject(rpcs[0]["params"])["capabilities"])["experimentalApi"] != true {
				t.Fatal("goal deferral requires experimental API")
			}
			params := asObject(rpcs[2]["params"])
			if len(params) != 4 || params["deferGoalContinuation"] != true || params["threadId"] != "original" || params["cwd"] != req.Workdir || params["excludeTurns"] != true {
				t.Fatalf("unexpected fork params: %v", params)
			}
		})
	}
	req := fixtureRequest(t)
	req.ExecPolicy = &model.ExecutionPolicy{EnvMode: "allowlist"}
	d := mockCLI(t, req, "codex", initScript+"exec sleep 60").(codexDriver)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if _, err := d.ForkSession(ctx, "original", req.Workdir, req.ExecPolicy); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
}
