package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/lyu-xg/terrace/internal/notes"
)

// noteBodyLimit allows for JSON escaping, which can spend six bytes per byte.
const noteBodyLimit = 6*notes.MaxBytes + jsonLimit

func noteError(err error) error {
	var conflictErr *notes.ConflictError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &conflictErr):
		fields := response{"conflict": true, "deleted": conflictErr.Current == nil, "current": conflictErr.Current}
		return &apiError{status: http.StatusConflict, detail: conflictErr.Error(), fields: fields}
	case errors.Is(err, notes.ErrNotFound):
		return notFound("Note not found")
	case errors.Is(err, notes.ErrExists):
		return conflict("A note with this name already exists")
	case errors.Is(err, notes.ErrTooLarge):
		return failure(http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, notes.ErrInvalidSlug), errors.Is(err, notes.ErrInvalidContent), errors.Is(err, notes.ErrInvalidProject):
		return badRequest(err.Error())
	case errors.Is(err, notes.ErrTooMany):
		return conflict(err.Error())
	case notes.IsNotRegular(err):
		return forbidden("Note is not a regular file")
	case errors.Is(err, notes.ErrBusy), errors.Is(err, notes.ErrUnavailable):
		return failure(http.StatusServiceUnavailable, err.Error())
	}
	return err
}

// noteBaseVersion takes the version from If-Match or the request body.
func noteBaseVersion(r *http.Request, body string) string {
	if match := strings.TrimSpace(r.Header.Get("If-Match")); match != "" {
		return strings.Trim(strings.TrimPrefix(match, "W/"), `"`)
	}
	return body
}

func writeNote(w http.ResponseWriter, status int, note *notes.Note) {
	w.Header().Set("ETag", `"`+note.Version+`"`)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, response{"note": note})
}

func (s *Server) publishNote(projectID, event string, fields response) {
	if s.bus == nil {
		return
	}
	fields["project_id"] = projectID
	s.bus.Publish(event, fields)
}

func (s *Server) listNotes(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	items, err := s.notes.List(p.ID, r.URL.Query().Get("q"))
	if err != nil {
		return nil, noteError(err)
	}
	w.Header().Set("Cache-Control", "no-store")
	return response{"notes": items, "max_bytes": notes.MaxBytes}, nil
}

func (s *Server) getNote(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	note, err := s.notes.Get(p.ID, r.PathValue("slug"))
	if err != nil {
		return nil, noteError(err)
	}
	writeNote(w, http.StatusOK, note)
	return nil, nil
}

func (s *Server) createNote(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Slug    string `json:"slug"`
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := decodeBody(w, r, &body, noteBodyLimit, false); err != nil {
		return nil, err
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	note, err := s.notes.Create(p.ID, strings.TrimSpace(body.Slug), body.Title, body.Content)
	if err != nil {
		return nil, noteError(err)
	}
	s.publishNote(p.ID, "notes.updated", response{"slug": note.Slug, "version": note.Version})
	writeNote(w, http.StatusCreated, note)
	return nil, nil
}

func (s *Server) updateNote(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Content *string `json:"content"`
		Version string  `json:"version"`
		Force   bool    `json:"force"`
	}
	if err := decodeBody(w, r, &body, noteBodyLimit, false); err != nil {
		return nil, err
	}
	if body.Content == nil {
		return nil, badRequest("content is required")
	}
	base := noteBaseVersion(r, body.Version)
	if base == "" && !body.Force {
		return nil, failure(http.StatusPreconditionRequired, "Send the version you edited (If-Match or version)")
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	slug := r.PathValue("slug")
	note, err := s.notes.Update(p.ID, slug, *body.Content, base, body.Force)
	if err != nil {
		return nil, noteError(err)
	}
	// A forced write can restore a deleted note or rewrite the base content; tell
	// other tabs even though the version matches what this client sent.
	if body.Force || note.Version != base {
		s.publishNote(p.ID, "notes.updated", response{"slug": note.Slug, "version": note.Version})
	}
	writeNote(w, http.StatusOK, note)
	return nil, nil
}

func (s *Server) renameNote(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Slug    string `json:"slug"`
		Version string `json:"version"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	old := r.PathValue("slug")
	note, err := s.notes.Rename(p.ID, old, strings.TrimSpace(body.Slug), noteBaseVersion(r, body.Version))
	if err != nil {
		return nil, noteError(err)
	}
	if note.Slug != old {
		s.publishNote(p.ID, "notes.updated", response{"slug": note.Slug, "old_slug": old, "version": note.Version})
	}
	writeNote(w, http.StatusOK, note)
	return nil, nil
}

func (s *Server) deleteNote(_ http.ResponseWriter, r *http.Request) (any, error) {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	slug := r.PathValue("slug")
	if err := s.notes.Delete(p.ID, slug, noteBaseVersion(r, r.URL.Query().Get("version"))); err != nil {
		return nil, noteError(err)
	}
	s.publishNote(p.ID, "notes.deleted", response{"slug": slug})
	return response{"ok": true}, nil
}
