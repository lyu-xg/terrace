// Package notes stores each project's Markdown notes as plain files under
// <data>/notes/<project_id>/<slug>.md. Every access goes through os.Root, names
// come from a strict slug allow-list, and symlinks are never followed.
package notes

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxBytes caps a single note.
	MaxBytes = 1 << 20
	// MaxNotes caps the notes in one project.
	MaxNotes = 2000
	// MaxSlugLength caps a slug, which is also the file name without ".md".
	MaxSlugLength = 64

	extension    = ".md"
	openAttempts = 8
	listPeekSize = 16 << 10
	maxTitle     = 200
	maxPreview   = 160
)

var (
	ErrUnavailable    = errors.New("note storage is unavailable")
	ErrNotFound       = errors.New("note not found")
	ErrExists         = errors.New("a note with this name already exists")
	ErrInvalidSlug    = fmt.Errorf("note names use 1-%d lowercase letters, digits and single hyphens", MaxSlugLength)
	ErrInvalidProject = errors.New("invalid project ID for note storage")
	ErrTooLarge       = fmt.Errorf("note is too large (max %d KiB)", MaxBytes>>10)
	ErrInvalidContent = errors.New("note content must be UTF-8 text without NUL bytes")
	ErrTooMany        = fmt.Errorf("a project can hold at most %d notes", MaxNotes)
	ErrBusy           = errors.New("note changed repeatedly while it was read; retry")
	errNotRegular     = errors.New("note is not a regular file")
)

// ConflictError reports that the note changed since the caller read it.
// Current is nil when the note was deleted.
type ConflictError struct{ Current *Note }

func (e *ConflictError) Error() string {
	if e.Current == nil {
		return "note was deleted"
	}
	return "note changed since it was loaded"
}

// Note is one Markdown note. Content is set only when a single note is read.
type Note struct {
	Slug      string  `json:"slug"`
	Title     string  `json:"title"`
	Version   string  `json:"version,omitempty"`
	SizeBytes int64   `json:"size_bytes"`
	UpdatedAt string  `json:"updated_at"`
	Preview   string  `json:"preview,omitempty"`
	Content   *string `json:"content,omitempty"`

	modTime time.Time
}

// Store serializes writes; readers see atomically replaced files.
type Store struct {
	dir string
	mu  sync.Mutex
}

func New(dir string) *Store { return &Store{dir: dir} }

// Dir returns the notes root directory.
func (s *Store) Dir() string { return s.dir }

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// ValidSlug reports whether slug is an allowed note name.
func ValidSlug(slug string) bool {
	return len(slug) <= MaxSlugLength && slugPattern.MatchString(slug)
}

// Slugify derives an ASCII slug from a title. It returns "" when the title has
// no ASCII letters or digits, for example a Chinese title.
func Slugify(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		} else {
			dash = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// Version is the content hash that clients send back as their base version.
func Version(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:16])
}

var listMarker = regexp.MustCompile(`^(?:[-*+]|\d+[.)]|>)\s+(?:\[[ xX]\]\s+)?`)

var headingPattern = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.+?)(?:[ \t]+#+)?[ \t]*$`)

// Title returns the text of the first ATX heading outside a code fence, or slug.
func Title(content, slug string) string {
	fence := ""
	for line := range strings.Lines(content) {
		line = strings.TrimRight(line, "\r\n")
		trimmed := strings.TrimLeft(line, " ")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		if m := headingPattern.FindStringSubmatch(line); m != nil {
			if title := clip(strings.TrimSpace(m[1]), maxTitle); title != "" {
				return title
			}
		}
	}
	return slug
}

func preview(content string) string {
	var parts []string
	size := 0
	for line := range strings.Lines(content) {
		line = strings.TrimSpace(line)
		if line == "" || headingPattern.MatchString(line) || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			continue
		}
		parts = append(parts, listMarker.ReplaceAllString(line, ""))
		if size += len(line); size > maxPreview*4 {
			break
		}
	}
	return clip(strings.Join(parts, " "), maxPreview)
}

func clip(text string, runes int) string {
	if utf8.RuneCountInString(text) <= runes {
		return text
	}
	r := []rune(text)
	return strings.TrimSpace(string(r[:runes])) + "…"
}

func validContent(content string) error {
	if len(content) > MaxBytes {
		return ErrTooLarge
	}
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return ErrInvalidContent
	}
	return nil
}

func validProject(projectID string) bool {
	return projectID != "" && projectID != "." && projectID != ".." && filepath.IsLocal(projectID) &&
		!strings.ContainsAny(projectID, "/\\\x00") && !strings.HasPrefix(projectID, ".")
}

