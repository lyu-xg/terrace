package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type reviewThreadResult struct{ Thread model.Thread }

func (f *fixture) branchRequest(path string, body any, status int) []byte {
	f.t.Helper()
	data, err := json.Marshal(body)
	must(f.t, err)
	result, _ := f.raw("POST", path, bytes.NewReader(data), map[string]string{
		"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin", "Origin": f.web.URL,
	}, status)
	return result
}

func (f *fixture) branchReview(path string) orchestrator.ReviewSnapshot {
	f.t.Helper()
	return decodeResponse[struct{ Review orchestrator.ReviewSnapshot }](f.t,
		f.request("GET", path+"/review?refresh=1", nil, 200)).Review
}

func gitReviewTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func reviewCommit(t *testing.T, dir, file, content string) string {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0600))
	gitReviewTest(t, dir, "add", "--", file)
	gitReviewTest(t, dir, "commit", "-qm", "Update "+file)
	return gitReviewTest(t, dir, "rev-parse", "HEAD")
}

func reviewFixture(t *testing.T, check string) (*fixture, projectResult, model.Thread) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "0")
	f := setup(t, nil, "")
	root := f.cfg.WorkspaceScanRoot
	must(t, f.wm.InitGitRepo(root))
	p := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "Landing", "workspace_path": root, "check_cmd": check,
	}, 200))
	gitReviewTest(t, root, "config", "user.name", "Terrace Fixture")
	gitReviewTest(t, root, "config", "user.email", "fixture@example.invalid")
	reviewCommit(t, root, "shared.txt", "original\n")
	worker := decodeResponse[reviewThreadResult](t, f.request("POST", "/api/projects/"+p.Project.ID+"/threads", response{
		"title": "Landing worker", "auto_start": false,
	}, 200)).Thread
	return f, p, worker
}

func TestExecPolicyWorkerSetupAndMCPCheck(t *testing.T) {
	t.Setenv("FAKE_SECRET_TOKEN", "private")
	t.Setenv("ALLOWED_PROXY", "expected")
	probe := `test -z "${FAKE_SECRET_TOKEN+x}" && test "$ALLOWED_PROXY" = expected && test "$TERRACE_WORKTREE_DIR" = "$PWD"`
	f, p, existing := reviewFixture(t, probe)
	_, err := f.store.CreateChannelBinding(model.ChannelBinding{
		ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID, AdapterID: "test", ConversationID: "test", ConversationKind: "direct",
		ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"ALLOWED_PROXY"}},
	}, true)
	must(t, err)
	setup := probe + ` && printf ok > "$TERRACE_SOURCE_DIR/.git/setup-result"`
	_, err = f.store.UpdateProject(p.Project.ID, model.ProjectPatch{WorktreeSetupCmd: &setup})
	must(t, err)
	_, err = f.s.orch.SpawnWorker(t.Context(), p.Project.ID, "Bound", "", "worktree", "codex", nil, p.Coordinator.ID, false, orchestrator.WorkerPlacement{})
	must(t, err)
	result, err := os.ReadFile(filepath.Join(p.Project.WorkspacePath, ".git", "setup-result"))
	must(t, err)
	eq(t, string(result), "ok")
	head := reviewCommit(t, existing.GitDir(), "worker.txt", "reviewed change\n")
	checked := decodeWorkerTool[struct{ Check model.ThreadCheck }](t,
		f.workerTool(p, existing, "run_worker_check", response{"expected_head": head}))
	eq(t, checked.Check.Status, "passed")
}

