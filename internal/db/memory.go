package db

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
)

const memoryColumns = "id, project_id, category, key, content, author_thread_id, updated_at, pinned, superseded_by"

func scanMemory(s scanner) (model.MemoryItem, error) {
	var item model.MemoryItem
	err := s.Scan(&item.ID, &item.ProjectID, &item.Category, &item.Key, &item.Content,
		&item.AuthorThreadID, &item.UpdatedAt, &item.Pinned, &item.SupersededBy, &item.Snippet)
	return item, err
}

func listMemory(q queryer, projectID, category string) ([]model.MemoryItem, error) {
	const query = "SELECT " + memoryColumns + ", '' FROM memory_items WHERE project_id=?"
	if category != "" {
		return collect(q, scanMemory, query+" AND category=? ORDER BY updated_at DESC", projectID, category)
	}
	return collect(q, scanMemory, query+" ORDER BY category ASC, updated_at DESC", projectID)
}

func (d *Database) ListMemory(projectID, category string) ([]model.MemoryItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return listMemory(d.conn, projectID, category)
}

// ListMemoryFiltered keeps superseded bodies out of the default MCP read.
func (d *Database) ListMemoryFiltered(projectID, category string, includeSuperseded bool) ([]model.MemoryItem, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	where := " FROM memory_items WHERE project_id=?"
	args := []any{projectID}
	if category != "" {
		where += " AND category=?"
		args = append(args, category)
	}
	var superseded int
	if err := d.conn.QueryRow("SELECT COUNT(*)"+where+" AND superseded_by<>''", args...).Scan(&superseded); err != nil {
		return nil, 0, err
	}
	if !includeSuperseded {
		where += " AND superseded_by=''"
	}
	items, err := collect(d.conn, scanMemory, "SELECT "+memoryColumns+", ''"+where+
		" ORDER BY category, updated_at DESC, id", args...)
	return items, superseded, err
}

