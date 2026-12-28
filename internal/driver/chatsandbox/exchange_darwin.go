package chatsandbox

import "golang.org/x/sys/unix"

func exchangeAuth(tmp, host string) error {
	return unix.RenamexNp(tmp, host, unix.RENAME_SWAP)
}
