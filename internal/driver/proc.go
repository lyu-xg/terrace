package driver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	processGrace = 500 * time.Millisecond
	drainGrace   = 2 * time.Second
	stderrLimit  = 64 * 1024
)

// TerminateProcessGroup signals a CLI and its descendants. The caller that
// started the command must also call Wait once. runCLI owns Wait for all drivers.
func TerminateProcessGroup(cmd *exec.Cmd, grace time.Duration) {
	if cmd == nil || cmd.Process == nil || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		return
	}
	group := cmd.SysProcAttr.Pgid
	if group == 0 {
		group = cmd.Process.Pid
	}
	if syscall.Kill(-group, syscall.SIGTERM) != nil {
		return
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()

	for {
		if errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) {
			return
		}
		select {
		case <-deadline.C:
			_ = syscall.Kill(-group, syscall.SIGKILL)
			return
		case <-tick.C:
		}
	}
}

type stderrTail []byte

func (tail *stderrTail) Write(p []byte) (int, error) {
	if len(p) >= stderrLimit {
		*tail = append((*tail)[:0], p[len(p)-stderrLimit:]...)
		return len(p), nil
	}
	if drop := len(*tail) + len(p) - stderrLimit; drop > 0 {
		copy(*tail, (*tail)[drop:])
		*tail = (*tail)[:len(*tail)-drop]
	}
	*tail = append(*tail, p...)
	return len(p), nil
}

type processResult struct {
	exitErr error
	stderr  string
}

type cliOutput struct{ file *os.File }

func (out cliOutput) Read(p []byte) (int, error) {
	n, err := out.file.Read(p)
	if !errors.Is(err, os.ErrDeadlineExceeded) || !pipeWritersClosed(out.file) {
		return n, err
	}
	// All writers closed. A slow event handler can reach this point after the
	// deadline with unread bytes still in the pipe. Read them through EOF.
	if err := out.file.SetReadDeadline(time.Time{}); err != nil {
		return 0, err
	}
	return out.file.Read(p)
}

func pipeWritersClosed(file *os.File) bool {
	conn, err := file.SyscallConn()
	if err != nil {
		return false
	}
	var closed bool
	err = conn.Control(func(fd uintptr) {
		poll := [1]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		for {
			_, pollErr := unix.Poll(poll[:], 0)
			if pollErr == unix.EINTR {
				continue
			}
			closed = pollErr == nil && poll[0].Revents&unix.POLLHUP != 0
			return
		}
	})
	return err == nil && closed
}

// Use caller-owned stdout and stderr pipes so Wait can reap the CLI even if a
// descendant still holds a write end. The cancellation watcher can then close
// our read ends once it has signaled the whole group.
func runCLI(ctx context.Context, cmd *exec.Cmd, startGroup func() (int, func(), error),
	onProcess func(*exec.Cmd), onExit func(), consume func(object)) (processResult, error) {
	if err := ctx.Err(); err != nil {
		return processResult{}, err
	}
	stdout, stdoutWrite, err := os.Pipe()
	if err != nil {
		return processResult{}, err
	}
	defer stdout.Close()
	defer stdoutWrite.Close()

	stderr, stderrWrite, err := os.Pipe()
	if err != nil {
		return processResult{}, err
	}
	defer stderr.Close()
	defer stderrWrite.Close()

	cmd.Stdout, cmd.Stderr = stdoutWrite, stderrWrite
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cleanup := func() { TerminateProcessGroup(cmd, processGrace) }
	if startGroup != nil {
		group, stop, err := startGroup()
		if err != nil {
			return processResult{}, fmt.Errorf("start agent process group: %w", err)
		}
		cmd.SysProcAttr.Pgid = group
		cleanup = stop
		if err := ctx.Err(); err != nil {
			cleanup()
			return processResult{}, err
		}
	}
	// Only a piped Codex prompt uses an os/exec copying goroutine. Bound the
	// wait even if an inherited stdin stays open and no one reads the prompt.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		cleanup()
		return processResult{}, fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	_ = stdoutWrite.Close()
	_ = stderrWrite.Close()

	diagnostics := make(chan string, 1)
	go func() {
		var tail stderrTail
		_, _ = io.Copy(&tail, cliOutput{file: stderr})
		diagnostics <- string(tail)
	}()

	waited := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		if onExit != nil {
			onExit()
		}
		close(waited)
	}()

	drained := make(chan struct{})
	cleaned := make(chan struct{})
	go func() {
		defer close(cleaned)
		select {
		case <-ctx.Done():
		case <-waited:
		}
		cleanup()
		// Descendants in a different process group can hold a pipe open.
		// Interrupt their reads without closing the pipe on a slow reader.
		deadline := time.Now().Add(drainGrace)
		_ = stdout.SetReadDeadline(deadline)
		_ = stderr.SetReadDeadline(deadline)
		select {
		case <-drained:
			return
		case <-ctx.Done():
		}
		_ = stdout.Close()
		_ = stderr.Close()
	}()

	if onProcess != nil {
		onProcess(cmd)
	}
	readErr := readJSONLines(cliOutput{file: stdout}, consume)
	capturedStderr := <-diagnostics
	close(drained)
	<-waited
	<-cleaned
	result := processResult{exitErr: exitErr, stderr: capturedStderr}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if readErr != nil {
		return result, fmt.Errorf("read %s output: %w", cmd.Path, readErr)
	}
	return result, nil
}

func readJSONLines(stdout io.Reader, consume func(object)) error {
	reader := bufio.NewReader(stdout)
	for {
		line, err := reader.ReadBytes('\n')
		var event object
		if json.Unmarshal(line, &event) == nil && event != nil {
			consume(event)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Keep the last characters, including any CLI error at the end of a noisy log.
func diagnosticText(stderr string) string {
	stderr = strings.TrimSpace(stderr)
	chars := []rune(stderr)
	if len(chars) > 1500 {
		return string(chars[len(chars)-1500:])
	}
	return stderr
}
