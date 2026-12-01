package server

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const directorySearchFlag = unix.O_PATH

// Pin the entry without opening it for I/O. A FIFO, device or symlink must
// never be opened as file content, even if it replaces a regular entry.
func openRegularAt(dir *os.File, name string) (*os.File, os.FileInfo, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	entry := os.NewFile(uintptr(fd), name)
	defer entry.Close()
	info, err := entry.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errNotRegular
	}
	file, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", fd))
	return file, info, err
}
