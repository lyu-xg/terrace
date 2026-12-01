package worktree

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestBranchCheckCapsOutputAndRejectsChangedCheckout(t *testing.T) {
	_, repo, _ := makeRepo(t)
	head := gitOutput(t, repo, "rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "elsewhere.git"))
	status, _, output := RunBranchCheck(context.Background(), repo, head,
		"git cat-file -e HEAD:tracked.txt && printf '%05000d' 0 && printf 'final' >&2")
	if status != "passed" || len(output) != checkLogBytes || !strings.HasSuffix(output, "final") {
		t.Fatalf("status %s, log length %d, has final %t", status, len(output), strings.HasSuffix(output, "final"))
	}
	status, _, _ = RunBranchCheck(context.Background(), repo, head, "printf change >tracked.txt")
	if status != "unknown" {
		t.Fatalf("check against a modified tree returned %s", status)
	}
}
