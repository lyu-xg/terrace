package driver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestSandboxCLIPaths(t *testing.T) {
	root := t.TempDir()
	wrapper := filepath.Join(root, "wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sandboxCLI(nil, wrapper); err == nil {
		t.Fatal("unmapped wrapper accepted")
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(wrapper, alias); err != nil {
		t.Fatal(err)
	}
	mounts := []model.SandboxMount{{Source: root, Target: "/opt/tools"}, {Source: "/usr", Target: "/usr"}}
	for path, want := range map[string]string{wrapper: "/opt/tools/wrapper", alias: "/opt/tools/wrapper", "/opt/tools/wrapper": "/opt/tools/wrapper", "/usr/bin/env": "/usr/bin/env"} {
		got, extra, err := sandboxCLI(mounts, path)
		if err != nil || got != want || len(extra) != 0 {
			t.Errorf("%s: %q %v %v", path, got, extra, err)
		}
	}
}
