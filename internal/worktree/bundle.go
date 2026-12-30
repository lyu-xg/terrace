package worktree

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Use the same exclusion even for unrelated histories. In that case the
// range contains the entire worker history, so check its cost before packing.
func checkBundle(repo, dest, base, tip string) error {
	if _, err := os.Lstat(dest); !os.IsNotExist(err) || !ValidBaseSHA(base) || !ValidBaseSHA(tip) {
		return archiveFailed
	}
	out, err := git(repo, "--no-replace-objects", "rev-list", "--disk-usage", "--objects", base+".."+tip)
	if err != nil {
		return archiveFailed
	}
	size, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil || size <= 0 {
		return archiveFailed
	}
	if size > maxArchive {
		return oversized
	}
	return nil
}

// git bundle needs a named positive ref. Check the advertised SHA against
// the reserved tip and cap the actual pack independently of the estimate.
func writeBundle(repo, tempDir, base, ref, tip string, limit int64) (string, error) {
	tmp, err := os.CreateTemp(tempDir, ".pending-*.bundle")
	if err != nil {
		return "", archiveFailed
	}
	defer tmp.Close()
	path := tmp.Name()
	verified := false
	defer func() {
		if !verified {
			os.Remove(path)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "bundle", "create", "-", base+".."+ref)
	cmd.Dir = repo
	cmd.Env = localGitEnv(cmd.Environ())
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return "", archiveFailed
	}
	n, err := io.Copy(tmp, io.LimitReader(stdout, limit+1))
	stdout.Close()
	waitErr := cmd.Wait()
	if n > limit {
		return "", oversized
	}
	if err != nil || waitErr != nil || n == 0 || tmp.Sync() != nil || tmp.Close() != nil {
		return "", archiveFailed
	}
	if _, err := git(repo, "--no-replace-objects", "bundle", "verify", path); err != nil {
		return "", archiveFailed
	}
	heads, err := git(repo, "--no-replace-objects", "bundle", "list-heads", path)
	if err != nil || strings.TrimSpace(heads) != tip+" "+ref {
		return "", archiveFailed
	}
	verified = true
	return path, nil
}