func TestReviewCheckBindingAndLandingRefusals(t *testing.T) {
	f, p, worker := reviewFixture(t, "test -e pass && printf 'check output'")
	path := "/api/threads/" + worker.ID
	repo := p.Project.WorkspacePath
	original := gitReviewTest(t, repo, "rev-parse", "main")
	head := reviewCommit(t, worker.Workdir, "worker.txt", "change\n")
	snapshot := f.branchReview(path)
	eq(t, snapshot.HeadSHA, head)
	eq(t, snapshot.Ahead, 1)
	eq(t, snapshot.Behind, 0)
	eq(t, snapshot.CanFF, true)
	eq(t, snapshot.Ready, true)
	eq(t, snapshot.CheckStatus, "unknown")
	if !strings.Contains(snapshot.Diffstat, "1 file changed") {
		t.Fatal(snapshot.Diffstat)
	}

	land := func(head string, force bool, status int, code string) {
		t.Helper()
		res := f.branchRequest(path+"/land", response{"mode": "ff", "expected_head": head, "expected_base": original,
			"force": force, "expected_check": p.Project.CheckCmd}, status)
		if code != "" {
			eq(t, decodeResponse[map[string]string](t, res)["code"], code)
		}
	}
	f.request("POST", path+"/land", response{"mode": "ff", "expected_head": head}, 403)
	f.request("POST", path+"/merge", response{}, 404)
	f.branchRequest(path+"/land", response{"mode": "ff", "expected_head": head}, 400)
	check := func(head, status string) {
		t.Helper()
		got := decodeResponse[struct{ Check model.ThreadCheck }](t,
			f.branchRequest(path+"/checks", response{"expected_head": head}, 200)).Check
		eq(t, got.Status, status)
		eq(t, got.HeadSHA, head)
		if status == "passed" {
			eq(t, got.LogTail, "check output")
		}
	}
	check(head, "failed")
	land(head, false, 409, "check_required")
	land(original, true, 409, "head_changed")
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), original)

	head = reviewCommit(t, worker.Workdir, "pass", "check fixture")
	eq(t, f.branchReview(path).CheckStatus, "stale")
	check(head, "passed")
	projectPath := "/api/projects/" + p.Project.ID
	f.request("PATCH", projectPath, response{"check_cmd": ""}, 200)
	land(head, false, 409, "base_changed")
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), original)
	f.request("PATCH", projectPath, response{"check_cmd": p.Project.CheckCmd}, 200)
	must(t, os.WriteFile(filepath.Join(worker.Workdir, "untracked"), []byte("local"), 0600))
	land(head, false, 409, "worker_dirty")
	must(t, os.Remove(filepath.Join(worker.Workdir, "untracked")))
	f.request("POST", path+"/messages", response{"content": "hold"}, 200)
	eq(t, receiveRun(t, f.run).ThreadID, worker.ID)
	land(head, true, 409, "thread_busy")
	f.run.finish <- "ready"
	deadline := time.Now().Add(5 * time.Second)
	for {
		thread, err := f.store.GetThread(worker.ID)
		must(t, err)
		if thread.Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker failed to finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	resolved := decodeResponse[struct{ Threads []model.Thread }](t,
		f.request("POST", "/api/projects/"+p.Project.ID+"/resolve-done", nil, 200))
	eq(t, len(resolved.Threads), 0)

	remote := filepath.Join(t.TempDir(), "remote.git")
	gitReviewTest(t, t.TempDir(), "init", "--bare", "-q", remote)
	gitReviewTest(t, repo, "remote", "add", "origin", remote)
	gitReviewTest(t, repo, "config", "branch.main.mergeOptions", "--squash")
	land(head, false, 200, "")
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), head)
	eq(t, gitReviewTest(t, remote, "for-each-ref"), "")
	eq(t, gitReviewTest(t, repo, "status", "--porcelain"), "")
	snapshot = f.branchReview(path)
	eq(t, snapshot.Landed, true)
	eq(t, snapshot.Cleanup, true)
	must(t, os.WriteFile(filepath.Join(worker.Workdir, "untracked"), []byte("local"), 0600))
	f.branchRequest(path+"/land/cleanup", response{}, 409)
	must(t, os.Remove(filepath.Join(worker.Workdir, "untracked")))
	gitReviewTest(t, worker.Workdir, "update-index", "--assume-unchanged", "worker.txt")
	must(t, os.WriteFile(filepath.Join(worker.Workdir, "worker.txt"), []byte("unseen edit"), 0600))
	f.branchRequest(path+"/land/cleanup", response{}, 409)
	gitReviewTest(t, worker.Workdir, "update-index", "--no-assume-unchanged", "worker.txt")
	gitReviewTest(t, worker.Workdir, "restore", "--", "worker.txt")
	must(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("ignored.keep\n"), 0600))
	ignored := filepath.Join(worker.Workdir, "ignored.keep")
	must(t, os.WriteFile(ignored, []byte("local fixture"), 0600))
	eq(t, f.branchReview(path).CleanupBlocker, "cleanup_files")
	f.branchRequest(path+"/land/cleanup", response{}, 409)
	must(t, os.Remove(ignored))
	must(t, os.WriteFile(filepath.Join(repo, ".git/info/exclude"), []byte("*\n"), 0600))
	for _, name := range []string{"__pycache__", ".pytest_cache", ".venv", "node_modules"} {
		must(t, os.Mkdir(filepath.Join(worker.Workdir, name), 0700))
		must(t, os.WriteFile(filepath.Join(worker.Workdir, name, "cache"), nil, 0444))
	}
	for _, name := range []string{"cache.pyc", ".DS_Store"} {
		must(t, os.WriteFile(filepath.Join(worker.Workdir, name), nil, 0600))
	}
	for _, name := range []string{"output.log", ".env", ".venv/.git", "node_modules/.env.private"} {
		file := filepath.Join(worker.Workdir, name)
		must(t, os.WriteFile(file, []byte("fixture"), 0600))
		eq(t, f.branchReview(path).CleanupBlocker, "cleanup_files")
		f.branchRequest(path+"/land/cleanup", response{}, 409)
		must(t, os.Remove(file))
	}
	copies := []string{".env"}
	_, err := f.store.UpdateProject(p.Project.ID, model.ProjectPatch{WorktreeCopyPaths: &copies})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(repo, ".env"), []byte("fixture"), 0600))
	must(t, f.wm.PrepareWorktree(repo, worker.Workdir, worker.BranchName, copies, "", nil))
	eq(t, f.branchReview(path).Cleanup, true)
	must(t, os.WriteFile(filepath.Join(worker.Workdir, ".env"), []byte("changed"), 0600))
	eq(t, f.branchReview(path).CleanupBlocker, "cleanup_files")
	f.branchRequest(path+"/land/cleanup", response{}, 409)
	must(t, os.WriteFile(filepath.Join(worker.Workdir, ".env"), []byte("fixture"), 0600))
	eq(t, f.branchReview(path).Cleanup, true)
	cleaned := decodeResponse[reviewThreadResult](t, f.branchRequest(path+"/land/cleanup", response{}, 200)).Thread
	eq(t, cleaned.WorktreeCleaned, true)
	eq(t, gitReviewTest(t, repo, "branch", "--list", worker.BranchName), "")
	if _, err := os.Stat(worker.Workdir); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists: %v", err)
	}
}

