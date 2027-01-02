package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/bits"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/config"
	"golang.org/x/sys/unix"
)

const (
	maxTextBytes   = 2 << 20
	maxFileEntries = 200
	// Word documents render in the browser. The cap matches the upload limit.
	maxDocxPreviewBytes    = 25 << 20
	maxModel3DPreviewBytes = 50 << 20
)

// zipLocalHeader starts every ZIP archive, including Office Open XML files.
var zipLocalHeader = []byte("PK\x03\x04")

type fileLocation struct {
	path, relative, anchor string
	outside                bool
}

var lineAnchor = regexp.MustCompile(`(?i)^L?[0-9]+(?:-L?[0-9]+)?$`)

func (s *Server) resolveFile(r *http.Request, raw, selectedThread string, forPreview, allowAlias bool) (fileLocation, error) {
	var location fileLocation
	if strings.HasPrefix(selectedThread, "chat_") {
		return location, notFound("Thread not found")
	}
	p, err := s.project(r)
	if err != nil {
		return location, err
	}
	if raw == "" || strings.ContainsRune(raw, 0) {
		return location, badRequest("Enter a file path")
	}

	threads, err := s.store.ListThreads(p.ID)
	if err != nil {
		return location, err
	}
	repos, err := s.store.ListProjectRepos(p.ID)
	if err != nil {
		return location, err
	}
	var roots []string
	addRoot := func(path string) string {
		if !filepath.IsAbs(path) {
			return ""
		}
		resolved, err := canonicalPath(path)
		if err != nil || resolved != filepath.Clean(path) {
			return ""
		}
		if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
			return ""
		}
		if !slices.Contains(roots, resolved) {
			roots = append(roots, resolved)
		}
		return resolved
	}
	base := addRoot(p.WorkspacePath)
	boundPaths := make(map[string]string, len(repos))
	for _, repo := range repos {
		addRoot(repo.Path)
		boundPaths[repo.ID] = repo.Path
	}
	foundThread := selectedThread == ""
	for _, t := range threads {
		if t.WorkspaceMode == "worktree" {
			addRoot(t.CheckoutPath)
		}
		root := ""
		if t.WorkspaceMode != "shared" || t.RepoPath == "" || boundPaths[value(t.RepoID)] == t.RepoPath {
			root = addRoot(t.Workdir)
		}
		if t.ID == selectedThread {
			foundThread = true
			base = root
		}
	}
	if !foundThread {
		return location, notFound("Thread not found in project")
	}
	for _, dir := range p.ExtraDirs {
		if !filepath.IsAbs(dir) {
			dir, _ = filepath.Abs(expandHome(dir))
		}
		addRoot(dir)
	}
	for _, dir := range []string{s.cfg.UploadsDir, s.cfg.LibraryDir} {
		if storage := projectStorage(dir, p.ID); storage != "" {
			addRoot(storage)
		}
	}
	if base == "" && selectedThread == "" && len(roots) > 0 {
		base = roots[0]
	}

	path := raw
	if rest, ok := strings.CutPrefix(path, "file://"); ok {
		path = rest
		if forPreview {
			if name, fragment, ok := splitLineAnchor(path); ok {
				path, location.anchor = name, fragment
			}
		}
		if decoded, err := url.PathUnescape(path); err == nil {
			path = decoded
		}
		forPreview = false
	}
	makeAbsolute := func(path string) (string, error) {
		path = expandHome(path)
		if filepath.IsAbs(path) {
			return path, nil
		}
		if base == "" {
			if selectedThread != "" {
				return "", notFound("Thread workspace is unavailable")
			}
			return "", forbidden("No accessible project workspace for a relative path")
		}
		return joinUnclean(base, path), nil
	}
	isAbsInput := filepath.IsAbs(expandHome(path))
	absolute, err := makeAbsolute(path)
	if err != nil {
		return location, err
	}
	canAlias := allowAlias && isAbsInput && len(s.cfg.PathAliases) > 0
	if forPreview {
		if name, fragment, ok := splitLineAnchor(path); ok {
			if _, err := os.Lstat(absolute); errors.Is(err, os.ErrNotExist) || (canAlias && errors.Is(err, unix.ENOTDIR)) {
				nameAbs, nameErr := makeAbsolute(name)
				if nameErr != nil {
					return location, nameErr
				}
				aliasedLiteralExists := false
				if canAlias {
					if _, origNameErr := os.Lstat(nameAbs); errors.Is(origNameErr, os.ErrNotExist) || errors.Is(origNameErr, unix.ENOTDIR) {
						if mapped, ok := mapPathAlias(s.cfg.PathAliases, absolute); ok {
							if _, statErr := os.Lstat(mapped); !errors.Is(statErr, os.ErrNotExist) && !errors.Is(statErr, unix.ENOTDIR) {
								aliasedLiteralExists = true
							}
						}
					}
				}
				if !aliasedLiteralExists {
					location.anchor = fragment
					absolute = nameAbs
				}
			}
		}
	}
	resolved, err := canonicalPath(absolute)
	missingOriginal := false
	if err != nil {
		if canAlias && errors.Is(err, unix.ENOTDIR) {
			missingOriginal = true
		} else {
			return location, canonicalPathError(err)
		}
	} else if canAlias {
		if _, statErr := os.Lstat(resolved); errors.Is(statErr, os.ErrNotExist) {
			missingOriginal = true
		}
	}
	if missingOriginal {
		if mapped, ok := mapPathAlias(s.cfg.PathAliases, absolute); ok {
			resolved, err = canonicalPath(mapped)
			if err != nil {
				return location, canonicalPathError(err)
			}
		} else if err != nil {
			return location, canonicalPathError(err)
		}
	}
	location.path = resolved

	// A host-wide file scope must not expose Chat's credentials or uploads
	// through an unrelated workspace, even via a symlink.
	if privateChatPath(s.cfg.DataDir, location.path) {
		return location, notFound("File not found")
	}
	location.relative = filepath.Base(location.path)
	location.outside = true
	for _, root := range roots {
		if inside(root, location.path) {
			location.relative, _ = filepath.Rel(root, location.path)
			location.outside = false
			break
		}
	}
	if !location.outside || s.cfg.FileScope == "host" {
		return location, nil
	}
	if s.cfg.FileScope == "home" {
		for _, root := range []string{s.cfg.WorkspaceScanRoot, "/tmp"} {
			if root == "" {
				continue
			}
			if resolved, err := canonicalPath(root); err == nil && inside(resolved, location.path) {
				return location, nil
			}
		}
	}
	return location, forbidden("Path is outside the allowed file scope")
}

