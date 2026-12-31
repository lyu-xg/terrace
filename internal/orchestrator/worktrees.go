package orchestrator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

type worktreePreparer interface {
	PrepareWorktree(sourceDir, worktreeDir, branch string, paths []string, command string, policy *model.ExecutionPolicy) error
}

func prepareHostWorktree(prep worktreePreparer, source, dir, branch string, paths []string, command string, policy *model.ExecutionPolicy) error {
	if strings.TrimSpace(command) != "" {
		if err := policy.ValidateLocalExecution(); err != nil {
			return err
		}
	}
	return prep.PrepareWorktree(source, dir, branch, paths, command, policy)
}

type WorkerPlacement struct {
	// Pipeline evidence still belongs to the reserved server checkout.
	pipelineStage bool
	// An omitted MCP selector uses the project default only after resolving inherited policy.
	mcpBridge      *string
	BridgeID       string
	ExplainContext string
	Repo           string
	Subdir         string
	BaseBranch     string
	BaseSHA        string
	AccessMode     string
	PinRuntime     bool
	UserMessage    string
	Effort         string
	EffortSet      bool
}

func (o *Orchestrator) selectWorkerRepo(projectID, selector string) (*model.ProjectRepo, error) {
	repos, err := o.store.ListProjectRepos(projectID)
	if err != nil {
		return nil, err
	}
	selector = strings.TrimSpace(selector)
	for _, repo := range repos {
		if repo.ID == selector || (selector == "" && repo.IsDefault) {
			return &repo, nil
		}
	}
	for _, repo := range repos {
		if repo.Name == selector {
			return &repo, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrInvalidWorkerRepo, selector)
}

func workerDirectory(root, subdir string) (string, error) {
	badSubdir := func() (string, error) {
		return "", fmt.Errorf("%w: %q must refer to an existing directory within the checkout", ErrInvalidWorkerSubdir, subdir)
	}
	if subdir == "" {
		return root, nil
	}
	if !filepath.IsLocal(subdir) || strings.ContainsRune(subdir, 0) {
		return badSubdir()
	}
	for _, component := range strings.Split(subdir, string(filepath.Separator)) {
		if component == ".." {
			return badSubdir()
		}
	}
	rootPath, err := filepath.EvalSymlinks(root)
	if err != nil {
		return badSubdir()
	}
	path, err := filepath.EvalSymlinks(filepath.Join(rootPath, subdir))
	if err != nil {
		return badSubdir()
	}
	rel, err := filepath.Rel(rootPath, path)
	if err != nil || !filepath.IsLocal(rel) {
		return badSubdir()
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return badSubdir()
	}
	return path, nil
}

func verifyWorkerRepo(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || resolved != filepath.Clean(path) {
		return fmt.Errorf("%w: repository path is unavailable or changed: %q", ErrInvalidWorkerRepo, path)
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: repository path is not a directory: %q", ErrInvalidWorkerRepo, path)
	}
	return nil
}

// ThreadGitDir checks current bindings before touching a shared repository.
func (o *Orchestrator) ThreadGitDir(thread model.Thread) (string, error) {
	dir := thread.GitDir()
	if thread.WorktreeCleaned {
		return "", nil
	}
	if thread.WorkspaceMode == "shared" && thread.RepoPath != "" {
		if err := o.requireThreadRepo(thread); err != nil {
			return "", err
		}
		if err := verifyWorkerRepo(dir); err != nil {
			return "", err
		}
	}
	if o.worktrees == nil || !o.worktrees.IsGitRoot(dir) {
		return "", nil
	}
	return dir, nil
}

func (o *Orchestrator) requireThreadRepo(thread model.Thread) error {
	if thread.RepoPath == "" {
		return nil // Legacy workers can retain a pre-migration directory.
	}
	if thread.RepoID == nil {
		return model.ErrWorkerRepoUnavailable
	}
	repo, err := o.selectWorkerRepo(thread.ProjectID, *thread.RepoID)
	if err != nil {
		return err
	}
	if repo.Path != thread.RepoPath {
		return model.ErrWorkerRepoUnavailable
	}
	return nil
}

func threadRepoPath(project *model.Project, thread model.Thread) string {
	if thread.RepoPath != "" {
		return thread.RepoPath
	}
	return project.WorkspacePath
}

func (o *Orchestrator) workerWorktreeRoot(projectID string) string {
	if o.dirs.WorktreesDir == "" || !validProjectComponent(projectID) {
		return ""
	}
	return filepath.Join(o.dirs.WorktreesDir, projectID)
}

func (o *Orchestrator) cleanupWorkerCheckout(project *model.Project, thread model.Thread) model.WorktreeCleanup {
	if thread.WorktreeCleaned {
		return model.WorktreeCleanup{Removed: true}
	}
	root := o.workerWorktreeRoot(thread.ProjectID)
	if o.worktrees == nil || root == "" {
		return model.WorktreeCleanup{Reason: "Managed worktree storage is unavailable."}
	}
	return o.worktrees.CleanupWorktree(threadRepoPath(project, thread), root, thread.GitDir(), thread.BranchName, thread.BaseBranch, project.WorktreeCopyPaths...)
}

func (o *Orchestrator) failedWorktree(workspace, root, workdir, branch, base string, err error) error {
	if err == nil {
		err = errors.New("Git did not return an isolated worktree")
	}
	if workdir != "" && filepath.Clean(workdir) != filepath.Clean(workspace) {
		if cleanupErr := o.worktrees.DiscardUnpublishedWorktree(workspace, root, workdir, branch, base); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove incomplete worktree: %w", cleanupErr))
		}
	}
	return fmt.Errorf("%w: %w", ErrWorktreeCreation, err)
}
