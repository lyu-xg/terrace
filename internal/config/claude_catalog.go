package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	claudeScanChunkSize   = 1 << 20
	claudeAliasMaxSize    = 16 << 10
	claudeAliasMarker     = "aliases:{"
	claudeLatestFamilyKey = "latest_per_family"
)

// defaultClaudeAliases defines the baseline Claude families and their canonical
// picker order. Any additional families discovered from the installed CLI
// binary are appended after these in catalog order.
var defaultClaudeAliases = [...]string{"opus", "sonnet", "haiku"}

// claudeAliasKeyRE matches lowercase Claude family alias tokens (e.g. "opus",
// "sonnet", "haiku", or additional families exposed by newer CLI binaries).
var claudeAliasKeyRE = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

var errClaudeCatalogObject = errors.New("expected JSON object")

func isClaudeAliasKey(alias string) bool {
	return claudeAliasKeyRE.MatchString(alias)
}

type claudeAliasDefault struct {
	model       string
	perProvider map[string]string
}

type claudeAliasDefaults struct {
	entries map[string]claudeAliasDefault
	order   []string
}

func (d claudeAliasDefaults) len() int {
	return len(d.entries)
}

func (d claudeAliasDefaults) has(alias string) bool {
	_, ok := d.entries[alias]
	return ok
}

func (d claudeAliasDefaults) model(alias, provider string) string {
	entry := d.entries[alias]
	if model := entry.perProvider[provider]; model != "" {
		return model
	}
	// Claude Code uses the embedded default if per_provider has no value.
	return entry.model
}

func (d claudeAliasDefaults) aliases() []string {
	out := make([]string, 0, len(defaultClaudeAliases)+len(d.order))
	out = append(out, defaultClaudeAliases[:]...)
	for _, alias := range d.order {
		if !slices.Contains(out, alias) {
			out = append(out, alias)
		}
	}
	return out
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

// load caches the current executable's immutable alias map, including an empty
// result for an unrecognized bundle. Catalog refreshes reuse the same fingerprint.
func (d *claudeAliasDiscovery) load(bin string) claudeAliasDefaults {
	d.mu.Lock()
	defer d.mu.Unlock()

	path, err := resolveClaudeBinary(bin)
	if err != nil {
		d.fingerprint, d.defaults = claudeBinaryFingerprint{}, claudeAliasDefaults{}
		return claudeAliasDefaults{}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		d.fingerprint, d.defaults = claudeBinaryFingerprint{}, claudeAliasDefaults{}
		return claudeAliasDefaults{}
	}
	fingerprint := claudeBinaryFingerprint{path, info.Size(), info.ModTime()}
	if fingerprint == d.fingerprint {
		return d.defaults
	}

	d.fingerprint, d.defaults = claudeBinaryFingerprint{}, claudeAliasDefaults{}
	file, err := os.Open(path)
	if err != nil {
		return claudeAliasDefaults{}
	}
	defer file.Close()
	defaults, err := scanClaudeAliases(file, info.Size())
	if err != nil {
		return claudeAliasDefaults{}
	}
	// Avoid caching bytes read across an in-place upgrade or a stat/open race.
	if opened, err := file.Stat(); err == nil && os.SameFile(info, opened) &&
		opened.Size() == info.Size() && opened.ModTime().Equal(info.ModTime()) {
		d.fingerprint, d.defaults = fingerprint, defaults
		return defaults
	}
	return claudeAliasDefaults{}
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
		return claudeAliasDefaults{}, nil
	}
	buf := make([]byte, min(size, claudeScanChunkSize+claudeAliasMaxSize))
	// The native distribution's bundle is near the end of the file. Start
	// there, but still search every chunk if the catalog has moved or is absent.
	for offset := (size - 1) / claudeScanChunkSize * claudeScanChunkSize; offset >= 0; offset -= claudeScanChunkSize {
		// The overlap gives every marker in this chunk room for the full object.
		chunk := buf[:min(int64(len(buf)), size-offset)]
		if _, err := file.ReadAt(chunk, offset); err != nil {
			return claudeAliasDefaults{}, err
		}
		for start := 0; start < min(len(chunk), claudeScanChunkSize); {
			i := bytes.Index(chunk[start:], []byte(claudeAliasMarker))
			if i < 0 || start+i >= claudeScanChunkSize {
				break
			}
			marker := start + i
			object := marker + len(claudeAliasMarker) - 1
			end := min(len(chunk), marker+claudeAliasMaxSize)
			before := chunk[max(0, marker-claudeAliasMaxSize):marker]
			if defaults := parseClaudeCatalog(before, chunk[object:end]); defaults.len() > 0 {
				return defaults, nil
			}
			start = object + 1
		}
	}
	return claudeAliasDefaults{}, nil
}