func canonicalPathError(err error) error {
	if errors.Is(err, errDanglingSymlink) || errors.Is(err, unix.ENOTDIR) {
		return notFound("File not found")
	}
	if errors.Is(err, os.ErrPermission) {
		return forbidden("Path is not accessible")
	}
	return badRequest("Invalid file path")
}

// mapPathAlias rewrites an absolute path using the longest matching directory
// prefix alias. Inputs are cleaned first so ".." segments cannot bypass the
// prefix boundary.
func mapPathAlias(aliases []config.PathAlias, absolute string) (string, bool) {
	clean := filepath.Clean(absolute)
	if !filepath.IsAbs(clean) {
		return "", false
	}
	var best config.PathAlias
	matched := false
	for _, alias := range aliases {
		from := filepath.Clean(alias.From)
		to := filepath.Clean(alias.To)
		if !filepath.IsAbs(from) || !filepath.IsAbs(to) || from == "/" || from == to {
			continue
		}
		if clean == from || strings.HasPrefix(clean, from+"/") {
			if !matched || len(from) > len(best.From) || (len(from) == len(best.From) && from < best.From) {
				best = config.PathAlias{From: from, To: to}
				matched = true
			}
		}
	}
	if !matched {
		return "", false
	}
	if clean == best.From {
		return best.To, true
	}
	return filepath.Join(best.To, clean[len(best.From)+1:]), true
}

// Workspace roots grant access to their descendants. Resolve both sides,
// including missing creation tails, before checking either direction.
func privateChatPath(data, path string) bool {
	if data == "" {
		return true
	}
	data, err := canonicalPath(data)
	if err != nil {
		return true
	}
	path, err = canonicalPath(path)
	if err != nil || inside(path, data) {
		return true
	}
	sandbox, err := canonicalPath(filepath.Join(data, "chat-sandbox"))
	if err != nil || inside(sandbox, path) || inside(path, sandbox) {
		return true
	}
	uploads, err := canonicalPath(filepath.Join(data, "uploads"))
	if err != nil || inside(path, uploads) {
		return true
	}
	rel, err := filepath.Rel(uploads, path)
	if err != nil || strings.HasPrefix(rel, "chat_") {
		return true
	}
	return filepath.Dir(path) == data && strings.HasPrefix(filepath.Base(path), "projects.db")
}

