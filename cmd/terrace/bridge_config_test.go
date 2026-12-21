package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
)

func TestBridgeDriverProbe(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
if [ "$*" = "auth status" ]; then
 printf '%s' "$AUTH"
 exit "$STATUS"
fi
echo 1.2.3
`), 0700); err != nil {
		t.Fatal(err)
	}
	excluded := filepath.Join(dir, "agy")
	marker := filepath.Join(dir, "probed")
	t.Setenv("PROBED", marker)
	if err := os.WriteFile(excluded, []byte("#!/bin/sh\necho called >\"$PROBED\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ClaudeBin: bin, AgyBin: excluded}
	for _, tc := range []struct {
		output, status string
		loggedIn       bool
	}{
		{"", "0", false}, {"ok", "0", false}, {"{}", "0", false}, {`{"loggedIn":null}`, "0", false}, {`{"loggedIn":false}`, "0", false}, {`{"loggedIn":true}`, "0", true}, {`{"loggedIn":true}`, "1", false}, {`{"loggedIn":true} trailing`, "0", false},
	} {
		t.Setenv("AUTH", tc.output)
		t.Setenv("STATUS", tc.status)
		caps := bridgeDrivers(t.Context(), cfg, map[string]string{"claude": bin})
		if len(caps) != 1 || caps[0].LoggedIn != tc.loggedIn {
			t.Fatalf("probe %q status %s: %v", tc.output, tc.status, caps)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("excluded driver was probed")
	}
}

func TestBridgeConfigOverrides(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadBridgeConfig(dir, bridgeConfig{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"drivers":["pi"],"disable_drivers":["claude"],"default_workdir":"/old","workspaces":{"a":"/old","b":"/kept"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var flags bridgeConfig
	f := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.flags(f, true)
	if err := f.Parse([]string{"--drivers", "codex,claude,pi,agy", "--disable-driver", "agy,pi", "--disable-driver", "pi", "--workdir", "/new", "--workspace", "a=/a", "--workspace", "c=/c"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadBridgeConfig(dir, flags)
	if err != nil || cfg.enabled("agy") || cfg.enabled("pi") || cfg.enabled("claude") || !cfg.enabled("codex") || cfg.DefaultWorkdir == nil || *cfg.DefaultWorkdir != "/new" || cfg.Workspaces["a"] != "/a" || cfg.Workspaces["b"] != "/kept" || cfg.Workspaces["c"] != "/c" {
		t.Fatalf("config %+v %v", cfg, err)
	}
	for _, arg := range []string{"--drivers", "--disable-driver"} {
		if err := runBridge([]string{"status", "--data-dir", dir, arg, "unknown"}); err == nil || !strings.Contains(err.Error(), "unknown bridge driver") {
			t.Fatalf("flag %s: %v", arg, err)
		}
	}
	for _, arg := range []string{"--workdir=", "--workdir=~/path", "--workspace==/tmp", "--workspace=a=", "--workspace=a=/a/../b"} {
		if err := runBridge([]string{"run", "--data-dir", dir, arg}); err == nil || !strings.Contains(err.Error(), "workspace") {
			t.Fatalf("%s: %v", arg, err)
		}
	}
	for _, raw := range []string{"null", "{} {}", "{}", `{"unknown":1}`, `{"drivers":["invalid"]}`, `{"workspaces":{"":"/tmp"}}`, `{"default_workdir":"relative"}`, `{"default_workdir":""}`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readBridgeConfig(path); (err == nil) != (raw == "{}") {
			t.Fatalf("config %s: %v", raw, err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{dir, link} {
		if _, err := readBridgeConfig(bad); err == nil {
			t.Fatal("accepted non-regular config")
		}
	}
}