func TestReviewRebasesAndRechecksNewCommit(t *testing.T) {
	f, p, worker := reviewFixture(t, "git rev-parse HEAD")
	repo := p.Project.WorkspacePath
	path := "/api/threads/" + worker.ID
	head := reviewCommit(t, worker.Workdir, "worker.txt", "change\n")
	advanced := reviewCommit(t, repo, "base.txt", "base changes\n")
	review := f.branchReview(path)
	eq(t, review.HeadSHA, head)
	eq(t, review.BaseSHA, advanced)
	eq(t, review.Ahead, 1)
	eq(t, review.Behind, 1)
	eq(t, review.CanFF, false)
	eq(t, review.Rebase, "clean")
	f.branchRequest(path+"/checks", response{"expected_head": head}, 200)
	f.branchRequest(path+"/land", response{"mode": "rebase", "expected_head": head, "expected_base": head}, 409)
	land := response{"mode": "rebase", "expected_head": head, "expected_base": advanced}
	updated := decodeResponse[reviewThreadResult](t, f.branchRequest(path+"/land", land, 200)).Thread
	if updated.LandedHead == head || updated.LandedHead == "" {
		t.Fatalf("expected a rewritten commit, got %q", updated.LandedHead)
	}
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), updated.LandedHead)
	eq(t, gitReviewTest(t, repo, "rev-parse", "main^"), advanced)
	review = f.branchReview(path)
	eq(t, review.CheckStatus, "passed")
	eq(t, strings.TrimSpace(review.Check.LogTail), updated.LandedHead)
}

func TestReviewConflictAndCheckedOutBase(t *testing.T) {
	f, p, worker := reviewFixture(t, "")
	repo := p.Project.WorkspacePath
	path := "/api/threads/" + worker.ID
	head := reviewCommit(t, worker.Workdir, "shared.txt", "worker\n")
	baseCheckout := filepath.Join(t.TempDir(), "base")
	gitReviewTest(t, repo, "checkout", "--detach", "-q")
	gitReviewTest(t, repo, "worktree", "add", "-q", baseCheckout, "main")
	advanced := reviewCommit(t, baseCheckout, "shared.txt", "base\n")
	review := f.branchReview(path)
	eq(t, review.Rebase, "conflict")
	eq(t, gitReviewTest(t, worker.Workdir, "status", "--porcelain"), "")
	eq(t, gitReviewTest(t, worker.Workdir, "rev-parse", "HEAD"), head)
	must(t, os.WriteFile(filepath.Join(baseCheckout, "dirty"), []byte("local"), 0600))
	land := response{"mode": "rebase", "expected_head": head, "expected_base": advanced}
	eq(t, decodeResponse[map[string]string](t, f.branchRequest(path+"/land", land, 409))["code"], "base_dirty")
	must(t, os.Remove(filepath.Join(baseCheckout, "dirty")))
	eq(t, decodeResponse[map[string]string](t, f.branchRequest(path+"/land", land, 409))["code"], "rebase_conflict")
	eq(t, gitReviewTest(t, baseCheckout, "rev-parse", "HEAD"), advanced)
	eq(t, gitReviewTest(t, worker.Workdir, "rev-parse", "HEAD"), head)
	eq(t, gitReviewTest(t, worker.Workdir, "status", "--porcelain"), "")

	gitReviewTest(t, worker.Workdir, "reset", "--hard", advanced)
	head = reviewCommit(t, worker.Workdir, "worker.txt", "new\n")
	f.branchRequest(path+"/land", response{"mode": "ff", "expected_head": head, "expected_base": advanced}, 200)
	eq(t, gitReviewTest(t, baseCheckout, "rev-parse", "HEAD"), head)
	eq(t, gitReviewTest(t, baseCheckout, "status", "--porcelain"), "")
	if _, err := os.Stat(filepath.Join(baseCheckout, "worker.txt")); err != nil {
		t.Fatal(err)
	}
	eq(t, gitReviewTest(t, repo, "rev-parse", "--abbrev-ref", "HEAD"), "HEAD")
}

func TestReviewDoesNotAdvanceBaseWhenRebasedCommitFailsCheck(t *testing.T) {
	f, p, worker := reviewFixture(t, "test ! -f base.txt")
	repo := p.Project.WorkspacePath
	path := "/api/threads/" + worker.ID
	head := reviewCommit(t, worker.Workdir, "worker.txt", "change\n")
	advanced := reviewCommit(t, repo, "base.txt", "base changes\n")
	f.branchRequest(path+"/checks", response{"expected_head": head}, 200)
	res := f.branchRequest(path+"/land", response{"mode": "rebase", "expected_head": head, "expected_base": advanced}, 409)
	eq(t, decodeResponse[map[string]string](t, res)["code"], "check_required")
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), advanced)
	review := f.branchReview(path)
	eq(t, review.CheckStatus, "failed")
	eq(t, review.Check.HeadSHA, review.HeadSHA)
	eq(t, review.CanFF, true)
	if review.HeadSHA == head {
		t.Fatal("expected a new worker commit after rebase")
	}
}