func splitLineAnchor(path string) (string, string, bool) {
	index := strings.LastIndexByte(path, '#')
	if index >= 0 && lineAnchor.MatchString(path[index+1:]) {
		return path[:index], path[index+1:], true
	}
	return path, "", false
}

var errNotRegular = errors.New("not a regular file")

func openRegular(path string) (*os.File, os.FileInfo, error) {
	dir, _, err := openDirectoryHandle(filepath.Dir(path), false, false)
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	return openRegularAt(dir, filepath.Base(path))
}

func fileAccessError(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.ELOOP), errors.Is(err, errNotRegular):
		return notFound("File or directory not found")
	case errors.Is(err, os.ErrPermission):
		return forbidden("Path is not accessible")
	default:
		return err
	}
}

type fileMetadata struct {
	Name             string  `json:"name"`
	Path             string  `json:"path"`
	RelPath          string  `json:"rel_path"`
	LineAnchor       string  `json:"line_anchor"`
	SizeBytes        int64   `json:"size_bytes"`
	MimeType         string  `json:"mime_type"`
	PreviewKind      string  `json:"preview_kind"`
	ContentText      *string `json:"content_text"`
	Truncated        bool    `json:"truncated"`
	RawURL           string  `json:"raw_url"`
	DownloadURL      string  `json:"download_url"`
	Editable         bool    `json:"editable"`
	OutsideWorkspace bool    `json:"outside_workspace"`
	MtimeNS          int64   `json:"mtime_ns"`
	SHA256           string  `json:"sha256"`
}

func (s *Server) fileInfo(_ http.ResponseWriter, r *http.Request) (any, error) {
	query := r.URL.Query()
	location, err := s.resolveFile(r, query.Get("path"), query.Get("thread_id"), query.Get("literal") != "1", true)
	if err != nil {
		return nil, err
	}
	file, info, err := openRegular(location.path)
	if err != nil {
		var api *apiError
		accessErr := fileAccessError(err)
		if errors.As(accessErr, &api) && api.status == http.StatusNotFound {
			api.fields = response{"outside_workspace": location.outside}
		}
		return nil, accessErr
	}
	defer file.Close()
	result, err := inspectFile(r.Context(), file, info, location)
	if err != nil {
		return nil, err
	}
	params := url.Values{"path": {location.path}, "literal": {"1"}}
	if thread := query.Get("thread_id"); thread != "" {
		params.Set("thread_id", thread)
	}
	result.RawURL = "/api/projects/" + url.PathEscape(projectID(r)) + "/files/raw?" + params.Encode()
	result.DownloadURL = result.RawURL + "&download=1"
	return result, nil
}

func inspectFile(ctx context.Context, file *os.File, info os.FileInfo, location fileLocation) (fileMetadata, error) {
	meta := fileMetadata{
		Name: filepath.Base(location.path), Path: location.path, RelPath: location.relative, LineAnchor: location.anchor,
		SizeBytes: info.Size(), MtimeNS: info.ModTime().UnixNano(), OutsideWorkspace: location.outside,
		PreviewKind: "binary",
	}
	var prefix [512]byte
	n, err := file.ReadAt(prefix[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return meta, err
	}
	var inline bool
	meta.MimeType, inline = fileMIME(meta.Name, "", prefix[:n], true)
	// Models are read-only. Avoid hashing large assets or exposing malformed
	// and oversized files as editable text (including ASCII STL and OBJ).
	if modelMIMETypes[strings.ToLower(filepath.Ext(meta.Name))] != "" {
		if isModel3DPreview(meta.Name, prefix[:n], info.Size()) {
			meta.PreviewKind = "model3d"
		}
		return meta, nil
	}
	if inline && strings.HasPrefix(meta.MimeType, "video/") {
		// Video previews only need metadata. The raw route streams the bytes.
		meta.PreviewKind = "video"
		return meta, nil
	}
	head, err := io.ReadAll(io.LimitReader(file, maxTextBytes+1))
	if err != nil {
		return meta, err
	}
	hash := sha256.New()
	hash.Write(head)
	if _, err := io.Copy(hash, contextReader{ctx: ctx, reader: file}); err != nil {
		return meta, err
	}
	after, err := file.Stat()
	if err != nil {
		return meta, err
	}
	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return meta, conflict("File changed while reading; reload and retry")
	}
	meta.SHA256 = hex.EncodeToString(hash.Sum(nil))
	switch {
	case isDocxPreview(meta.Name, prefix[:n], info.Size()):
		meta.PreviewKind = "docx"
	case inline && meta.MimeType == "application/pdf":
		meta.PreviewKind = "pdf"
	case inline && safeImage(meta.MimeType):
		meta.PreviewKind = "image"
	case !bytes.Contains(head, []byte{0}):
		meta.Truncated = len(head) > maxTextBytes
		if meta.Truncated {
			head = head[:maxTextBytes]
		}
		valid := utf8.Valid(head)
		// A bounded preview can end in the middle of one multibyte rune.
		if meta.Truncated && !valid {
			for n := 1; n < utf8.UTFMax && !valid; n++ {
				if utf8.Valid(head[:len(head)-n]) {
					head, valid = head[:len(head)-n], true
				}
			}
		}
		ext := strings.ToLower(filepath.Ext(meta.Name))
		if valid || strings.HasPrefix(meta.MimeType, "text/") || ext == ".md" || ext == ".markdown" {
			text := strings.ToValidUTF8(string(head), "�")
			meta.ContentText = &text
			meta.Editable = valid && !meta.Truncated
			meta.PreviewKind = "text"
			if ext == ".md" || ext == ".markdown" {
				meta.PreviewKind = "markdown"
			}
		} else {
			meta.Truncated = false
		}
	}
	return meta, nil
}

