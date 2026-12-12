package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"path/filepath"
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
	if err = set.Parse(args); err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("runner accepts only flags, pass the pairing code on stdin")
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
	return remote.Run(ctx, dir, supervisorVersion(), cfg)
}
