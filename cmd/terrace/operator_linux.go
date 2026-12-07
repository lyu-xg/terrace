//go:build linux

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// Authenticate before handing a connection to the operator HTTP handler.
type operatorListener struct{ *net.UnixListener }

func (l *operatorListener) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		raw, err := c.SyscallConn()
		root := false
		if err == nil {
			err = raw.Control(func(fd uintptr) {
				cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
				root = err == nil && cred.Uid == 0
			})
		}
		if err == nil && root {
			return c, nil
		}
		c.Close()
	}
}

func secureOperator(l net.Listener, path string) (net.Listener, error) {
	if path == "" && l == nil {
		return nil, nil
	}
	u, ok := l.(*net.UnixListener)
	if !ok || !filepath.IsAbs(path) || filepath.Clean(path) != path || u.Addr().Network() != "unix" || u.Addr().String() != path {
		return nil, errors.New("--operator-uds requires a matching named terrace-operator systemd Unix listener")
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 {
			return nil, fmt.Errorf("operator socket directory must be root-owned and not writable by group or others: %s", dir)
		}
		if dir == "/" {
			break
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode() != os.ModeSocket|0600 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return nil, errors.New("operator socket must be root-owned and mode 0600")
	}
	return &operatorListener{u}, nil
}
