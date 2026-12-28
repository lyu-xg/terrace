package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

func (s *Server) listMemory(_ http.ResponseWriter, r *http.Request) (any, error) {
	if query := strings.TrimSpace(r.URL.Query().Get("q")); query != "" {
		items, err := s.store.SearchMemory(projectID(r), query, 10)
		return response{"items": items}, err
	}
	items, err := s.store.ListMemory(projectID(r), "")
	return response{"items": items}, err
}

func (s *Server) upsertMemory(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Category string `json:"category"`
		Key      string `json:"key"`
		Content  string `json:"content"`
		model.MemoryPatch
	}
	body.Category = "notes"
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if strings.TrimSpace(body.Key) == "" || utf8.RuneCountInString(body.Key) > 160 || body.Content == "" {
		return nil, badRequest("A memory key of up to 160 characters and content are required")
	}
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	item, err := s.store.UpsertMemory(p.ID, body.Category, body.Key, body.Content, "", body.MemoryPatch)
	if err == nil {
		s.bus.Publish("memory.updated", response{"project_id": p.ID, "item": item})
	}
	return response{"item": item}, err
}

func (s *Server) deleteMemory(_ http.ResponseWriter, r *http.Request) (any, error) {
	pid, id := projectID(r), r.PathValue("item_id")
	ok, err := s.store.DeleteMemory(pid, id)
	if !ok && err == nil {
		err = notFound("Memory item not found")
	}
	if err == nil {
		s.bus.Publish("memory.deleted", response{"project_id": pid, "item_id": id})
	}
	return response{"ok": ok}, err
}

func (s *Server) listLibrary(_ http.ResponseWriter, r *http.Request) (any, error) {
	if query := strings.TrimSpace(r.URL.Query().Get("q")); query != "" {
		items, err := s.store.SearchLibrary(projectID(r), query, 8)
		return response{"items": items}, err
	}
	items, err := s.store.ListLibrary(projectID(r))
	return response{"items": items}, err
}

func (s *Server) libraryItem(r *http.Request) (*model.LibraryItem, error) {
	item, err := s.store.GetLibraryItem(projectID(r), r.PathValue("item_id"))
	return require(item, err, "Library item not found")
}

func (s *Server) getLibrary(_ http.ResponseWriter, r *http.Request) (any, error) {
	item, err := s.libraryItem(r)
	return response{"item": item}, err
}

