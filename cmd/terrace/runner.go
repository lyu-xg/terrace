package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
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
	check := set.Bool("check", false, "check the connection to the paired Terrace server and exit")
	set.Usage = func() {
		fmt.Fprint(set.Output(), `Usage: terrace runner [--data-dir DIR] [--pair | --check]
       terrace runner (login | status) codex [--data-dir DIR]

Run worktree workers for a Terrace server on this machine. The runner connects
out to the server over your private network and needs no inbound port or SSH.

  terrace runner login codex   sign in separately in a foreground terminal
  terrace runner status codex  check the runner's own Codex authorization
  terrace runner --pair    paste a one-time code from Terrace (Runner dialog)
  terrace runner           start and keep running; work arrives from the server
  terrace runner --check   test the connection without taking work

On macOS, contrib/runner-login-codex.command in the source checkout opens
login for the default profile. Use the same --data-dir for all custom commands.
Ask the worker to use project_hub.submit_worktree with explicit file paths.
Delivery requires a successful turn and a clean checkout. Before replacing a
runner, stop its login service, recover local work and revoke it in Terrace.

`)
		set.PrintDefaults()
	}
	if err = set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	var pairFlag, checkFlag, dataFlag bool
	set.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "pair":
			pairFlag = true
		case "check":
			checkFlag = true
		case "data-dir":
			dataFlag = true
		}
	})
	if pairFlag && checkFlag {
		return errors.New("use either --pair or --check")
	}
	var action string
	if set.NArg() != 0 {
		action = set.Arg(0)
		usage := errors.New("use terrace runner login codex or terrace runner status codex with optional --data-dir; use --pair or --check separately")
		// Reject even explicit false flags so pairing input cannot become login input.
		if pairFlag || checkFlag || (action != "login" && action != "status") || set.Arg(1) != "codex" {
			return usage
		}
		tail := flag.NewFlagSet(action, flag.ContinueOnError)
		tail.SetOutput(io.Discard)
		tail.StringVar(data, "data-dir", *data, "private runner directory")
		if err := tail.Parse(set.Args()[2:]); errors.Is(err, flag.ErrHelp) {
			set.Usage()
			return nil
		} else if err != nil || tail.NArg() != 0 || (dataFlag && tail.NFlag() != 0) {
			return usage
		}
	}
	if *data == "" {
		return errRunnerDirectory
	}
	dir, err := filepath.Abs(*data)
	if err != nil || os.MkdirAll(dir, 0700) != nil {
		return errRunnerDirectory
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errRunnerDirectory
	}
	build := supervisorVersion()
	if *pair {
		// Read before installing the signal context, so Control-C still ends the prompt.
		code, err := readPairingCode(os.Stdin, os.Stderr)
		if err != nil {
			return err
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		p, err := remote.Pair(ctx, dir, code, build)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Paired with %s as %q.\n", p.Address, p.Name)
		warnBuild(p.Build, build)
		fmt.Fprintf(os.Stderr, "Next: run %s and keep it running. It connects out to the server; nothing listens here.\n", runnerStartCommand(*data, home))
		return nil
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	cfg := config.Load()
	cfg.SetDataDir(dir)
	if action != "" {
		return runRunnerCodex(ctx, action, cfg)
	}
	if *check {
		p, err := remote.Check(ctx, dir, build, cfg)
		if err != nil {
			return err
		}
		fmt.Printf("Connected to %s as %q.\n", p.Address, p.Name)
		warnBuild(p.Build, build)
		if drivers := remote.Drivers(cfg); len(drivers) == 0 {
			fmt.Println("No Claude Code or Codex CLI found. Install the worker's CLI. For Codex, run terrace runner login codex in a terminal with the same --data-dir.")
		} else {
			fmt.Println("Agent CLIs found:", strings.Join(drivers, ", "))
			if cfg.IsDriverAvailable("codex") {
				fmt.Println("To check the separate Codex sign-in, run terrace runner status codex with the same --data-dir.")
			}
		}
		return nil
	}
	return remote.Run(ctx, dir, build, cfg)
}

func warnBuild(server, local string) {
	if warning := remote.BuildWarning(server, local); warning != "" {
		fmt.Fprintln(os.Stderr, "Warning:", warning)
	}
}

// runnerStartCommand repeats a non-default --data-dir in the suggested next step.
func runnerStartCommand(data, home string) string {
	cmd := "terrace runner"
	if exe, err := os.Executable(); err == nil && exe == filepath.Join(home, ".local/bin/terrace") {
		cmd = `"$HOME/.local/bin/terrace" runner`
	}
	if data == filepath.Join(home, ".terrace-runner") {
		return cmd
	}
	return cmd + " --data-dir '" + strings.ReplaceAll(data, "'", "'\\''") + "'"
}

// readPairingCode reads one line. On a terminal it prompts and hides the input,
// so the code reaches neither shell history nor the scrollback. Raw mode also
// lifts the 1 KiB canonical line limit that truncates long pastes on macOS.
func readPairingCode(in *os.File, prompt io.Writer) (string, error) {
	if info, err := in.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		restore := hideInput(in)
		if restore == nil {
			return "", errors.New("cannot hide pairing input; run --pair in a terminal with stty")
		}
		defer func() {
			restore()
			fmt.Fprintln(prompt)
		}()
		fmt.Fprint(prompt, "Paste the pairing code from Terrace and press Enter (input is hidden): ")
	}
	line, err := bufio.NewReaderSize(in, 16<<10).ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return "", errors.New("expected a pairing code on stdin")
	}
	return line, nil
}

// hideInput turns off echo and line buffering with stty, which macOS and Linux
// both ship. It returns nil if the terminal cannot be changed.
func hideInput(tty *os.File) func() {
	stty := func(args ...string) (string, error) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = tty
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	saved, err := stty("-g")
	if err != nil {
		return nil
	}
	if _, err = stty("-echo", "-icanon", "min", "1", "time", "0"); err != nil {
		return nil
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-signals:
			_, _ = stty(saved)
			fmt.Fprintln(os.Stderr)
			os.Exit(130)
		case <-done:
		}
	}()
	return func() {
		close(done)
		signal.Stop(signals)
		_, _ = stty(saved)
	}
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
