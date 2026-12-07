package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	staticHashLength   = 8
	liveStatSettleWait = 50 * time.Millisecond
	vendorStaticDir    = "vendor"
)

// First-party stylesheets and scripts carry numeric fallback versions in
// href/src attributes and in import-map values ("specifier": "./static/app/x.js?v=1").
// Only names present in the hash map are rewritten, so vendor assets keep theirs.
var staticVersionRe = regexp.MustCompile(`((?:href|src)\s*=\s*|:\s*)(["'])((?:\./|/)?static/)([^"'?#[:space:]]+\.(?:css|js))\?v=[0-9]+(["'])`)

type cachedAssetHash struct {
	size      int64
	modTime   time.Time
	checkedAt time.Time
	hash      string
}

// staticAssets serves embedded or live-from-disk web UI assets with automatic
// 8-character SHA-256 content-hash cache busting.
type staticAssets struct {
	fsys fs.FS
	live bool

	// Embedded mode: computed once at server startup.
	embeddedIndex   []byte
	embeddedETag    string
	embeddedVersion string
	embeddedHashes  map[string]string

	// Live-disk mode: guarded by mu; re-hashes when mtime/size changes.
	mu                sync.Mutex
	hashCache         map[string]cachedAssetHash
	cachedIndex       []byte
	cachedIndexETag   string
	cachedIndexHashes map[string]string
}

func newStaticAssets(fsys fs.FS, live bool) (*staticAssets, error) {
	info, err := fs.Stat(fsys, "index.html")
	if err != nil {
		return nil, fmt.Errorf("load web assets: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("load web assets: index.html is not a regular file")
	}
	a := &staticAssets{
		fsys: fsys,
		live: live,
	}
	if !live {
		names, err := staticAssetNames(fsys)
		if err != nil {
			return nil, fmt.Errorf("list web assets: %w", err)
		}
		hashes := make(map[string]string, len(names))
		var indexRaw []byte
		for _, name := range names {
			data, err := fs.ReadFile(fsys, name)
			if err != nil {
				if name != "index.html" && errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return nil, fmt.Errorf("load web asset %s: %w", name, err)
			}
			hashes[name] = shortSHA256(data)
			if name == "index.html" {
				indexRaw = data
			}
		}
		rendered := rewriteStaticAssetVersions(indexRaw, hashes)
		a.embeddedIndex = rendered
		a.embeddedETag = `"` + shortSHA256(rendered) + `"`
		a.embeddedVersion = computeCompositeVersion(hashes)
		a.embeddedHashes = hashes
		return a, nil
	}

	a.hashCache = make(map[string]cachedAssetHash)
	if _, _, err := a.renderLiveIndex(); err != nil {
		return nil, fmt.Errorf("load web assets: %w", err)
	}
	return a, nil
}

// StaticVersion returns the current 8-char SHA-256 composite version hash of the
// served frontend assets. In live-disk mode it reflects on-disk edits immediately.
func (a *staticAssets) StaticVersion() string {
	if !a.live {
		return a.embeddedVersion
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	hashes, err := a.liveHashesLocked()
	if err != nil {
		return ""
	}
	return computeCompositeVersion(hashes)
}

func (a *staticAssets) serveIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	if !a.live {
		w.Header().Set("ETag", a.embeddedETag)
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(a.embeddedIndex))
		return
	}
	body, etag, err := a.renderLiveIndex()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Failed to load index.html", http.StatusInternalServerError)
		return
	}
	w.Header().Set("ETag", etag)
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(body))
}

