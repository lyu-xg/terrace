package server

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

func boardHeaders(w http.ResponseWriter, board model.Board) {
	w.Header().Set("ETag", `"`+strconv.FormatInt(board.Version, 10)+`"`)
	w.Header().Set("Cache-Control", "no-store")
}

func validBoardScope(r *http.Request) bool {
	q := r.URL.Query()
	for _, kind := range q["scope_kind"] {
		if kind != "project" {
			return false
		}
	}
	for _, id := range q["scope_id"] {
		if id != "" {
			return false
		}
	}
	return true
}

func (s *Server) getBoard(w http.ResponseWriter, r *http.Request) (any, error) {
	if !validBoardScope(r) {
		return nil, badRequest("Only project boards are supported")
	}
	b, err := s.store.GetProjectBoard(projectID(r))
	if err != nil {
		return nil, err
	}
	boardHeaders(w, b)
	return response{"board": b}, nil
}

func boardPrecondition(r *http.Request, expected json.RawMessage, force bool) (int64, error) {
	var version int64
	if expected != nil && (string(expected) == "null" || json.Unmarshal(expected, &version) != nil || version < 0) {
		return 0, badRequest("Invalid expected_version")
	}
	if headers := r.Header.Values("If-Match"); len(headers) > 0 {
		match := strings.TrimPrefix(strings.TrimSpace(headers[0]), "W/")
		if len(match) >= 2 && match[0] == '"' && match[len(match)-1] == '"' {
			match = match[1 : len(match)-1]
		}
		v, err := strconv.ParseUint(match, 10, 63)
		if len(headers) != 1 || err != nil {
			return 0, badRequest("Invalid If-Match")
		}
		if expected != nil && version != int64(v) {
			return 0, badRequest("If-Match and expected_version disagree")
		}
		return int64(v), nil
	}
	if expected == nil && !force {
		return 0, failure(http.StatusPreconditionRequired, "Send expected_version or If-Match")
	}
	return version, nil
}

func (s *Server) updateBoard(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Content         *string         `json:"content"`
		Title           *string         `json:"title"`
		ExpectedVersion json.RawMessage `json:"expected_version"`
		Force           bool            `json:"force"`
		ScopeKind       string          `json:"scope_kind"`
		ScopeID         string          `json:"scope_id"`
	}
	// encoding/json replaces invalid UTF-8 when decoding into a string.
	var raw json.RawMessage
	if err := decodeBody(w, r, &raw, 6*model.MaxBoardBytes+jsonLimit, false); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return nil, boardTooLarge()
		}
		return nil, err
	}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &body) != nil || body.Content == nil {
		return nil, badRequest("Expected a UTF-8 JSON object with content")
	}
	if !validBoardScope(r) || (body.ScopeKind != "" && body.ScopeKind != "project") || body.ScopeID != "" {
		return nil, badRequest("Only project boards are supported")
	}
	expected, err := boardPrecondition(r, body.ExpectedVersion, body.Force)
	if err != nil {
		return nil, err
	}
	user, sub := s.auth.identity(r)
	b, changed, err := s.store.UpdateProjectBoard(projectID(r), model.BoardUpdate{
		Content: *body.Content, Title: body.Title, ExpectedVersion: expected, Force: body.Force,
		UpdatedByKind: "user", UpdatedByID: cmp.Or(sub, "local-dev"), UpdatedByLabel: cmp.Or(model.ChannelLabel(user), "dev-local"),
	})
	var conflict *model.BoardConflictError
	switch {
	case errors.As(err, &conflict):
		boardHeaders(w, conflict.Current)
		return nil, &apiError{status: http.StatusConflict, detail: err.Error(), fields: response{
			"conflict": true, "code": "board_conflict", "expected_version": expected,
			"current_version": conflict.Current.Version, "board": conflict.Current,
		}}
	case errors.Is(err, model.ErrBoardTooLarge):
		return nil, boardTooLarge()
	case errors.Is(err, model.ErrInvalidBoard), errors.Is(err, model.ErrBoardTitleTooLong):
		return nil, badRequest(err.Error())
	case err != nil:
		return nil, err
	}
	if changed && s.bus != nil {
		s.bus.Publish("board.updated", b.Metadata())
	}
	boardHeaders(w, b)
	return response{"board": b}, nil
}

func boardTooLarge() error {
	return &apiError{status: http.StatusRequestEntityTooLarge, detail: model.ErrBoardTooLarge.Error(),
		fields: response{"code": "board_too_large", "max_bytes": model.MaxBoardBytes}}
}
