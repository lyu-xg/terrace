//go:build unix

package identity

import (
	"os"
	"syscall"
)

func openPrivateKey(path string) (*os.File, error) {
	// Avoid blocking on a FIFO before we can inspect the opened file.
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
}