func (a *staticAssets) serveAsset(w http.ResponseWriter, r *http.Request, path string) {
	if path == "index.html" {
		a.serveIndex(w, r)
		return
	}
	file, err := a.fsys.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	content, seekable := file.(io.ReadSeeker)
	if err != nil || !info.Mode().IsRegular() || !seekable {
		http.NotFound(w, r)
		return
	}
	modTime := info.ModTime()
	if a.live {
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		// Rely on exact ETag rather than 1-second Last-Modified so rapid edits
		// within the same second cannot trigger stale 304 responses.
		modTime = time.Time{}
		if isVersionedStaticAsset(path) {
			a.mu.Lock()
			cached, ok := a.hashCache[path]
			cacheValid := ok &&
				cached.size == info.Size() &&
				cached.modTime.Equal(info.ModTime()) &&
				cached.checkedAt.Sub(cached.modTime) >= liveStatSettleWait
			a.mu.Unlock()
			if cacheValid {
				w.Header().Set("ETag", `"`+cached.hash+`"`)
			} else {
				data, readErr := io.ReadAll(file)
				if readErr != nil {
					http.Error(w, "Failed to read static asset", http.StatusInternalServerError)
					return
				}
				hash := shortSHA256(data)
				a.mu.Lock()
				if int64(len(data)) == info.Size() {
					a.hashCache[path] = cachedAssetHash{
						size:      info.Size(),
						modTime:   info.ModTime(),
						checkedAt: time.Now(),
						hash:      hash,
					}
				} else {
					delete(a.hashCache, path)
				}
				a.mu.Unlock()
				w.Header().Set("ETag", `"`+hash+`"`)
				content = bytes.NewReader(data)
			}
		} else {
			w.Header().Set("ETag", fmt.Sprintf(`W/"%x-%x"`, info.Size(), info.ModTime().UnixNano()))
		}
	} else if hash, ok := a.embeddedHashes[path]; ok {
		w.Header().Set("ETag", `"`+hash+`"`)
		if r.URL.Query().Get("v") == hash {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
	}
	if strings.HasSuffix(strings.ToLower(path), ".webmanifest") {
		w.Header().Set("Content-Type", "application/manifest+json")
	}
	http.ServeContent(w, r, info.Name(), modTime, content)
}

func (a *staticAssets) renderLiveIndex() ([]byte, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	hashes, err := a.liveHashesLocked()
	if err != nil {
		return nil, "", err
	}
	if a.cachedIndex != nil && maps.Equal(a.cachedIndexHashes, hashes) {
		return a.cachedIndex, a.cachedIndexETag, nil
	}
	raw, err := fs.ReadFile(a.fsys, "index.html")
	if err != nil {
		return nil, "", err
	}
	rendered := rewriteStaticAssetVersions(raw, hashes)
	etag := `"` + shortSHA256(rendered) + `"`
	a.cachedIndex = rendered
	a.cachedIndexETag = etag
	a.cachedIndexHashes = hashes
	return rendered, etag, nil
}

func (a *staticAssets) liveAssetHashLocked(name string) (string, bool, error) {
	info, err := fs.Stat(a.fsys, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			delete(a.hashCache, name)
			return "", false, nil
		}
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		delete(a.hashCache, name)
		return "", false, nil
	}
	// Reuse cached hash only when size and mtime match and the previous read
	// happened after the filesystem's coarse mtime tick settled past modTime.
	if cached, ok := a.hashCache[name]; ok &&
		cached.size == info.Size() &&
		cached.modTime.Equal(info.ModTime()) &&
		cached.checkedAt.Sub(cached.modTime) >= liveStatSettleWait {
		return cached.hash, true, nil
	}
	file, err := a.fsys.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			delete(a.hashCache, name)
			return "", false, nil
		}
		return "", false, err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil {
		return "", false, err
	}
	if !openedInfo.Mode().IsRegular() {
		delete(a.hashCache, name)
		return "", false, nil
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return "", false, err
	}
	hash := shortSHA256(data)
	if int64(len(data)) == openedInfo.Size() {
		a.hashCache[name] = cachedAssetHash{
			size:      openedInfo.Size(),
			modTime:   openedInfo.ModTime(),
			checkedAt: time.Now(),
			hash:      hash,
		}
	} else {
		delete(a.hashCache, name)
	}
	return hash, true, nil
}

// staticAssetNames lists index.html and every first-party stylesheet and script,
// including the ES modules under app/. Vendored assets are versioned by hand.
func staticAssetNames(fsys fs.FS) ([]string, error) {
	names := []string{"index.html"}
	err := fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == vendorStaticDir {
				return fs.SkipDir
			}
			return nil
		}
		if isVersionedStaticAsset(name) {
			names = append(names, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

func (a *staticAssets) liveHashesLocked() (map[string]string, error) {
	names, err := staticAssetNames(a.fsys)
	if err != nil {
		return nil, err
	}
	hashes := make(map[string]string, len(names))
	for _, name := range names {
		hash, ok, err := a.liveAssetHashLocked(name)
		if err == nil && ok {
			hashes[name] = hash
		} else if name == "index.html" {
			if err == nil {
				err = fs.ErrNotExist
			}
			return nil, err
		}
	}
	// A deleted module can be recreated with the same size and mtime.
	for name := range a.hashCache {
		if _, present := hashes[name]; !present {
			delete(a.hashCache, name)
		}
	}
	return hashes, nil
}

func isVersionedStaticAsset(name string) bool {
	ext := path.Ext(name)
	return !strings.HasPrefix(name, vendorStaticDir+"/") && (ext == ".css" || ext == ".js")
}

func shortSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:staticHashLength]
}

func computeCompositeVersion(hashes map[string]string) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write([]byte(hashes[name]))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:staticHashLength]
}

func rewriteStaticAssetVersions(html []byte, hashes map[string]string) []byte {
	matches := staticVersionRe.FindAllSubmatchIndex(html, -1)
	if len(matches) == 0 {
		return html
	}
	var out bytes.Buffer
	out.Grow(len(html) + len(matches)*8)
	last := 0
	for _, m := range matches {
		out.Write(html[last:m[0]])
		openQuote := html[m[4]:m[5]]
		closeQuote := html[m[10]:m[11]]
		asset := string(html[m[8]:m[9]])
		hash := hashes[asset]
		if !bytes.Equal(openQuote, closeQuote) || hash == "" {
			out.Write(html[m[0]:m[1]])
		} else {
			out.Write(html[m[2]:m[3]])
			out.Write(openQuote)
			out.Write(html[m[6]:m[7]])
			out.WriteString(asset)
			out.WriteString("?v=")
			out.WriteString(hash)
			out.Write(closeQuote)
		}
		last = m[1]
	}
	out.Write(html[last:])
	return out.Bytes()
}
