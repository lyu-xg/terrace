package db

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestHotBackupLiveWALAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "projects.db")
	memDir := filepath.Join(dir, "memory")

	store, err := Open(dbPath, memDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Write live data while the database stays open in WAL mode.
	project, coord, err := store.CreateProject(model.Project{
		Name:          "Hot Backup Live Project",
		WorkspacePath: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateMessage(model.Message{
		ThreadID: coord.ID,
		Role:     "user",
		Content:  "live wal row before backup",
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Destination path intentionally contains a single quote to verify safe binding.
	backupPath := filepath.Join(dir, "backups", "o'clock-backup.db")
	res, err := HotBackup(context.Background(), dbPath, backupPath)
	if err != nil {
		t.Fatalf("HotBackup failed on live WAL db: %v", err)
	}
	if res.Integrity != "ok" {
		t.Fatalf("Integrity = %q, want ok", res.Integrity)
	}
	if res.SchemaVersion < 17 {
		t.Fatalf("SchemaVersion = %d, want >= 17", res.SchemaVersion)
	}
	if res.SizeBytes <= 0 {
		t.Fatalf("SizeBytes = %d, want > 0", res.SizeBytes)
	}
	if res.BackupPath != backupPath {
		t.Fatalf("BackupPath = %q, want %q", res.BackupPath, backupPath)
	}

	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("backup permissions = %o, want 0600", info.Mode().Perm())
	}

	// Ensure no temporary staging files remain in the backup directory.
	entries, err := os.ReadDir(filepath.Dir(backupPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(backupPath) {
		t.Fatalf("unexpected files in backup dir: %v", entries)
	}

	// Verify backed-up database contains the committed live WAL rows.
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(backupPath), RawQuery: "mode=ro"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var gotName, gotContent string
	if err := conn.QueryRow("SELECT name FROM projects WHERE id = ?", project.ID).Scan(&gotName); err != nil {
		t.Fatalf("read backed-up project: %v", err)
	}
	if err := conn.QueryRow("SELECT content FROM messages WHERE thread_id = ?", coord.ID).Scan(&gotContent); err != nil {
		t.Fatalf("read backed-up message: %v", err)
	}
	if gotName != "Hot Backup Live Project" || gotContent != "live wal row before backup" {
		t.Fatalf("backed-up data mismatch: name=%q content=%q", gotName, gotContent)
	}

	// Live store must remain writable after read-only hot backup.
	if _, err := store.CreateMessage(model.Message{
		ThreadID: coord.ID,
		Role:     "assistant",
		Content:  "post-backup write",
	}, nil); err != nil {
		t.Fatalf("live store write after backup failed: %v", err)
	}

	// Refuses to overwrite an existing destination file.
	if _, err := HotBackup(context.Background(), dbPath, backupPath); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected overwrite refusal, got: %v", err)
	}
	// Refuses same source and destination path.
	if _, err := HotBackup(context.Background(), dbPath, dbPath); err == nil {
		t.Fatal("expected same-path refusal")
	}
	// Fails cleanly for nonexistent source without creating destination.
	missingDst := filepath.Join(dir, "backups", "should-not-exist.db")
	if _, err := HotBackup(context.Background(), filepath.Join(dir, "missing.db"), missingDst); err == nil {
		t.Fatal("expected error for missing source db")
	}
	if _, err := os.Stat(missingDst); !os.IsNotExist(err) {
		t.Fatalf("destination created on failed backup: %v", err)
	}
}