func (d *Database) UpsertMemory(projectID, category, key, content, authorThreadID string, patch model.MemoryPatch) (*model.MemoryItem, error) {
	item := model.MemoryItem{
		ID: newID("mem"), ProjectID: projectID, Category: strings.ToLower(strings.TrimSpace(defaultString(category, "notes"))),
		Key: strings.TrimSpace(key), Content: content, AuthorThreadID: authorThreadID, UpdatedAt: now(),
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	saved, err := transaction(d.conn, func(tx *sql.Tx) (*model.MemoryItem, error) {
		err := tx.QueryRow(`INSERT INTO memory_items (`+memoryColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, COALESCE(?, 0), COALESCE(TRIM(?), ''))
			ON CONFLICT(project_id, category, key) DO UPDATE SET content=excluded.content,
				author_thread_id=excluded.author_thread_id, updated_at=excluded.updated_at,
				pinned=COALESCE(?, pinned), superseded_by=COALESCE(TRIM(?), superseded_by)
			RETURNING id, pinned, superseded_by`, item.ID, item.ProjectID, item.Category, item.Key, item.Content, item.AuthorThreadID,
			item.UpdatedAt, patch.Pinned, patch.SupersededBy, patch.Pinned, patch.SupersededBy).Scan(&item.ID, &item.Pinned, &item.SupersededBy)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec("DELETE FROM memory_fts WHERE item_id=?", item.ID); err != nil {
			return nil, err
		}
		_, err = tx.Exec("INSERT INTO memory_fts (item_id, project_id, category, key, content) VALUES (?, ?, ?, ?, ?)",
			item.ID, item.ProjectID, item.Category, item.Key, item.Content)
		return &item, err
	})
	if err != nil {
		return nil, err
	}
	d.refreshMemoryMirror(projectID)
	return saved, nil
}

// PatchMemory changes snapshot metadata without rewriting the body or FTS index.
func (d *Database) PatchMemory(projectID, itemID string, patch model.MemoryPatch, expectedUpdatedAt string) (*model.MemoryItem, error) {
	if patch.Pinned == nil && patch.SupersededBy == nil {
		return nil, errors.New("provide pinned or superseded_by")
	}
	if patch.SupersededBy != nil {
		replacement := strings.TrimSpace(*patch.SupersededBy)
		if replacement == itemID {
			return nil, errors.New("a memory item cannot supersede itself")
		}
		patch.SupersededBy = &replacement
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	saved, err := transaction(d.conn, func(tx *sql.Tx) (*model.MemoryItem, error) {
		var current string
		err := tx.QueryRow("SELECT updated_at FROM memory_items WHERE id=? AND project_id=?", itemID, projectID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, model.ErrMemoryNotFound
		}
		if err != nil {
			return nil, err
		}
		// Advance the version even for two writes in the same microsecond.
		updated := now()
		if updated <= current {
			if prev, err := time.Parse(time.RFC3339Nano, current); err == nil {
				updated = prev.Add(time.Microsecond).UTC().Format(timestampLayout)
			}
		}
		item, err := scanMemory(tx.QueryRow(`UPDATE memory_items SET pinned=coalesce(?1,pinned),
 superseded_by=coalesce(?2,superseded_by),updated_at=?3
 WHERE id=?4 AND project_id=?5 AND (?6='' OR updated_at=?6)
 RETURNING `+memoryColumns+", ''", patch.Pinned, patch.SupersededBy, updated, itemID, projectID, expectedUpdatedAt))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, model.ErrMemoryConflict
		}
		return &item, err
	})
	if err != nil {
		return nil, err
	}
	d.refreshMemoryMirror(projectID)
	return saved, nil
}

func (d *Database) DeleteMemory(projectID, itemID string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	deleted, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		if _, err := tx.Exec("DELETE FROM memory_fts WHERE item_id=? AND project_id=?", itemID, projectID); err != nil {
			return false, err
		}
		return affected(tx.Exec("DELETE FROM memory_items WHERE id=? AND project_id=?", itemID, projectID))
	})
	if deleted {
		d.refreshMemoryMirror(projectID)
	}
	return deleted, err
}

func (d *Database) SearchMemory(projectID, query string, limit int) ([]model.MemoryItem, error) {
	match := ftsQuery(query)
	if match == "" {
		return []model.MemoryItem{}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanMemory, `SELECT m.id, m.project_id, m.category, m.key, m.content,
		m.author_thread_id, m.updated_at, m.pinned, m.superseded_by, snippet(memory_fts, 4, '[', ']', '...', 24)
		FROM memory_fts JOIN memory_items m ON m.id=memory_fts.item_id
		WHERE memory_fts.project_id=? AND memory_fts MATCH ?
		ORDER BY bm25(memory_fts) LIMIT ?`, projectID, match, limit)
}

func ftsQuery(raw string) string {
	tokens := strings.FieldsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || r == '"' || r == '\'' })
	var terms []string
	for _, token := range tokens[:min(len(tokens), 12)] {
		hasWord := false
		clean := strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				hasWord = true
				return r
			}
			if r == '_' || r == '-' || r == '.' {
				return r
			}
			return -1
		}, token)
		if hasWord {
			terms = append(terms, `"`+clean+`"*`)
		}
	}
	return strings.Join(terms, " OR ")
}

// The mirror is derived from SQLite and remains best effort, as in the Python store.
func (d *Database) refreshMemoryMirror(projectID string) {
	// A write transaction also serializes the snapshot and its publication
	// across separate connections to the same database.
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, d.writeMemoryMirror(tx, projectID)
	})
	if err != nil {
		slog.Warn("could not refresh Shared Project Memory mirror", "project_id", projectID, "error", err)
	}
}

func (d *Database) writeMemoryMirror(q queryer, projectID string) error {
	if !filepath.IsLocal(projectID) || filepath.Base(projectID) != projectID || projectID == "." {
		return fmt.Errorf("invalid project ID %q for memory directory", projectID)
	}
	items, err := listMemory(q, projectID, "")
	if err != nil {
		return err
	}
	var md strings.Builder
	md.WriteString("# Shared Project Memory\n")
	for i, item := range items {
		if i == 0 || item.Category != items[i-1].Category {
			fmt.Fprintf(&md, "\n\n## %s\n", titleCase(item.Category))
		}
		fmt.Fprintf(&md, "\n### %s (`%s`)\n", item.Key, item.UpdatedAt)
		if item.SupersededBy != "" {
			fmt.Fprintf(&md, "Superseded by %s.\n\n", item.SupersededBy)
		}
		fmt.Fprintln(&md, item.Content)
	}
	if err := os.MkdirAll(d.memoryDir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(d.memoryDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Mkdir(projectID, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	dir, err := root.OpenRoot(projectID)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Chmod(".", 0700); err != nil {
		return err
	}

	tempName := newID(".memory")
	f, err := dir.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tempName)
	_, writeErr := f.WriteString(md.String())
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return dir.Rename(tempName, "MEMORY.md")
}

func titleCase(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	wordStart := true
	for _, r := range s {
		if unicode.IsSpace(r) || r == '-' || r == '_' {
			wordStart = true
			out.WriteRune(r)
			continue
		}
		if wordStart {
			out.WriteRune(unicode.ToTitle(r))
			wordStart = false
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}