func (s *Server) addLibraryNote(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Title    string   `json:"title"`
		Content  string   `json:"content"`
		Filename string   `json:"filename"`
		Tags     []string `json:"tags"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if strings.TrimSpace(body.Title) == "" || utf8.RuneCountInString(body.Title) > 200 || body.Content == "" {
		return nil, badRequest("A library title of up to 200 characters and content are required")
	}
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	if body.Filename == "" {
		body.Filename = strings.ReplaceAll(strings.ToLower(body.Title), " ", "-") + ".md"
	}
	item, err := s.store.AddLibraryItem(model.LibraryItem{
		ProjectID: p.ID, Title: body.Title, ContentText: body.Content,
		Kind: "note", MimeType: "text/markdown", Filename: body.Filename, Tags: body.Tags,
	})
	if err == nil {
		s.bus.Publish("library.updated", response{"project_id": p.ID, "item": item})
	}
	return response{"item": item}, err
}

func (s *Server) listUploads(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ListAttachments(p.ID, 100)
	return response{"uploads": items}, err
}

func decodedHeader(r *http.Request, name string) string {
	raw := r.Header.Get(name)
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return raw
	}
	return strings.ToValidUTF8(decoded, "�")
}

func uploadFilename(r *http.Request, fallback string) string {
	name := filepath.Base(strings.ReplaceAll(decodedHeader(r, "X-Filename"), "\\", "/"))
	name = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return -1
		}
		return c
	}, name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return fallback
	}
	return name
}

func projectStorage(base, id string) string {
	if base == "" || !filepath.IsLocal(id) || id == "." || filepath.Base(id) != id {
		return ""
	}
	root, err := canonicalPath(base)
	if err != nil {
		return ""
	}
	return filepath.Join(root, id)
}

const maxUploadBytes = 25 << 20

type stagedUpload struct {
	dir       *os.File
	file      *os.File
	name      string
	path      string
	size      int64
	mime      string
	image     bool
	video     bool
	persisted bool
}

func (u *stagedUpload) close() {
	u.file.Close()
	if !u.persisted {
		unix.Unlinkat(int(u.dir.Fd()), u.name, 0)
	}
	u.dir.Close()
}

func stageUpload(w http.ResponseWriter, r *http.Request, folder, displayName string, emptyOK bool) (*stagedUpload, error) {
	if r.ContentLength > maxUploadBytes {
		return nil, failure(http.StatusRequestEntityTooLarge, "File too large (max 25 MiB)")
	}
	u, err := newStagedUpload(folder, displayName)
	if err != nil {
		return nil, err
	}
	saved := false
	defer func() {
		if !saved {
			u.close()
		}
	}()
	body := http.MaxBytesReader(w, r.Body, maxUploadBytes)
	defer body.Close()
	u.size, err = io.Copy(u.file, body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return nil, failure(http.StatusRequestEntityTooLarge, "File too large (max 25 MiB)")
		}
		return nil, err
	}
	if u.size == 0 && !emptyOK {
		return nil, badRequest("Empty file upload")
	}
	var header [512]byte
	n, err := u.file.ReadAt(header[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var inline bool
	u.mime, inline = fileMIME(displayName, r.Header.Get("Content-Type"), header[:n], false)
	u.image = inline && safeImage(u.mime)
	u.video = inline && safeVideo(u.mime)
	saved = true
	return u, nil
}

type boundedOutput struct {
	buf bytes.Buffer
	max int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.buf.Write(p[:min(len(p), max(0, b.max-b.buf.Len()))])
	return len(p), nil
}

func extractPDF(ctx context.Context, file *os.File) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pdftotext", "-", "-")
	cmd.Stdin = io.NewSectionReader(file, 0, maxUploadBytes)
	cmd.WaitDelay = time.Second
	out := &boundedOutput{max: 2 << 20}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return "(PDF uploaded; text extraction unavailable)"
	}
	return strings.TrimSpace(strings.ToValidUTF8(out.buf.String(), ""))
}

func (u *stagedUpload) extracted(ctx context.Context, name string, library bool) (string, error) {
	if u.mime == "application/pdf" || strings.EqualFold(filepath.Ext(name), ".pdf") {
		return extractPDF(ctx, u.file), nil
	}
	if u.image {
		if library {
			return fmt.Sprintf("[Image file: %s (%s, %d bytes) at %s]", name, u.mime, u.size, u.path), nil
		}
		return "", nil
	}
	if u.video {
		if library {
			return fmt.Sprintf("[Binary file: %s (%s, %d bytes) at %s]", name, u.mime, u.size, u.path), nil
		}
		return "", nil
	}
	data, err := io.ReadAll(io.NewSectionReader(u.file, 0, u.size))
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(data[:min(len(data), 4096)], 0) >= 0 || !utf8.Valid(data) {
		if library {
			return fmt.Sprintf("[Binary file: %s (%s, %d bytes) at %s]", name, u.mime, u.size, u.path), nil
		}
		return "", nil
	}
	text := string(data)
	if !library && len(text) > 50000 {
		count := 0
		for index := range text {
			if count == 50000 {
				return text[:index], nil
			}
			count++
		}
	}
	return text, nil
}

func (s *Server) uploadAttachment(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(r.Header.Get("X-Thread-ID"))
	if tid != "" {
		if strings.HasPrefix(tid, "chat_") {
			return nil, notFound("Thread not found")
		}
		t, err := s.store.GetWorkspaceThread(tid)
		if err != nil {
			return nil, err
		}
		if t == nil || t.ProjectID != p.ID {
			return nil, badRequest("Thread does not belong to this project")
		}
	}
	name := uploadFilename(r, "upload.bin")
	u, err := stageUpload(w, r, projectStorage(s.cfg.UploadsDir, p.ID), name, false)
	if err != nil {
		return nil, err
	}
	defer u.close()
	extracted, err := u.extracted(r.Context(), name, false)
	if err != nil {
		return nil, err
	}
	a := model.Attachment{ProjectID: p.ID, ThreadID: tid, Filename: name, MimeType: u.mime,
		SizeBytes: u.size, FilePath: u.path, IsImage: u.image, ExtractedText: extracted}
	var item *model.LibraryItem
	var saved *model.Attachment
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	if err := u.checkLocation(); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("X-Save-To-Library"))) {
	case "true", "1", "yes":
		text := extracted
		if text == "" {
			text = fmt.Sprintf("[%s binary file, %d bytes]", u.mime, u.size)
		}
		saved, item, err = s.store.AddAttachmentWithLibrary(a, model.LibraryItem{
			Title: name, ContentText: text, Kind: "upload", Filename: name,
			MimeType: u.mime, SizeBytes: u.size, Tags: []string{"upload"},
		})
	default:
		saved, err = s.store.AddAttachment(a)
	}
	if err != nil {
		return nil, err
	}
	u.persisted = true
	if item != nil {
		s.bus.Publish("library.updated", response{"project_id": p.ID, "item": item})
	}
	return response{"attachment": struct {
		model.PublicAttachment
		ProjectID string `json:"project_id"`
		CreatedAt string `json:"created_at"`
	}{saved.Public(), saved.ProjectID, saved.CreatedAt}}, nil
}

func (u *stagedUpload) checkLocation() error {
	info, err := u.file.Stat()
	if err != nil {
		return err
	}
	if !samePath(u.path, info) {
		return conflict("Upload storage changed before the file was saved")
	}
	return nil
}

func (s *Server) uploadLibrary(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	name := uploadFilename(r, "upload.txt")
	u, err := stageUpload(w, r, projectStorage(s.cfg.LibraryDir, p.ID), name, true)
	if err != nil {
		return nil, err
	}
	defer u.close()
	extracted, err := u.extracted(r.Context(), name, true)
	if err != nil {
		return nil, err
	}
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	if err := u.checkLocation(); err != nil {
		return nil, err
	}
	item, err := s.store.AddLibraryItem(model.LibraryItem{
		ProjectID: p.ID, Title: strings.TrimSpace(decodedHeader(r, "X-Title")),
		Filename: name, MimeType: u.mime, SizeBytes: u.size, FilePath: u.path,
		Kind: "upload", ContentText: extracted, Tags: strings.Split(decodedHeader(r, "X-Tags"), ","),
	})
	if err != nil {
		return nil, err
	}
	u.persisted = true
	s.bus.Publish("library.updated", response{"project_id": p.ID, "item": item})
	return response{"item": item}, nil
}

func storedFilePath(path string, folders ...string) string {
	if path == "" {
		return ""
	}
	for _, folder := range folders {
		if folder == "" {
			continue
		}
		candidate := path
		if !filepath.IsAbs(candidate) {
			// The Python service could persist paths relative to its own
			// launch directory. Rebase only recognized project storage paths.
			parent := filepath.Dir(candidate)
			if filepath.Base(parent) != filepath.Base(folder) ||
				filepath.Base(filepath.Dir(parent)) != filepath.Base(filepath.Dir(folder)) {
				continue
			}
			candidate = filepath.Join(folder, filepath.Base(candidate))
		}
		resolved, err := canonicalPath(candidate)
		if err == nil && resolved != folder && inside(folder, resolved) &&
			(filepath.IsAbs(path) || resolved == candidate) {
			return resolved
		}
	}
	return ""
}

func (s *Server) downloadAttachment(w http.ResponseWriter, r *http.Request) (any, error) {
	pid := projectID(r)
	a, err := s.store.GetAttachment(pid, r.PathValue("attachment_id"))
	a, err = require(a, err, "Attachment not found")
	if err != nil {
		return nil, err
	}
	path := storedFilePath(a.FilePath, projectStorage(s.cfg.UploadsDir, pid))
	if path == "" {
		return nil, notFound("Uploaded file missing on disk")
	}
	file, info, err := openRegular(path)
	if err != nil {
		return nil, fileAccessError(err)
	}
	defer file.Close()
	download := r.URL.Query().Get("download")
	return nil, serveSafeFile(w, r, file, info, a.Filename, a.MimeType, download != "" && download != "0", false)
}

func (s *Server) downloadLibrary(w http.ResponseWriter, r *http.Request) (any, error) {
	item, err := s.libraryItem(r)
	if err != nil {
		return nil, err
	}
	name := item.Filename
	if path := storedFilePath(item.FilePath, projectStorage(s.cfg.LibraryDir, item.ProjectID), projectStorage(s.cfg.UploadsDir, item.ProjectID)); path != "" {
		file, info, err := openRegular(path)
		if err == nil {
			defer file.Close()
			if name == "" {
				name = item.Title + ".bin"
			}
			inlineParam := r.URL.Query().Get("inline")
			inline := inlineParam != "" && inlineParam != "0"
			return nil, serveSafeFile(w, r, file, info, name, item.MimeType, !inline, item.Kind == "evidence")
		}
	}
	// Evidence indexes only a prefix or caption. It cannot replace the original.
	if item.Kind == "evidence" {
		return nil, notFound("Evidence file missing on disk")
	}
	if name == "" {
		name = item.Title + ".md"
	}
	setFileHeaders(w, "attachment", name, "application/octet-stream")
	io.WriteString(w, item.ContentText)
	return nil, nil
}

func (s *Server) deleteAttachment(_ http.ResponseWriter, r *http.Request) (any, error) {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	pid := projectID(r)
	a, err := s.store.DeleteAttachment(pid, r.PathValue("attachment_id"))
	a, err = require(a, err, "Attachment not found")
	if err != nil {
		return nil, err
	}
	s.cleanupDeletedMedia(pid, "attachment", a.ID, a.FilePath)
	return response{"ok": true}, nil
}

func (s *Server) deleteLibrary(_ http.ResponseWriter, r *http.Request) (any, error) {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	pid, id := projectID(r), r.PathValue("item_id")
	item, err := s.store.DeleteLibraryItem(pid, id)
	item, err = require(item, err, "Library item not found")
	if err != nil {
		return nil, err
	}
	s.bus.Publish("library.deleted", response{"project_id": pid, "item_id": id})
	s.cleanupDeletedMedia(pid, "library item", item.ID, item.FilePath)
	return response{"ok": true}, nil
}

func (s *Server) cleanupDeletedMedia(project, kind, id, filename string) {
	if err := s.removeUnreferenced(project, filename); err != nil {
		slog.Warn("clean up file after media record deletion", "project_id", project,
			"kind", kind, "record_id", id, "error", err)
	}
}

func (s *Server) removeUnreferenced(project, filename string) error {
	uploadsDir := projectStorage(s.cfg.UploadsDir, project)
	libraryDir := projectStorage(s.cfg.LibraryDir, project)
	path := storedFilePath(filename, uploadsDir, libraryDir)
	if path == "" {
		return nil
	}
	// Do not unlink the target of a stored symlink. Legacy rows may use an
	// alias of the configured data directory, but the basename must be real.
	if filepath.IsAbs(filename) && filename != path {
		return nil
	}
	referenced, err := s.store.IsFileReferenced(project, path)
	if err != nil || referenced {
		return err
	}
	// Older rows can resolve to the same stored file through a different path.
	attachments, err := s.store.ListAttachments(project, -1)
	if err != nil {
		return fmt.Errorf("check remaining attachment references: %w", err)
	}
	for _, attachment := range attachments {
		if storedFilePath(attachment.FilePath, uploadsDir) == path {
			return nil
		}
	}
	library, err := s.store.ListLibrary(project)
	if err != nil {
		return fmt.Errorf("check remaining library references: %w", err)
	}
	for _, item := range library {
		if storedFilePath(item.FilePath, libraryDir, uploadsDir) == path {
			return nil
		}
	}
	dir, _, err := openDirectory(filepath.Dir(path), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	err = unix.Unlinkat(int(dir.Fd()), filepath.Base(path), 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func newStagedUpload(folder, displayName string) (*stagedUpload, error) {
	if folder == "" {
		return nil, badRequest("Invalid project storage path")
	}
	parent, _, err := openDirectory(filepath.Dir(folder), false)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	name := filepath.Base(folder)
	if err := unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), folder)
	ext := strings.ToLower(filepath.Ext(displayName))
	if len(ext) > 20 || strings.IndexFunc(ext, func(r rune) bool { return r != '.' && !unicode.IsLetter(r) && !unicode.IsNumber(r) }) >= 0 {
		ext = ""
	}
	name = strings.ToLower(rand.Text()) + ext
	fileFD, err := unix.Openat(fd, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		dir.Close()
		return nil, err
	}
	u := &stagedUpload{dir: dir, file: os.NewFile(uintptr(fileFD), name), name: name, path: filepath.Join(folder, name)}
	return u, nil
}
