package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
)

func TestNonLoopbackRequiresExplicitOptIn(t *testing.T) {
	t.Setenv("TERRACE_REQUIRE_SSO", "0")
	err := run([]string{"serve", "--host", "0.0.0.0"})
	if err == nil || !strings.Contains(err.Error(), "--allow-remote") {
		t.Fatalf("unexpected remote bind result: %v", err)
	}
	for _, address := range []string{"localhost", "127.0.0.1", "::1", "::ffff:127.0.0.1"} {
		if !loopbackHost(address) {
			t.Fatalf("loopback address rejected: %s", address)
		}
	}
}

func TestUnixSocketListener(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "t-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	path := filepath.Join(root, "proxy", "web.sock")
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		t.Fatal(err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	listener, cleanup, err := listen("0.0.0.0", 0, path)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0660 {
		t.Fatalf("Unix socket mode: %v, %v", info, err)
	}
	if other, closeOther, err := listen("", 0, path); err == nil {
		closeOther()
		t.Fatalf("listener replaced an active socket: %v", other)
	}

	web := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	go web.Serve(listener)
	defer web.Close()

	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
	res, err := client.Get("http://unix/healthz")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("Unix socket HTTP status: %d", res.StatusCode)
	}
	cleanup()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left after cleanup: %v", err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := listen("", 0, path); err == nil {
		t.Fatal("listener replaced a regular file")
	}
	longPath := filepath.Join(root, strings.Repeat("a", 200), "web.sock")
	if _, _, err := listen("", 0, longPath); err == nil || !strings.Contains(err.Error(), "path is too long") {
		t.Fatalf("overlong socket path was not rejected cleanly: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(longPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("overlong socket path created parent directory: %v", err)
	}
}

func TestDataDirectoryIsExclusive(t *testing.T) {
	path := t.TempDir()
	lock, err := lockDataDir(path)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := lockDataDir(path); err == nil {
		next.Close()
		t.Fatal("second process could acquire the data directory")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := lockDataDir(path)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
}

func TestFederationStartup(t *testing.T) {
	t.Setenv("TERRACE_FEDERATION_ENABLED", "1")
	t.Setenv("TERRACE_FEDERATION_PUBLIC_URL", "http://alice.example")
	t.Setenv("TERRACE_REQUIRE_SSO", "1")
	t.Setenv("TERRACE_TRUSTED_PROXIES", "127.0.0.1/32")
	t.Setenv("TERRACE_WEB_PUSH", "0")
	t.Setenv("TERRACE_UNIX_SOCKET", "")
	t.Setenv("TERRACE_AUTH_USER_HEADER", "")
	t.Setenv("TERRACE_AUTH_SUB_HEADER", "")
	dir := t.TempDir()
	args := []string{"--data-dir", dir, "--port", "0"}
	key := filepath.Join(dir, "federation", "identity_ed25519.pem")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	invalidCtx, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	if err := serveWithOverrides(invalidCtx, args, nil); err == nil || !strings.Contains(err.Error(), "TERRACE_FEDERATION_PUBLIC_URL") {
		t.Fatalf("invalid public URL startup error = %v", err)
	}
	if _, err := os.Stat(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid configuration created a key")
	}
	t.Setenv("TERRACE_FEDERATION_PUBLIC_URL", "https://alice.example/terrace/")
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- serveWithOverrides(ctx, args, &serveOverrides{OnReady: func(addr net.Addr) { ready <- addr }})
	}()
	select {
	case addr := <-ready:
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr.String()+"/api/federation/admin/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Sso-User", "Owner")
		req.Header.Set("X-Sso-Sub", "owner")
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Errorf("federation status = %d", res.StatusCode)
		}
		if info, err := os.Stat(key); err != nil || info.Mode().Perm() != 0600 {
			t.Errorf("missing or insecure key: %v", err)
		}
	case err := <-done:
		t.Fatalf("startup failed: %v", err)
	case <-time.After(45 * time.Second):
		t.Fatal("timed out waiting for startup")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not finish")
	}
}

