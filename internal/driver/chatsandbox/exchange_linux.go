package chatsandbox

import "golang.org/x/sys/unix"

func exchangeAuth(tmp, host string) error {
	return unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, host, unix.RENAME_EXCHANGE)
}
