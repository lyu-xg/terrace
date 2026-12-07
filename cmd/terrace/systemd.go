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

func systemdListenerFromEnv(
	selfPID int,
	getenv func(string) string,
	unsetenv func(string) error,
	startFD int,
) (web, operator net.Listener, err error) {
	pidStr := strings.TrimSpace(getenv("LISTEN_PID"))
	if pidStr == "" {
		return nil, nil, nil
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid != selfPID {
		return nil, nil, nil
	}

	fdsStr := strings.TrimSpace(getenv("LISTEN_FDS"))
	names := strings.Split(getenv("LISTEN_FDNAMES"), ":")
	// Unset LISTEN_* once targeted at this PID so child processes (detached
	// turn supervisors, agent CLIs) never inherit systemd activation env vars.
	_ = unsetenv("LISTEN_PID")
	_ = unsetenv("LISTEN_FDS")
	_ = unsetenv("LISTEN_FDNAMES")

	if fdsStr == "" {
		return nil, nil, nil
	}
	nfds, err := strconv.Atoi(fdsStr)
	if err != nil || nfds < 0 {
		return nil, nil, fmt.Errorf("invalid LISTEN_FDS value %q", fdsStr)
	}
	if nfds == 0 {
		return nil, nil, nil
	}

	if nfds > 2 || len(names) != nfds {
		return nil, nil, fmt.Errorf("unexpected systemd listener count or names")
	}

	// Mark every inherited descriptor close-on-exec before spawning anything.
	for i := range nfds {
		syscall.CloseOnExec(startFD + i)
	}

	// All source descriptors are closed here. net.FileListener duplicates its FD.
	files := make([]*os.File, nfds)
	for i := range nfds {
		f := os.NewFile(uintptr(startFD+i), "systemd-socket")
		files[i] = f
		defer f.Close()
	}
	fail := func(err error) (net.Listener, net.Listener, error) {
		if web != nil {
			web.Close()
		}
		if operator != nil {
			operator.Close()
		}
		return nil, nil, err
	}
	for i, f := range files {
		l, err := net.FileListener(f)
		if err != nil {
			return fail(fmt.Errorf("inherit systemd listener: %w", err))
		}
		if u, ok := l.(*net.UnixListener); ok {
			u.SetUnlinkOnClose(false)
		}
		if names[i] == "terrace-operator" {
			if operator != nil {
				l.Close()
				return fail(fmt.Errorf("duplicate operator listener"))
			}
			operator = l
		} else {
			if web != nil {
				l.Close()
				return fail(fmt.Errorf("ambiguous Web listeners"))
			}
			web = l
		}
	}
	return web, operator, nil
}
