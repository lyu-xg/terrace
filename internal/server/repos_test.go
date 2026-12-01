package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestProjectRepositoryCRUDAndFileScope(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	f := setup(t, nil, "")
	root := f.cfg.WorkspaceScanRoot
	project := f.project("Multiple repositories", root)
	other := f.project("Different project", root)
	projectPath := "/api/projects/" + project.Project.ID
	repos := projectPath + "/repos"
	read := func() []repoView {
		t.Helper()
		return decodeResponse[struct{ Repos []repoView }](t, f.request("GET", repos, nil, 200)).Repos
	}
	initial := read()
	eq(t, len(initial), 1)
	eq(t, initial[0].Path, root)
	eq(t, initial[0].IsDefault, true)
	eq(t, initial[0].IsGit, false)
	f.request("DELETE", repos+"/"+initial[0].ID, nil, 409)

	secondPath := filepath.Join(root, "second")
	must(t, os.Mkdir(secondPath, 0700))
	must(t, f.wm.InitGitRepo(secondPath))
	thirdPath := filepath.Join(root, "third")
	must(t, os.Mkdir(thirdPath, 0700))
	f.request("POST", repos, response{"name": "Missing", "path": "missing"}, 400)
	f.request("POST", repos, response{"name": "File", "path": filepath.Join(secondPath, ".git", "HEAD")}, 400)
	outside := t.TempDir()
	f.request("POST", repos, response{"name": "Outside", "path": outside}, 403)
	must(t, os.Symlink(outside, filepath.Join(root, "escape")))
	f.request("POST", repos, response{"name": "Escape", "path": "escape"}, 403)
	second := decodeResponse[struct{ Repo repoView }](t, f.request("POST", repos, response{"name": "Code", "path": "second"}, 200)).Repo
	eq(t, second.IsDefault, false)
	eq(t, second.IsGit, true)
	eq(t, second.Path, secondPath)
	f.request("POST", repos, response{"name": "Code", "path": "third"}, 409)
	f.request("POST", repos, response{"name": "Duplicate", "path": "second"}, 409)

	secondURL := repos + "/" + second.ID
	f.request("PATCH", "/api/projects/"+other.Project.ID+"/repos/"+second.ID, response{"name": "Cross-project"}, 404)
	f.request("PATCH", secondURL, response{"name": "Renamed code"}, 200)
	f.request("POST", secondURL+"/default", nil, 200)
	updated := read()
	eq(t, len(updated), 2)
	eq(t, updated[0].Name, "Renamed code")
	eq(t, updated[0].IsDefault, true)
	saved, err := f.store.GetProject(project.Project.ID)
	must(t, err)
	eq(t, saved.WorkspacePath, secondPath)
	coord, err := f.store.GetCoordinatorThread(project.Project.ID)
	must(t, err)
	eq(t, coord.Workdir, secondPath)

	f.request("PATCH", projectPath, response{"workspace_path": thirdPath}, 200)
	eq(t, read()[0].Path, thirdPath)
	eq(t, read()[0].IsGit, false)
	f.request("POST", repos+"/"+initial[0].ID+"/default", nil, 200)
	f.request("DELETE", secondURL, nil, 200)
	eq(t, len(read()), 1)
}

