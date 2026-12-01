package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// BackupResult summarizes an integrity-verified SQLite hot backup.
type BackupResult struct {
	SourcePath    string `json:"source"`
	BackupPath    string `json:"backup"`
	SizeBytes     int64  `json:"size_bytes"`
	Integrity     string `json:"integrity"`
	SchemaVersion int    `json:"schema_version"`
}

// HotBackup creates a consistent, standalone SQLite backup of srcPath at dstPath
// using read-only VACUUM INTO and verifies PRAGMA integrity_check = ok before
// atomically publishing the destination file.
func HotBackup(ctx context.Context, srcPath, dstPath string) (*BackupResult, error) {
	if strings.TrimSpace(srcPath) == "" {
		return nil, errors.New("source database path is required")
	}
	if strings.TrimSpace(dstPath) == "" {
		return nil, errors.New("backup destination path is required")
	}
	srcAbs, err := filepath.Abs(srcPath)
	if err != nil {
		return nil, fmt.Errorf("resolve source database path: %w", err)
	}
	dstAbs, err := filepath.Abs(dstPath)
	if err != nil {
		return nil, fmt.Errorf("resolve backup destination path: %w", err)
	}
	if srcAbs == dstAbs {
		return nil, errors.New("backup destination must differ from source database")
	}

	srcInfo, err := os.Stat(srcAbs)
	if err != nil {
		return nil, fmt.Errorf("stat source database: %w", err)
	}
	if !srcInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("source database is not a regular file: %s", srcAbs)
	}
	if _, err := os.Lstat(dstAbs); err == nil {
		return nil, fmt.Errorf("backup destination already exists: %s", dstAbs)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("check backup destination: %w", err)
	}

	dstDir := filepath.Dir(dstAbs)
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		return nil, fmt.Errorf("create backup directory: %w", err)
	}

	// Stage VACUUM INTO inside a private 0700 directory so the backup is never
	// readable by other local users before chmod 0600, even if dstDir is shared.
	stageDir, err := os.MkdirTemp(dstDir, ".terrace-backup-*")
	if err != nil {
		return nil, fmt.Errorf("create backup staging directory: %w", err)
	}
	defer os.RemoveAll(stageDir)
	tmpPath := filepath.Join(stageDir, "backup.db")

	if err := runVacuumInto(ctx, srcAbs, tmpPath); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		return nil, fmt.Errorf("secure backup permissions: %w", err)
	}

	schemaVersion, err := verifyBackupIntegrity(ctx, tmpPath)
	if err != nil {
		return nil, err
	}
	if err := syncFile(tmpPath); err != nil {
		return nil, fmt.Errorf("sync backup file: %w", err)
	}

	if err := publishNoOverwrite(tmpPath, dstAbs); err != nil {
		return nil, err
	}
	_ = syncDir(dstDir)

	info, err := os.Stat(dstAbs)
	if err != nil {
		return nil, fmt.Errorf("stat completed backup: %w", err)
	}
	return &BackupResult{
		SourcePath:    srcAbs,
		BackupPath:    dstAbs,
		SizeBytes:     info.Size(),
		Integrity:     "ok",
		SchemaVersion: schemaVersion,
	}, nil
}

func runVacuumInto(ctx context.Context, srcPath, dstPath string) error {
	params := url.Values{
		"mode":    {"ro"},
		"_pragma": {"busy_timeout=5000"},
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(srcPath), RawQuery: params.Encode()}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return fmt.Errorf("open source database read-only: %w", err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	if _, err := conn.ExecContext(ctx, "VACUUM INTO ?", dstPath); err != nil {
		return fmt.Errorf("SQLite hot backup (VACUUM INTO): %w", err)
	}
	return nil
}

func verifyBackupIntegrity(ctx context.Context, backupPath string) (int, error) {
	params := url.Values{
		"mode":   {"ro"},
		"_pragma": {"busy_timeout=5000", "query_only=ON"},
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(backupPath), RawQuery: params.Encode()}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return 0, fmt.Errorf("open backup for verification: %w", err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	rows, err := conn.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return 0, fmt.Errorf("run PRAGMA integrity_check: %w", err)
	}
	defer rows.Close()
	var results []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return 0, fmt.Errorf("read PRAGMA integrity_check: %w", err)
		}
		results = append(results, line)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate PRAGMA integrity_check: %w", err)
	}
	if len(results) != 1 || !strings.EqualFold(strings.TrimSpace(results[0]), "ok") {
		return 0, fmt.Errorf("backup failed PRAGMA integrity_check: %s", strings.Join(results, "; "))
	}

	var schemaVersion int
	var hasMigrations bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='schema_migrations')").Scan(&hasMigrations); err == nil && hasMigrations {
		_ = conn.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&schemaVersion)
	}
	return schemaVersion, nil
}

func publishNoOverwrite(tmpPath, dstPath string) error {
	if err := os.Link(tmpPath, dstPath); err == nil {
		if rmErr := os.Remove(tmpPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("clean temporary backup %s: %w", tmpPath, rmErr)
		}
		return nil
	} else if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("backup destination already exists: %s", dstPath)
	}
	if _, err := os.Lstat(dstPath); err == nil {
		return fmt.Errorf("backup destination already exists: %s", dstPath)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("publish backup file: %w", err)
	}
	return nil
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	return errors.Join(syncErr, closeErr)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	return errors.Join(syncErr, closeErr)
}
