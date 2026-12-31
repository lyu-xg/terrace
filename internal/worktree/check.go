package worktree

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const CheckTimeout = 120 * time.Second
const checkLogBytes = 4096

type logTail struct{ data []byte }

func (w *logTail) Write(p []byte) (int, error) {
	if len(p) >= checkLogBytes {
		w.data = append(w.data[:0], p[len(p)-checkLogBytes:]...)
	} else {
		excess := max(0, len(w.data)+len(p)-checkLogBytes)
		w.data = append(w.data[:copy(w.data, w.data[excess:])], p...)
	}
	return len(p), nil
}

func RunBranchCheck(ctx context.Context, dir, head, command string, policy *model.ExecutionPolicy) (status, summary, output string) {
	if err := policy.ValidateLocalExecution(); err != nil {
		return "unknown", err.Error(), ""
	}
	if !matchesCleanHead(dir, head) {
		return "unknown", "The worktree changed before the check started", ""
	}
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	tail := new(logTail)
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = localGitEnv(policy.Environment(cmd.Environ(), "TERRACE_WORKTREE_DIR="+dir))
	cmd.Stdout, cmd.Stderr = tail, tail
	err := runProcessGroup(ctx, cmd)
	output = strings.ToValidUTF8(string(tail.data), "")
	if errors.Is(err, context.Canceled) {
		return "unknown", "Check interrupted", output
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "failed", "Check timed out", output
	}
	if err != nil {
		return "failed", "Check failed: " + err.Error(), output
	}
	if !matchesCleanHead(dir, head) {
		return "unknown", "The check changed the commit or worktree", output
	}
	return "passed", "Check passed", output
}

func matchesCleanHead(dir, head string) bool {
	actual, err := commitAt(dir, "HEAD")
	if err != nil || actual != head {
		return false
	}
	dirty, err := isDirty(dir)
	return err == nil && !dirty
}