func TestRepositoryWorkerPlacementAndResolveCleanup(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	f := setup(t, nil, "")
	project := f.project("Worker placement", f.cfg.WorkspaceScanRoot)
	projectPath := "/api/projects/" + project.Project.ID
	repos := projectPath + "/repos"
	secondPath := filepath.Join(f.cfg.WorkspaceScanRoot, "code")
	must(t, os.Mkdir(secondPath, 0700))
	must(t, f.wm.InitGitRepo(secondPath))
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(secondPath, "config", "user.name", "Fixture")
	git(secondPath, "config", "user.email", "test@example.com")
	must(t, os.Mkdir(filepath.Join(secondPath, "app"), 0700))
	must(t, os.WriteFile(filepath.Join(secondPath, "app", "project.txt"), []byte("second repo"), 0600))
	eq(t, f.wm.CommitWorktree(secondPath, "Add app to second repo").OK, true)
	git(secondPath, "branch", "feature-base")
	second := decodeResponse[struct{ Repo repoView }](t, f.request("POST", repos, response{"name": "Code", "path": secondPath}, 200)).Repo
	spawn := func(payload response, status int) []byte {
		t.Helper()
		payload["title"], payload["auto_start"] = "Edit second repo", false
		return f.request("POST", projectPath+"/threads", payload, status)
	}
	spawn(response{"repo": "unknown", "workspace_mode": "worktree"}, 400)
	bad := spawn(response{"workspace_mode": "worktree"}, 409)
	if !strings.Contains(string(bad), "not a Git repository") {
		t.Fatalf("non-Git error did not explain the problem: %s", bad)
	}
	spawn(response{"repo": second.ID, "subdir": "../", "workspace_mode": "shared"}, 400)
	worker := decodeResponse[struct{ Thread model.Thread }](t, spawn(response{
		"repo": "Code", "subdir": "app", "workspace_mode": "worktree", "base_branch": "feature-base",
	}, 200)).Thread
	eq(t, worker.Repo, "Code")
	eq(t, *worker.RepoID, second.ID)
	eq(t, worker.RepoPath, secondPath)
	eq(t, worker.BaseBranch, "feature-base")
	eq(t, worker.Workdir, filepath.Join(worker.CheckoutPath, "app"))
	eq(t, worker.CheckoutPath, filepath.Join(f.cfg.WorktreesDir, project.Project.ID, worker.ID))
	contents, err := os.ReadFile(filepath.Join(worker.Workdir, "project.txt"))
	must(t, err)
	eq(t, string(contents), "second repo")
	eq(t, git(worker.CheckoutPath, "rev-parse", "HEAD"), git(secondPath, "rev-parse", "feature-base"))

	identity := mcp.Identity{ProjectID: project.Project.ID, ThreadID: project.Coordinator.ID, Role: "coordinator"}
	result, err := f.s.orch.DispatchMCPTool(context.Background(), identity, "list_worker_threads", nil)
	must(t, err)
	list := result.(map[string]any)["workers"].([]map[string]any)
	eq(t, len(list), 1)
	eq(t, list[0]["repo"], any("Code"))
	eq(t, list[0]["branch_name"], any(worker.BranchName))

	repoURL := repos + "/" + second.ID
	f.request("DELETE", repoURL, nil, 409)
	f.request("PATCH", repoURL, response{"path": filepath.Join(secondPath, "app")}, 409)
	threadURL := "/api/threads/" + worker.ID
	must(t, os.WriteFile(filepath.Join(worker.CheckoutPath, "root.txt"), []byte("worker change"), 0600))
	diff := decodeResponse[model.DiffSummary](t, f.request("GET", threadURL+"/diff", nil, 200))
	eq(t, diff.Files[0].Path, "root.txt")
	resolve := func() model.WorktreeCleanup {
		t.Helper()
		return decodeResponse[struct{ Cleanup model.WorktreeCleanup }](t,
			f.request("POST", threadURL+"/resolve", response{"cleanup_worktree": true}, 200)).Cleanup
	}
	dirty := resolve()
	eq(t, dirty.Removed, false)
	if !strings.Contains(dirty.Reason, "uncommitted") {
		t.Fatalf("dirty checkout retention: %+v", dirty)
	}
	eq(t, f.wm.CommitWorktree(worker.CheckoutPath, "Worker change").OK, true)
	unmerged := resolve()
	eq(t, unmerged.Removed, false)
	if !strings.Contains(unmerged.Reason, "merged") {
		t.Fatalf("unmerged branch retention: %+v", unmerged)
	}
	f.request("DELETE", threadURL, nil, 409)
	_, err = os.Stat(worker.CheckoutPath)
	must(t, err)
	git(secondPath, "switch", "feature-base")
	git(secondPath, "merge", "--ff-only", worker.BranchName)
	eq(t, resolve().Removed, true)
	if _, err := os.Stat(worker.CheckoutPath); !os.IsNotExist(err) {
		t.Fatalf("clean merged checkout remains: %v", err)
	}
	f.request("POST", threadURL+"/reopen", nil, 409)
	f.request("POST", threadURL+"/reset", nil, 409)
	f.request("POST", threadURL+"/messages", response{"content": "try to reuse checkout"}, 409)

	nested := decodeResponse[struct{ Repo repoView }](t, f.request("POST", repos,
		response{"name": "Nested shared directory", "path": filepath.Join(secondPath, "app")}, 200)).Repo
	eq(t, nested.IsGit, false)
	nestedWorker := decodeResponse[struct{ Thread model.Thread }](t, spawn(response{
		"repo": nested.ID, "workspace_mode": "shared",
	}, 200)).Thread
	nestedURL := "/api/threads/" + nestedWorker.ID
	eq(t, decodeResponse[model.DiffSummary](t, f.request("GET", nestedURL+"/diff", nil, 200)).IsGit, false)
	eq(t, decodeResponse[model.GitActionResult](t, f.request("POST", nestedURL+"/commit", nil, 200)).OK, false)

	shared := decodeResponse[struct{ Thread model.Thread }](t, spawn(response{
		"repo": second.ID, "workspace_mode": "shared",
	}, 200)).Thread
	sharedURL := "/api/threads/" + shared.ID
	f.request("POST", sharedURL+"/resolve", nil, 200)
	f.request("DELETE", repoURL, nil, 200)
	f.request("GET", sharedURL+"/diff", nil, 409)
	f.request("POST", sharedURL+"/commit", nil, 409)
	f.request("POST", sharedURL+"/reopen", nil, 409)
	archived, err := f.store.GetThread(worker.ID)
	must(t, err)
	eq(t, archived.RepoID == nil, true)
	eq(t, archived.Repo, second.Name)
	eq(t, archived.WorktreeCleaned, true)
}
