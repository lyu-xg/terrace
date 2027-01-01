// Package db implements Terrace's SQLite store.
package db

import (
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	_ "modernc.org/sqlite"
)

var _ model.Store = (*Database)(nil)

// Database holds Terrace's SQLite connection pool and the Shared Memory mirror path.
type Database struct {
	conn      *sql.DB
	roConn    *sql.DB
	memoryDir string
	mu        sync.Mutex
	meters    map[string]*threadMeter // protected by mu
}

// Open opens or creates a projects database and applies its pending migrations.
// An empty memoryDir uses a "memory" directory alongside the database.
func Open(path, memoryDir string) (*Database, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	// Let SQLite inherit restrictive permissions for fresh WAL and SHM files.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	switch {
	case err == nil:
		if err := file.Close(); err != nil {
			return nil, err
		}
	case !errors.Is(err, os.ErrExist):
		return nil, err
	}
	if memoryDir == "" {
		memoryDir = filepath.Join(filepath.Dir(path), "memory")
	}
	params := url.Values{
		"_pragma": {"busy_timeout=5000", "foreign_keys=ON", "journal_mode=WAL"},
		"_txlock": {"immediate"},
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: params.Encode()}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	roParams := url.Values{
		"mode":    {"ro"},
		"_pragma": {"busy_timeout=5000", "query_only=ON"},
	}
	roURI := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: roParams.Encode()}
	roConn, err := sql.Open("sqlite", roURI.String())
	if err != nil {
		conn.Close()
		return nil, err
	}
	roConn.SetMaxOpenConns(4)
	roConn.SetMaxIdleConns(0)
	d := &Database{conn: conn, roConn: roConn, memoryDir: memoryDir}
	if err := d.migrate(); err != nil {
		roConn.Close()
		conn.Close()
		return nil, fmt.Errorf("initialize SQLite schema: %w", err)
	}
	return d, nil
}

func (d *Database) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var roErr error
	if d.roConn != nil {
		roErr = d.roConn.Close()
	}
	return errors.Join(roErr, d.conn.Close())
}

//go:embed schema.sql
var schemaSQL string

//go:embed queue.sql
var queueSQL string

type migration struct {
	version int
	apply   func(*sql.Tx) error
}

func validateMigrations(migrations []migration) error {
	for i, m := range migrations {
		if m.version != i+1 {
			return fmt.Errorf("invalid migration sequence: expected version %d, got %d", i+1, m.version)
		}
	}
	return nil
}