var modelMIMETypes = map[string]string{
	".glb": "model/gltf-binary",
	".stl": "model/stl",
	".3mf": "model/3mf",
	".obj": "model/obj",
}

// Sniff only the metadata prefix. The browser validates the model on demand.
func isModel3DPreview(name string, head []byte, size int64) bool {
	if size <= 0 || size > maxModel3DPreviewBytes || len(head) == 0 {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".glb":
		return bytes.HasPrefix(head, []byte("glTF"))
	case ".3mf":
		return bytes.HasPrefix(head, zipLocalHeader)
	case ".stl":
		if len(head) >= 84 {
			triangles := int64(binary.LittleEndian.Uint32(head[80:84]))
			if triangles > 0 && 84+50*triangles == size {
				return true
			}
		}
		if !bytes.HasPrefix(bytes.TrimSpace(head), []byte("solid")) {
			return false
		}
		fallthrough
	case ".obj":
		if bytes.IndexByte(head, 0) >= 0 {
			return false
		}
		// A 512-byte prefix can split a valid UTF-8 character.
		if int64(len(head)) < size {
			i := len(head) - 1
			for i > 0 && !utf8.RuneStart(head[i]) {
				i--
			}
			if !utf8.FullRune(head[i:]) {
				head = head[:i]
			}
		}
		return utf8.Valid(head)
	}
	return false
}