// The bundled catalog is a minified JavaScript object literal with bare keys.
// Match quoted strings whole so key-like text inside an ID stays untouched.
var claudeAliasKeys = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|[A-Za-z_][A-Za-z_0-9]*\s*:`)

func quoteJSObjectKeys(src []byte) []byte {
	return claudeAliasKeys.ReplaceAllFunc(src, func(token []byte) []byte {
		if token[0] == '"' {
			return token
		}
		key := bytes.TrimSpace(token[:len(token)-1])
		return []byte(`"` + string(key) + `":`)
	})
}

func decodeOrderedJSONObject(dec *json.Decoder) ([]string, map[string]json.RawMessage, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, nil, errClaudeCatalogObject
	}
	var keys []string
	entries := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, nil, errClaudeCatalogObject
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, nil, err
		}
		if _, exists := entries[key]; !exists {
			keys = append(keys, key)
		}
		entries[key] = raw
	}
	if _, err := dec.Token(); err != nil {
		return nil, nil, err
	}
	return keys, entries, nil
}

func parseClaudeAliases(object []byte) claudeAliasDefaults {
	return parseClaudeCatalog(nil, object)
}

func parseClaudeCatalog(before, objectAndAfter []byte) claudeAliasDefaults {
	quoted := quoteJSObjectKeys(objectAndAfter)
	dec := json.NewDecoder(bytes.NewReader(quoted))
	aliasKeys, aliases, err := decodeOrderedJSONObject(dec)
	if err != nil {
		return claudeAliasDefaults{}
	}
	entries := make(map[string]claudeAliasDefault, len(aliasKeys))
	order := make([]string, 0, len(aliasKeys))
	for _, alias := range aliasKeys {
		if !isClaudeAliasKey(alias) {
			continue
		}
		var entry struct {
			Model       string                     `json:"default"`
			PerProvider map[string]json.RawMessage `json:"per_provider"`
		}
		if err := json.Unmarshal(aliases[alias], &entry); err != nil {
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
		if entry.Model == "" && len(providers) == 0 {
			continue
		}
		entries[alias] = claudeAliasDefault{model: entry.Model, perProvider: providers}
		order = append(order, alias)
	}

	latestObj := findSiblingObjectAfter(quoted[dec.InputOffset():], claudeLatestFamilyKey)
	if latestObj == nil && len(before) > 0 {
		latestObj = findSiblingObjectBefore(before, claudeLatestFamilyKey)
	}
	if latestObj != nil {
		latestKeys, latestMap, err := decodeOrderedJSONObject(json.NewDecoder(bytes.NewReader(latestObj)))
		if err == nil {
			for _, family := range latestKeys {
				if !isClaudeAliasKey(family) {
					continue
				}
				var target *string
				if err := json.Unmarshal(latestMap[family], &target); err != nil || target == nil {
					continue
				}
				modelID := strings.TrimSpace(*target)
				if modelID == "" {
					continue
				}
				if existing, ok := entries[family]; ok {
					if existing.model == "" {
						existing.model = modelID
						entries[family] = existing
					}
					continue
				}
				entries[family] = claudeAliasDefault{model: modelID}
				order = append(order, family)
			}
		}
	}

	if !hasClaudeCatalogSignal(entries) {
		return claudeAliasDefaults{}
	}
	return claudeAliasDefaults{entries: entries, order: order}
}

func hasClaudeCatalogSignal(entries map[string]claudeAliasDefault) bool {
	for alias, entry := range entries {
		if slices.Contains(defaultClaudeAliases[:], alias) {
			return true
		}
		if strings.Contains(strings.ToLower(entry.model), "claude-") {
			return true
		}
		for _, modelID := range entry.perProvider {
			if strings.Contains(strings.ToLower(modelID), "claude-") {
				return true
			}
		}
	}
	return false
}

// skipJSONString advances past a double-quoted literal starting at b[start] == '"'.
func skipJSONString(b []byte, start int) int {
	for i := start + 1; i < len(b); i++ {
		if b[i] == '\\' {
			i++
			continue
		}
		if b[i] == '"' {
			return i + 1
		}
	}
	return -1
}

func skipASCIIWhitespace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// findSiblingObjectAfter scans a key-quoted JS tail immediately after a field
// value inside an object literal, returning the slice starting at '{' for the
// named sibling key within the same enclosing object.
func findSiblingObjectAfter(rest []byte, key string) []byte {
	want := `"` + key + `"`
	depth := 0
	for i := 0; i < len(rest); {
		switch rest[i] {
		case '"':
			end := skipJSONString(rest, i)
			if end < 0 {
				return nil
			}
			if depth == 0 && string(rest[i:end]) == want {
				j := skipASCIIWhitespace(rest, end)
				if j < len(rest) && rest[j] == ':' {
					j = skipASCIIWhitespace(rest, j+1)
					if j < len(rest) && rest[j] == '{' {
						return rest[j:]
					}
				}
			}
			i = end
		case '{', '[':
			depth++
			i++
		case '}', ']':
			if depth == 0 {
				return nil
			}
			depth--
			i++
		default:
			i++
		}
	}
	return nil
}

// findSiblingObjectBefore locates a named sibling object appearing before
// aliases:{ within the same enclosing object literal.
func findSiblingObjectBefore(before []byte, key string) []byte {
	quoted := quoteJSObjectKeys(before)
	needle := []byte(`"` + key + `"`)
	for search := quoted; len(search) > 0; {
		idx := bytes.LastIndex(search, needle)
		if idx < 0 {
			return nil
		}
		j := skipASCIIWhitespace(quoted, idx+len(needle))
		if j < len(quoted) && quoted[j] == ':' {
			j = skipASCIIWhitespace(quoted, j+1)
			if j < len(quoted) && quoted[j] == '{' {
				dec := json.NewDecoder(bytes.NewReader(quoted[j:]))
				var discard json.RawMessage
				if err := dec.Decode(&discard); err == nil {
					if isSameObjectSpan(quoted[j+int(dec.InputOffset()):]) {
						return quoted[j:]
					}
				}
			}
		}
		search = search[:idx]
	}
	return nil
}

// isSameObjectSpan reports whether between stays within a single object scope
// (brace/bracket depth never drops below 0 and ends at 0).
func isSameObjectSpan(between []byte) bool {
	depth := 0
	for i := 0; i < len(between); {
		switch between[i] {
		case '"':
			end := skipJSONString(between, i)
			if end < 0 {
				return false
			}
			i = end
		case '{', '[':
			depth++
			i++
		case '}', ']':
			if depth == 0 {
				return false
			}
			depth--
			i++
		default:
			i++
		}
	}
	return depth == 0
}
