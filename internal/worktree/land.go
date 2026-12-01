package worktree

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Hold the standard index lock to exclude checkout, reset and commit. A
// prepared ref transaction in the checkout also protects its symbolic HEAD
// and verifies the exact old value of the base before we write any files.
func fastForwardCheckout(dir, ref, old, head string) error {
	path, err := git(dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	index := strings.TrimSuffix(path, "\n")
	lockPath := index + ".lock"
	lock, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if err != nil {
		return err
	}
	defer os.Remove(lockPath)
	if err := lock.Close(); err != nil {
		return err
	}

	staged, err := os.CreateTemp(filepath.Dir(index), "terrace-land-index-")
	if err != nil {
		return err
	}
	stagedIndex := staged.Name()
	defer os.Remove(stagedIndex)
	seedErr := copyLandIndex(index, staged)
	if err := staged.Close(); err != nil {
		return errors.Join(seedErr, err)
	}
	readTree := func(args ...string) error {
		_, err := runGit(dir, nil, []string{"GIT_INDEX_FILE=" + stagedIndex},
			append([]string{"-c", "core.hooksPath=/dev/null", "read-tree"}, args...)...)
		return err
	}
	if errors.Is(seedErr, os.ErrNotExist) {
		seedErr = readTree("--empty")
	}
	if seedErr != nil {
		return seedErr
	}

	updateTree := func(from, to string) error { return readTree("-m", "-u", from, to) }
	return withPreparedLandRef(dir, ref, old, head, func(commit func() error) error {
		actual, err := git(dir, "symbolic-ref", "--quiet", "HEAD")
		if err != nil || strings.TrimSuffix(actual, "\n") != ref {
			return ErrBaseChanged
		}
		dirty, err := isDirty(dir)
		if err != nil {
			return err
		}
		if dirty {
			return ErrBaseDirty
		}
		if err := protectIgnored(dir, ErrBaseDirty, "diff", "--name-only", "--no-renames", "-z", old, head, "--"); err != nil {
			return err
		}
		if err := verifyLandSignature(dir, head); err != nil {
			return err
		}
		if err := updateTree(old, head); err != nil {
			return err
		}
		publish := stagedIndex + ".publish"
		if err := os.Link(stagedIndex, publish); err != nil {
			return errors.Join(err, updateTree(head, old))
		}
		defer os.Remove(publish)
		// Publish the index while its standard lock is still held. A visible
		// landed ref must always have its corresponding checkout and index.
		if err := os.Rename(publish, index); err != nil {
			return errors.Join(err, updateTree(head, old))
		}
		if err := commit(); err != nil {
			actual, refErr := commitAt(dir, ref)
			if refErr == nil && actual == head {
				return nil // Git committed before its acknowledgment was lost.
			}
			if refErr != nil || actual != old {
				return errors.Join(err, refErr, ErrBaseChanged)
			}
			if rollbackErr := updateTree(head, old); rollbackErr != nil {
				return errors.Join(err, rollbackErr)
			}
			return errors.Join(err, os.Rename(stagedIndex, index))
		}
		return nil
	})
}

func copyLandIndex(path string, lock *os.File) error {
	index, err := os.Open(path)
	if err != nil {
		return err
	}
	defer index.Close()
	info, err := index.Stat()
	if err != nil {
		return err
	}
	if err := lock.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	_, err = io.Copy(lock, index)
	return err
}

func verifyLandSignature(dir, head string) error {
	value, err := git(dir, "config", "--bool", "--get", "merge.verifySignatures")
	if exitCode(err, 1) || err == nil && strings.TrimSpace(value) == "false" {
		return nil
	}
	if err != nil {
		return err
	}
	// Git merge defaults to marginal trust unless the repo sets its own floor.
	args := []string{"verify-commit", head}
	if _, err := git(dir, "config", "--get", "gpg.minTrustLevel"); exitCode(err, 1) {
		args = append([]string{"-c", "gpg.minTrustLevel=marginal"}, args...)
	} else if err != nil {
		return err
	}
	_, err = git(dir, args...)
	return err
}

func withPreparedLandRef(dir, ref, old, head string, update func(commit func() error) error) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath=/dev/null",
		"update-ref", "--stdin", "-m", "Terrace: fast-forward land")
	// Let Git clean up its own ref locks if the transaction times out.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Dir = dir
	cmd.Env = localGitEnv(cmd.Environ())
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer output.Close()
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		// Closing the stream aborts a prepared transaction if update refused.
		_ = input.Close()
		if waitErr := cmd.Wait(); waitErr != nil {
			err = errors.Join(err, fmt.Errorf("Git land ref transaction: %s: %w",
				strings.TrimSpace(stderr.String()), waitErr))
		}
	}()
	replies := bufio.NewScanner(output)
	expect := func(want string) error {
		if replies.Scan() && replies.Text() == want {
			return nil
		}
		return errors.Join(fmt.Errorf("Git land ref transaction did not return %q: %s", want, replies.Text()), replies.Err())
	}
	if _, err := fmt.Fprintf(input, "start\noption no-deref\nupdate %s %s %s\noption no-deref\nupdate ORIG_HEAD %s\nprepare\n", ref, head, old, old); err != nil {
		return err
	}
	if err := expect("start: ok"); err != nil {
		return err
	}
	if err := expect("prepare: ok"); err != nil {
		return err
	}
	return update(func() error {
		if _, err := io.WriteString(input, "commit\n"); err != nil {
			return err
		}
		return expect("commit: ok")
	})
}
