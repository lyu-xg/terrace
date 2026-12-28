package db

import (
	"database/sql"
	"errors"

	"github.com/lyu-xg/terrace/internal/model"
)

const attachmentColumns = `id, project_id, thread_id, filename, mime_type, size_bytes,
    file_path, is_image, created_at`

// ErrAttachmentQueued indicates a pending turn still refers to the attachment.
var ErrAttachmentQueued = errors.New("This attachment is in use by a queued message")

var ErrAttachmentUnavailable = errors.New("A message attachment is no longer available")

func scanAttachment(s scanner) (model.Attachment, error) {
	var a model.Attachment
	err := s.Scan(&a.ID, &a.ProjectID, &a.ThreadID, &a.Filename, &a.MimeType, &a.SizeBytes, &a.FilePath,
		&a.IsImage, &a.CreatedAt, &a.ExtractedText)
	return a, err
}

func (d *Database) AddAttachment(a model.Attachment) (*model.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return addAttachment(d.conn, a)
}

func addAttachment(q queryer, a model.Attachment) (*model.Attachment, error) {
	a.ID = defaultString(a.ID, newID("att"))
	a.MimeType = defaultString(a.MimeType, "application/octet-stream")
	a.CreatedAt = now()
	if _, err := q.Exec("INSERT INTO attachments ("+attachmentColumns+", extracted_text) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		a.ID, a.ProjectID, a.ThreadID, a.Filename, a.MimeType, a.SizeBytes, a.FilePath, a.IsImage,
		a.CreatedAt, a.ExtractedText); err != nil {
		return nil, err
	}
	return &a, nil
}

func getAttachment(q queryer, projectID, id string) (*model.Attachment, error) {
	return one(q.QueryRow("SELECT "+attachmentColumns+", extracted_text FROM attachments WHERE project_id=? AND id=?",
		projectID, id), scanAttachment)
}

func (d *Database) GetAttachment(projectID, attachmentID string) (*model.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return getAttachment(d.conn, projectID, attachmentID)
}

func getAttachmentMetadata(q queryer, projectID, id string) (*model.Attachment, error) {
	return one(q.QueryRow("SELECT "+attachmentColumns+", '' FROM attachments WHERE project_id=? AND id=?",
		projectID, id), scanAttachment)
}

func getAttachmentsByIDs(q queryer, projectID string, ids []string) ([]model.Attachment, error) {
	items := make([]model.Attachment, 0, len(ids))
	for _, id := range ids {
		a, err := getAttachmentMetadata(q, projectID, id)
		if err != nil {
			return nil, err
		}
		if a != nil {
			items = append(items, *a)
		}
	}
	return items, nil
}

func (d *Database) GetAttachmentsByIDs(projectID string, ids []string) ([]model.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return getAttachmentsByIDs(d.conn, projectID, ids)
}

func (d *Database) ListAttachments(projectID string, limit int) ([]model.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanAttachment, "SELECT "+attachmentColumns+
		", '' FROM attachments WHERE project_id=? ORDER BY created_at DESC LIMIT ?", projectID, limit)
}

func (d *Database) DeleteAttachment(projectID, attachmentID string) (*model.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Attachment, error) {
		a, err := getAttachmentMetadata(tx, projectID, attachmentID)
		if err != nil || a == nil {
			return nil, err
		}
		if projectID == model.ChatProjectID {
			var busy bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE id=? AND role='chat' AND status='running')", a.ThreadID).Scan(&busy); err != nil {
				return nil, err
			}
			if busy {
				return nil, ErrAttachmentQueued
			}
		}
		var queued bool
		err = tx.QueryRow(`SELECT EXISTS (
			SELECT q.id FROM queued_turns q, json_each(q.attachment_ids_json) id
			WHERE q.project_id=? AND id.value=?
		)`, projectID, attachmentID).Scan(&queued)
		if err != nil {
			return nil, err
		}
		if queued {
			return nil, ErrAttachmentQueued
		}
		_, err = tx.Exec("DELETE FROM attachments WHERE project_id=? AND id=?", projectID, attachmentID)
		return a, err
	})
}

func (d *Database) IsFileReferenced(projectID, filePath string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var referenced bool
	err := d.conn.QueryRow(`SELECT EXISTS (
		SELECT id FROM attachments WHERE project_id=? AND file_path=?
		UNION ALL
		SELECT id FROM library_items WHERE project_id=? AND file_path=?
	)`, projectID, filePath, projectID, filePath).Scan(&referenced)
	return referenced, err
}

func (d *Database) AddAttachmentWithLibrary(a model.Attachment, item model.LibraryItem) (*model.Attachment, *model.LibraryItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	type result struct {
		attachment *model.Attachment
		item       *model.LibraryItem
	}
	saved, err := transaction(d.conn, func(tx *sql.Tx) (result, error) {
		attachment, err := addAttachment(tx, a)
		if err != nil {
			return result{}, err
		}
		item.ProjectID, item.FilePath = attachment.ProjectID, attachment.FilePath
		libraryItem, err := addLibraryItem(tx, item)
		return result{attachment, libraryItem}, err
	})
	return saved.attachment, saved.item, err
}
