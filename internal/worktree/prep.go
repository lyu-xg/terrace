package worktree

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

const setupTimeout = 60 * time.Second

// PreparationError is safe to return to the caller. It carries the failing
// step and, for file copies, the configured path. It never includes hook output.
type PreparationError struct {
	Step string
	Path string
	Err  error
}

func (e *PreparationError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("prepare worktree (%s %q): %v", e.Step, e.Path, e.Err)
	}
	return fmt.Sprintf("prepare worktree (%s): %v", e.Step, e.Err)
}

func (e *PreparationError) Unwrap() error { return e.Err }

// ValidCopyPath accepts a single literal repository-relative file name.
func ValidCopyPath(path string) bool {
	if !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path || strings.HasPrefix(path, ":") ||
		strings.ContainsAny(path, "*?[]{}~\\\x00\r\n") {
		return false
	}
	for component := range strings.SplitSeq(path, string(filepath.Separator)) {
		if strings.EqualFold(component, ".git") {
			return false
		}
	}
	return true
}

// PrepareWorktree copies the explicitly configured ignored files before running
// the optional setup command. The caller owns rollback if preparation fails.
func (m *Manager) PrepareWorktree(sourceDir, worktreeDir, branch string, copyPaths []string, setupCommand string, policy *model.ExecutionPolicy) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(setupCommand) != "" {
		if err := policy.ValidateLocalExecution(); err != nil {
			return err
		}
	}
	if len(copyPaths) != 0 {
		if err := copyWorktreeFiles(sourceDir, worktreeDir, copyPaths); err != nil {
			return err
		}
	}
	if strings.TrimSpace(setupCommand) == "" {
		return nil
	}
	if err := runSetupCommand(sourceDir, worktreeDir, branch, setupCommand, setupTimeout, policy); err != nil {
		return &PreparationError{Step: "setup", Err: err}
	}
	return nil
}

func copyWorktreeFiles(sourceDir, worktreeDir string, paths []string) error {
	sourcePath, err := canonicalPath(sourceDir)
	if err != nil {
		return &PreparationError{Step: "copy", Err: err}
	}
	source, err := os.OpenRoot(sourcePath)
	if err != nil {
		return &PreparationError{Step: "copy", Err: err}
	}
	defer source.Close()
	destination, err := os.OpenRoot(worktreeDir)
	if err != nil {
		return &PreparationError{Step: "copy", Err: err}
	}
	defer destination.Close()
	for _, path := range paths {
		if err := copyIgnoredFile(source, destination, path); err != nil {
			return &PreparationError{Step: "copy", Path: path, Err: err}
		}
	}
	return nil
}

func copyIgnoredFile(source, destination *os.Root, path string) error {
	if !ValidCopyPath(path) {
		return errors.New("expected a literal repository-relative file path")
	}
	if _, err := destination.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A path ignored by the source's local .gitignore can be unignored in the
	// new worktree. Keep secrets out of future commits in both checkouts.
	for _, root := range []*os.Root{source, destination} {
		ignored, err := ignoredUntrackedFile(root.Name(), path)
		if err != nil || !ignored {
			return err
		}
	}

	absoluteSource, err := canonicalPath(filepath.Join(source.Name(), path))
	if err != nil {
		return err
	}
	resolved, err := filepath.Rel(source.Name(), absoluteSource)
	if err != nil || !ValidCopyPath(resolved) {
		return errors.New("source resolves outside permitted repository paths")
	}
	if resolved != path {
		ignored, err := ignoredUntrackedFile(source.Name(), resolved)
		if err != nil || !ignored {
			return err
		}
	}
	info, err := source.Lstat(resolved)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("source must be a regular file")
	}
	in, err := source.OpenFile(resolved, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	actual, err := in.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, actual) {
		return errors.New("source changed during copy")
	}

	parent := filepath.Dir(path)
	if err := destination.MkdirAll(parent, 0700); err != nil {
		return err
	}
	dir, err := destination.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	return copyWithoutReplacing(int(dir.Fd()), filepath.Base(path), in)
}

func ignoredUntrackedFile(repo, path string) (bool, error) {
	_, err := git(repo, "--literal-pathspecs", "ls-files", "--error-unmatch", "--", path)
	if err == nil {
		return false, nil
	}
	if !exitCode(err, 1) {
		return false, fmt.Errorf("check tracked path: %w", err)
	}
	if _, err := git(repo, "check-ignore", "--", path); err != nil {
		if exitCode(err, 1) {
			return false, errors.New("path must be Git-ignored")
		}
		return false, fmt.Errorf("check ignored path: %w", err)
	}
	return true, nil
}

func copyWithoutReplacing(dirFD int, name string, source *os.File) error {
	temp := ".terrace-copy-" + rand.Text()
	fd, err := unix.Openat(dirFD, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(dirFD, temp, 0)
	out := os.NewFile(uintptr(fd), temp)
	_, copyErr := io.Copy(out, source)
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	// A normal rename overwrites an existing path, including a file created
	// after the first destination check. Use an atomic no-replace rename.
	err = renameWithoutReplacing(dirFD, temp, name)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

func runSetupCommand(sourceDir, worktreeDir, branch, command string, timeout time.Duration, policy *model.ExecutionPolicy) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = worktreeDir
	cmd.Env = policy.Environment(cmd.Environ(),
		"TERRACE_SOURCE_DIR="+sourceDir,
		"TERRACE_WORKTREE_DIR="+worktreeDir,
		"TERRACE_BRANCH="+branch,
	)
	if err := runProcessGroup(ctx, cmd); err != nil {
		return fmt.Errorf("setup command failed: %w", err)
	}
	return nil
}

func runProcessGroup(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	select {
	case err := <-wait:
		return err
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-wait
		return ctx.Err()
	}
}
