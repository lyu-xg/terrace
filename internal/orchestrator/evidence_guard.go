package orchestrator

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	maxEvidenceBytes = 10 << 20
	maxEvidenceIndex = 256 << 10
)

var evidenceTypes = map[string]string{
	".txt": "text/plain", ".md": "text/markdown", ".log": "text/plain",
	".csv": "text/csv", ".json": "application/json", ".pdf": "application/pdf",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp",
}

func evidenceText(mime string) bool {
	return strings.HasPrefix(mime, "text/") || mime == "application/json"
}

var evidenceSecretRules = []struct {
	label   string
	pattern *regexp.Regexp
}{
	{"private key", regexp.MustCompile("-----BEGIN [A-Z ]*PRIVATE KEY-----")},
	{"API token", regexp.MustCompile("sk-[A-Za-z0-9_-]{20,}")},
	{"GitHub token", regexp.MustCompile("gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{20,}")},
	{"AWS access key", regexp.MustCompile("(AKIA|ASIA)[0-9A-Z]{16}")},
	{"signed JWT", regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)},
	{"basic authorization", regexp.MustCompile(`(?i)authorization\s*:\s*basic\s+\S+`)},
}

// Return only a rule label. Never include the matched bytes or path in a diagnostic.
func containsSecretEvidence(filename string, data []byte) string {
	name := strings.ToLower(filepath.Base(filename))
	switch name {
	case ".env", ".netrc", ".npmrc", ".pypirc", ".pgpass":
		return "sensitive filename"
	}
	if strings.HasPrefix(name, ".env.") || strings.Contains(name, "id_rsa") || strings.Contains(name, "id_ed25519") ||
		strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".key") {
		return "sensitive filename"
	}
	if evidenceText(evidenceTypes[filepath.Ext(name)]) {
		return evidenceSecretMatch(data)
	}
	return ""
}

func evidenceSecretMatch(data []byte) string {
	for _, rule := range evidenceSecretRules {
		if rule.pattern.Match(data) {
			return rule.label
		}
	}
	return ""
}

// The checkout is the outer boundary even for a worker started in a subdirectory.
// Never widen a shared thread's workdir to the repository or project workspace.
func readEvidenceFile(thread *model.Thread, path string) ([]byte, error) {
	base := thread.Workdir
	if thread.CheckoutPath != "" {
		base = thread.CheckoutPath
	}
	if thread.WorktreeCleaned || !filepath.IsAbs(base) {
		return nil, errors.New("thread workspace unavailable")
	}
	if strings.TrimSpace(path) == "" || slices.Contains(strings.Split(path, string(filepath.Separator)), "..") {
		return nil, errors.New("provide a file path without parent traversal")
	}
	info, err := os.Lstat(base)
	if err != nil || !info.IsDir() {
		return nil, errors.New("invalid thread workspace")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, errors.New("cannot open thread workspace")
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("thread workspace changed while opening")
	}

	rel := filepath.Clean(path)
	if filepath.IsAbs(path) {
		rel, err = filepath.Rel(base, path)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, errors.New("evidence path outside thread workspace")
		}
	} else if dir, err := filepath.Rel(base, thread.Workdir); err == nil && dir != "." && filepath.IsLocal(dir) {
		// Prefer the working directory and allow checkout-relative paths too.
		candidate := filepath.Join(dir, rel)
		if _, err := root.Lstat(candidate); !errors.Is(err, os.ErrNotExist) {
			rel = candidate
		}
	}
	// os.Root contains symlinks but permits those resolving within the root.
	// Reject those too, and ensure the opened file is the entry we checked.
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		if entry, err := root.Lstat(dir); err != nil || !entry.IsDir() {
			return nil, errors.New("invalid evidence directory or symlink")
		}
	}
	entry, err := root.Lstat(rel)
	if err != nil || !entry.Mode().IsRegular() {
		return nil, errors.New("evidence must be a regular file, without symlinks")
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, errors.New("cannot open evidence file")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(entry, opened) || opened.Mode().Perm()&0111 != 0 {
		return nil, errors.New("evidence must be a regular, non-executable file")
	}
	if opened.Size() == 0 {
		return nil, errors.New("evidence file is empty")
	}
	if opened.Size() > maxEvidenceBytes {
		return nil, errors.New("evidence exceeds 10 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEvidenceBytes+1))
	if err != nil {
		return nil, errors.New("cannot read evidence file")
	}
	if len(data) == 0 {
		return nil, errors.New("evidence file is empty")
	}
	if len(data) > maxEvidenceBytes {
		return nil, errors.New("evidence exceeds 10 MiB")
	}
	return data, nil
}

func indexEvidence(filename, mime, caption string, data []byte) (string, error) {
	if rule := containsSecretEvidence(filename, data); rule != "" {
		return "", fmt.Errorf("evidence blocked by secret guard: %s", rule)
	}
	if !evidenceText(mime) {
		if http.DetectContentType(data) != mime {
			return "", errors.New("evidence signature does not match file extension")
		}
		return strings.TrimSpace(caption + "\n" + filename), nil
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("text evidence must be UTF-8 without NUL bytes")
	}
	end := min(len(data), maxEvidenceIndex)
	for end < len(data) && !utf8.RuneStart(data[end]) {
		end--
	}
	return string(data[:end]), nil
}
