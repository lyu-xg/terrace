//go:build linux

package main

import (
	"encoding/binary"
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
	if err := checkOperatorPath(path, u); err != nil {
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

func checkOperatorPath(path string, listener *net.UnixListener) error {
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
	return checkOperatorInode(listener, info.Sys().(*syscall.Stat_t))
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

// The listener's fstat identifies a sockfs object, not its filesystem node.
// Query the kernel for the node the descriptor was actually bound to. This
// detects a stale activated descriptor even if the pathname was rebound.
func checkOperatorInode(listener *net.UnixListener, node *syscall.Stat_t) error {
	rawConn, err := listener.SyscallConn()
	if err != nil {
		return err
	}
	var sock unix.Stat_t
	var cookie uint64
	var optErr error
	if err := rawConn.Control(func(fd uintptr) {
		if optErr = unix.Fstat(int(fd), &sock); optErr == nil {
			cookie, optErr = unix.GetsockoptUint64(int(fd), unix.SOL_SOCKET, unix.SO_COOKIE)
		}
	}); err != nil {
		return err
	}
	if optErr != nil {
		return optErr
	}
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return fmt.Errorf("operator socket identity: %w", err)
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 2}); err != nil {
		return err
	}
	// linux/unix_diag.h: unix_diag_req, requesting UDIAG_SHOW_VFS.
	request := struct {
		Header              unix.NlMsghdr
		Family, Protocol    uint8
		Pad                 uint16
		States, Inode, Show uint32
		Cookie              [2]uint32
	}{
		Header: unix.NlMsghdr{Type: unix.SOCK_DIAG_BY_FAMILY, Flags: unix.NLM_F_REQUEST, Seq: 1},
		Family: unix.AF_UNIX, Inode: uint32(sock.Ino), Show: 2,
		Cookie: [2]uint32{uint32(cookie), uint32(cookie >> 32)},
	}
	raw := make([]byte, binary.Size(request))
	request.Header.Len = uint32(len(raw))
	if _, err = binary.Encode(raw, binary.NativeEndian, request); err != nil {
		return err
	}
	if err = unix.Sendto(fd, raw, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	var buf [4096]byte
	n, from, err := unix.Recvfrom(fd, buf[:], 0)
	if err != nil {
		return fmt.Errorf("operator socket identity response: %w", err)
	}
	peer, ok := from.(*unix.SockaddrNetlink)
	if !ok || peer.Pid != 0 {
		return errors.New("expected kernel socket identity")
	}
	messages, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return err
	}
	for _, m := range messages {
		if m.Header.Type == unix.NLMSG_ERROR && len(m.Data) >= 4 {
			if code := int32(binary.NativeEndian.Uint32(m.Data)); code < 0 {
				return fmt.Errorf("kernel operator socket lookup: %w", syscall.Errno(-code))
			}
		}
		if m.Header.Type != unix.SOCK_DIAG_BY_FAMILY || m.Header.Seq != 1 || len(m.Data) < 16 {
			continue
		}
		// unix_diag_msg is 16 bytes, followed by aligned netlink attributes.
		for attrs := m.Data[16:]; len(attrs) >= 4; {
			size := int(binary.NativeEndian.Uint16(attrs))
			aligned := (size + 3) &^ 3
			if size < 4 || aligned > len(attrs) {
				return errors.New("invalid socket identity attribute")
			}
			if binary.NativeEndian.Uint16(attrs[2:]) == 1 && size == 12 { // UNIX_DIAG_VFS
				inode := binary.NativeEndian.Uint32(attrs[4:])
				device := binary.NativeEndian.Uint32(attrs[8:])
				wantDevice := unix.Major(uint64(node.Dev))<<20 | unix.Minor(uint64(node.Dev))
				if uint64(inode) != node.Ino || device != wantDevice {
					return errors.New("activated operator descriptor does not match the socket inode")
				}
				return nil
			}
			attrs = attrs[aligned:]
		}
	}
	return errors.New("kernel did not identify the operator socket inode")
}
