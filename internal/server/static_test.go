package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func sha8(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:8]
}

// Keep the real application entry points explicit, including every split asset.
var frontendEntryAssets = []string{
	"styles.css", "usage.css", "chat.css", "dom.js", "code-highlight.js", "math.js", "i18n.js", "usage.js", "preview.js", "channel-plan.js", "app.js",
}

func expectedStaticVersion(hashes map[string]string) string {
	lines := make([]string, 0, len(hashes))
	for name, hash := range hashes {
		lines = append(lines, name+"\x00"+hash+"\n")
	}
	sort.Strings(lines)
	return sha8([]byte(strings.Join(lines, "")))
}

func TestStaticMermaidVendor(t *testing.T) {
	f := setup(t, nil, "")
	for _, file := range []string{"mermaid.min.js", "html-labels.min.js"} {
		path := "static/vendor/mermaid/" + file
		want, err := terrace.StaticFS.ReadFile(path)
		must(t, err)
		got, _ := f.raw("GET", "/"+path+"?v=13.0.0", nil, map[string]string{"Accept-Encoding": "identity"}, 200)
		eq(t, sha8(got), sha8(want))
	}
}

func TestEmbeddedStaticHashingHealthzAndWS(t *testing.T) {
	f := setup(t, nil, "")

	embedded, err := fs.Sub(terrace.StaticFS, "static")
	must(t, err)
	wantHashes := map[string]string{}
	for _, name := range append([]string{"index.html"}, frontendEntryAssets...) {
		data, err := fs.ReadFile(embedded, name)
		must(t, err)
		wantHashes[name] = sha8(data)
	}

	body, hdr := f.raw("GET", "/", nil, nil, 200)
	html := string(body)
	if cc := hdr.Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
		t.Fatalf("index Cache-Control = %q, want no-cache", cc)
	}
	etag := hdr.Get("ETag")
	if etag == "" {
		t.Fatal("index missing ETag header")
	}
	for _, name := range frontendEntryAssets {
		hash := wantHashes[name]
		wantRef := "static/" + name + "?v=" + hash + `"`
		if !strings.Contains(html, wantRef) {
			t.Errorf("served embedded index.html missing %q", wantRef)
		}
		if strings.Contains(html, "static/"+name+`?v=76"`) {
			t.Errorf("embedded index.html retained fallback version for %s", name)
		}
		asset, assetHdr := f.raw("GET", "/static/"+name+"?v="+hash, nil, map[string]string{"Accept-Encoding": "identity"}, 200)
		eq(t, sha8(asset), hash)
		eq(t, assetHdr.Get("ETag"), `"`+hash+`"`)
		if cc := assetHdr.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("embedded %s Cache-Control = %q, want immutable", name, cc)
		}
	}

	// Every ES module under app/ is embedded, hashed in the import map and served immutable.
	modules, err := fs.Glob(embedded, "app/*.js")
	must(t, err)
	if len(modules) == 0 {
		t.Fatal("embedded static/app has no modules")
	}
	for _, name := range append(modules, "model3d-viewer.js") {
		data, err := fs.ReadFile(embedded, name)
		must(t, err)
		hash := sha8(data)
		wantHashes[name] = hash
		wantEntry := `"./static/` + name + `": "./static/` + name + "?v=" + hash + `"`
		if !strings.Contains(html, wantEntry) {
			t.Errorf("served embedded import map missing %s", wantEntry)
		}
		asset, assetHdr := f.raw("GET", "/static/"+name+"?v="+hash, nil, map[string]string{"Accept-Encoding": "identity"}, 200)
		eq(t, sha8(asset), hash)
		if ct := assetHdr.Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
			t.Errorf("embedded %s Content-Type = %q, want text/javascript", name, ct)
		}
		if cc := assetHdr.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("embedded %s Cache-Control = %q, want immutable", name, cc)
		}
	}

	// The service worker is served at /sw.js, not from the page, but a change
	// to it is still a new frontend version.
	workers, err := fs.Glob(embedded, "sw/*.js")
	must(t, err)
	if len(workers) == 0 {
		t.Fatal("embedded static/sw has no service worker")
	}
	for _, name := range workers {
		data, err := fs.ReadFile(embedded, name)
		must(t, err)
		wantHashes[name] = sha8(data)
	}

	// Conditional GET with matching ETag returns 304 Not Modified.
	f.raw("GET", "/", nil, map[string]string{"If-None-Match": etag}, 304)

	// /healthz exposes status, version, and consistent static_version.
	healthBytes := f.request("GET", "/healthz", nil, 200)
	health := decodeResponse[response](t, healthBytes)
	eq(t, health["status"], any("ok"))
	version, _ := health["version"].(string)
	staticVer, _ := health["static_version"].(string)
	if version == "" {
		t.Fatalf("/healthz missing version: %+v", health)
	}
	eq(t, staticVer, expectedStaticVersion(wantHashes))
	// Embedded mode stays consistent across calls.
	health2 := decodeResponse[response](t, f.request("GET", "/healthz", nil, 200))
	eq(t, health2["static_version"], any(staticVer))

	// WebSocket ws.hello carries matching static_version and version.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn := f.dialWS("", nil)
	defer conn.CloseNow()
	var hello model.Event
	must(t, wsjson.Read(ctx, conn, &hello))
	eq(t, hello.Type, "ws.hello")
	eq(t, hello.Data["static_version"], any(staticVer))
	eq(t, hello.Data["version"], any(version))
}

