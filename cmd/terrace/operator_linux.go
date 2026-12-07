//go:build linux

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type operatorListener struct {
	*net.UnixListener
	uids map[uint32]bool
}

func (l *operatorListener) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		raw, err := c.SyscallConn()
		allowed := false
		if err == nil {
			err = raw.Control(func(fd uintptr) {
				cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
				allowed = e == nil && l.uids[cred.Uid]
			})
		}
		if err == nil && allowed {
			return c, nil
		}
		c.Close()
	}
}

func secureOperator(l net.Listener, path, uids string) (net.Listener, error) {
	if path == "" && l == nil {
		return nil, nil
	}
	u, ok := l.(*net.UnixListener)
	if !ok || path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || u.Addr().Network() != "unix" || u.Addr().String() != path {
		return nil, errors.New("--operator-uds requires a matching named terrace-operator systemd Unix listener")
	}
	if err := checkOperatorPath(path); err != nil {
		return nil, err
	}
	allowed := map[uint32]bool{}
	for part := range strings.SplitSeq(uids, ",") {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid operator UID %q", part)
		}
		if n != 0 && n == uint64(os.Geteuid()) {
			return nil, errors.New("the non-root service UID cannot be an operator")
		}
		allowed[uint32(n)] = true
	}
	return &operatorListener{u, allowed}, nil
}

func checkOperatorPath(path string) error {
	dir := filepath.Dir(path)
	for p := dir; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || (p == dir && info.Mode() != os.ModeDir|0700) || (info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0) {
			return fmt.Errorf("operator path requires a root-owned 0700 directory and trusted ancestors: %s", p)
		}
		if p == "/" {
			break
		}
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrPermission) {
		// PID 1 supplies a read-only bind mount of the socket inode. The service
		// can stat it without search permission on the private socket directory.
		view := dir + "." + filepath.Base(path) + ".inode"
		if err := verifyOperatorMount(dir, path, view); err != nil {
			return err
		}
		info, err = os.Lstat(view)
	}
	if err != nil {
		return err
	}
	if info.Mode() != os.ModeSocket|0600 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("operator socket must be root-owned and mode 0600")
	}
	return nil
}

type operatorMount struct{ device, root, point, options string }

func mountOf(path string) (operatorMount, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &st); err != nil {
		return operatorMount{}, err
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return operatorMount{}, err
	}
	id := strconv.FormatUint(st.Mnt_id, 10)
	decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")
	for line := range strings.SplitSeq(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) > 6 && f[0] == id {
			return operatorMount{f[2], decode.Replace(f[3]), decode.Replace(f[4]), f[5]}, nil
		}
	}
	return operatorMount{}, fmt.Errorf("cannot identify mount for %s", path)
}

func verifyOperatorMount(dir, path, view string) error {
	parent, err := mountOf(dir)
	if err != nil {
		return err
	}
	mounted, err := mountOf(view)
	if err != nil {
		return fmt.Errorf("operator socket metadata mount: %w", err)
	}
	relative, err := filepath.Rel(parent.point, path)
	if err != nil {
		return err
	}
	if mounted.point != view || mounted.device != parent.device || mounted.root != filepath.Join(parent.root, relative) || !strings.Contains(","+mounted.options+",", ",ro,") {
		return errors.New("operator inode view must be a read-only bind mount of the configured socket")
	}
	return nil
}
