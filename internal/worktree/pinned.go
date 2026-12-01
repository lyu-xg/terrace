package worktree

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"
)

const pinnedGitCommand = "--terrace-inherited-workspace"

func (m *Manager) IsGitRepoAt(dir *os.File) (bool, error) {
	err := runPinnedGit(dir, "check")
	if exitCode(err, 1) {
		return false, nil
	}
	return err == nil, err
}

func (m *Manager) InitGitRepoAt(dir *os.File) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.invalidateAllGitRoots()
	return runPinnedGit(dir, "init")
}

// Re-exec Terrace to change directory in the child alone. Neither Git nor the
// metadata rollback has to look up the workspace pathname again.
func runPinnedGit(dir *os.File, action string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, pinnedGitCommand, action)
	cmd.ExtraFiles = []*os.File{dir}
	output, err := cmd.CombinedOutput()
	if err != nil && len(output) != 0 {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(output)), err)
	}
	return err
}

// Dispatch here so the same helper works in Terrace and in its Go test binaries.
func init() {
	if len(os.Args) != 3 || os.Args[1] != pinnedGitCommand {
		return
	}
	const workspaceFD = 3
	err := unix.Fchdir(workspaceFD)
	_ = unix.Close(workspaceFD)
	if err == nil {
		m := &Manager{}
		switch os.Args[2] {
		case "check":
			if m.IsGitRepo(".") {
				os.Exit(0)
			}
			os.Exit(1)
		case "init":
			err = m.InitGitRepo(".")
		default:
			err = fmt.Errorf("unknown workspace operation %q", os.Args[2])
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}
