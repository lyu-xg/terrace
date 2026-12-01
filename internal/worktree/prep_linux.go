package worktree

import "golang.org/x/sys/unix"

func renameWithoutReplacing(dirFD int, source, destination string) error {
	return unix.Renameat2(dirFD, source, dirFD, destination, unix.RENAME_NOREPLACE)
}
