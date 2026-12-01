package db

import (
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const libraryColumns = `id, project_id, title, filename, kind, mime_type, size_bytes,
    file_path, content_text, author_thread_id, tags_json, created_at, updated_at`

func scanLibrary(s scanner) (model.LibraryItem, error) {
	var item model.LibraryItem
	var tags string
	err := s.Scan(&item.ID, &item.ProjectID, &item.Title, &item.Filename, &item.Kind, &item.MimeType,
		&item.SizeBytes, &item.FilePath, &item.ContentText, &item.AuthorThreadID, &tags,
		&item.CreatedAt, &item.UpdatedAt, &item.Preview)
	if err != nil {
		return item, err
	}
	err = decodeJSON(tags, &item.Tags, []string{})
	return item, err
}

func (d *Database) ListLibrary(projectID string) ([]model.LibraryItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanLibrary, `SELECT id, project_id, title, filename, kind, mime_type,
		size_bytes, file_path, '', author_thread_id, tags_json, created_at, updated_at,
		substr(content_text, 1, 240)
		FROM library_items WHERE project_id=? ORDER BY updated_at DESC`, projectID)
}

func getLibraryItem(q queryer, projectID, itemID string) (*model.LibraryItem, error) {
	return one(q.QueryRow("SELECT "+libraryColumns+", '' FROM library_items WHERE project_id=? AND id=?",
		projectID, itemID), scanLibrary)
}

func (d *Database) GetLibraryItem(projectID, itemID string) (*model.LibraryItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return getLibraryItem(d.conn, projectID, itemID)
}

func (d *Database) AddLibraryItem(item model.LibraryItem) (*model.LibraryItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.LibraryItem, error) {
		return addLibraryItem(tx, item)
	})
}

func addLibraryItem(tx *sql.Tx, item model.LibraryItem) (*model.LibraryItem, error) {
	item.ID = defaultString(item.ID, newID("lib"))
	item.Title = defaultString(strings.TrimSpace(item.Title), defaultString(item.Filename, "Untitled"))
	item.Kind = defaultString(item.Kind, "note")
	item.MimeType = defaultString(item.MimeType, "text/markdown")
	if item.SizeBytes == 0 && item.FilePath == "" {
		item.SizeBytes = int64(len(item.ContentText))
	}
	item.CreatedAt = now()
	item.UpdatedAt = item.CreatedAt
	item.Preview, item.Snippet = "", ""
	tags := make([]string, 0, len(item.Tags))
	for _, tag := range item.Tags {
		if trimmed := strings.TrimSpace(tag); trimmed != "" {
			tags = append(tags, trimmed)
		}
	}
	item.Tags = tags
	tagJSON, err := json.Marshal(tags)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec("INSERT INTO library_items ("+libraryColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		item.ID, item.ProjectID, item.Title, item.Filename, item.Kind, item.MimeType, item.SizeBytes,
		item.FilePath, item.ContentText, item.AuthorThreadID, string(tagJSON), item.CreatedAt, item.UpdatedAt); err != nil {
		return nil, err
	}
	_, err = tx.Exec("INSERT INTO library_fts (item_id, project_id, title, filename, tags, content_text) VALUES (?, ?, ?, ?, ?, ?)",
		item.ID, item.ProjectID, item.Title, item.Filename, strings.Join(tags, " "), item.ContentText)
	return &item, err
}

func (d *Database) DeleteLibraryItem(projectID, itemID string) (*model.LibraryItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.LibraryItem, error) {
		item, err := getLibraryItem(tx, projectID, itemID)
		if err != nil || item == nil {
			return nil, err
		}
		if _, err := tx.Exec("DELETE FROM library_fts WHERE item_id=? AND project_id=?", itemID, projectID); err != nil {
			return nil, err
		}
		_, err = tx.Exec("DELETE FROM library_items WHERE id=? AND project_id=?", itemID, projectID)
		return item, err
	})
}

func (d *Database) SearchLibrary(projectID, query string, limit int) ([]model.LibraryItem, error) {
	match := ftsQuery(query)
	if match == "" {
		return []model.LibraryItem{}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.LibraryItem, error) {
		var item model.LibraryItem
		var tags string
		if err := s.Scan(&item.ID, &item.Title, &item.Filename, &item.Kind, &tags, &item.UpdatedAt, &item.Snippet); err != nil {
			return item, err
		}
		err := decodeJSON(tags, &item.Tags, []string{})
		return item, err
	}, `SELECT l.id, l.title, l.filename, l.kind, l.tags_json, l.updated_at,
		snippet(library_fts, 5, '[', ']', '...', 32)
		FROM library_fts JOIN library_items l ON l.id=library_fts.item_id
		WHERE library_fts.project_id=? AND library_fts MATCH ?
		ORDER BY bm25(library_fts) LIMIT ?`, projectID, match, limit)
}
