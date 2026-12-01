package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
)

func backupDB(args []string, stdout io.Writer) error {
	cfg := config.Load()
	flags := flag.NewFlagSet("terrace backup-db", flag.ContinueOnError)
	flags.SetOutput(stdout)
	dataDir := flags.String("data-dir", cfg.DataDir, "Terrace data directory")
	dbPath := flags.String("db", "", "source SQLite database path (defaults to <data-dir>/projects.db)")
	outPath := flags.String("out", "", "backup destination file path (defaults to <data-dir>/backups/projects-<timestamp>.db)")
	asJSON := flags.Bool("json", false, "output backup summary as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}

	if strings.TrimSpace(*dataDir) != "" {
		cfg.SetDataDir(*dataDir)
	}
	src := strings.TrimSpace(*dbPath)
	if src == "" {
		src = cfg.DBPath
	}
	if src == "" {
		return errors.New("database path is unset; provide --db, --data-dir, or TERRACE_DATA_DIR")
	}
	src, err := resolveCLIPath(src)
	if err != nil {
		return err
	}

	dst := strings.TrimSpace(*outPath)
	if dst == "" {
		baseDir := cfg.DataDir
		if baseDir == "" {
			baseDir = filepath.Dir(src)
		}
		name := fmt.Sprintf("projects-%s.db", time.Now().UTC().Format("20060102-150405Z"))
		dst = filepath.Join(baseDir, "backups", name)
	} else {
		dst, err = resolveCLIPath(dst)
		if err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := db.HotBackup(ctx, src, dst)
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	_, err = fmt.Fprintf(
		stdout,
		"backup ok: %s (%d bytes, schema v%d, integrity=%s)\n",
		result.BackupPath, result.SizeBytes, result.SchemaVersion, result.Integrity,
	)
	return err
}

func resolveCLIPath(path string) (string, error) {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if path == "~" {
			path = home
		} else if suffix, ok := strings.CutPrefix(path, "~/"); ok {
			path = filepath.Join(home, suffix)
		}
	}
	return filepath.Abs(path)
}
