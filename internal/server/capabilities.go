package server

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/secretguard"
	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

type driverSummary struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Available  bool   `json:"available"`
	ModelCount int    `json:"model_count"`
}

type skillSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"`
	Source      string `json:"source"`
}

var capabilityProjectID = regexp.MustCompile(`^proj_[a-zA-Z0-9_-]{1,128}$`)

func (s *Server) capabilities(w http.ResponseWriter, r *http.Request) (any, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, badRequest("Invalid query")
	}
	var workspace string
	if ids, ok := query["project_id"]; ok {
		if len(ids) == 1 && ids[0] == model.ChatProjectID {
			return nil, notFound("Project not found")
		}
		if len(ids) != 1 || !capabilityProjectID.MatchString(ids[0]) {
			return nil, badRequest("Invalid project_id")
		}
		project, err := s.store.GetProject(ids[0])
		if err != nil {
			return nil, err
		}
		if project == nil {
			return nil, notFound("Project not found")
		}
		workspace = project.WorkspacePath
	}
	drivers := []driverSummary{}
	for _, d := range s.cfg.CachedDrivers() {
		// The empty ID is the CLI default, not a named model.
		count := 0
		for _, m := range d.Models {
			if m.ID != "" {
				count++
			}
		}
		drivers = append(drivers, driverSummary{d.ID, d.Label, d.Available, count})
	}
	w.Header().Set("Cache-Control", "no-store")
	return response{
		"drivers":      drivers,
		"mcp_tools":    mcp.ToolCatalog(),
		"skills":       s.discoverSkills(workspace),
		"secret_guard": response{"mode": secretguard.Mode()},
	}, nil
}

const (
	maxSkills      = 100
	maxSkillHeader = 16 << 10
)

// Resolve platform aliases in the base only. The discovery paths below it
// must still pass the no-follow directory walk and file open.
func skillBase(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	base, err := canonicalPath(filepath.Clean(path))
	if err != nil {
		return ""
	}
	return base
}

func (s *Server) discoverSkills(workspace string) []skillSummary {
	home, _ := os.UserHomeDir()
	if home != "" {
		home = filepath.Clean(home)
	}
	resolvedHome := skillBase(home)
	var aliases []string
	for _, h := range []string{resolvedHome, home} {
		if h != "" && h != "/" {
			aliases = append(aliases, h, "~")
		}
	}
	maskHome := strings.NewReplacer(aliases...)
	skills := []skillSummary{}
	seen := make(map[string]bool)
	remaining := maxSkills
	for _, root := range []struct{ scope, path string }{{"workspace", skillBase(workspace)}, {"user", resolvedHome}} {
		if root.path == "" || root.scope == "user" && s.cfg.FileScope != "home" && s.cfg.FileScope != "host" {
			continue
		}
		for _, source := range []string{".agents/skills", ".gemini/skills"} {
			path := filepath.Join(root.path, source)
			if s.validateRepoScope(path) != nil {
				continue
			}
			// Pin every component, including the skills root. Never follow a
			// substituted directory or file link, even within the workspace.
			dir, _, err := openDirectory(path, false)
			if err != nil {
				continue
			}
			// Bound directory enumeration independently of the header budget.
			names, _ := dir.Readdirnames(1024)
			dir.Close()
			slices.Sort(names)
			for _, name := range names {
				if remaining == 0 {
					return skills
				}
				file := openSkill(filepath.Join(path, name))
				if file == nil {
					continue
				}
				remaining--
				skill, ok := skillHeader(file)
				file.Close()
				if !ok {
					continue
				}
				skill.Name = maskHome.Replace(skill.Name)
				skill.Description = maskHome.Replace(skill.Description)
				if seen[skill.Name] {
					continue
				}
				seen[skill.Name] = true
				skill.Scope, skill.Source = root.scope, source
				skills = append(skills, skill)
			}
		}
	}
	return skills
}

func openSkill(path string) *os.File {
	dir, _, err := openDirectoryHandle(path, false, false)
	if err != nil {
		return nil
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), "SKILL.md", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	file := os.NewFile(uintptr(fd), "SKILL.md")
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil
	}
	return file
}

// Read through the closing delimiter only. Even a buffered line reader
// could prefetch instructions or examples from the body.
func skillHeader(r io.Reader) (skillSummary, bool) {
	var header []byte
	start := 0
	var b [1]byte
	for len(header) < maxSkillHeader {
		n, err := r.Read(b[:])
		if n > 0 {
			header = append(header, b[0])
		}
		if err != nil && err != io.EOF {
			break
		}
		if err == nil && b[0] != '\n' {
			continue
		}
		line := bytes.TrimRight(header[start:], " \t\r\n")
		if bytes.Equal(line, []byte("---")) {
			if start > 0 {
				var meta struct{ Name, Description string }
				if yaml.Unmarshal(header[:start], &meta) != nil {
					break
				}
				name, desc := strings.TrimSpace(meta.Name), strings.TrimSpace(meta.Description)
				if name == "" || desc == "" {
					break
				}
				return skillSummary{Name: name, Description: desc}, true
			}
		} else if start == 0 {
			break
		}
		if err == io.EOF {
			break
		}
		start = len(header)
	}
	return skillSummary{}, false
}