// projectRoot opens <dir>/<project>. With create unset, a missing directory
// returns (nil, nil).
func (s *Store) projectRoot(projectID string, create bool) (*os.Root, error) {
	if s == nil || s.dir == "" {
		return nil, ErrUnavailable
	}
	if !validProject(projectID) {
		return nil, ErrInvalidProject
	}
	if create {
		if err := os.MkdirAll(s.dir, 0700); err != nil {
			return nil, err
		}
	}
	base, err := os.OpenRoot(s.dir)
	if errors.Is(err, os.ErrNotExist) && !create {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer base.Close()
	if create {
		if err := base.Mkdir(projectID, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := base.Lstat(projectID)
	if errors.Is(err, os.ErrNotExist) && !create {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("project note storage must be a directory")
	}
	root, err := base.OpenRoot(projectID)
	if err != nil {
		return nil, err
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, errors.New("project note directory changed while opening")
	}
	return root, nil
}

func fileName(slug string) string { return slug + extension }

// openNote opens slug only if it is a regular file. os.Root follows symlinks
// that stay inside the root, so the opened file must be the entry Lstat saw. A
// save replaces the file atomically, which can swap the entry between Lstat and
// open; a regular file that differs from the Lstat result is retried a few times
// before the read is reported as busy. Symlinks and FIFOs are never opened as notes.
func openNote(root *os.Root, slug string) (*os.File, os.FileInfo, error) {
	name := fileName(slug)
	for attempt := 0; attempt < openAttempts; attempt++ {
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		if err != nil {
			return nil, nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, errNotRegular
		}
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if errors.Is(err, os.ErrNotExist) {
			// Renamed or deleted between Lstat and open; look again.
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		opened, err := f.Stat()
		switch {
		case err != nil:
			f.Close()
			return nil, nil, err
		case !opened.Mode().IsRegular():
			f.Close()
			return nil, nil, errNotRegular
		case os.SameFile(info, opened):
			return f, opened, nil
		}
		f.Close()
	}
	return nil, nil, ErrBusy
}

// peek reads the first limit bytes of a note for listing.
func peek(root *os.Root, slug string, limit int64) (*Note, string, error) {
	f, info, err := openNote(root, slug)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, "", err
	}
	content := strings.ToValidUTF8(string(data), "\uFFFD")
	return &Note{
		Slug:      slug,
		Title:     Title(content, slug),
		SizeBytes: info.Size(),
		UpdatedAt: info.ModTime().UTC().Format(time.RFC3339Nano),
		modTime:   info.ModTime(),
	}, content, nil
}

// List returns the project's notes, most recently edited first. A non-empty
// query keeps notes whose title, name or content contains it, ignoring case.
func (s *Store) List(projectID, query string) ([]Note, error) {
	root, err := s.projectRoot(projectID, false)
	if err != nil || root == nil {
		return []Note{}, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return nil, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	limit := int64(listPeekSize)
	if query != "" {
		limit = MaxBytes
	}
	notes := make([]Note, 0, len(entries))
	for _, entry := range entries {
		slug, ok := strings.CutSuffix(entry.Name(), extension)
		if !ok || !ValidSlug(slug) || !entry.Type().IsRegular() {
			continue
		}
		note, content, err := peek(root, slug, limit)
		if errors.Is(err, ErrNotFound) || errors.Is(err, errNotRegular) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if query != "" && !strings.Contains(strings.ToLower(note.Title+"\n"+slug+"\n"+content), query) {
			continue
		}
		note.Preview = preview(content)
		notes = append(notes, *note)
	}
	slices.SortStableFunc(notes, func(a, b Note) int {
		if c := b.modTime.Compare(a.modTime); c != 0 {
			return c
		}
		return strings.Compare(a.Slug, b.Slug)
	})
	// Files copied in by hand can exceed the cap; keep the newest.
	return notes[:min(len(notes), MaxNotes)], nil
}

// Get reads one note with its content and version.
func (s *Store) Get(projectID, slug string) (*Note, error) {
	if !ValidSlug(slug) {
		return nil, ErrNotFound
	}
	root, err := s.projectRoot(projectID, false)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, ErrNotFound
	}
	defer root.Close()
	return get(root, slug)
}

func get(root *os.Root, slug string) (*Note, error) {
	f, info, err := openNote(root, slug)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info.Size() > MaxBytes {
		return nil, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxBytes {
		return nil, ErrTooLarge
	}
	content := strings.ToValidUTF8(string(data), "�")
	return &Note{
		Slug:      slug,
		Title:     Title(content, slug),
		Version:   Version(content),
		SizeBytes: int64(len(data)),
		UpdatedAt: info.ModTime().UTC().Format(time.RFC3339Nano),
		Content:   &content,
	}, nil
}

// Create writes a new note. An empty slug is derived from the first heading or
// title and made unique; an explicit slug that exists returns ErrExists.
func (s *Store) Create(projectID, slug, title, content string) (*Note, error) {
	if err := validContent(content); err != nil {
		return nil, err
	}
	explicit := slug != ""
	if explicit && !ValidSlug(slug) {
		return nil, ErrInvalidSlug
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.projectRoot(projectID, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	count, err := countNotes(root)
	if err != nil {
		return nil, err
	}
	if count >= MaxNotes {
		return nil, ErrTooMany
	}
	if !explicit {
		base := Slugify(title)
		if base == "" {
			base = Slugify(Title(content, ""))
		}
		if base == "" {
			base = "note"
		}
		for i := 1; ; i++ {
			candidate := base
			if i > 1 {
				suffix := fmt.Sprintf("-%d", i)
				candidate = strings.TrimRight(base[:min(len(base), MaxSlugLength-len(suffix))], "-") + suffix
			}
			if _, err := root.Lstat(fileName(candidate)); errors.Is(err, os.ErrNotExist) {
				slug = candidate
				break
			}
			if i > MaxNotes {
				return nil, ErrTooMany
			}
		}
	}
	if err := writeFile(root, slug, content, true); err != nil {
		return nil, err
	}
	return get(root, slug)
}

func countNotes(root *os.Root) (int, error) {
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	count := 0
	for _, name := range names {
		if slug, ok := strings.CutSuffix(name, extension); ok && ValidSlug(slug) {
			count++
		}
	}
	return count, err
}

// Update replaces a note's content if baseVersion still matches, or always when
// force is set. Force also recreates a deleted note.
func (s *Store) Update(projectID, slug, content, baseVersion string, force bool) (*Note, error) {
	if !ValidSlug(slug) {
		return nil, ErrNotFound
	}
	if err := validContent(content); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.projectRoot(projectID, force)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, &ConflictError{}
	}
	defer root.Close()
	current, err := get(root, slug)
	switch {
	case errors.Is(err, ErrNotFound):
		if !force {
			return nil, &ConflictError{}
		}
		count, err := countNotes(root)
		if err != nil {
			return nil, err
		}
		if count >= MaxNotes {
			return nil, ErrTooMany
		}
		if err := writeFile(root, slug, content, true); err != nil {
			return nil, err
		}
		return get(root, slug)
	case errors.Is(err, ErrTooLarge) && force:
	case err != nil:
		return nil, err
	case !force && current.Version != baseVersion:
		return nil, &ConflictError{Current: current}
	case *current.Content == content:
		return current, nil
	}
	if err := writeFile(root, slug, content, false); err != nil {
		return nil, err
	}
	return get(root, slug)
}

// Rename moves a note to a new slug without overwriting another note.
func (s *Store) Rename(projectID, slug, newSlug, baseVersion string) (*Note, error) {
	if !ValidSlug(slug) {
		return nil, ErrNotFound
	}
	if !ValidSlug(newSlug) {
		return nil, ErrInvalidSlug
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.projectRoot(projectID, false)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, ErrNotFound
	}
	defer root.Close()
	current, err := get(root, slug)
	if err != nil {
		return nil, err
	}
	if baseVersion != "" && current.Version != baseVersion {
		return nil, &ConflictError{Current: current}
	}
	if newSlug == slug {
		return current, nil
	}
	// Link refuses an existing destination, unlike rename.
	if err := root.Link(fileName(slug), fileName(newSlug)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, ErrExists
		}
		return nil, err
	}
	if err := root.Remove(fileName(slug)); err != nil {
		_ = root.Remove(fileName(newSlug))
		return nil, err
	}
	return get(root, newSlug)
}

// Delete removes a note. A non-empty baseVersion must match the current one.
func (s *Store) Delete(projectID, slug, baseVersion string) error {
	if !ValidSlug(slug) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.projectRoot(projectID, false)
	if err != nil {
		return err
	}
	if root == nil {
		return ErrNotFound
	}
	defer root.Close()
	info, err := root.Lstat(fileName(slug))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errNotRegular
	}
	if baseVersion != "" {
		current, err := get(root, slug)
		if err != nil && !errors.Is(err, ErrTooLarge) {
			return err
		}
		if current != nil && current.Version != baseVersion {
			return &ConflictError{Current: current}
		}
	}
	return root.Remove(fileName(slug))
}

// writeFile publishes content atomically: a private temporary file is linked
// into place for a new note and renamed over an existing one.
func writeFile(root *os.Root, slug, content string, create bool) error {
	temp := ".tmp-" + rand.Text()
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	_, writeErr := io.WriteString(f, content)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if create {
		if err := root.Link(temp, fileName(slug)); err != nil {
			if errors.Is(err, os.ErrExist) {
				return ErrExists
			}
			return err
		}
		return nil
	}
	if info, err := root.Lstat(fileName(slug)); err == nil && !info.Mode().IsRegular() {
		return errNotRegular
	}
	return root.Rename(temp, fileName(slug))
}

// IsNotRegular reports whether err means a note name points at a symlink or
// another non-regular file.
func IsNotRegular(err error) bool { return errors.Is(err, errNotRegular) }