func TestReviewLandsToUncheckedRefWithExplicitForce(t *testing.T) {
	f, p, worker := reviewFixture(t, "false")
	repo := p.Project.WorkspacePath
	path := "/api/threads/" + worker.ID
	head := reviewCommit(t, worker.Workdir, "worker.txt", "change\n")
	gitReviewTest(t, repo, "checkout", "--detach", "-q")
	detached := gitReviewTest(t, repo, "rev-parse", "HEAD")
	must(t, os.WriteFile(filepath.Join(repo, "local"), []byte("keep"), 0600))
	updated := decodeResponse[reviewThreadResult](t, f.branchRequest(path+"/land", response{
		"mode": "ff", "expected_head": head, "expected_base": detached, "force": true, "expected_check": p.Project.CheckCmd,
	}, 200)).Thread
	eq(t, updated.LandedHead, head)
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), head)
	eq(t, gitReviewTest(t, repo, "rev-parse", "HEAD"), detached)
	local, err := os.ReadFile(filepath.Join(repo, "local"))
	must(t, err)
	eq(t, string(local), "keep")
}

func TestReviewRefusesBaseOwnedByPausedRebase(t *testing.T) {
	f, p, worker := reviewFixture(t, "")
	repo := p.Project.WorkspacePath
	path := "/api/threads/" + worker.ID
	head := reviewCommit(t, worker.Workdir, "worker.txt", "worker\n")

	gitReviewTest(t, repo, "checkout", "-qb", "onto")
	reviewCommit(t, repo, "shared.txt", "onto\n")
	gitReviewTest(t, repo, "checkout", "-q", "main")
	reviewCommit(t, repo, "shared.txt", "main\n")
	base := gitReviewTest(t, repo, "rev-parse", "main")
	cmd := exec.Command("git", "rebase", "onto")
	cmd.Dir = repo
	if err := cmd.Run(); err == nil {
		t.Fatal("expected a rebase conflict")
	}
	eq(t, gitReviewTest(t, repo, "rev-parse", "--abbrev-ref", "HEAD"), "HEAD")
	eq(t, f.branchReview(path).BaseDirty, true)
	request := response{"mode": "rebase", "expected_head": head, "expected_base": base}
	eq(t, decodeResponse[map[string]string](t, f.branchRequest(path+"/land", request, 409))["code"], "base_dirty")
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), base)
	gitReviewTest(t, repo, "rebase", "--abort")
}

func TestLandWorkerFromNonDefaultRepositorySubdirectory(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "0")
	f := setup(t, nil, "")
	defaultRepo := filepath.Join(f.cfg.WorkspaceScanRoot, "default")
	secondRepo := filepath.Join(f.cfg.WorkspaceScanRoot, "code")
	for _, repo := range []string{defaultRepo, secondRepo} {
		must(t, os.Mkdir(repo, 0700))
		must(t, f.wm.InitGitRepo(repo))
		gitReviewTest(t, repo, "config", "user.name", "Terrace Fixture")
		gitReviewTest(t, repo, "config", "user.email", "fixture@example.invalid")
		reviewCommit(t, repo, "base.txt", filepath.Base(repo))
	}
	defaultHead := gitReviewTest(t, defaultRepo, "rev-parse", "main")
	must(t, os.Mkdir(filepath.Join(secondRepo, "app"), 0700))
	base := reviewCommit(t, secondRepo, "app/tracked.txt", "nested worker directory")
	p := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "Multiple repositories", "workspace_path": defaultRepo, "check_cmd": "exit 1",
	}, 200))
	projectPath := "/api/projects/" + p.Project.ID
	repo := decodeResponse[struct{ Repo repoView }](t, f.request("POST", projectPath+"/repos", response{
		"name": "Code", "path": secondRepo, "check_cmd": "  test -f root-change.txt  ",
	}, 200)).Repo
	eq(t, repo.CheckCmd, "test -f root-change.txt")
	repoURL := projectPath + "/repos/" + repo.ID
	f.request("PATCH", repoURL, response{"check_cmd": "bad\x00command"}, 400)
	worker := decodeResponse[reviewThreadResult](t, f.request("POST", projectPath+"/threads", response{
		"title": "Edit secondary repository", "repo": "Code", "subdir": "app", "auto_start": false,
	}, 200)).Thread
	eq(t, worker.RepoPath, secondRepo)
	eq(t, worker.Workdir, filepath.Join(worker.GitDir(), "app"))
	path := "/api/threads/" + worker.ID

	must(t, os.WriteFile(filepath.Join(worker.GitDir(), "root-change.txt"), []byte("worker\n"), 0600))
	commit := decodeResponse[model.GitActionResult](t, f.request("POST", path+"/commit",
		response{"commit_message": "Change secondary repository"}, 200))
	eq(t, commit.OK, true)
	head := gitReviewTest(t, worker.GitDir(), "rev-parse", "HEAD")
	review := f.branchReview(path)
	eq(t, review.Ready, true)
	eq(t, review.BaseSHA, base)
	eq(t, review.HeadSHA, head)
	eq(t, review.CheckCmd, repo.CheckCmd)
	f.request("PATCH", repoURL, response{"check_cmd": ""}, 200)
	eq(t, f.branchReview(path).CheckCmd, "exit 1")
	f.request("PATCH", repoURL, response{"check_cmd": repo.CheckCmd}, 200)
	checked := decodeWorkerTool[struct{ Check model.ThreadCheck }](t,
		f.workerTool(p, worker, "run_worker_check", response{"expected_head": head}))
	eq(t, checked.Check.Status, "passed")
	must(t, os.WriteFile(filepath.Join(secondRepo, ".git/info/exclude"), []byte("*.pyc\n"), 0600))
	must(t, os.WriteFile(filepath.Join(worker.Workdir, "module.pyc"), nil, 0444))
	landing := decodeWorkerTool[workerLandingResult](t, f.workerTool(p, worker, "land_worker_thread",
		response{"expected_head": head, "cleanup_worktree": true}))
	eq(t, landing.Landed, true)
	eq(t, landing.BaseBranch, "main")
	eq(t, landing.OldHead, base)
	eq(t, landing.NewHead, head)
	eq(t, landing.Mode, "ff")
	eq(t, landing.WorktreeCleaned, true)
	eq(t, landing.ReviewSnapshot.Landed, true)
	eq(t, gitReviewTest(t, secondRepo, "rev-parse", "main"), head)
	eq(t, gitReviewTest(t, defaultRepo, "rev-parse", "main"), defaultHead)
	if _, err := os.Stat(worker.GitDir()); !os.IsNotExist(err) {
		t.Fatalf("landed checkout remains: %v", err)
	}
}