func TestDisabledDriverServeCatalog(t *testing.T) {
	for _, key := range []string{"BRIDGE_LISTEN", "BRIDGE_SOCKET", "ORIGIN", "FEDERATION_ENABLED", "DETACHED_TURNS", "STATIC_DIR", "UNIX_SOCKET", "PATH_ALIASES"} {
		t.Setenv("TERRACE_"+key, "")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TERRACE_DISABLE_DRIVERS", " Claude , PI ")
	t.Setenv("TERRACE_REQUIRE_SSO", "0")
	t.Setenv("CODEX_BIN", "/bin/sh")
	args := []string{"--data-dir", t.TempDir(), "--port", "0", "--disable-driver", "AGY,pi", "--disable-driver=agy"}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- serveWithOverrides(ctx, args, &serveOverrides{OnReady: func(addr net.Addr) { ready <- addr }})
	}()
	select {
	case err := <-done:
		t.Fatalf("exited before ready: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case addr := <-ready:
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		res, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + addr.String() + "/api/meta")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var meta struct{ Catalog config.ModelCatalog }
		if err := json.NewDecoder(res.Body).Decode(&meta); err != nil {
			t.Fatal(err)
		}
		if len(meta.Catalog.Drivers) != 1 || meta.Catalog.Drivers[0].ID != "codex" || meta.Catalog.Defaults.CoordinatorDriver != "codex" {
			t.Fatalf("wrong serve catalog: %+v", meta.Catalog)
		}
	}
}

func TestDisableDriverStartup(t *testing.T) {
	t.Setenv("TERRACE_DISABLE_DRIVERS", " Claude , PI ")
	cfg := config.LoadSettings()
	err := serveWithOverrides(t.Context(), []string{"--disable-driver", "Pi, AGY", "--disable-driver=claude", "unexpected"}, &serveOverrides{Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "unexpected argument") || strings.Join(cfg.DisabledDrivers, ",") != "claude,pi,agy" {
		t.Fatalf("combined flags: %v, %v", cfg.DisabledDrivers, err)
	}
	for _, raw := range []string{"unknown", "pi,", ""} {
		if err := serve([]string{"--disable-driver", raw, "unexpected"}); err == nil || !strings.Contains(err.Error(), "invalid disabled driver") {
			t.Fatalf("serve flag %q: %v", raw, err)
		}
	}
	t.Setenv("TERRACE_DISABLE_DRIVERS", "invalid")
	for _, args := range [][]string{{"serve", "unexpected"}, {"exec", "--help"}} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "invalid disabled driver") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestPathAliasesStartupValidation(t *testing.T) {
	t.Setenv("TERRACE_DISABLE_DRIVERS", "")
	t.Setenv("TERRACE_PATH_ALIASES", "/legacy/home=/current/home, /legacy/home/sub=/current/sub")
	cfg := config.LoadSettings()
	err := serveWithOverrides(t.Context(), []string{"unexpected"}, &serveOverrides{Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("valid path aliases should pass validation before arg check, got: %v", err)
	}
	if len(cfg.PathAliases) != 2 || cfg.PathAliases[0].From != "/legacy/home/sub" {
		t.Fatalf("unexpected parsed aliases: %+v", cfg.PathAliases)
	}

	for _, raw := range []string{"/a=/b,", "/=/new", "relative=/abs", "/same=/same", "/dup=/one,/dup/=/two"} {
		t.Setenv("TERRACE_PATH_ALIASES", raw)
		err := run([]string{"serve", "unexpected"})
		if err == nil || !strings.Contains(err.Error(), "TERRACE_PATH_ALIASES") {
			t.Fatalf("serve accepted invalid TERRACE_PATH_ALIASES %q: %v", raw, err)
		}
	}
}
