package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"log/slog"
	"time"
)

// Include durable state while detached turns are being reattached at startup.
const busyThreads = `SELECT thread_id FROM detached_turns
 UNION SELECT id FROM threads WHERE status='running'
 UNION SELECT thread_id FROM messages WHERE status='streaming'`

func (d *Database) RetentionStats(ctx context.Context) (freelist int64, busy bool, err error) {
	err = d.roConn.QueryRowContext(ctx, `SELECT
	(SELECT page_size FROM pragma_page_size)*(SELECT freelist_count FROM pragma_freelist_count),
	EXISTS(`+busyThreads+`)`).Scan(&freelist, &busy)
	return
}

type CompactStats struct {
	Messages int   `json:"messages"`
	Bytes    int64 `json:"bytes"`
}

type toolChange struct {
	id, thread string
	digest     [32]byte
	next       []byte
	saved      int64
}

type ToolBatch struct {
	CompactStats
	changes []toolChange
}

func compactTools(messageID, raw string) ([]byte, error) {
	calls, err := decodeToolCalls(raw)
	if err != nil {
		// Ignore corrupt JSON and incompatible legacy shapes without logging
		// tool data. Encoding and database errors still abort the run.
		slog.Warn("skipping invalid tool_calls_json during retention", "message_id", messageID)
		return nil, nil
	}
	changed := false
	for i := range calls {
		c := &calls[i]
		if c.Compacted || c.Name == "_collapsed" {
			continue
		}
		c.Input = nil
		if err := limitParameters(c, 512); err != nil {
			return nil, err
		}
		c.Output = toolPrefix(c.Output, 1024)
		c.Preview = toolPrefix(c.Preview, 1024)
		c.Compacted = true
		changed = true
	}
	if !changed {
		return nil, nil
	}
	// Legacy rows can still exceed the write cap after shortening each call.
	_, encoded, err := capToolMessage(calls)
	return encoded, err
}

// ScanToolBatches streams legacy rows one at a time. Close the reader before
// backing up or writing so it cannot pin a WAL snapshot for the entire run.
func (d *Database) ScanToolBatches(ctx context.Context, cutoff time.Time, busy map[string]bool, visit func(ToolBatch) error) error {
	var cursor int64
	for {
		rows, err := d.roConn.QueryContext(ctx, `SELECT rowid,id,thread_id,tool_calls_json FROM messages
			WHERE rowid>? AND role='assistant' AND tool_calls_json NOT IN ('[]','','null')
			AND julianday(created_at)<julianday(?) AND thread_id NOT IN (`+busyThreads+`)
			ORDER BY rowid`, cursor, cutoff.UTC().Format(timestampLayout))
		if err != nil {
			return err
		}
		var batch ToolBatch
		for len(batch.changes) < 200 && rows.Next() {
			var id, thread, raw string
			if err := rows.Scan(&cursor, &id, &thread, &raw); err != nil {
				rows.Close()
				return err
			}
			if busy[thread] {
				continue
			}
			next, err := compactTools(id, raw)
			if err != nil {
				rows.Close()
				return err
			}
			if len(next) == 0 {
				continue
			}
			// For small messages the marker can outweigh the saved bytes.
			saved := int64(max(0, len(raw)-len(next)))
			batch.changes = append(batch.changes, toolChange{id, thread, sha256.Sum256([]byte(raw)), next, saved})
			batch.Bytes += saved
			batch.Messages++
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if batch.Messages == 0 {
			return nil
		}
		if err := visit(batch); err != nil {
			return err
		}
		if batch.Messages < 200 {
			return nil
		}
	}
}

// ApplyToolBatch runs inside the scheduler's turn guard. Recheck durable
// activity and the original bytes under BEGIN IMMEDIATE before each rewrite.
// Only this column changes, so the FTS UPDATE OF trigger never fires.
func (d *Database) ApplyToolBatch(ctx context.Context, batch ToolBatch, busy map[string]bool) (CompactStats, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (CompactStats, error) {
		var done CompactStats
		ids, err := collect(tx, func(s scanner) (string, error) {
			var id string
			err := s.Scan(&id)
			return id, err
		}, busyThreads)
		if err != nil {
			return done, err
		}
		if busy == nil {
			busy = make(map[string]bool)
		}
		for _, id := range ids {
			busy[id] = true
		}
		for _, c := range batch.changes {
			if busy[c.thread] {
				continue
			}
			var raw []byte
			err := tx.QueryRowContext(ctx, "SELECT tool_calls_json FROM messages WHERE id=? AND thread_id=? AND role='assistant'", c.id, c.thread).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return done, err
			}
			if sha256.Sum256(raw) != c.digest {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE messages SET tool_calls_json=? WHERE id=?", string(c.next), c.id); err != nil {
				return done, err
			}
			done.Messages++
			done.Bytes += c.saved
		}
		return done, nil
	})
}

func (d *Database) PassiveCheckpoint(ctx context.Context) error {
	_, err := d.conn.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)")
	return err
}

var ErrActiveTurns = errors.New("VACUUM requires all turns to be idle")

// VacuumIdle must be called under the scheduler guard after a verified backup.
func (d *Database) VacuumIdle(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, busy, err := d.RetentionStats(ctx)
	if err != nil {
		return err
	}
	if busy {
		return ErrActiveTurns
	}
	if _, err := d.conn.ExecContext(ctx, "VACUUM"); err != nil {
		return err
	}
	var blocked, frames, checkpointed int
	if err := d.conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&blocked, &frames, &checkpointed); err != nil {
		return err
	}
	if blocked != 0 {
		return errors.New("WAL truncation blocked by a reader")
	}
	return nil
}
