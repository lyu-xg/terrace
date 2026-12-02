package config

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

const (
	claudeScanChunkSize = 1 << 20
	claudeAliasMaxSize  = 16 << 10
	claudeAliasMarker   = "aliases:{"
)

var claudeAliases = [...]string{"opus", "sonnet", "haiku"}

type claudeAliasDefault struct {
	model       string
	perProvider map[string]string
}

type claudeAliasDefaults map[string]claudeAliasDefault

func (d claudeAliasDefaults) model(alias, provider string) string {
	entry := d[alias]
	if model := entry.perProvider[provider]; model != "" {
		return model
	}
	// Claude Code uses the embedded default if per_provider has no value.
	return entry.model
}

type claudeBinaryFingerprint struct {
	path    string
	size    int64
	modTime time.Time
}

type claudeAliasDiscovery struct {
	mu          sync.Mutex
	fingerprint claudeBinaryFingerprint
	defaults    claudeAliasDefaults
}

var localClaudeAliases claudeAliasDiscovery

// load caches the current executable's immutable alias map, including a nil
// result for an unrecognized bundle. Catalog refreshes reuse the same fingerprint.
func (d *claudeAliasDiscovery) load(bin string) claudeAliasDefaults {
	d.mu.Lock()
	defer d.mu.Unlock()

	path, err := resolveClaudeBinary(bin)
	if err != nil {
		d.fingerprint, d.defaults = claudeBinaryFingerprint{}, nil
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		d.fingerprint, d.defaults = claudeBinaryFingerprint{}, nil
		return nil
	}
	fingerprint := claudeBinaryFingerprint{path, info.Size(), info.ModTime()}
	if fingerprint == d.fingerprint {
		return d.defaults
	}

	d.fingerprint, d.defaults = claudeBinaryFingerprint{}, nil
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	defaults, err := scanClaudeAliases(file, info.Size())
	if err != nil {
		return nil
	}
	// Avoid caching bytes read across an in-place upgrade or a stat/open race.
	if opened, err := file.Stat(); err == nil && os.SameFile(info, opened) &&
		opened.Size() == info.Size() && opened.ModTime().Equal(info.ModTime()) {
		d.fingerprint, d.defaults = fingerprint, defaults
		return defaults
	}
	return nil
}

func resolveClaudeBinary(bin string) (string, error) {
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

func scanClaudeAliases(file io.ReaderAt, size int64) (claudeAliasDefaults, error) {
	if size < int64(len(claudeAliasMarker)) {
		return nil, nil
	}
	buf := make([]byte, min(size, claudeScanChunkSize+claudeAliasMaxSize))
	// The native distribution's bundle is near the end of the file. Start
	// there, but still search every chunk if the catalog has moved or is absent.
	for offset := (size - 1) / claudeScanChunkSize * claudeScanChunkSize; offset >= 0; offset -= claudeScanChunkSize {
		// The overlap gives every marker in this chunk room for the full object.
		chunk := buf[:min(int64(len(buf)), size-offset)]
		if _, err := file.ReadAt(chunk, offset); err != nil {
			return nil, err
		}
		for start := 0; start < min(len(chunk), claudeScanChunkSize); {
			i := bytes.Index(chunk[start:], []byte(claudeAliasMarker))
			if i < 0 || start+i >= claudeScanChunkSize {
				break
			}
			marker := start + i
			object := marker + len(claudeAliasMarker) - 1
			end := min(len(chunk), marker+claudeAliasMaxSize)
			if defaults := parseClaudeAliases(chunk[object:end]); len(defaults) > 0 {
				return defaults, nil
			}
			start = object + 1
		}
	}
	return nil, nil
}

// The bundled catalog is a minified JavaScript object literal with bare keys.
// Match quoted strings whole so key-like text inside an ID stays untouched.
var claudeAliasKeys = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|[A-Za-z_][A-Za-z_0-9]*\s*:`)

func parseClaudeAliases(object []byte) claudeAliasDefaults {
	quoted := claudeAliasKeys.ReplaceAllFunc(object, func(token []byte) []byte {
		if token[0] == '"' {
			return token
		}
		key := bytes.TrimSpace(token[:len(token)-1])
		return []byte(`"` + string(key) + `":`)
	})
	var aliases map[string]json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(quoted)).Decode(&aliases); err != nil {
		return nil
	}
	defaults := make(claudeAliasDefaults)
	for _, alias := range claudeAliases {
		var entry struct {
			Model       string                     `json:"default"`
			PerProvider map[string]json.RawMessage `json:"per_provider"`
		}
		if err := json.Unmarshal(aliases[alias], &entry); err != nil {
			continue
		}
		if entry.Model == "" && len(entry.PerProvider) == 0 {
			continue
		}
		providers := make(map[string]string, len(entry.PerProvider))
		for provider, raw := range entry.PerProvider {
			var target *string
			if err := json.Unmarshal(raw, &target); err != nil {
				continue
			}
			if target != nil && *target != "" {
				providers[provider] = *target
			}
		}
		defaults[alias] = claudeAliasDefault{entry.Model, providers}
	}
	return defaults
}
