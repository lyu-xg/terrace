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
	labels := getenv("LISTEN_FDNAMES")
	names := strings.Split(labels, ":")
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

	// systemd owns the pathname. Keep only the first Web descriptor (legacy
	// semantics) and the single named operator descriptor, in either order.
	var webFile, operatorFile *os.File
	invalidNames := labels != "" && len(names) != nfds
	duplicateOperator := false
	for i := range nfds {
		fd := startFD + i
		syscall.CloseOnExec(fd)
		isOperator := !invalidNames && labels != "" && names[i] == "terrace-operator"
		switch {
		case invalidNames:
			syscall.Close(fd)
		case isOperator && operatorFile == nil:
			operatorFile = os.NewFile(uintptr(fd), "systemd-operator")
			defer operatorFile.Close()
		case isOperator:
			duplicateOperator = true
			syscall.Close(fd)
		case webFile == nil:
			webFile = os.NewFile(uintptr(fd), "systemd-web")
			defer webFile.Close()
		default:
			syscall.Close(fd)
		}
	}
	if invalidNames || duplicateOperator {
		return nil, nil, fmt.Errorf("invalid systemd listener names")
	}
	inherit := func(file *os.File) (net.Listener, error) {
		if file == nil {
			return nil, nil
		}
		listener, err := net.FileListener(file)
		if err != nil {
			return nil, fmt.Errorf("inherit %s listener: %w", file.Name(), err)
		}
		if u, ok := listener.(*net.UnixListener); ok {
			u.SetUnlinkOnClose(false)
		}
		return listener, nil
	}
	web, err = inherit(webFile)
	if err != nil {
		return nil, nil, err
	}
	operator, err = inherit(operatorFile)
	if err != nil {
		if web != nil {
			web.Close()
		}
		return nil, nil, err
	}
	return web, operator, nil
}