func TestReviewActionsRequireTrustedIngressInSSOMode(t *testing.T) {
	for _, network := range []struct {
		name    string
		proxies []string
		status  int
	}{
		{name: "implicit loopback", status: 403},
		{name: "configured proxy", proxies: []string{"127.0.0.1/32"}, status: 400},
	} {
		t.Run(network.name, func(t *testing.T) {
			f := setup(t, func(cfg *config.Config) {
				cfg.RequireSSO = true
				cfg.TrustedProxies = network.proxies
			}, "")
			headers := map[string]string{
				"Origin": f.web.URL, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json",
				"X-Sso-User": "Fixture User", "X-Sso-Sub": "sso:fixture",
			}
			f.raw("POST", "/api/threads/test/land", strings.NewReader("{}"), headers, network.status)
		})
	}
}

type workerLandingResult struct {
	Landed          bool
	BaseBranch      string `json:"base_branch"`
	OldHead         string `json:"old_head"`
	NewHead         string `json:"new_head"`
	Mode            string
	WorktreeCleaned bool                        `json:"worktree_cleaned"`
	CleanupError    string                      `json:"cleanup_error"`
	ReviewSnapshot  orchestrator.ReviewSnapshot `json:"review_snapshot"`
}

func (f *fixture) workerTool(p projectResult, worker model.Thread, tool string, args response) any {
	f.t.Helper()
	args["thread_id"] = worker.ID
	actor := mcp.Identity{Role: "coordinator", ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID}
	result, err := f.s.orch.DispatchMCPTool(f.t.Context(), actor, tool, args)
	must(f.t, err)
	return result
}

func decodeWorkerTool[T any](t *testing.T, result any) T {
	t.Helper()
	body, err := json.Marshal(result)
	must(t, err)
	return decodeResponse[T](t, body)
}

