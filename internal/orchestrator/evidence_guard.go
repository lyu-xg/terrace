package orchestrator

import (
	"bytes"
	"errors"
	"fmt"

	"net/http"

	"path/filepath"
	"regexp"

	"strings"

	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/evidence"
	"github.com/lyu-xg/terrace/internal/model"
)

const (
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
	if evidence.SensitiveName(name) {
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
	if thread.WorktreeCleaned {
		return nil, errors.New("thread workspace unavailable")
	}
	return evidence.Read(base, thread.Workdir, path)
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
