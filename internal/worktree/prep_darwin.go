package worktree

import "golang.org/x/sys/unix"

func renameWithoutReplacing(dirFD int, source, destination string) error {
	return unix.RenameatxNp(dirFD, source, dirFD, destination, unix.RENAME_EXCL)
}