// isDocxPreview reports whether the browser should try to render a Word
// document. The client parses the archive and falls back to a download.
func isDocxPreview(name string, head []byte, size int64) bool {
	return strings.EqualFold(filepath.Ext(name), ".docx") && bytes.HasPrefix(head, zipLocalHeader) && size <= maxDocxPreviewBytes
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func (s *Server) fileRaw(w http.ResponseWriter, r *http.Request) (any, error) {
	query := r.URL.Query()
	location, err := s.resolveFile(r, query.Get("path"), query.Get("thread_id"), query.Get("literal") != "1", true)
	if err != nil {
		return nil, err
	}
	f, info, err := openRegular(location.path)
	if err != nil {
		return nil, fileAccessError(err)
	}
	defer f.Close()
	download := query.Get("download")
	return nil, serveSafeFile(w, r, f, info, filepath.Base(location.path), "", download != "" && download != "0", true)
}

func (s *Server) writeFile(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Path            string       `json:"path"`
		Content         *string      `json:"content"`
		ThreadID        string       `json:"thread_id"`
		ExpectedMtimeNS *json.Number `json:"expected_mtime_ns"`
		ExpectedSHA256  *string      `json:"expected_sha256"`
		Force           bool         `json:"force"`
		Create          bool         `json:"create"`
	}
	// A JSON string can use six bytes to encode each decoded ASCII byte.
	if err := decodeBody(w, r, &body, 6*maxTextBytes+jsonLimit, false); err != nil {
		return nil, err
	}
	var expectedMtimeNS int64
	if body.ExpectedMtimeNS != nil {
		var err error
		expectedMtimeNS, err = body.ExpectedMtimeNS.Int64()
		if err != nil {
			return nil, badRequest("expected_mtime_ns must be a signed 64-bit integer")
		}
	}
	if body.Content == nil || strings.ContainsRune(*body.Content, 0) {
		return nil, badRequest("Text content is required")
	}
	if len(*body.Content) > maxTextBytes {
		return nil, failure(http.StatusRequestEntityTooLarge, "Text file is too large (max 2 MiB)")
	}

	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	location, err := s.resolveFile(r, body.Path, body.ThreadID, false, false)
	if err != nil {
		return nil, err
	}
	parent, name := filepath.Dir(location.path), filepath.Base(location.path)
	dir, _, err := openDirectoryHandle(parent, false, false)
	if err != nil {
		return nil, fileAccessError(err)
	}
	defer dir.Close()
	dirInfo, err := dir.Stat()
	if err != nil {
		return nil, err
	}

	var previous *fileMetadata
	mode := os.FileMode(0644)
	f, oldInfo, err := openRegularAt(dir, name)
	switch {
	case err == nil:
		defer f.Close()
		current, err := inspectFile(r.Context(), f, oldInfo, location)
		if err != nil {
			return nil, err
		}
		previous = &current
		if !body.Force && (body.Create || (body.ExpectedMtimeNS != nil && expectedMtimeNS != current.MtimeNS) ||
			(body.ExpectedSHA256 != nil && !strings.EqualFold(*body.ExpectedSHA256, current.SHA256))) {
			return nil, changedFile(current)
		}
		if !current.Editable {
			return nil, badRequest("File is not editable text within the 2 MiB limit")
		}
		mode = oldInfo.Mode().Perm()
	case errors.Is(err, os.ErrNotExist) && body.Create:
		if !body.Force && (body.ExpectedMtimeNS != nil || body.ExpectedSHA256 != nil) {
			return nil, &apiError{status: http.StatusConflict, detail: "File was removed", fields: response{
				"conflict": true, "mtime_ns": nil, "sha256": nil, "content_text": nil,
			}}
		}
	case errors.Is(err, errNotRegular):
		return nil, badRequest("Only regular text files can be edited")
	default:
		return nil, fileAccessError(err)
	}

	dirFD := int(dir.Fd())
	tempName := ".terrace-write-" + rand.Text()
	tempFD, err := unix.Openat(dirFD, tempName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, fileAccessError(err)
	}
	defer unix.Unlinkat(dirFD, tempName, 0)
	tmp := os.NewFile(uintptr(tempFD), tempName)
	_, writeErr := io.WriteString(tmp, *body.Content)
	writeErr = errors.Join(writeErr, tmp.Chmod(mode), tmp.Sync())
	newInfo, statErr := tmp.Stat()
	if err := errors.Join(writeErr, statErr, tmp.Close()); err != nil {
		return nil, err
	}
	if !samePath(parent, dirInfo) {
		return nil, conflict("Parent directory changed while writing")
	}
	created := previous == nil
	if created {
		// Link publishes the complete file atomically and fails if another
		// writer has created the destination in the meantime.
		err = unix.Linkat(dirFD, tempName, dirFD, name, 0)
		if errors.Is(err, os.ErrExist) {
			current, info, openErr := openRegularAt(dir, name)
			if openErr != nil {
				return nil, conflict("File already exists")
			}
			defer current.Close()
			meta, err := inspectFile(r.Context(), current, info, location)
			if err != nil {
				return nil, err
			}
			return nil, changedFile(meta)
		}
	} else {
		// Recheck just before publication to narrow the window for external edits.
		fresh, info, openErr := openRegularAt(dir, name)
		if openErr != nil {
			return nil, conflict("File changed while writing")
		}
		defer fresh.Close()
		if !body.Force {
			meta, err := inspectFile(r.Context(), fresh, info, location)
			if err != nil {
				return nil, err
			}
			if !os.SameFile(oldInfo, info) || previous.MtimeNS != meta.MtimeNS || previous.SHA256 != meta.SHA256 {
				return nil, changedFile(meta)
			}
		}
		err = unix.Renameat(dirFD, tempName, dirFD, name)
	}
	if err != nil {
		return nil, fileAccessError(err)
	}
	hash := sha256.Sum256([]byte(*body.Content))
	return response{"path": location.path, "rel_path": location.relative, "size_bytes": newInfo.Size(),
		"mtime_ns": newInfo.ModTime().UnixNano(), "sha256": hex.EncodeToString(hash[:]),
		"outside_workspace": location.outside, "created": created}, nil
}