func TestCoordinatorLandsReviewedWorker(t *testing.T) {
	for _, mode := range []string{"ff", "rebase"} {
		t.Run(mode, func(t *testing.T) {
			f, p, worker := reviewFixture(t, "git rev-parse HEAD")
			repo := p.Project.WorkspacePath
			remote := filepath.Join(t.TempDir(), "remote.git")
			gitReviewTest(t, repo, "init", "--bare", "-q", remote)
			gitReviewTest(t, repo, "remote", "add", "origin", remote)
			head := reviewCommit(t, worker.GitDir(), "worker.txt", "reviewed change\n")
			base := gitReviewTest(t, repo, "rev-parse", "main")
			behind := 0
			if mode == "rebase" {
				base = reviewCommit(t, repo, "base.txt", "base advanced\n")
				behind = 1
			}
			check := f.workerTool(p, worker, "run_worker_check", response{"expected_head": head})
			eq(t, decodeWorkerTool[struct{ Check model.ThreadCheck }](t, check).Check.Status, "passed")

			diff := decodeWorkerTool[struct {
				model.DiffSummary
				Review struct {
					orchestrator.ReviewSnapshot
					CanFastForward bool `json:"can_fast_forward"`
					RebaseConflict bool `json:"rebase_conflict"`
				} `json:"review_snapshot"`
			}](t, f.workerTool(p, worker, "get_worker_diff", response{}))
			eq(t, diff.Branch, worker.BranchName)
			eq(t, diff.BaseBranch, "main")
			eq(t, diff.Review.HeadSHA, head)
			eq(t, diff.Review.BaseSHA, base)
			eq(t, diff.Review.Ahead, 1)
			eq(t, diff.Review.Behind, behind)
			eq(t, diff.Review.CanFastForward, mode == "ff")
			eq(t, diff.Review.RebaseConflict, false)
			eq(t, diff.Review.Dirty, false)
			eq(t, diff.Review.CheckStatus, "passed")
			if !strings.Contains(diff.Review.Diffstat, "1 file changed") || !strings.Contains(diff.Diff, "+reviewed change") {
				t.Fatalf("missing reviewed diff: %+v", diff)
			}

			events, unsubscribe := f.bus.Subscribe()
			defer unsubscribe()
			landing := decodeWorkerTool[workerLandingResult](t, f.workerTool(p, worker, "land_worker_thread",
				response{"mode": mode, "expected_head": diff.Review.HeadSHA}))
			eq(t, landing.Landed, true)
			eq(t, landing.BaseBranch, "main")
			eq(t, landing.OldHead, base)
			eq(t, landing.Mode, mode)
			eq(t, landing.WorktreeCleaned, false)
			eq(t, landing.ReviewSnapshot.Landed, true)
			eq(t, landing.ReviewSnapshot.CheckStatus, "passed")
			eq(t, strings.TrimSpace(landing.ReviewSnapshot.Check.LogTail), landing.NewHead)
			eq(t, landing.NewHead == head, mode == "ff")
			eq(t, gitReviewTest(t, repo, "rev-parse", "main"), landing.NewHead)
			eq(t, gitReviewTest(t, repo, "rev-parse", "main^"), base)
			eq(t, gitReviewTest(t, repo, "status", "--porcelain"), "")
			eq(t, gitReviewTest(t, remote, "for-each-ref"), "")
			updated, err := f.store.GetThread(worker.ID)
			must(t, err)
			eq(t, updated.Status, "done")
			eq(t, updated.LandedHead, landing.NewHead)
			eq(t, updated.PendingRequest == nil, true)
			for {
				select {
				case event := <-events:
					if thread, ok := event.Data["thread"].(model.Thread); event.Type == "thread.updated" &&
						ok && thread.ID == worker.ID && thread.LandedHead == landing.NewHead {
						return
					}
				default:
					t.Fatal("land did not broadcast the finalized thread")
				}
			}
		})
	}
}

func TestCoordinatorLandRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, check string
		want        error
	}{
		{"dirty worker", "", worktree.ErrWorkerDirty},
		{"running worker", "", orchestrator.ErrBranchBusy},
		{"open user request", "", orchestrator.ErrOpenRequest},
		{"waiting user", "", orchestrator.ErrOpenRequest},
		{"stale head", "false", worktree.ErrHeadChanged},
		{"missing check", "true", orchestrator.ErrCheckRequired},
		{"failed check", "false", orchestrator.ErrCheckRequired},
		{"stale check", "true", orchestrator.ErrCheckRequired},
		{"rebase conflict", "", worktree.ErrRebase},
		{"dirty base", "", worktree.ErrBaseDirty},
		{"switched base checkout", "", worktree.ErrBaseChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, p, worker := reviewFixture(t, tc.check)
			repo, dir := p.Project.WorkspacePath, worker.GitDir()
			base := gitReviewTest(t, repo, "rev-parse", "main")
			args := response{"thread_id": worker.ID, "mode": "rebase"}
			head := reviewCommit(t, dir, "shared.txt", "worker\n")
			switch tc.name {
			case "dirty worker":
				must(t, os.WriteFile(filepath.Join(dir, "untracked"), []byte("worker"), 0600))
			case "running worker":
				f.request("POST", "/api/threads/"+worker.ID+"/messages", response{"content": "hold"}, 200)
				eq(t, receiveRun(t, f.run).ThreadID, worker.ID)
				defer func() { f.run.finish <- "done" }()
			case "open user request":
				_, err := f.store.UpsertThreadRequest(model.ThreadRequest{
					ThreadID: worker.ID, ProjectID: p.Project.ID, Owner: "user", Kind: "clarification", Question: "Which wording?",
				}, model.PendingCoordinatorUpdate{})
				must(t, err)
			case "waiting user":
				status := "waiting_user"
				_, err := f.store.UpdateThread(worker.ID, model.ThreadPatch{Status: &status})
				must(t, err)
			case "stale head":
				args["expected_head"] = base
			case "failed check", "stale check":
				f.workerTool(p, worker, "run_worker_check", response{"expected_head": head})
				if tc.name == "stale check" {
					head = reviewCommit(t, dir, "next.txt", "unchecked commit\n")
				}
			case "rebase conflict":
				base = reviewCommit(t, repo, "shared.txt", "base\n")
				diff := decodeWorkerTool[struct {
					Review struct {
						RebaseConflict bool `json:"rebase_conflict"`
					} `json:"review_snapshot"`
				}](t, f.workerTool(p, worker, "get_worker_diff", response{}))
				eq(t, diff.Review.RebaseConflict, true)
			case "dirty base":
				must(t, os.WriteFile(filepath.Join(repo, "untracked"), []byte("base"), 0600))
			case "switched base checkout":
				base = reviewCommit(t, repo, "advanced.txt", "base\n")
				gitReviewTest(t, repo, "branch", "other")
				cmd := fmt.Sprintf("test ! -f advanced.txt || git -C %q switch other", repo)
				f.request("PATCH", "/api/projects/"+p.Project.ID, response{"check_cmd": cmd}, 200)
				f.workerTool(p, worker, "run_worker_check", response{"expected_head": head})
			}
			if tc.name != "stale head" {
				args["expected_head"] = head
			}
			actor := mcp.Identity{Role: "coordinator", ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID}
			_, err := f.s.orch.DispatchMCPTool(t.Context(), actor, "land_worker_thread", args)
			if !errors.Is(err, tc.want) {
				t.Fatalf("MCP land error = %v, want %v", err, tc.want)
			}
			eq(t, gitReviewTest(t, repo, "rev-parse", "main"), base)
			if tc.name == "rebase conflict" {
				eq(t, gitReviewTest(t, dir, "rev-parse", "HEAD"), head)
				eq(t, gitReviewTest(t, dir, "status", "--porcelain"), "")
			}
		})
	}
}

