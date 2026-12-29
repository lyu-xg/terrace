package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestGlobalInstructionsSettings(t *testing.T) {
	const path = "/api/settings/global-instructions"
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:owner")
	auth := map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:owner", "Origin": "https://test.example"}
	start := func(dir string) *fixture {
		return setup(t, func(c *config.Config) {
			c.RequireSSO = true
			c.TrustedProxies = []string{"127.0.0.1/32"}
			c.ExpectedOrigin = auth["Origin"]
			if dir != "" {
				c.SetDataDir(dir)
			}
		}, "")
	}
	f := start("")
	for _, method := range []string{"GET", "PUT"} {
		f.raw(method, path, nil, nil, 403)
		for key, value := range map[string]string{"X-SSO-Sub": "sso:other", "Origin": "https://other.example"} {
			prev := auth[key]
			auth[key] = value
			f.raw(method, path, nil, auth, 403)
			auth[key] = prev
		}
	}
	read := func(f *fixture, want string) {
		t.Helper()
		data, h := f.raw("GET", path, nil, auth, 200)
		eq(t, h.Get("Cache-Control"), "no-store")
		eq(t, decodeResponse[map[string]string](t, data)["instructions"], want)
		prompt, err := f.s.orch.BuildSystemContext(model.Project{ID: "example"}, model.Thread{Role: "coordinator"})
		must(t, err)
		eq(t, strings.Contains(prompt, "## Global Standing Instructions"), want != "")
		if want != "" && !strings.Contains(prompt, "\n"+want+"\n") {
			t.Fatal("orchestrator did not receive saved instructions")
		}
	}
	read(f, "")
	file := filepath.Join(f.cfg.DataDir, globalInstructionsFile)
	const want = "Use examples.\n简明回答。"
	data, _ := f.raw("PUT", path, strings.NewReader(`{"instructions":" \u001cUse examples.\n简明回答。\t"}`), auth, 200)
	eq(t, decodeResponse[map[string]string](t, data)["instructions"], want)
	read(f, want)
	info, err := os.Stat(file)
	must(t, err)
	eq(t, info.Mode().Perm(), os.FileMode(0600))

	limit := strings.Repeat("🌱", 16000)
	for _, bad := range []string{
		`{}`, `{"instructions":null}`, `{"instructions":1}`, `{"instructions":"ok","other":false}`,
		`{"instructions":"ok"} {}`, `{"instructions":"a\u0000b"}`, `{"instructions":"` + "\xff" + `"}`,
		`{"instructions":"` + limit + `x"}`,
	} {
		f.raw("PUT", path, strings.NewReader(bad), auth, 400)
	}
	f.raw("PUT", path, strings.NewReader(`{"instructions":"`+strings.Repeat("x", jsonLimit)+`"}`), auth, 413)
	read(f, want)
	read(start(f.cfg.DataDir), want)
	f.raw("PUT", path, strings.NewReader(`{"instructions":"`+limit+`"}`), auth, 200)
	read(f, limit)
	f.raw("PUT", path, strings.NewReader(`{"instructions":" \t\n"}`), auth, 200)
	read(f, "")
	read(start(f.cfg.DataDir), "")

	for _, raw := range []string{"{", `{"instructions":"bad\u0000text"}`} {
		must(t, os.WriteFile(file, []byte(raw), 0600))
		read(start(f.cfg.DataDir), "")
	}

	// Both files are valid JSON with a short instruction. Only the byte limit differs.
	const valid = `{"instructions":"valid"}`
	padded := valid + strings.Repeat(" ", jsonLimit-len(valid))
	must(t, os.WriteFile(file, []byte(padded), 0600))
	read(start(f.cfg.DataDir), "valid")
	must(t, os.WriteFile(file, []byte(padded+" "), 0600))
	read(start(f.cfg.DataDir), "")

	inside, outside := t.TempDir(), t.TempDir()
	must(t, os.WriteFile(filepath.Join(inside, "target.json"), []byte(valid), 0600))
	must(t, os.Symlink("target.json", filepath.Join(inside, globalInstructionsFile)))
	read(start(inside), "")
	must(t, os.Symlink(filepath.Join(inside, "target.json"), filepath.Join(outside, globalInstructionsFile)))
	read(start(outside), "")

	// A failed atomic rename must not publish an unsaved value.
	must(t, os.Rename(file, file+".invalid"))
	must(t, os.Mkdir(file, 0700))
	read(start(f.cfg.DataDir), "")
	f.raw("PUT", path, strings.NewReader(`{"instructions":"unsaved"}`), auth, 500)
	read(f, "")
}

func TestGlobalInstructionsRequireIdentity(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
	f := setup(t, nil, "")
	for _, method := range []string{"GET", "PUT"} {
		f.raw(method, "/api/settings/global-instructions", nil, nil, 403)
	}
}

func TestGlobalInstructionsOriginWithoutOwner(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
	const origin = "https://test.example"
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = origin
	}, "")
	uds := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.UnixAddr{Net: "unix"})
	uds = context.WithValue(uds, approvalProxyKey{}, true)
	for proxy, ctx := range map[string]context.Context{"tcp": t.Context(), "unix": uds} {
		for _, method := range []string{"GET", "PUT"} {
			for header, want := range map[string]int{"": 200, origin: 200, "https://other.example": 403} {
				t.Run(proxy+"/"+method+"/"+header, func(t *testing.T) {
					var body io.Reader
					if method == "PUT" {
						body = strings.NewReader(`{"instructions":"ok"}`)
					}
					req := httptest.NewRequestWithContext(ctx, method, "/api/settings/global-instructions", body)
					if proxy == "tcp" {
						req.RemoteAddr = "127.0.0.1:1234"
					}
					req.Header.Set("X-SSO-User", "Fixture")
					req.Header.Set("X-SSO-Sub", "sso:fixture")
					if header != "" {
						req.Header.Set("Origin", header)
					}
					res := httptest.NewRecorder()
					f.s.ServeHTTP(res, req)
					eq(t, res.Code, want)
				})
			}
		}
	}
}