func TestLiveStaticDirHotReloadAndCacheHeaders(t *testing.T) {
	dir := t.TempDir()
	index := `<!DOCTYPE html><html>`
	hashes := map[string]string{}
	write := func(name, body string) {
		t.Helper()
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0600))
		hashes[name] = sha8([]byte(body))
	}
	for _, name := range frontendEntryAssets {
		if strings.HasSuffix(name, ".css") {
			index += `<link rel="stylesheet" href="static/` + name + `?v=58">`
		} else {
			index += `<script src="static/` + name + `?v=58"></script>`
		}
		write(name, "/* v1: "+name+" */")
	}
	// Simulate a new module that is referenced before its file is saved.
	index += `<script src="static/extra-feature.js?v=58"></script></html>`
	write("index.html", index)

	// Configure via Config.StaticDir (as populated from TERRACE_STATIC_DIR).
	f := setup(t, func(cfg *config.Config) { cfg.StaticDir = dir }, "")
	assertIndex := func(html string) {
		t.Helper()
		for _, name := range append([]string{"extra-feature.js"}, frontendEntryAssets...) {
			hash := hashes[name]
			if hash == "" {
				hash = "58"
			}
			if !strings.Contains(html, "static/"+name+"?v="+hash+`"`) {
				t.Errorf("served live index missing %s at version %s: %s", name, hash, html)
			}
		}
	}
	assertVersion := func() string {
		t.Helper()
		health := decodeResponse[response](t, f.request("GET", "/healthz", nil, 200))
		want := expectedStaticVersion(hashes)
		eq(t, health["static_version"], any(want))
		return want
	}

	body, hdr := f.raw("GET", "/", nil, nil, 200)
	assertIndex(string(body))
	eq(t, hdr.Get("Cache-Control"), "no-cache, must-revalidate")
	indexETag := hdr.Get("ETag")
	if indexETag == "" {
		t.Fatal("live index missing ETag")
	}
	assertVersion()

	for _, name := range frontendEntryAssets {
		oldHash := hashes[name]
		assetPath := "/static/" + name
		oldBody, oldHeaders := f.raw("GET", assetPath, nil, map[string]string{"Accept-Encoding": "identity"}, 200)
		eq(t, sha8(oldBody), oldHash)
		eq(t, oldHeaders.Get("ETag"), `"`+oldHash+`"`)

		// Change the same number of bytes to guard against coarse mtime ticks.
		content := "/* v2: " + name + " */"
		write(name, content)
		// Observe the edit through health and HTML before fetching the asset itself.
		assertVersion()
		body, hdr = f.raw("GET", "/", nil, map[string]string{"If-None-Match": indexETag}, 200)
		assertIndex(string(body))
		if hdr.Get("ETag") == indexETag {
			t.Fatalf("live index ETag did not change after editing %s", name)
		}
		indexETag = hdr.Get("ETag")

		assetBody, assetHeaders := f.raw("GET", assetPath, nil, map[string]string{
			"Accept-Encoding": "identity",
			"If-None-Match":   oldHeaders.Get("ETag"),
		}, 200)
		eq(t, string(assetBody), content)
		eq(t, assetHeaders.Get("ETag"), `"`+hashes[name]+`"`)
		eq(t, assetHeaders.Get("Cache-Control"), "no-cache, must-revalidate")
	}

	// The /static/index.html entry point picks up files with a future mtime.
	write("app.js", "console.log('v3-hot-reloaded');")
	appPath := filepath.Join(dir, "app.js")
	future := time.Now().Add(2 * time.Second)
	must(t, os.Chtimes(appPath, future, future))
	body, _ = f.raw("GET", "/static/index.html", nil, nil, 200)
	assertIndex(string(body))
	assertVersion()

	extra := "extra-feature.js"
	extraPath := filepath.Join(dir, extra)
	past := time.Now().Add(-time.Minute)
	write(extra, "window.extraFeature = true;")
	must(t, os.Chtimes(extraPath, past, past))
	body, _ = f.raw("GET", "/", nil, nil, 200)
	assertIndex(string(body))
	assertVersion()
	must(t, os.Remove(extraPath))
	delete(hashes, extra)
	body, _ = f.raw("GET", "/", nil, nil, 200)
	assertIndex(string(body))
	assertVersion()

	// A replacement with the deleted file's size and mtime still gets a new hash.
	write(extra, "window.extraFeature = null;")
	must(t, os.Chtimes(extraPath, past, past))
	body, _ = f.raw("GET", "/", nil, nil, 200)
	assertIndex(string(body))
	staticVersion := assertVersion()

	// A module under app/ is hashed in the import map, and an edit changes its hash and the version.
	must(t, os.Mkdir(filepath.Join(dir, "app"), 0700))
	write("app/feature.js", "export const v = 1;")
	write("index.html", index+`<script type="importmap">{"imports": {"./static/app/feature.js": "./static/app/feature.js?v=58"}}</script>`)
	body, _ = f.raw("GET", "/", nil, nil, 200)
	if want := `"./static/app/feature.js?v=` + hashes["app/feature.js"] + `"`; !strings.Contains(string(body), want) {
		t.Fatalf("live import map missing %s: %s", want, body)
	}
	assertVersion()
	write("app/feature.js", "export const v = 2;")
	body, _ = f.raw("GET", "/", nil, nil, 200)
	if want := `"./static/app/feature.js?v=` + hashes["app/feature.js"] + `"`; !strings.Contains(string(body), want) {
		t.Fatalf("live import map missing edited %s: %s", want, body)
	}
	moduleBody, moduleHdr := f.raw("GET", "/static/app/feature.js", nil, map[string]string{"Accept-Encoding": "identity"}, 200)
	eq(t, string(moduleBody), "export const v = 2;")
	eq(t, moduleHdr.Get("ETag"), `"`+hashes["app/feature.js"]+`"`)
	staticVersion = assertVersion()

	// New WebSocket handshakes expose the same current static_version.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn := f.dialWS("", nil)
	defer conn.CloseNow()
	var hello model.Event
	must(t, wsjson.Read(ctx, conn, &hello))
	eq(t, hello.Type, "ws.hello")
	eq(t, hello.Data["static_version"], any(staticVersion))

	if _, err := newStaticAssets(os.DirFS(t.TempDir()), true); err == nil {
		t.Fatal("expected missing index.html in live static dir to fail")
	}
}