func TestCoordinatorLandOverrideAndCleanupRetention(t *testing.T) {
	f, p, worker := reviewFixture(t, "false")
	head := reviewCommit(t, worker.GitDir(), "worker.txt", "change\n")
	f.workerTool(p, worker, "run_worker_check", response{"expected_head": head})
	actor := mcp.Identity{Role: "worker", ProjectID: p.Project.ID, ThreadID: worker.ID}
	if _, err := f.s.orch.DispatchMCPTool(t.Context(), actor, "land_worker_thread",
		response{"thread_id": worker.ID, "force_skip_check": true}); err == nil ||
		!strings.Contains(err.Error(), "only available to the Coordinator") {
		t.Fatalf("unexpected worker land result: %v", err)
	}
	repo := p.Project.WorkspacePath
	must(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("local.cache\n"), 0600))
	ignored := filepath.Join(worker.GitDir(), "local.cache")
	must(t, os.WriteFile(ignored, []byte("retain"), 0600))
	landing := decodeWorkerTool[workerLandingResult](t, f.workerTool(p, worker, "land_worker_thread",
		response{"force_skip_check": true, "cleanup_worktree": true, "expected_head": head}))
	eq(t, landing.Landed, true)
	eq(t, landing.NewHead, head)
	eq(t, landing.Mode, "ff")
	eq(t, landing.WorktreeCleaned, false)
	eq(t, landing.CleanupError, "worker_dirty")
	eq(t, gitReviewTest(t, repo, "rev-parse", "main"), head)
	data, err := os.ReadFile(ignored)
	must(t, err)
	eq(t, string(data), "retain")
}

func TestCoordinatorFilteredWorkerDiff(t *testing.T) {
	f, p, worker := reviewFixture(t, "")
	dir := worker.GitDir()
	reviewCommit(t, dir, "large.txt", strings.Repeat("large\n", 9000))
	head := reviewCommit(t, dir, "item[1].txt", "included\n")
	must(t, os.WriteFile(filepath.Join(dir, "item[1].txt"), []byte("edited\n"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "item1.txt"), []byte("untracked\n"), 0600))
	read := func(args response) model.DiffSummary {
		t.Helper()
		result := decodeWorkerTool[struct {
			model.DiffSummary
			Review orchestrator.ReviewSnapshot `json:"review_snapshot"`
		}](t, f.workerTool(p, worker, "get_worker_diff", args))
		eq(t, result.Review.HeadSHA, head)
		eq(t, result.Review.Dirty, true)
		eq(t, result.Error, "")
		return result.DiffSummary
	}
	stat := read(response{"stat_only": true})
	if stat.Diff != "" || stat.Truncated || len(stat.Files) != 3 || stat.Additions != 9001 {
		t.Fatalf("stat_only: %d files, +%d, %d bytes", len(stat.Files), stat.Additions, len(stat.Diff))
	}
	filtered := read(response{"paths": []any{"item[1].txt"}})
	if filtered.Truncated || len(filtered.Files) != 1 || filtered.Files[0].Path != "item[1].txt" ||
		!strings.Contains(filtered.Diff, "+included") || !strings.Contains(filtered.Diff, "+edited") ||
		strings.Contains(filtered.Diff, "large.txt") || strings.Contains(filtered.Status, "item1.txt") {
		t.Fatalf("filtered: %+v", filtered)
	}
	untracked := read(response{"stat_only": true, "paths": []string{"item1.txt"}})
	if len(untracked.Files) != 1 || !untracked.Files[0].Untracked || untracked.Diff != "" {
		t.Fatalf("untracked: %+v", untracked)
	}
	must(t, os.Mkdir(filepath.Join(dir, "dir"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "dir", "new.txt"), []byte("nested\n"), 0600))
	nested := read(response{"paths": []string{"dir/"}})
	if len(nested.Files) != 1 || nested.Files[0].Path != "dir/new.txt" || !nested.Files[0].Untracked {
		t.Fatalf("directory filter: %+v", nested)
	}
	actor := mcp.Identity{Role: "coordinator", ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID}
	for _, bad := range []any{nil, "file", []any{}, []any{1}, []string{""}, []string{"/"}, []string{"dir//"},
		[]string{"../escape"}, []string{"a/../b"},
		[]string{"/absolute"}, []string{"--output=out"}, []string{":(exclude)large.txt"}, []string{"a\x00b"}, []string{"..\\file"}} {
		_, err := f.s.orch.DispatchMCPTool(t.Context(), actor, "get_worker_diff", response{"thread_id": worker.ID, "paths": bad})
		if err == nil || !strings.Contains(err.Error(), "paths") {
			t.Fatalf("accepted paths %v: %v", bad, err)
		}
	}
	if _, err := f.s.orch.DispatchMCPTool(t.Context(), actor, "get_worker_diff", response{"thread_id": worker.ID, "stat_only": "true"}); err == nil {
		t.Fatal("accepted non-boolean stat_only")
	}
}

