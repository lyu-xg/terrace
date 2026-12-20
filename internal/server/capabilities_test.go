package server

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
)

type inventory struct {
	Drivers []driverSummary
	Tools   []mcp.ToolSummary `json:"mcp_tools"`
	Skills  []skillSummary
	Guard   struct{ Mode string } `json:"secret_guard"`
}

func writeTestSkill(t *testing.T, root, source, folder, name, desc string) string {
	t.Helper()
	dir := filepath.Join(root, source, "skills", folder)
	must(t, os.MkdirAll(dir, 0700))
	path := filepath.Join(dir, "SKILL.md")
	must(t, os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: "+desc+"\nmetadata:\n  hidden: private-field\n---\nprivate-body"), 0600))
	return path
}

func TestCapabilitiesInventory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TERRACE_CHANNEL_SECRET_GUARD", "block")
	f := setup(t, func(cfg *config.Config) { cfg.FileScope = "home"; cfg.WorkspaceScanRoot = home }, "")
	ws := filepath.Join(home, "workspace")
	writeTestSkill(t, ws, ".agents", "build", "build", ">-\n  Use this:\n  build locally.")
	writeTestSkill(t, ws, ".gemini", "build", "build", "shadowed")
	writeTestSkill(t, home, ".agents", "build", "build", "from home")
	writeTestSkill(t, home, ".gemini", "review", "review", "Review files under "+home)
	project := f.project("Demo", ws).Project
	// Make cold-cache discovery observable.
	probe := filepath.Join(home, "probe")
	must(t, os.WriteFile(probe, []byte("#!/bin/sh\ntouch \"$HOME/ran\"\n"), 0700))
	f.cfg.PiBin = probe
	path := "/api/capabilities?project_id=" + project.ID
	data := f.request("GET", path, nil, 200)
	for _, bad := range []string{home, "private-field", "private-body", "shadowed", "from home", "inputSchema", probe} {
		if bytes.Contains(data, []byte(bad)) {
			t.Fatal("unexpected metadata disclosure")
		}
	}
	got := decodeResponse[inventory](t, data)
	eq(t, got.Guard.Mode, "block")
	eq(t, len(got.Drivers), 4)
	for i, id := range config.CatalogDriverOrder() {
		d := got.Drivers[i]
		eq(t, d.ID, id)
		eq(t, d.Available, id == "codex" || id == "pi")
		if d.Label == "" || d.ModelCount < 0 || id == "codex" && d.ModelCount == 0 {
			t.Fatal(d)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); !os.IsNotExist(err) {
		t.Fatal("inventory ran driver")
	}
	if !slices.Equal(got.Tools, mcp.ToolCatalog()) || len(got.Tools) == 0 {
		t.Fatal("wrong MCP catalog")
	}
	var runtimeRoles []string
	for _, tool := range got.Tools {
		if tool.Name == "list_worker_runtimes" {
			runtimeRoles = append(runtimeRoles, tool.Role)
		}
	}
	if !slices.Equal(runtimeRoles, []string{"coordinator"}) {
		t.Fatalf("runtime inventory roles: %v", runtimeRoles)
	}
	eq(t, len(got.Skills), 2)
	eq(t, got.Skills[0], skillSummary{"build", "Use this: build locally.", "workspace", ".agents/skills"})
	eq(t, got.Skills[1], skillSummary{"review", "Review files under ~", "user", ".gemini/skills"})
	user := decodeResponse[inventory](t, f.request("GET", "/api/capabilities", nil, 200))
	eq(t, len(user.Skills), 2)
	eq(t, user.Skills[0].Description, "from home")
	for _, query := range []string{"", "../workspace", "%2Ftmp", "%zz", project.ID + "&project_id=proj_other"} {
		f.request("GET", "/api/capabilities?project_id="+query, nil, 400)
	}
	f.request("GET", "/api/capabilities?project_id=proj_unknown", nil, 404)
}

func TestCapabilitiesHomePaths(t *testing.T) {
	base := t.TempDir()
	real, err := filepath.EvalSymlinks(base)
	must(t, err)
	home := filepath.Join(t.TempDir(), "alias")
	must(t, os.Symlink(real, home))
	workspace := filepath.Join(base, "project")
	writeTestSkill(t, workspace, ".agents", "docs", "docs", "See docs/api and https://example.invalid/guide")
	writeTestSkill(t, base, ".agents", "tool", "tool", "Read "+home+"/guide or "+real+"/guide")
	s := &Server{cfg: &config.Config{FileScope: "home", WorkspaceScanRoot: home}}
	for _, path := range []string{home, home + "/", real + "/"} {
		t.Setenv("HOME", path)
		skills := s.discoverSkills(filepath.Join(home, "project"))
		eq(t, len(skills), 2)
		eq(t, skills[0].Scope, "workspace")
		eq(t, skills[1].Scope, "user")
		if path == real+"/" {
			eq(t, skills[1].Description, "Read "+home+"/guide or ~/guide")
		} else {
			eq(t, skills[1].Description, "Read ~/guide or ~/guide")
		}
	}
	t.Setenv("HOME", "/")
	s.cfg.FileScope = "workspace"
	skills := s.discoverSkills(workspace)
	eq(t, len(skills), 1)
	eq(t, skills[0].Description, "See docs/api and https://example.invalid/guide")
}

func TestCapabilitiesScopeAndBounds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	f := setup(t, nil, "")
	ws := f.cfg.WorkspaceScanRoot
	outside := writeTestSkill(t, home, ".agents", "outside", "outside", "inaccessible")
	root := filepath.Join(ws, ".agents", "skills")
	must(t, os.MkdirAll(filepath.Join(root, "file"), 0700))
	must(t, os.Symlink(outside, filepath.Join(root, "file", "SKILL.md")))
	must(t, os.Symlink(filepath.Dir(outside), filepath.Join(root, "dir")))
	must(t, os.Symlink(filepath.Join(home, ".agents"), filepath.Join(ws, ".gemini")))
	writeTestSkill(t, ws, ".agents", "large", "large", strings.Repeat("x", 16<<10))
	p := f.project("Bounded", ws).Project
	path := "/api/capabilities?project_id=" + p.ID
	for _, url := range []string{path, "/api/capabilities"} {
		got := decodeResponse[inventory](t, f.request("GET", url, nil, 200))
		if got.Skills == nil || len(got.Skills) != 0 {
			t.Fatal("expected empty list")
		}
	}
	for i := range 105 {
		name := fmt.Sprintf("demo-%03d", i)
		writeTestSkill(t, ws, ".agents", name, name, "example")
	}
	got := decodeResponse[inventory](t, f.request("GET", path, nil, 200))
	eq(t, len(got.Skills), 100)
	eq(t, got.Skills[0].Name, "demo-000")
	eq(t, got.Skills[99].Name, "demo-099")
}

func TestSkillHeader(t *testing.T) {
	reader := strings.NewReader("---\r\nname: clean\r\ndescription: 'line: value'\r\n---\r\nbody")
	s, ok := skillHeader(reader)
	if !ok || s.Name != "clean" || s.Description != "line: value" || reader.Len() != 4 {
		t.Fatal("overread or bad frontmatter")
	}
	for _, bad := range []string{"name: a\n---", "---\nname: x\n---", "---\nname: [\ndescription: a\n---", "---\nname: a\ndescription: no fence"} {
		if _, ok := skillHeader(strings.NewReader(bad)); ok {
			t.Fatal("invalid frontmatter accepted")
		}
	}
}

func TestCapabilitiesRequiresWebAuth(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.AuthUserHeader = "X-User"
		cfg.AuthSubHeader = "X-Subject"
	}, "")
	f.request("GET", "/api/capabilities", nil, 403)
}
