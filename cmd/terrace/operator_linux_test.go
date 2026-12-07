//go:build linux

package main

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Exercise kernel credentials on an accessible test socket. The production
// pathname adds an independent DAC check before this listener sees a peer.
func TestOperatorKernelPeer(t *testing.T) {
	for _, allow := range []bool{false, true} {
		dir := shortSocketDir(t)
		path := filepath.Join(dir, "operator")
		unixListener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		l := operatorListener{unixListener, map[uint32]bool{uint32(os.Geteuid()): allow}}
		done := make(chan struct{})
		go func() {
			defer close(done)
			c, err := l.Accept()
			if err == nil {
				c.Write([]byte("x"))
				c.Close()
			}
		}()
		client, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		client.SetReadDeadline(time.Now().Add(3 * time.Second))
		var b [1]byte
		n, err := client.Read(b[:])
		client.Close()
		l.Close()
		<-done
		if (allow && (err != nil || n != 1)) || (!allow && (n != 0 || err == nil)) {
			t.Fatalf("allow=%v n=%d err=%v", allow, n, err)
		}
		if e, ok := err.(net.Error); ok && e.Timeout() {
			t.Fatal("rejected peer remained connected")
		}
	}
}

func TestOperatorMissingActivation(t *testing.T) {
	if _, err := secureOperator(nil, "/run/fixture/private.sock", "0"); err == nil {
		t.Fatal("missing activated descriptor accepted")
	}
	dir := shortSocketDir(t)
	path := filepath.Join(dir, "socket")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := secureOperator(l, "", "0"); err == nil {
		t.Fatal("named operator descriptor accepted without flag")
	}
	if _, err := secureOperator(l, path+"x", "0"); err == nil {
		t.Fatal("mismatched path accepted")
	}
	if os.Geteuid() != 0 {
		if _, err := secureOperator(l, path, "0"); err == nil {
			t.Fatal("user-owned operator directory accepted")
		}
	}
}

func TestOperatorRejectsReboundSocket(t *testing.T) {
	path := filepath.Join(shortSocketDir(t), "operator")
	listen := func() *net.UnixListener {
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		l.SetUnlinkOnClose(false)
		t.Cleanup(func() { l.Close() })
		return l
	}
	old := listen()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	current := listen()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	node := info.Sys().(*syscall.Stat_t)
	if err := checkOperatorInode(current, node); err != nil {
		t.Fatal(err)
	}
	raw, err := current.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) {
		flags, e := unix.FcntlInt(fd, unix.F_GETFL, 0)
		if e != nil || flags&unix.O_NONBLOCK == 0 {
			t.Errorf("listener lost nonblocking mode: flags=%x err=%v", flags, e)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := checkOperatorInode(old, node); err == nil {
		t.Fatal("accepted a stale listening descriptor")
	}
}
