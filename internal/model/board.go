package model

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxBoardBytes      = 64 << 10
	MaxBoardTitleRunes = 120
	DefaultBoardTitle  = "Status Board"
)

var (
	ErrProjectNotFound   = errors.New("Project not found")
	ErrBoardTooLarge     = errors.New("Board exceeds 64 KiB")
	ErrInvalidBoard      = errors.New("Board content and title must be UTF-8 without NUL")
	ErrBoardTitleTooLong = errors.New("Board title exceeds 120 characters")
)

type Board struct {
	ProjectID      string `json:"project_id"`
	ScopeKind      string `json:"scope_kind"`
	ScopeID        string `json:"scope_id"`
	Title          string `json:"title"`
	Content        string `json:"content"`
	Version        int64  `json:"version"`
	SizeBytes      int    `json:"size_bytes"`
	MaxBytes       int    `json:"max_bytes"`
	UpdatedByKind  string `json:"updated_by_kind"`
	UpdatedByID    string `json:"updated_by_id"`
	UpdatedByLabel string `json:"updated_by_label"`
	UpdatedAt      string `json:"updated_at"`
}

// Metadata is safe to keep in the event replay buffer. Fetch content on demand.
func (b Board) Metadata() map[string]any {
	return map[string]any{
		"project_id": b.ProjectID, "scope_kind": b.ScopeKind, "scope_id": b.ScopeID,
		"title": b.Title, "version": b.Version, "size_bytes": b.SizeBytes,
		"updated_by_kind": b.UpdatedByKind, "updated_by_id": b.UpdatedByID,
		"updated_by_label": b.UpdatedByLabel, "updated_at": b.UpdatedAt,
	}
}

type BoardUpdate struct {
	Content                                    string
	Title                                      *string // nil keeps the current title
	ExpectedVersion                            int64
	Force                                      bool
	UpdatedByKind, UpdatedByID, UpdatedByLabel string
}

// NormalizeBoardTitle keeps punctuation such as release tags on one line.
func NormalizeBoardTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			return -1
		}
		return r
	}, title)
	chars := []rune(strings.Join(strings.Fields(title), " "))
	return strings.TrimRight(string(chars[:min(len(chars), MaxBoardTitleRunes)]), " ")
}

func (in BoardUpdate) Validate() error {
	if len(in.Content) > MaxBoardBytes {
		return ErrBoardTooLarge
	}
	if !utf8.ValidString(in.Content) || strings.ContainsRune(in.Content, 0) {
		return ErrInvalidBoard
	}
	if in.Title != nil {
		if !utf8.ValidString(*in.Title) || strings.ContainsRune(*in.Title, 0) {
			return ErrInvalidBoard
		}
		if utf8.RuneCountInString(*in.Title) > MaxBoardTitleRunes {
			return ErrBoardTitleTooLong
		}
	}
	return nil
}

type BoardConflictError struct {
	ExpectedVersion int64
	Current         Board
}

func (e *BoardConflictError) Error() string {
	return fmt.Sprintf("Board was updated concurrently (expected version %d, current version %d)", e.ExpectedVersion, e.Current.Version)
}