func (d *Database) migrate() error {
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		migrations := []migration{
			{1, func(tx *sql.Tx) error {
				return addColumn(tx, "messages", "attachments_json", "TEXT NOT NULL DEFAULT '[]'")
			}},
			{2, func(tx *sql.Tx) error {
				if err := addColumn(tx, "threads", "last_read_message_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
				// Python's read-marker branch distinguishes an explicit empty
				// watermark from a legacy thread that has never set one.
				return addColumn(tx, "threads", "read_watermark_set", "INTEGER NOT NULL DEFAULT 0")
			}},
			{3, func(tx *sql.Tx) error {
				_, err := tx.Exec(queueSQL)
				return err
			}},
			{4, migrateProjectOrder},
			{5, migrateThreadRequests},
			{6, migrateCoordinatorUpdates},
			{7, migrateWorktreeSettings},
			{8, migrateMessageSearch},
			{9, func(tx *sql.Tx) error {
				return addColumn(tx, "projects", "pinned", "INTEGER NOT NULL DEFAULT 0")
			}},
			{10, migrateProjectRepos},
			{11, migrateLandQueue},
			{12, migrateApprovals},
			{13, func(tx *sql.Tx) error {
				return addColumn(tx, "threads", "plan_json", "TEXT NOT NULL DEFAULT 'null'")
			}},
			{14, migrateDetachedTurns},
			{15, migratePromptSettings},
			{16, func(tx *sql.Tx) error {
				return addColumn(tx, "projects", "approval_mode", "TEXT NOT NULL DEFAULT 'standard'")
			}},
			{17, func(tx *sql.Tx) error {
				return addColumn(tx, "threads", "read_watermark_manual", "INTEGER NOT NULL DEFAULT 0")
			}},
			{18, func(tx *sql.Tx) error {
				if err := addColumn(tx, "threads", "effort", "TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
				if err := addColumn(tx, "threads", "context_tokens", "INTEGER NOT NULL DEFAULT 0"); err != nil {
					return err
				}
				return addColumn(tx, "threads", "context_window", "INTEGER NOT NULL DEFAULT 0")
			}},
			{19, func(tx *sql.Tx) error {
				if err := addColumn(tx, "messages", "reply_to_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
				return addColumn(tx, "queued_turns", "reply_to_json", "TEXT NOT NULL DEFAULT ''")
			}},
			{20, func(tx *sql.Tx) error {
				return addColumn(tx, "projects", "theme_color", "TEXT NOT NULL DEFAULT ''")
			}},
			{21, func(tx *sql.Tx) error {
				return addColumn(tx, "projects", "coordinator_running_mode", "TEXT NOT NULL DEFAULT 'steer'")
			}},
			{22, func(tx *sql.Tx) error {
				if err := addColumn(tx, "queued_turns", "effort", "TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
				return addColumn(tx, "queued_turns", "effort_set", "INTEGER NOT NULL DEFAULT 0")
			}},
			{23, func(tx *sql.Tx) error {
				if err := addColumn(tx, "messages", "work_trace_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
					return err
				}
				return addColumn(tx, "messages", "worked_ms", "INTEGER NOT NULL DEFAULT 0")
			}},
			{24, func(tx *sql.Tx) error {
				if err := addColumn(tx, "projects", "coordinator_effort", "TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
				return addColumn(tx, "projects", "worker_effort", "TEXT NOT NULL DEFAULT ''")
			}},
			{25, migrateUsageIndexes},
			{26, migratePeerMessages},
			{27, migratePeerCoordinators},
			{28, migrateChannels},
			{29, migrateChannelDiscoveries},
			{30, func(tx *sql.Tx) error {
				return addColumn(tx, "channel_bindings", "conversation_title", "TEXT NOT NULL DEFAULT ''")
			}},
			{31, migrateChannelDeadNotices},
			{32, func(tx *sql.Tx) error {
				_, err := tx.Exec(`ALTER TABLE channel_bindings ADD COLUMN last_seen TEXT NOT NULL DEFAULT '';
     UPDATE channel_bindings SET last_seen=coalesce((SELECT max(created_at) FROM channel_events WHERE binding_id=channel_bindings.id),'');`)
				return err
			}},
			{33, migrateCoordinatorHandles},
			{34, migrateCoordinatorMessaging},
			{35, migrateAutoBind},
			{coordinatorFocusVersion, func(tx *sql.Tx) error {
				return addColumn(tx, "threads", "charter", "TEXT NOT NULL DEFAULT ''")
			}},
			{notifyVersion, migrateNotify},
			{runtimeDefaultsVersion, migrateRuntimeDefaults},
			{fallbackVersion, migrateFallback},
			{svpVersion, migrateSVP},
			{approvalPreviewVersion, func(tx *sql.Tx) error {
				return addColumn(tx, "approvals", "preview_json", "TEXT NOT NULL DEFAULT ''")
			}},
			{federationVersion, migrateFederation},
			{choiceVersion, func(tx *sql.Tx) error {
				return addColumn(tx, "thread_requests", "choices_json", "TEXT NOT NULL DEFAULT ''")
			}},
			{channelOutboundVersion, migrateChannelOutbound},
			{autoBindRunningModeVersion, func(tx *sql.Tx) error {
				return addColumn(tx, "channel_autobind_policies", "running_mode", "TEXT NOT NULL DEFAULT 'queue'")
			}},
			{boardVersion, migrateProjectBoards},
			{agentBridgeVersion, migrateAgentBridge},
			{workerAccessModeVersion, migrateWorkerAccessMode},
			{workerComparisonsVersion, migrateWorkerComparisons},
			{federationPolicyVersion, migrateFederationPolicies},
			{autoBindTopicModeVersion, func(tx *sql.Tx) error {
				return addColumn(tx, "channel_autobind_policies", "topic_mode", "TEXT NOT NULL DEFAULT 'shared' CHECK (topic_mode IN ('shared','per_topic','on_reply'))")
			}},
			{channelOnReplyVersion, migrateChannelOnReply},
			{projectTasksVersion, migrateProjectTasks},
			{projectSchedulesVersion, migrateProjectSchedules},
			{chatVersion, migrateChat},
			{execPolicyVersion, migrateExecPolicy},
			{outboundModeVersion, migrateOutboundMode},
			{autoBindPolicyVersion, migrateAutoBindPolicy},
		}
		if err := validateMigrations(migrations); err != nil {
			return struct{}{}, err
		}
		// Check an existing ledger before executing even the bootstrap schema.
		// A newer version may have removed columns referenced by our indexes.
		var hasLedger bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='schema_migrations')").Scan(&hasLedger); err != nil {
			return struct{}{}, err
		}
		if hasLedger {
			var version int
			if err := tx.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&version); err != nil {
				return struct{}{}, err
			}
			if latest := migrations[len(migrations)-1].version; version > latest {
				return struct{}{}, fmt.Errorf("database schema version %d is newer than supported version %d", version, latest)
			}
		}
		if _, err := tx.Exec(schemaSQL); err != nil {
			return struct{}{}, err
		}
		for _, migration := range migrations {
			version := migration.version
			var applied bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT version FROM schema_migrations WHERE version=?)", version).Scan(&applied); err != nil {
				return struct{}{}, err
			}
			if applied {
				continue
			}
			if err := migration.apply(tx); err != nil {
				return struct{}{}, fmt.Errorf("migration %d: %w", version, err)
			}
			if _, err := tx.Exec("INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)", version, now()); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func migratePromptSettings(tx *sql.Tx) error {
	if err := addColumn(tx, "projects", "worker_playbook", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumn(tx, "memory_items", "pinned", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := addColumn(tx, "memory_items", "superseded_by", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for _, table := range []string{"messages", "queued_turns"} {
		if err := addColumn(tx, table, "forwarded_user_intent", "INTEGER"); err != nil {
			return err
		}
	}
	return nil
}

func addColumn(tx *sql.Tx, table, column, definition string) error {
	var exists bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT name FROM pragma_table_info(?) WHERE name=?)", table, column).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + definition)
	return err
}

const timestampLayout = "2006-01-02T15:04:05.000000Z"

func now() string {
	return time.Now().UTC().Format(timestampLayout)
}

func newID(prefix string) string {
	var raw [6]byte
	rand.Read(raw[:])
	return prefix + "_" + hex.EncodeToString(raw[:])
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func nonNil[T ~[]E, E any](value T) T {
	if value == nil {
		return T{}
	}
	return value
}

func decodeJSON[T any](raw string, value *T, empty T) error {
	if raw = strings.TrimSpace(raw); raw != "" && raw != "null" {
		return json.Unmarshal([]byte(raw), value)
	}
	*value = empty
	return nil
}

type queryer interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

type scanner interface {
	Scan(...any) error
}

func one[T any](row *sql.Row, scan func(scanner) (T, error)) (*T, error) {
	item, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func collect[T any](q queryer, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func transaction[T any](conn *sql.DB, run func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := conn.Begin()
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	result, err := run(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return result, nil
}

func affected(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

type patchFields struct {
	assignments []string
	values      []any
}

func (p *patchFields) add(column string, value any) {
	p.assignments = append(p.assignments, column+"=?")
	p.values = append(p.values, value)
}

func addOptional[T any](p *patchFields, column string, value *T) {
	if value != nil {
		p.add(column, *value)
	}
}

func (p patchFields) apply(conn queryer, table, id string) error {
	if len(p.assignments) == 0 {
		return nil
	}
	_, err := conn.Exec("UPDATE "+table+" SET "+strings.Join(p.assignments, ", ")+" WHERE id=?", append(p.values, id)...)
	return err
}