func changedFile(meta fileMetadata) error {
	return &apiError{status: http.StatusConflict, detail: "File changed on disk", fields: response{
		"conflict": true, "mtime_ns": meta.MtimeNS, "sha256": meta.SHA256, "content_text": meta.ContentText,
	}}
}

type fileListEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	RelPath   string `json:"rel_path"`
	IsDir     bool   `json:"is_dir"`
	SizeBytes int64  `json:"size_bytes"`
}

func (s *Server) listFiles(_ http.ResponseWriter, r *http.Request) (any, error) {
	query := r.URL.Query()
	name := query.Get("dir")
	if name == "" {
		name = "."
	}
	location, err := s.resolveFile(r, name, query.Get("thread_id"), false, true)
	if err != nil {
		return nil, err
	}
	dir, _, err := openDirectory(location.path, false)
	if err != nil {
		return nil, fileAccessError(err)
	}
	defer dir.Close()
	match := strings.ToLower(query.Get("q"))
	insideGit := slices.Contains(strings.Split(location.path, string(filepath.Separator)), ".git")
	entries := make([]fileListEntry, 0, maxFileEntries)
	truncated := false
	// Track only the first page in sort order even in very large directories.
	compare := func(a, b fileListEntry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	}
	for {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		children, err := dir.ReadDir(256)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for _, child := range children {
			name := child.Name()
			if (!insideGit && name == ".git") || !strings.Contains(strings.ToLower(name), match) {
				continue
			}
			if !child.IsDir() && !child.Type().IsRegular() {
				continue
			}
			entry := fileListEntry{Name: name, Path: filepath.Join(location.path, name),
				RelPath: filepath.Join(location.relative, name), IsDir: child.IsDir()}
			if !entry.IsDir {
				var info unix.Stat_t
				if err := unix.Fstatat(int(dir.Fd()), name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil || info.Mode&unix.S_IFMT != unix.S_IFREG {
					continue
				}
				entry.SizeBytes = info.Size
			}
			i := sort.Search(len(entries), func(i int) bool { return compare(entries[i], entry) >= 0 })
			if len(entries) == maxFileEntries {
				truncated = true
				if i == maxFileEntries {
					continue
				}
				copy(entries[i+1:], entries[i:])
				entries[i] = entry
			} else {
				entries = slices.Insert(entries, i, entry)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	var parent *string
	parentPath := filepath.Dir(location.path)
	if parentPath != location.path {
		if _, err := s.resolveFile(r, parentPath, query.Get("thread_id"), false, false); err == nil {
			parent = &parentPath
		}
	}
	return response{"dir": location.path, "parent": parent, "rel_path": location.relative, "entries": entries,
		"outside_workspace": location.outside, "truncated": truncated}, nil
}

func mediaType(value string) string {
	result, _, _ := mime.ParseMediaType(value)
	return result
}

func safeImage(value string) bool {
	switch value {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "image/avif":
		return true
	default:
		return false
	}
}

func safeVideo(value string) bool {
	switch value {
	case "video/mp4", "video/quicktime", "video/webm":
		return true
	default:
		return false
	}
}

var inlineFileTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime",
	".webm": "video/webm", ".pdf": "application/pdf",
}

// Go's sniffer detects MP4 brands beginning with mp4. Other ISO base media
// brands distinguish AVIF, QuickTime and MP4 files without that brand.
func isoMediaType(head []byte) string {
	if len(head) < 16 || string(head[4:8]) != "ftyp" {
		return ""
	}
	size := binary.BigEndian.Uint32(head[:4])
	if size < 16 || size%4 != 0 || size > uint32(len(head)) {
		return ""
	}
	var videoType string
	for i := 8; i < int(size); i += 4 {
		if i == 12 { // minor version, not a brand
			continue
		}
		switch string(head[i : i+4]) {
		case "avif", "avis":
			return "image/avif"
		case "M4A ", "M4B ", "M4P ":
			return ""
		case "qt  ":
			videoType = "video/quicktime"
		case "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "iso7", "iso8", "iso9", "avc1", "mp41", "mp42", "M4V ":
			if videoType == "" {
				videoType = "video/mp4"
			}
		}
	}
	return videoType
}

// WebM and Matroska share the EBML magic. Check the DocType element before
// taking Go's video/webm sniff result as a WebM signature.
func hasWebMDocType(head []byte) bool {
	size, n := ebmlInteger(head[4:], true)
	if n == 0 {
		return false
	}
	header := head[4+n:]
	header = header[:min(uint64(len(header)), size)]
	for len(header) > 0 {
		id, n := ebmlInteger(header, false)
		if n == 0 {
			return false
		}
		size, length := ebmlInteger(header[n:], true)
		if length == 0 || size > uint64(len(header)-n-length) {
			return false
		}
		header = header[n+length:]
		if id == 0x4282 {
			return string(header[:size]) == "webm"
		}
		header = header[size:]
	}
	return false
}

func ebmlInteger(data []byte, isSize bool) (uint64, int) {
	if len(data) == 0 || data[0] == 0 {
		return 0, 0
	}
	n := bits.LeadingZeros8(data[0]) + 1
	if n > len(data) {
		return 0, 0
	}
	first := data[0]
	if isSize {
		first &= 0xff >> n
	}
	value := uint64(first)
	for _, next := range data[1:n] {
		value = value<<8 | uint64(next)
	}
	return value, n
}

// Only content with a recognized safe signature can be served inline.
func fileMIME(name, declared string, head []byte, requireExtensionMatch bool) (mimeType string, inline bool) {
	return fileMIMEWithExt(name, declared, head, requireExtensionMatch, mime.TypeByExtension)
}

func fileMIMEWithExt(name, declared string, head []byte, requireExtensionMatch bool, extLookup func(string) string) (mimeType string, inline bool) {
	ext := strings.ToLower(filepath.Ext(name))
	if modelType := modelMIMETypes[ext]; modelType != "" {
		return modelType, false
	}
	expected := inlineFileTypes[ext]
	guess := mediaType(extLookup(ext))
	if expected != "" {
		guess = expected
	}
	switch ext {
	case ".html", ".htm":
		guess = "text/html"
	case ".xhtml":
		guess = "application/xhtml+xml"
	case ".js", ".mjs", ".cjs":
		guess = "text/javascript"
	case ".svg", ".svgz":
		guess = "image/svg+xml"
	}
	declared = mediaType(declared)
	if len(head) > 512 {
		head = head[:512]
	}
	sniffed := mediaType(http.DetectContentType(head))
	if isoType := isoMediaType(head); isoType != "" {
		sniffed = isoType
	} else if sniffed == "video/webm" && !hasWebMDocType(head) {
		sniffed = "application/octet-stream"
	}
	if activeFileType(guess) || activeFileType(declared) || activeFileType(sniffed) {
		for _, candidate := range []string{guess, declared, sniffed} {
			if activeFileType(candidate) {
				return candidate, false
			}
		}
	}
	if requireExtensionMatch {
		if expected != "" && expected == sniffed {
			return sniffed, true
		}
	} else if safeImage(sniffed) || safeVideo(sniffed) || sniffed == "application/pdf" {
		return sniffed, true
	}
	if declared != "" && declared != "application/octet-stream" && !safeVideo(declared) {
		return declared, false
	}
	if guess != "" && !safeVideo(guess) {
		return guess, false
	}
	return sniffed, false
}

func activeFileType(value string) bool {
	switch value {
	case "text/html", "application/xhtml+xml", "text/javascript", "application/javascript",
		"application/x-javascript", "text/ecmascript", "application/ecmascript", "image/svg+xml":
		return true
	default:
		return false
	}
}

func setFileHeaders(w http.ResponseWriter, disposition, filename, mimeType string) {
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	encoded := strings.ReplaceAll(url.QueryEscape(filename), "+", "%20")
	w.Header().Set("Content-Disposition", disposition+"; filename*=UTF-8''"+encoded)
}

func serveSafeFile(w http.ResponseWriter, r *http.Request, f *os.File, info os.FileInfo, name, declared string, download, requireExtensionMatch bool) error {
	var head [512]byte
	n, err := f.ReadAt(head[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return fileAccessError(err)
	}
	contentType, inline := fileMIME(name, declared, head[:n], requireExtensionMatch)
	if download || !inline {
		setFileHeaders(w, "attachment", name, "application/octet-stream")
	} else {
		setFileHeaders(w, "inline", name, contentType)
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
	return nil
}
