package server

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const directorySearchFlag = unix.O_SEARCH

func openRegularAt(dir *os.File, name string) (*os.File, os.FileInfo, error) {
	dirFD := int(dir.Fd())
	var before unix.Stat_t
	if err := unix.Fstatat(dirFD, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, nil, err
	}
	if before.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil, errNotRegular
	}
	// Darwin has no O_PATH. Open relative to the pinned parent, reject links,
	// and avoid blocking or taking a controlling terminal on a replaced entry.
	// Only hand the descriptor to the caller if it is still the regular inode.
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	after := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || before.Dev != after.Dev || before.Ino != after.Ino {
		file.Close()
		return nil, nil, errNotRegular
	}
	return file, info, nil
}