func TestCoordinatorLandRequiresReviewedHead(t *testing.T) {
	f, p, worker := reviewFixture(t, "")
	base := gitReviewTest(t, p.Project.WorkspacePath, "rev-parse", "main")
	reviewCommit(t, worker.GitDir(), "new.txt", "change\n")
	actor := mcp.Identity{Role: "coordinator", ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID}
	for _, args := range []response{{}, {"expected_head": nil}, {"expected_head": "abc"}, {"expected_head": 1}} {
		args["thread_id"] = worker.ID
		if _, err := f.s.orch.DispatchMCPTool(t.Context(), actor, "land_worker_thread", args); err == nil || !strings.Contains(err.Error(), "expected_head") {
			t.Fatalf("unreviewed landing: %v", err)
		}
	}
	eq(t, gitReviewTest(t, p.Project.WorkspacePath, "rev-parse", "main"), base)
}

func TestCoordinatorDismissAndCleanup(t *testing.T) {
	for _, state := range []string{"merged", "dirty", "unmerged"} {
		t.Run(state, func(t *testing.T) {
			f, p, worker := reviewFixture(t, "")
			switch state {
			case "merged":
				must(t, os.WriteFile(filepath.Join(p.Project.WorkspacePath, ".git/info/exclude"), []byte(".pytest_cache/\n"), 0600))
				must(t, os.Mkdir(filepath.Join(worker.GitDir(), ".pytest_cache"), 0700))
				must(t, os.WriteFile(filepath.Join(worker.GitDir(), ".pytest_cache/results"), nil, 0444))
			case "dirty":
				must(t, os.WriteFile(filepath.Join(worker.GitDir(), "draft.txt"), []byte("draft\n"), 0600))
			case "unmerged":
				reviewCommit(t, worker.GitDir(), "new.txt", "unmerged\n")
			}
			waiting, err := f.store.UpsertThreadRequest(model.ThreadRequest{
				ThreadID: worker.ID, ProjectID: p.Project.ID, Owner: "coordinator", Kind: "dependency", Question: "Is the sample ready?",
			}, model.PendingCoordinatorUpdate{})
			must(t, err)
			actor := mcp.Identity{Role: "coordinator", ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID}
			// UpsertThreadRequest records the blocker during an active turn.
			// A matching request is still ineligible until the worker settles.
			_, err = f.s.orch.DispatchMCPTool(t.Context(), actor, "resolve_worker_thread", response{
				"thread_id": worker.ID, "dismiss_request_id": waiting.PendingRequest.ID, "cleanup_worktree": true,
			})
			if !errors.Is(err, orchestrator.ErrOpenRequest) {
				t.Fatalf("resolved running worker: %v", err)
			}
			done := "done"
			_, err = f.store.UpdateThread(worker.ID, model.ThreadPatch{Status: &done})
			must(t, err)
			_, err = f.s.orch.DispatchMCPTool(t.Context(), actor, "resolve_worker_thread", response{
				"thread_id": worker.ID, "dismiss_request_id": "stale", "cleanup_worktree": true,
			})
			if !errors.Is(err, model.ErrRequestUnavailable) {
				t.Fatalf("wrong dismissal: %v", err)
			}
			_, err = os.Stat(worker.GitDir())
			must(t, err)
			requestID := waiting.PendingRequest.ID
			result := decodeWorkerTool[struct {
				Status    string
				Dismissed string `json:"dismissed_request_id"`
				Cleanup   model.WorktreeCleanup
			}](t, f.workerTool(p, worker, "resolve_worker_thread", response{
				"dismiss_request_id": requestID, "cleanup_worktree": true,
			}))
			eq(t, result.Dismissed, requestID)
			eq(t, result.Status, "resolved")
			removed := state == "merged"
			eq(t, result.Cleanup.Removed, removed)
			if !removed && result.Cleanup.Reason == "" {
				t.Fatal("missing retention reason")
			}
			updated, err := f.store.GetThread(worker.ID)
			must(t, err)
			eq(t, updated.WorktreeCleaned, removed)
			eq(t, updated.PendingRequest == nil, true)
			_, err = os.Stat(worker.GitDir())
			eq(t, os.IsNotExist(err), removed)
		})
	}
}
