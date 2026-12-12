package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/driver"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/remote"
	"golang.org/x/sys/unix"
)

func runRunner(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	set := flag.NewFlagSet("runner", flag.ContinueOnError)
	data := set.String("data-dir", filepath.Join(home, ".terrace-runner"), "private runner directory")
	pair := set.Bool("pair", false, "read a one-time pairing code from stdin and exit")
	if err = set.Parse(args); err != nil {
		return err
	}
	var action string
	if set.NArg() != 0 {
		action = set.Arg(0)
		usage := errors.New("use terrace runner login codex or terrace runner status codex with optional --data-dir, or pair separately with --pair and a code on stdin")
		if (action != "login" && action != "status") || set.Arg(1) != "codex" {
			return usage
		}
		// Support --data-dir on either side of the command. Reject even
		// --pair=false here so pairing input can never become login input.
		pairFlag, dataFlag := false, false
		set.Visit(func(f *flag.Flag) {
			pairFlag = pairFlag || f.Name == "pair"
			dataFlag = dataFlag || f.Name == "data-dir"
		})
		tail := flag.NewFlagSet(action, flag.ContinueOnError)
		tail.SetOutput(io.Discard)
		tail.StringVar(data, "data-dir", *data, "private runner directory")
		if pairFlag || tail.Parse(set.Args()[2:]) != nil || tail.NArg() != 0 || (dataFlag && tail.NFlag() != 0) || *data == "" {
			return usage
		}
	}
	dir, err := filepath.Abs(*data)
	if err != nil || os.MkdirAll(dir, 0700) != nil {
		return errRunnerDirectory
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errRunnerDirectory
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *pair {
		scanner := bufio.NewScanner(os.Stdin)
		if !scanner.Scan() {
			return errors.New("expected pairing code on stdin")
		}
		return remote.Pair(ctx, dir, scanner.Text())
	}
	cfg := config.Load()
	cfg.SetDataDir(dir)
	if action != "" {
		return runRunnerCodex(ctx, action, cfg)
	}
	return remote.Run(ctx, dir, supervisorVersion(), cfg)
}

var errRunnerDirectory = errors.New("runner configuration error. Use a private runner data directory with mode 0700")

func runRunnerCodex(ctx context.Context, action string, cfg *config.Config) error {
	paths := &model.RunnerPaths{DataDir: cfg.DataDir}
	var err error
	if action == "login" {
		// Never read piped input or send interactive prompts to a log.
		noTerminal := errors.New("run terrace runner login codex in a foreground terminal on the runner")
		if group, e := unix.IoctlGetInt(int(os.Stdin.Fd()), unix.TIOCGPGRP); e != nil || group != unix.Getpgrp() {
			return noTerminal
		}
		tty, e := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if e != nil {
			return noTerminal
		}
		defer tty.Close()
		err = driver.LoginRunnerCodex(ctx, cfg.CodexBin, paths, tty)
	} else {
		err = driver.RunnerCodexStatus(ctx, cfg.CodexBin, paths)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return driver.ErrRunnerCodexConfig
	}
	if err == nil {
		fmt.Fprintln(os.Stdout, "Runner Codex is ready.")
	}
	return err
}
