package worktree

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestExecPolicyWorktreeCommands(t *testing.T) {
	m, repo, root := prepRepo(t)
	dir, branch, _ := newWorktree(t, m, repo, root)
	head := gitOutput(t, dir, "rev-parse", "HEAD")
	t.Setenv("FAKE_SECRET_TOKEN", "private")
	t.Setenv("ALLOWED_PROXY", "from-host")
	t.Setenv("TERRACE_WORKTREE_DIR", "wrong")
	p := &model.ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"ALLOWED_PROXY"}, EnvSet: map[string]string{"REGION": "test"}}
	const probe = `test -z "${FAKE_SECRET_TOKEN+x}" && test "$ALLOWED_PROXY" = from-host &&
		test "$REGION" = test && test "$TERRACE_WORKTREE_DIR" = "$PWD"`
	must(t, m.PrepareWorktree(repo, dir, branch, nil, probe+` && test -d "$TERRACE_SOURCE_DIR" && test -n "$TERRACE_BRANCH"`, p))
	p.EnvSet["GIT_DIR"] = "wrong"
	status, summary, _ := RunBranchCheck(t.Context(), dir, head, probe+` && test -z "${GIT_DIR+x}"`, p)
	if status != "passed" {
		t.Fatal(summary)
	}
	p.EnvSet["PATH"] = "wrong"
	if m.PrepareWorktree(repo, dir, branch, nil, "true", p) == nil {
		t.Fatal("invalid setup policy accepted")
	}
	if status, _, _ := RunBranchCheck(t.Context(), dir, head, "true", p); status == "passed" {
		t.Fatal("invalid check policy accepted")
	}
}

func TestBranchCheckCapsOutputAndRejectsChangedCheckout(t *testing.T) {
	_, repo, _ := makeRepo(t)
	head := gitOutput(t, repo, "rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "elsewhere.git"))
	status, _, output := RunBranchCheck(context.Background(), repo, head,
		"git cat-file -e HEAD:tracked.txt && printf '%05000d' 0 && printf 'final' >&2", nil)
	if status != "passed" || len(output) != checkLogBytes || !strings.HasSuffix(output, "final") {
		t.Fatalf("status %s, log length %d, has final %t", status, len(output), strings.HasSuffix(output, "final"))
	}
	status, _, _ = RunBranchCheck(context.Background(), repo, head, "printf change >tracked.txt", nil)
	if status != "unknown" {
		t.Fatalf("check against a modified tree returned %s", status)
	}
}