func TestRewriteStaticAssetVersionsEdgeCases(t *testing.T) {
	hashes := map[string]string{
		"styles.css": "11111111",
		"math.js":    "44444444",
		"i18n.js":    "22222222",
		"app.js":     "33333333",
	}
	in := `<link href="/static/styles.css?v=99"><script src="static/math.js?v=53"></script><script src='static/app.js?v=123'></script><img src="static/icons/icon.svg?v=16"><script src="static/vendor/legacy.js?v=12"></script><a href="static/app.js?v=1'>`
	got := string(rewriteStaticAssetVersions([]byte(in), hashes))
	want := `<link href="/static/styles.css?v=11111111"><script src="static/math.js?v=44444444"></script><script src='static/app.js?v=33333333'></script><img src="static/icons/icon.svg?v=16"><script src="static/vendor/legacy.js?v=12"></script><a href="static/app.js?v=1'>`
	eq(t, got, want)

	// Import-map values and modules in subdirectories are rewritten; keys and vendor files are not.
	mapIn := `{"imports": {"./static/app/boot.js": "./static/app/boot.js?v=71", "./static/vendor/x.js": "./static/vendor/x.js?v=3"}}`
	mapGot := string(rewriteStaticAssetVersions([]byte(mapIn), map[string]string{"app/boot.js": "55555555"}))
	eq(t, mapGot, `{"imports": {"./static/app/boot.js": "./static/app/boot.js?v=55555555", "./static/vendor/x.js": "./static/vendor/x.js?v=3"}}`)

	// Missing asset in hashes leaves tag untouched.
	gotMissing := string(rewriteStaticAssetVersions([]byte(`<link href="static/styles.css?v=51">`), map[string]string{}))
	eq(t, gotMissing, `<link href="static/styles.css?v=51">`)

	// Missing static asset returns 404 cleanly without panic.
	f := setup(t, nil, "")
	res, err := http.Get(f.web.URL + "/static/does-not-exist.js")
	must(t, err)
	res.Body.Close()
	eq(t, res.StatusCode, http.StatusNotFound)
}
