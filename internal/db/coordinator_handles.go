package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/text/unicode/norm"
)

const maxHandleRunes = 64
const pendingHandlePrefix = "pending-thr-"

func handleKey(s string) string {
	return norm.NFC.String(strings.ToLower(norm.NFC.String(s)))
}

// titleHandle collapses separators, preserves marks attached to a letter and
// leaves the first rune after a separator to decide whether a hyphen is needed.
func titleHandle(title string) string {
	var b strings.Builder
	var separator, letter bool
	for _, r := range handleKey(title) {
		isLetter := unicode.IsLetter(r)
		mark := unicode.IsMark(r) && letter
		if isLetter || unicode.IsDigit(r) || mark {
			if separator && b.Len() != 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			separator = false
		} else {
			separator = true
		}
		letter = isLetter || mark
	}
	return defaultString(b.String(), "coordinator")
}

func validHandle(key string) bool {
	return key != "" && utf8.RuneCountInString(key) <= maxHandleRunes && titleHandle(key) == key
}

func migrateCoordinatorHandles(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE threads ADD COLUMN channel_generated_title INTEGER NOT NULL DEFAULT 0;
		UPDATE threads SET channel_generated_title=1 WHERE id IN (SELECT thread_id FROM channel_keys);
		CREATE TABLE coordinator_handles (
		project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		handle_key TEXT NOT NULL,
		thread_id TEXT REFERENCES threads(id) ON DELETE SET NULL,
		source TEXT NOT NULL CHECK(source IN ('web','provisional','binding','manual')),
		retired_at TEXT,
		PRIMARY KEY(project_id,handle_key));
		CREATE UNIQUE INDEX idx_active_coordinator_handle ON coordinator_handles(thread_id) WHERE retired_at IS NULL;
		CREATE TRIGGER retire_coordinator_handle BEFORE DELETE ON threads WHEN OLD.role='coordinator' BEGIN
			UPDATE coordinator_handles SET retired_at=CURRENT_TIMESTAMP WHERE thread_id=OLD.id AND retired_at IS NULL;
		END;`)
	if err != nil {
		return err
	}
	return allocateBindingHandles(tx, nil)
}

// A nil binding backfills the entire directory. On a binding change this same
// ordering gives the main Coordinator and existing topics deterministic suffixes.
func allocateBindingHandles(q queryer, binding *string) error {
	type target struct {
		project, id, title      string
		bindingID, bindingTitle sql.NullString
	}
	query := `SELECT t.project_id,t.id,t.title,b.id,b.conversation_title FROM threads t
		LEFT JOIN channel_threads ct ON ct.thread_id=t.id
		LEFT JOIN channel_bindings b ON b.id=COALESCE(ct.binding_id,
			(SELECT k.binding_id FROM channel_keys k WHERE k.thread_id=t.id ORDER BY k.created_at DESC,k.binding_id LIMIT 1))
		WHERE t.role='coordinator'`
	var args []any
	if binding != nil {
		query += " AND b.id=?"
		args = append(args, *binding)
	}
	targets, err := collect(q, func(s scanner) (target, error) {
		var t target
		err := s.Scan(&t.project, &t.id, &t.title, &t.bindingID, &t.bindingTitle)
		return t, err
	}, query+" ORDER BY t.project_id,t.is_default DESC,t.created_at,t.id", args...)
	if err != nil {
		return err
	}
	for _, t := range targets {
		title, source := t.title, "web"
		if t.bindingID.Valid {
			title, source = bindingHandleSeed(t.id, t.bindingTitle.String)
		}
		if _, err := assignHandle(q, t.project, t.id, title, source); err != nil {
			return err
		}
	}
	return nil
}

func bindingHandleSeed(id, title string) (string, string) {
	if title != "" {
		return title, "binding"
	}
	return pendingHandlePrefix + titleHandle(strings.TrimPrefix(id, "thr_")), "provisional"
}

// assignHandle runs in the transaction that creates, binds or renames a thread.
// Published keys stay reserved for the project's lifetime, including after deletion.
func assignHandle(q queryer, project, id, title, source string) (string, error) {
	var current, previousSource string
	err := q.QueryRow("SELECT handle_key,source FROM coordinator_handles WHERE thread_id=? AND retired_at IS NULL", id).Scan(&current, &previousSource)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if source != "manual" && (previousSource == "manual" || previousSource == "binding" || previousSource == source) {
		return current, nil
	}

	base := titleHandle(title)
	if source == "manual" {
		base = handleKey(strings.TrimSpace(title))
		if !validHandle(base) || strings.HasPrefix(base, pendingHandlePrefix) || strings.HasPrefix(base, "thr_") || strings.HasPrefix(base, "proj_") || strings.IndexFunc(title, unicode.IsControl) >= 0 {
			return "", model.ErrInvalidHandle
		}
	}

	for ordinal := 1; ; ordinal++ {
		suffix := ""
		if ordinal > 1 {
			suffix = "-" + strconv.Itoa(ordinal)
		}
		stem := base
		if source != "provisional" && strings.HasPrefix(stem+suffix, pendingHandlePrefix) {
			stem = "coordinator-" + stem
		}
		runes := []rune(stem)
		key := strings.TrimRight(string(runes[:min(len(runes), maxHandleRunes-len(suffix))]), "-") + suffix
		if key == current {
			if source == "manual" {
				return current, nil
			} // An equivalent spelling is not a rename.
			_, err := q.Exec("UPDATE coordinator_handles SET source=? WHERE project_id=? AND handle_key=?", source, project, key)
			return key, err
		}
		var used bool
		if err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM coordinator_handles WHERE project_id=? AND handle_key=?)", project, key).Scan(&used); err != nil {
			return "", err
		}
		if used {
			if source == "manual" {
				return "", model.ErrHandleTaken
			}
			continue
		}
		if current != "" {
			if _, err := q.Exec("UPDATE coordinator_handles SET retired_at=? WHERE project_id=? AND handle_key=?", now(), project, current); err != nil {
				return "", err
			}
		}
		_, err := q.Exec("INSERT INTO coordinator_handles(project_id,handle_key,thread_id,source) VALUES(?,?,?,?)", project, key, id, source)
		return key, err
	}
}

func renameCoordinator(q queryer, id, handle string) error {
	var project, role string
	err := q.QueryRow("SELECT project_id,role FROM threads WHERE id=?", id).Scan(&project, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} // UpdateThread returns a nil thread for a missing ID.
	if err != nil {
		return err
	}
	if role != "coordinator" {
		return fmt.Errorf("%w: only Coordinators have handles", model.ErrInvalidHandle)
	}
	_, err = assignHandle(q, project, id, handle, "manual")
	return err
}
