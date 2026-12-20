package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	// firstPartyOnly marks a target inferred from model IDs in a build without
	// an alias table. It says nothing about third-party provider mappings.
	firstPartyOnly bool
}

type claudeAliasDefaults struct {
	entries map[string]claudeAliasDefault
	order   []string
	// inferred reports that the entries come from model IDs found in the
	// binary rather than from its alias table.
	inferred bool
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
	if entry.firstPartyOnly && provider != "first_party" {
		return ""
	}
	// Claude Code uses the embedded default if per_provider has no value.
	return entry.model
}

// withKnown fills gaps from the last known catalog. A parsed alias table is
// authoritative; an inferred or empty result keeps families it did not find.
func (d claudeAliasDefaults) withKnown(known claudeAliasDefaults) claudeAliasDefaults {
	if known.len() == 0 || (d.len() > 0 && !d.inferred) {
		return d
	}
	if d.len() == 0 {
		return known
	}
	out := claudeAliasDefaults{entries: maps.Clone(d.entries), order: slices.Clone(d.order), inferred: true}
	for _, alias := range known.order {
		if _, ok := out.entries[alias]; !ok {
			out.entries[alias] = known.entries[alias]
			out.order = append(out.order, alias)
		}
	}
	return out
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

type binaryFingerprint struct {
	path    string
	size    int64
	modTime time.Time
}

var errNotExecutable = errors.New("not an executable regular file")

// fingerprintExecutable resolves bin through PATH and symlinks and stats the
// target, so replacing the file or re-pointing a symlink changes the result.
func fingerprintExecutable(bin string) (binaryFingerprint, os.FileInfo, error) {
	path, err := resolveExecutable(bin)
	if err != nil {
		return binaryFingerprint{}, nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return binaryFingerprint{}, nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return binaryFingerprint{}, nil, errNotExecutable
	}
	return binaryFingerprint{path, info.Size(), info.ModTime()}, info, nil
}

func resolveExecutable(bin string) (string, error) {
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

type claudeAliasDiscovery struct {
	mu          sync.Mutex
	fingerprint binaryFingerprint
	defaults    claudeAliasDefaults
	// known is the last non-empty result. It outlives binary swaps so that a
	// build the scanner cannot read never drops families from the picker.
	known claudeAliasDefaults
}

var localClaudeAliases claudeAliasDiscovery

func (d *claudeAliasDiscovery) cached() claudeAliasDefaults {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.defaults
}

// load caches the alias map of the current executable by fingerprint, so an
// upgrade is read once and an unchanged binary is never rescanned.
func (d *claudeAliasDiscovery) load(bin string) claudeAliasDefaults {
	d.mu.Lock()
	defer d.mu.Unlock()

	fingerprint, info, err := fingerprintExecutable(bin)
	if err != nil {
		d.fingerprint, d.defaults = binaryFingerprint{}, claudeAliasDefaults{}
		return claudeAliasDefaults{}
	}
	if fingerprint == d.fingerprint {
		return d.defaults
	}

	d.fingerprint, d.defaults = binaryFingerprint{}, claudeAliasDefaults{}
	file, err := os.Open(fingerprint.path)
	if err != nil {
		return d.known
	}
	defer file.Close()
	scanned, err := scanClaudeAliases(file, info.Size())
	if err != nil {
		return d.known
	}
	defaults := scanned.withKnown(d.known)
	// Avoid caching bytes read across an in-place upgrade or a stat/open race.
	if opened, err := file.Stat(); err == nil && os.SameFile(info, opened) &&
		opened.Size() == info.Size() && opened.ModTime().Equal(info.ModTime()) {
		d.fingerprint, d.defaults = fingerprint, defaults
		if defaults.len() > 0 {
			d.known = defaults
		}
	}
	return defaults
}

// scanClaudeAliases reads the alias table of a Claude Code bundle. Builds that
// ship compiled bytecode have no table; for those it infers the families from
// the model IDs and override variables left in the binary's strings.
func scanClaudeAliases(file io.ReaderAt, size int64) (claudeAliasDefaults, error) {
	if size < int64(len(claudeAliasMarker)) {
		return claudeAliasDefaults{}, nil
	}
	evidence := newClaudeModelEvidence()
	buf := make([]byte, min(size, claudeScanChunkSize+claudeAliasMaxSize))
	// The native distribution's bundle is near the end of the file. Start
	// there, but still search every chunk if the catalog has moved or is absent.
	for offset := (size - 1) / claudeScanChunkSize * claudeScanChunkSize; offset >= 0; offset -= claudeScanChunkSize {
		// The overlap gives every marker in this chunk room for the full object.
		chunk := buf[:min(int64(len(buf)), size-offset)]
		if _, err := file.ReadAt(chunk, offset); err != nil {
			return claudeAliasDefaults{}, err
		}
		limit := min(len(chunk), claudeScanChunkSize)
		for start := 0; start < limit; {
			i := bytes.Index(chunk[start:], []byte(claudeAliasMarker))
			if i < 0 || start+i >= limit {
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
		evidence.collect(chunk, limit)
	}
	return evidence.defaults(), nil
}

type claudeModelVersion struct {
	major, minor int
}

func (v claudeModelVersion) less(other claudeModelVersion) bool {
	return v.major < other.major || (v.major == other.major && v.minor < other.minor)
}

// claudeModelEvidence collects what a bytecode build still exposes as plain
// strings: model IDs such as claude-opus-4-6 and the documented per-family
// override variables such as ANTHROPIC_DEFAULT_OPUS_MODEL.
type claudeModelEvidence struct {
	overridable map[string]bool
	latest      map[string]claudeModelVersion
}

func newClaudeModelEvidence() *claudeModelEvidence {
	return &claudeModelEvidence{overridable: map[string]bool{}, latest: map[string]claudeModelVersion{}}
}

const (
	claudeModelPrefix    = "claude-"
	claudeOverridePrefix = "ANTHROPIC_DEFAULT_"
	claudeOverrideSuffix = "_MODEL"
	claudeFamilyMaxLen   = 32
)

// collect records tokens that start before limit; the caller's chunk overlap
// holds the rest of each token.
func (e *claudeModelEvidence) collect(chunk []byte, limit int) {
	for start := 0; start < limit; {
		i := bytes.Index(chunk[start:], []byte(claudeModelPrefix))
		if i < 0 || start+i >= limit {
			break
		}
		start += i + len(claudeModelPrefix)
		if family, version, ok := parseClaudeModelToken(chunk[start:]); ok {
			if current, seen := e.latest[family]; !seen || current.less(version) {
				e.latest[family] = version
			}
		}
	}
	for start := 0; start < limit; {
		i := bytes.Index(chunk[start:], []byte(claudeOverridePrefix))
		if i < 0 || start+i >= limit {
			break
		}
		start += i + len(claudeOverridePrefix)
		rest := chunk[start:]
		n := 0
		for n < len(rest) && n <= claudeFamilyMaxLen && rest[n] >= 'A' && rest[n] <= 'Z' {
			n++
		}
		if n > 0 && n <= claudeFamilyMaxLen && bytes.HasPrefix(rest[n:], []byte(claudeOverrideSuffix)) {
			e.overridable[strings.ToLower(string(rest[:n]))] = true
		}
	}
}

// parseClaudeModelToken reads "<family>-<major>[-<minor>]" after "claude-".
// Versions are one or two digits; a longer number is a snapshot date.
func parseClaudeModelToken(b []byte) (string, claudeModelVersion, bool) {
	n := 0
	for n < len(b) && n <= claudeFamilyMaxLen && b[n] >= 'a' && b[n] <= 'z' {
		n++
	}
	if n == 0 || n > claudeFamilyMaxLen || n >= len(b) || b[n] != '-' {
		return "", claudeModelVersion{}, false
	}
	major, rest, ok := leadingVersionNumber(b[n+1:])
	if !ok || major == 0 {
		return "", claudeModelVersion{}, false
	}
	version := claudeModelVersion{major: major}
	if len(rest) > 1 && rest[0] == '-' {
		if minor, _, ok := leadingVersionNumber(rest[1:]); ok {
			version.minor = minor
		}
	}
	return string(b[:n]), version, true
}

func leadingVersionNumber(b []byte) (int, []byte, bool) {
	n := 0
	for n < len(b) && b[n] >= '0' && b[n] <= '9' {
		n++
	}
	// In a bytecode string pool the next record's header follows an ID
	// directly, and a length of 48-57 reads as one more digit. A second digit
	// followed by a non-printable byte is taken as that header. Reading short
	// is safe: the newest version wins wherever another copy reads in full.
	if n == 2 && n < len(b) && (b[n] < 0x20 || b[n] >= 0x7f) {
		n = 1
	}
	if n == 0 || n > 2 {
		return 0, b, false
	}
	value, err := strconv.Atoi(string(b[:n]))
	return value, b[n:], err == nil
}

// defaults maps each alias family to its newest model ID. Families beyond the
// baseline need an override variable too, so a model the binary only knows
// about (a snapshot, a gated release) does not become an alias.
func (e *claudeModelEvidence) defaults() claudeAliasDefaults {
	extra := make([]string, 0, len(e.overridable))
	for family := range e.overridable {
		if isClaudeAliasKey(family) && !slices.Contains(defaultClaudeAliases[:], family) {
			extra = append(extra, family)
		}
	}
	slices.Sort(extra)
	entries := make(map[string]claudeAliasDefault)
	var order []string
	for _, family := range append(slices.Clone(defaultClaudeAliases[:]), extra...) {
		version, ok := e.latest[family]
		if !ok {
			continue
		}
		modelID := claudeModelPrefix + family + "-" + strconv.Itoa(version.major)
		if version.minor > 0 {
			modelID += "-" + strconv.Itoa(version.minor)
		}
		entries[family] = claudeAliasDefault{model: modelID, firstPartyOnly: true}
		order = append(order, family)
	}
	if len(entries) == 0 {
		return claudeAliasDefaults{}
	}
	return claudeAliasDefaults{entries: entries, order: order, inferred: true}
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
