package server

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

type repoView struct {
	model.ProjectRepo
	IsGit bool `json:"is_git"`
}

type repoInput struct {
	CheckCmd *string `json:"check_cmd"`
	Name     *string `json:"name"`
	Path     *string `json:"path"`
}

func (s *Server) repoView(repo model.ProjectRepo) repoView {
	return repoView{ProjectRepo: repo, IsGit: s.worktrees.IsGitRoot(repo.Path)}
}

func (s *Server) listProjectRepos(_ http.ResponseWriter, r *http.Request) (any, error) {
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	repos, err := s.store.ListProjectRepos(project.ID)
	if err != nil {
		return nil, err
	}
	result := make([]repoView, 0, len(repos))
	for _, repo := range repos {
		result = append(result, s.repoView(repo))
	}
	return response{"repos": result}, nil
}

func (s *Server) createProjectRepo(w http.ResponseWriter, r *http.Request) (any, error) {
	var body repoInput
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if body.Name == nil || body.Path == nil {
		return nil, badRequest("Repository name and path are required")
	}
	if err := s.validateRepoInput(&body); err != nil {
		return nil, err
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	project, err := s.project(r)
	if err != nil {
		return nil, err
	}
	repo, err := s.store.CreateProjectRepo(model.ProjectRepo{ProjectID: project.ID, Name: *body.Name, Path: *body.Path, CheckCmd: value(body.CheckCmd)})
	if err != nil {
		return nil, err
	}
	return response{"repo": s.repoView(*repo)}, nil
}

func (s *Server) patchProjectRepo(w http.ResponseWriter, r *http.Request) (any, error) {
	var body repoInput
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if err := s.validateRepoInput(&body); err != nil {
		return nil, err
	}
	return s.applyProjectRepoPatch(r, model.ProjectRepoPatch{Name: body.Name, Path: body.Path, CheckCmd: body.CheckCmd})
}

func (s *Server) setDefaultProjectRepo(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.applyProjectRepoPatch(r, model.ProjectRepoPatch{SetDefault: true})
}

func (s *Server) applyProjectRepoPatch(r *http.Request, patch model.ProjectRepoPatch) (any, error) {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	repo, err := s.orch.UpdateProjectRepository(projectID(r), r.PathValue("repo_id"), patch)
	repo, err = require(repo, err, "Repository not found")
	if err != nil {
		return nil, err
	}
	return response{"repo": s.repoView(*repo)}, nil
}

func (s *Server) deleteProjectRepo(_ http.ResponseWriter, r *http.Request) (any, error) {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	removed, err := s.store.DeleteProjectRepo(projectID(r), r.PathValue("repo_id"))
	if err != nil {
		return nil, err
	}
	if !removed {
		return nil, notFound("Repository not found")
	}
	return response{"ok": true}, nil
}

func validateCheckCmd(cmd *string) error {
	if cmd != nil {
		*cmd = strings.TrimSpace(*cmd)
		if len(*cmd) > 4096 || strings.ContainsRune(*cmd, 0) {
			return badRequest("Check command must be at most 4096 bytes and contain no NUL characters")
		}
	}
	return nil
}

func (s *Server) validateRepoInput(body *repoInput) error {
	if err := validateCheckCmd(body.CheckCmd); err != nil {
		return err
	}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || utf8.RuneCountInString(name) > 120 || strings.ContainsFunc(name, unicode.IsControl) {
			return badRequest("Repository name must contain 1 to 120 printable characters")
		}
		*body.Name = name
	}
	if body.Path != nil {
		path := expandHome(strings.TrimSpace(*body.Path))
		if path == "" {
			return badRequest("Repository path is required")
		}
		if !filepath.IsAbs(path) {
			root, err := canonicalPath(s.cfg.WorkspaceScanRoot)
			if err != nil {
				return fmt.Errorf("resolve workspace scan root: %w", err)
			}
			path = joinUnclean(root, path)
		}
		resolved, err := s.projectWorkspace(path, false, false, nil)
		if err != nil {
			return err
		}
		if err := s.validateRepoScope(resolved); err != nil {
			return err
		}
		*body.Path = resolved
	}
	return nil
}

// A new repository root becomes an allowed project file directory. In
// restricted scopes it must be under the administrator's scan root.
func (s *Server) validateRepoScope(path string) error {
	if s.cfg.FileScope == "host" {
		return nil
	}
	roots := []string{s.cfg.WorkspaceScanRoot}
	if s.cfg.FileScope == "home" {
		roots = append(roots, "/tmp")
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		if resolved, err := canonicalPath(root); err == nil && inside(resolved, path) {
			return nil
		}
	}
	return forbidden("Repository path is outside the allowed file scope")
}
