package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const sdListenFdsStart = 3

// hasSystemdActivation reports whether systemd socket activation environment
// variables are targeted at the current process with at least one descriptor.
func hasSystemdActivation() bool {
	pidStr := strings.TrimSpace(os.Getenv("LISTEN_PID"))
	if pidStr == "" {
		return false
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid != os.Getpid() {
		return false
	}
	fdsStr := strings.TrimSpace(os.Getenv("LISTEN_FDS"))
	if fdsStr == "" {
		return false
	}
	nfds, err := strconv.Atoi(fdsStr)
	return err == nil && nfds >= 1
}

// systemdListener implements the systemd sd_listen_fds(3) protocol.
// When LISTEN_PID matches os.Getpid() and LISTEN_FDS >= 1, it inherits FD 3
// via net.FileListener and disables unlink-on-close for Unix domain sockets so
// graceful shutdown never removes a systemd-managed socket path.
func systemdListener() (net.Listener, bool, error) {
	return systemdListenerFromEnv(os.Getpid(), os.Getenv, os.Unsetenv, sdListenFdsStart)
}

func systemdListenerFromEnv(
	selfPID int,
	getenv func(string) string,
	unsetenv func(string) error,
	startFD int,
) (net.Listener, bool, error) {
	pidStr := strings.TrimSpace(getenv("LISTEN_PID"))
	if pidStr == "" {
		return nil, false, nil
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid != selfPID {
		return nil, false, nil
	}

	fdsStr := strings.TrimSpace(getenv("LISTEN_FDS"))
	// Unset LISTEN_* once targeted at this PID so child processes (detached
	// turn supervisors, agent CLIs) never inherit systemd activation env vars.
	_ = unsetenv("LISTEN_PID")
	_ = unsetenv("LISTEN_FDS")
	_ = unsetenv("LISTEN_FDNAMES")

	if fdsStr == "" {
		return nil, false, nil
	}
	nfds, err := strconv.Atoi(fdsStr)
	if err != nil || nfds < 0 {
		return nil, false, fmt.Errorf("invalid LISTEN_FDS value %q", fdsStr)
	}
	if nfds == 0 {
		return nil, false, nil
	}

	// Mark every inherited descriptor close-on-exec before spawning anything.
	for i := range nfds {
		syscall.CloseOnExec(startFD + i)
	}

	file := os.NewFile(uintptr(startFD), "systemd-socket")
	if file == nil {
		return nil, false, fmt.Errorf("systemd socket descriptor %d is unavailable", startFD)
	}
	listener, err := net.FileListener(file)
	closeErr := file.Close()
	for i := 1; i < nfds; i++ {
		_ = syscall.Close(startFD + i)
	}
	if err != nil {
		return nil, false, fmt.Errorf("inherit systemd listener fd %d: %w", startFD, err)
	}
	if closeErr != nil {
		_ = listener.Close()
		return nil, false, fmt.Errorf("close systemd listener wrapper fd %d: %w", startFD, closeErr)
	}
	if ul, ok := listener.(*net.UnixListener); ok {
		// Systemd owns the listening socket inode; never unlink it when draining.
		ul.SetUnlinkOnClose(false)
	}
	return listener, true, nil
}
