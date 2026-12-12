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
	"github.com/lyu-xg/terrace/internal/remote"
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

Run worktree workers for a Terrace server on this machine. The runner connects
out to the server over your private network and needs no inbound port or SSH.

  terrace runner --pair    paste a one-time code from Terrace (Runner dialog)
  terrace runner           start and keep running; work arrives from the server
  terrace runner --check   test the connection without taking work

`)
		set.PrintDefaults()
	}
	if err = set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if set.NArg() != 0 {
		return errors.New("runner accepts only flags, pass the pairing code on stdin")
	}
	if *pair && *check {
		return errors.New("use either --pair or --check")
	}
	dir, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("runner data directory must have mode 0700")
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
		fmt.Fprintf(os.Stderr, "Next: run %s and keep it running. It connects out to the server; nothing listens here.\n", runnerCommand(*data, home))
		return nil
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	cfg := config.Load()
	cfg.SetDataDir(dir)
	if *check {
		p, err := remote.Check(ctx, dir, build, cfg)
		if err != nil {
			return err
		}
		fmt.Printf("Connected to %s as %q.\n", p.Address, p.Name)
		warnBuild(p.Build, build)
		if drivers := remote.Drivers(cfg); len(drivers) == 0 {
			fmt.Println("No Claude Code or Codex CLI found on PATH. Install and sign in to one of them.")
		} else {
			fmt.Println("Agent CLIs found:", strings.Join(drivers, ", "))
		}
		return nil
	}
	return remote.Run(ctx, dir, build, cfg)
}

func warnBuild(server, local string) {
	if server != "" && server != local {
		fmt.Fprintf(os.Stderr, "Warning: this runner is %s but the server is %s. Install the same build on both.\n", local, server)
	}
}

// runnerCommand repeats a non-default --data-dir in the suggested next step.
func runnerCommand(data, home string) string {
	if data == filepath.Join(home, ".terrace-runner") {
		return "terrace runner"
	}
	return fmt.Sprintf("terrace runner --data-dir %q", data)
}

// readPairingCode reads one line. On a terminal it prompts and hides the input,
// so the code reaches neither shell history nor the scrollback. Raw mode also
// lifts the 1 KiB canonical line limit that truncates long pastes on macOS.
func readPairingCode(in *os.File, prompt io.Writer) (string, error) {
	if info, err := in.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprint(prompt, "Paste the pairing code from Terrace and press Enter (input is hidden): ")
		if restore := hideInput(in); restore != nil {
			defer func() {
				restore()
				fmt.Fprintln(prompt)
			}()
		}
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
