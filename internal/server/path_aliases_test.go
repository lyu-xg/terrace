package server

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestPathAliasesReadOnlyFallback(t *testing.T) {
	legacyRoot := filepath.Join(t.TempDir(), "legacy-home")
	var currentHome, specialTarget string

	f := setup(t, func(cfg *config.Config) {
		currentHome = cfg.WorkspaceScanRoot
		specialTarget = filepath.Join(currentHome, "special-target")
		cfg.FileScope = "workspace"
		cfg.PathAliases = []config.PathAlias{
			{From: filepath.Join(legacyRoot, "special"), To: specialTarget},
			{From: legacyRoot, To: currentHome},
		}
	}, "")

	ws := filepath.Join(currentHome, "ws-main")
	must(t, os.MkdirAll(filepath.Join(ws, "sub"), 0755))
	must(t, os.MkdirAll(specialTarget, 0755))

	notePath := filepath.Join(ws, "note.txt")
	must(t, os.WriteFile(notePath, []byte("line1\nline2\n"), 0644))
	pngBytes := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 24)
	imgPath := filepath.Join(ws, "photo.png")
	must(t, os.WriteFile(imgPath, []byte(pngBytes), 0644))
	spacedPath := filepath.Join(ws, "my file.txt")
	must(t, os.WriteFile(spacedPath, []byte("spaced content"), 0644))
	subFile := filepath.Join(ws, "sub", "child.txt")
	must(t, os.WriteFile(subFile, []byte("child content"), 0644))
	specialFile := filepath.Join(specialTarget, "item.txt")
	must(t, os.WriteFile(specialFile, []byte("from-special"), 0644))

	p := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "AliasFallback", "workspace_path": ws, "extra_dirs": []string{specialTarget},
	}, 200))
	base := "/api/projects/" + p.Project.ID

	canonicalNote, err := canonicalPath(notePath)
	must(t, err)
	canonicalSpaced, err := canonicalPath(spacedPath)
	must(t, err)
	canonicalSubDir, err := canonicalPath(filepath.Join(ws, "sub"))
	must(t, err)
	canonicalSpecial, err := canonicalPath(specialFile)
	must(t, err)

	// 1. fileInfo resolves file:// URL with line anchor and returns canonical new path + URLs.
	legacyNote := filepath.Join(legacyRoot, "ws-main", "note.txt")
	meta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape("file://"+legacyNote+"#L10-L20"), nil, 200))
	eq(t, meta.Path, canonicalNote)
	eq(t, meta.LineAnchor, "L10-L20")
	eq(t, meta.OutsideWorkspace, false)
	eq(t, *meta.ContentText, "line1\nline2\n")
	if !strings.Contains(meta.RawURL, url.QueryEscape(canonicalNote)) || !strings.Contains(meta.DownloadURL, url.QueryEscape(canonicalNote)) {
		t.Fatalf("expected canonical new path in URLs, got raw=%q download=%q", meta.RawURL, meta.DownloadURL)
	}

	// 2. fileInfo resolves plain path with #L anchor.
	plainMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(legacyNote+"#L2-L4"), nil, 200))
	eq(t, plainMeta.Path, canonicalNote)
	eq(t, plainMeta.LineAnchor, "L2-L4")

	// 3. fileInfo resolves URL-encoded spaces in file:// URL with #L anchor.
	legacySpacedURL := "file://" + filepath.Join(legacyRoot, "ws-main", "my%20file.txt") + "#L3"
	spacedMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(legacySpacedURL), nil, 200))
	eq(t, spacedMeta.Path, canonicalSpaced)
	eq(t, spacedMeta.LineAnchor, "L3")
	eq(t, *spacedMeta.ContentText, "spaced content")

	// 4. fileRaw serves inline and download responses via old path.
	legacyImg := filepath.Join(legacyRoot, "ws-main", "photo.png")
	rawInline, inlineHdr := f.raw("GET", base+"/files/raw?path="+url.QueryEscape("file://"+legacyImg), nil, nil, 200)
	eq(t, string(rawInline), pngBytes)
	eq(t, strings.HasPrefix(inlineHdr.Get("Content-Disposition"), "inline;"), true)

	rawDL, dlHdr := f.raw("GET", base+"/files/raw?path="+url.QueryEscape(legacyImg)+"&download=1", nil, nil, 200)
	eq(t, string(rawDL), pngBytes)
	eq(t, strings.HasPrefix(dlHdr.Get("Content-Disposition"), "attachment;"), true)

	// 5. listFiles resolves missing old directory path and reports canonical new directory & entries.
	legacySubDir := filepath.Join(legacyRoot, "ws-main", "sub")
	listed := decodeResponse[struct {
		Dir     string          `json:"dir"`
		Parent  *string         `json:"parent"`
		Entries []fileListEntry `json:"entries"`
	}](t, f.request("GET", base+"/files/list?dir="+url.QueryEscape(legacySubDir), nil, 200))
	eq(t, listed.Dir, canonicalSubDir)
	if listed.Parent == nil {
		t.Fatal("expected parent directory for aliased subdir")
	}
	canonicalWS, err := canonicalPath(ws)
	must(t, err)
	eq(t, *listed.Parent, canonicalWS)
	eq(t, len(listed.Entries), 1)
	eq(t, listed.Entries[0].Path, filepath.Join(canonicalSubDir, "child.txt"))

	// 5b. listFiles on aliased workspace root keeps parent nil under workspace scope (no scope escape).
	legacyWS := filepath.Join(legacyRoot, "ws-main")
	rootListed := decodeResponse[struct {
		Dir              string          `json:"dir"`
		Parent           *string         `json:"parent"`
		RelPath          string          `json:"rel_path"`
		OutsideWorkspace bool            `json:"outside_workspace"`
		Entries          []fileListEntry `json:"entries"`
	}](t, f.request("GET", base+"/files/list?dir="+url.QueryEscape(legacyWS), nil, 200))
	eq(t, rootListed.Dir, canonicalWS)
	if rootListed.Parent != nil {
		t.Fatalf("expected nil parent at workspace root under workspace scope, got %q", *rootListed.Parent)
	}
	eq(t, rootListed.RelPath, ".")
	eq(t, rootListed.OutsideWorkspace, false)

	// 6. Longest-prefix alias wins over shorter parent alias (both file and exact directory match).
	legacySpecial := filepath.Join(legacyRoot, "special", "item.txt")
	specialMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(legacySpecial), nil, 200))
	eq(t, specialMeta.Path, canonicalSpecial)
	eq(t, *specialMeta.ContentText, "from-special")

	canonicalSpecialDir, err := canonicalPath(specialTarget)
	must(t, err)
	exactListed := decodeResponse[struct {
		Dir     string          `json:"dir"`
		Entries []fileListEntry `json:"entries"`
	}](t, f.request("GET", base+"/files/list?dir="+url.QueryEscape(filepath.Join(legacyRoot, "special")), nil, 200))
	eq(t, exactListed.Dir, canonicalSpecialDir)
	eq(t, len(exactListed.Entries), 1)
	eq(t, exactListed.Entries[0].Path, canonicalSpecial)
}

func TestPathAliasesOriginalWinsAndENOTDIRFallback(t *testing.T) {
	existingOld := t.TempDir()
	fileBlocker := filepath.Join(t.TempDir(), "blocker-file")
	must(t, os.WriteFile(fileBlocker, []byte("not a dir"), 0644))

	var currentHome string
	f := setup(t, func(cfg *config.Config) {
		currentHome = cfg.WorkspaceScanRoot
		cfg.FileScope = "host"
		cfg.PathAliases = []config.PathAlias{
			{From: existingOld, To: currentHome},
			{From: fileBlocker, To: currentHome},
		}
	}, "")

	ws := filepath.Join(currentHome, "ws")
	must(t, os.MkdirAll(ws, 0755))
	p := f.project("OriginalWins", ws)
	base := "/api/projects/" + p.Project.ID

	oldFile := filepath.Join(existingOld, "both.txt")
	newFile := filepath.Join(currentHome, "both.txt")
	onlyNew := filepath.Join(currentHome, "only-new.txt")
	must(t, os.WriteFile(oldFile, []byte("from-original"), 0644))
	must(t, os.WriteFile(newFile, []byte("from-aliased"), 0644))
	must(t, os.WriteFile(onlyNew, []byte("only-in-new"), 0644))

	canonicalOld, err := canonicalPath(oldFile)
	must(t, err)
	canonicalOnlyNew, err := canonicalPath(onlyNew)
	must(t, err)

	// Existing original file takes precedence over the alias target.
	meta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(oldFile), nil, 200))
	eq(t, meta.Path, canonicalOld)
	eq(t, *meta.ContentText, "from-original")

	// Missing file under an existing old directory still falls back to alias.
	fallbackMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(filepath.Join(existingOld, "only-new.txt")), nil, 200))
	eq(t, fallbackMeta.Path, canonicalOnlyNew)
	eq(t, *fallbackMeta.ContentText, "only-in-new")

	// ENOTDIR when an ancestor component at the old path is a plain regular file falls back cleanly (plain and with #L anchor).
	enotdirPlain := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(filepath.Join(fileBlocker, "only-new.txt")), nil, 200))
	eq(t, enotdirPlain.Path, canonicalOnlyNew)
	eq(t, enotdirPlain.LineAnchor, "")
	eq(t, *enotdirPlain.ContentText, "only-in-new")

	enotdirMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(filepath.Join(fileBlocker, "only-new.txt")+"#L1"), nil, 200))
	eq(t, enotdirMeta.Path, canonicalOnlyNew)
	eq(t, enotdirMeta.LineAnchor, "L1")
	eq(t, *enotdirMeta.ContentText, "only-in-new")
}

func TestPathAliasesNeverApplyToWrites(t *testing.T) {
	legacyRoot := filepath.Join(t.TempDir(), "legacy-home")

	for _, scope := range []struct {
		name       string
		wantStatus int
	}{
		{name: "workspace", wantStatus: 403},
		{name: "host", wantStatus: 404},
	} {
		t.Run(scope.name, func(t *testing.T) {
			var currentHome string
			f := setup(t, func(cfg *config.Config) {
				currentHome = cfg.WorkspaceScanRoot
				cfg.FileScope = scope.name
				cfg.PathAliases = []config.PathAlias{{From: legacyRoot, To: currentHome}}
			}, "")

			ws := filepath.Join(currentHome, "ws")
			must(t, os.MkdirAll(ws, 0755))
			target := filepath.Join(ws, "doc.txt")
			must(t, os.WriteFile(target, []byte("original"), 0644))
			p := f.project("WriteNoAlias-"+scope.name, ws)
			base := "/api/projects/" + p.Project.ID

			legacyTarget := filepath.Join(legacyRoot, "ws", "doc.txt")
			// Read via old path succeeds.
			meta := decodeResponse[fileMetadata](t, f.request("GET",
				base+"/files/info?path="+url.QueryEscape(legacyTarget), nil, 200))
			eq(t, *meta.ContentText, "original")

			// Write via old path must be rejected (both edit and create+force).
			f.request("PUT", base+"/files/content", map[string]any{
				"path": legacyTarget, "content": "overwritten", "force": true,
			}, scope.wantStatus)
			f.request("PUT", base+"/files/content", map[string]any{
				"path": legacyTarget, "content": "created", "create": true, "force": true,
			}, scope.wantStatus)

			got, err := os.ReadFile(target)
			must(t, err)
			eq(t, string(got), "original")

			// Writing through the canonical path returned by fileInfo works.
			f.request("PUT", base+"/files/content", map[string]any{
				"path": meta.Path, "content": "updated-canonical", "force": true,
			}, 200)
			got, err = os.ReadFile(target)
			must(t, err)
			eq(t, string(got), "updated-canonical")
		})
	}
}

func TestPathAliasesBoundaryAndRelativeSafety(t *testing.T) {
	baseTmp := t.TempDir()
	legacyHome := filepath.Join(baseTmp, "legacy-home")
	var currentHome string

	f := setup(t, func(cfg *config.Config) {
		currentHome = cfg.WorkspaceScanRoot
		cfg.FileScope = "workspace"
		cfg.PathAliases = []config.PathAlias{{From: legacyHome, To: currentHome}}
	}, "")

	ws := filepath.Join(currentHome, "ws")
	must(t, os.MkdirAll(ws, 0755))
	must(t, os.WriteFile(filepath.Join(ws, "ok.txt"), []byte("ok"), 0644))
	p := f.project("BoundarySafety", ws)
	base := "/api/projects/" + p.Project.ID

	// Sibling prefix /legacy-home2 must not match /legacy-home.
	siblingPath := filepath.Join(baseTmp, "legacy-home2", "ws", "ok.txt")
	f.request("GET", base+"/files/info?path="+url.QueryEscape(siblingPath), nil, 403)

	// Path traversal out of alias prefix must not match /legacy-home.
	outsideFile := filepath.Join(baseTmp, "outside.txt")
	must(t, os.WriteFile(outsideFile, []byte("outside"), 0644))
	traversal := legacyHome + "/../outside.txt"
	f.request("GET", base+"/files/info?path="+url.QueryEscape(traversal), nil, 403)

	// Even with host scope, sibling prefix must not remap to currentHome.
	f.cfg.FileScope = "host"
	f.request("GET", base+"/files/info?path="+url.QueryEscape(siblingPath), nil, 404)

	// Relative paths must never be rewritten by aliases even if workspace itself is an alias source.
	f.cfg.FileScope = "workspace"
	altWS := filepath.Join(currentHome, "alt-ws")
	must(t, os.MkdirAll(altWS, 0755))
	must(t, os.WriteFile(filepath.Join(altWS, "rel-only.txt"), []byte("alt"), 0644))
	f.cfg.PathAliases = []config.PathAlias{{From: ws, To: altWS}}
	f.request("GET", base+"/files/info?path=rel-only.txt", nil, 404)
}

func TestPathAliasesSymlinkAndPrivateChatIsolation(t *testing.T) {
	legacyData := filepath.Join(t.TempDir(), "legacy-data")
	legacyExisting := t.TempDir()
	var currentHome string

	f := setup(t, func(cfg *config.Config) {
		currentHome = cfg.WorkspaceScanRoot
		cfg.FileScope = "host"
		cfg.PathAliases = []config.PathAlias{
			{From: legacyData, To: cfg.DataDir},
			{From: legacyExisting, To: currentHome},
		}
	}, "")

	ws := filepath.Join(currentHome, "ws")
	must(t, os.MkdirAll(ws, 0755))
	p := f.project("PrivateChatSafety", ws)
	base := "/api/projects/" + p.Project.ID

	// Create sensitive files inside Chat sandbox and Chat uploads.
	sandboxDir := filepath.Join(f.cfg.DataDir, "chat-sandbox")
	chatUploadDir := filepath.Join(f.cfg.UploadsDir, "chat_secret")
	must(t, os.MkdirAll(sandboxDir, 0700))
	must(t, os.MkdirAll(chatUploadDir, 0700))
	sandboxFile := filepath.Join(sandboxDir, "secret.txt")
	chatUploadFile := filepath.Join(chatUploadDir, "pic.png")
	must(t, os.WriteFile(sandboxFile, []byte("top-secret"), 0600))
	must(t, os.WriteFile(chatUploadFile, []byte("chat-upload"), 0600))

	// Direct alias into chat-sandbox, uploads/chat_*, and projects.db must all be blocked (404) even under host scope.
	for _, rel := range []string{
		filepath.Join("chat-sandbox", "secret.txt"),
		filepath.Join("uploads", "chat_secret", "pic.png"),
		"projects.db",
	} {
		oldPath := filepath.Join(legacyData, rel)
		f.request("GET", base+"/files/info?path="+url.QueryEscape(oldPath), nil, 404)
		f.request("GET", base+"/files/raw?path="+url.QueryEscape(oldPath), nil, 404)
	}

	// Alias target that is a symlink into chat-sandbox must also be blocked (404).
	linkToSandbox := filepath.Join(ws, "sneaky-link.txt")
	must(t, os.Symlink(sandboxFile, linkToSandbox))
	f.request("GET", base+"/files/info?path="+url.QueryEscape(filepath.Join(legacyExisting, "ws", "sneaky-link.txt")), nil, 404)

	// Dangling symlink at the original path must NOT redirect to an existing aliased target.
	must(t, os.WriteFile(filepath.Join(currentHome, "dangling.txt"), []byte("should-not-redirect"), 0644))
	danglingOriginal := filepath.Join(legacyExisting, "dangling.txt")
	must(t, os.Symlink(filepath.Join(t.TempDir(), "nowhere"), danglingOriginal))
	f.request("GET", base+"/files/info?path="+url.QueryEscape(danglingOriginal), nil, 404)

	// Dangling symlink whose target traverses a regular file (ENOTDIR from EvalSymlinks) must NOT redirect to an aliased target.
	regularTarget := filepath.Join(t.TempDir(), "regular-file")
	must(t, os.WriteFile(regularTarget, []byte("not a directory"), 0644))
	must(t, os.WriteFile(filepath.Join(currentHome, "enotdir-link.txt"), []byte("should-not-redirect"), 0644))
	enotdirSymlink := filepath.Join(legacyExisting, "enotdir-link.txt")
	must(t, os.Symlink(filepath.Join(regularTarget, "child"), enotdirSymlink))
	f.request("GET", base+"/files/info?path="+url.QueryEscape(enotdirSymlink), nil, 404)
	f.request("GET", base+"/files/raw?path="+url.QueryEscape(enotdirSymlink), nil, 404)

	// Intermediate symlink whose target traverses a regular file must also NOT redirect to an aliased target.
	must(t, os.MkdirAll(filepath.Join(currentHome, "enotdir-dir"), 0755))
	must(t, os.WriteFile(filepath.Join(currentHome, "enotdir-dir", "child.txt"), []byte("should-not-redirect"), 0644))
	enotdirDirSymlink := filepath.Join(legacyExisting, "enotdir-dir")
	must(t, os.Symlink(filepath.Join(regularTarget, "dir"), enotdirDirSymlink))
	f.request("GET", base+"/files/info?path="+url.QueryEscape(filepath.Join(enotdirDirSymlink, "child.txt")), nil, 404)
	f.request("GET", base+"/files/info?path="+url.QueryEscape(filepath.Join(enotdirDirSymlink, "child.txt")+"#L1"), nil, 404)

	// Permission error at the original path must NOT silently redirect to an aliased target.
	if os.Geteuid() != 0 {
		restrictedDir := filepath.Join(legacyExisting, "restricted")
		must(t, os.Mkdir(restrictedDir, 0700))
		must(t, os.MkdirAll(filepath.Join(currentHome, "restricted"), 0755))
		must(t, os.WriteFile(filepath.Join(currentHome, "restricted", "item.txt"), []byte("aliased"), 0644))
		must(t, os.Chmod(restrictedDir, 0000))
		t.Cleanup(func() { _ = os.Chmod(restrictedDir, 0700) })
		f.request("GET", base+"/files/info?path="+url.QueryEscape(filepath.Join(restrictedDir, "item.txt")), nil, 403)
	}
}

func TestPathAliasesScopeAndCrossProjectIsolation(t *testing.T) {
	legacyData := filepath.Join(t.TempDir(), "legacy-data")
	legacyHome := filepath.Join(t.TempDir(), "legacy-home")
	legacySystem := filepath.Join(t.TempDir(), "legacy-system")
	externalDir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(externalDir, "ext.txt"), []byte("external"), 0644))

	var currentHome string
	f := setup(t, func(cfg *config.Config) {
		currentHome = cfg.WorkspaceScanRoot
		cfg.FileScope = "workspace"
		cfg.PathAliases = []config.PathAlias{
			{From: legacyData, To: cfg.DataDir},
			{From: legacyHome, To: currentHome},
			{From: legacySystem, To: "/etc"},
		}
	}, "")

	wsA := filepath.Join(currentHome, "ws-a")
	wsB := filepath.Join(currentHome, "ws-b")
	homeNote := filepath.Join(currentHome, "home-only.txt")
	must(t, os.MkdirAll(wsA, 0755))
	must(t, os.MkdirAll(wsB, 0755))
	must(t, os.WriteFile(homeNote, []byte("home-note"), 0644))

	pA := f.project("AliasScopeA", wsA)
	pB := f.project("AliasScopeB", wsB)
	baseA := "/api/projects/" + pA.Project.ID
	baseB := "/api/projects/" + pB.Project.ID

	// Upload a file into project A.
	pngBytes := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 24)
	upRaw, _ := f.raw("POST", baseA+"/uploads", strings.NewReader(pngBytes), map[string]string{
		"X-Filename": "snap.png", "X-Thread-Id": pA.Coordinator.ID, "Content-Type": "image/png",
	}, 200)
	upAtt := decodeResponse[struct{ Attachment model.PublicAttachment }](t, upRaw).Attachment
	stored, err := f.store.GetAttachment(pA.Project.ID, upAtt.ID)
	must(t, err)

	relUpload, err := filepath.Rel(f.cfg.DataDir, stored.FilePath)
	must(t, err)
	legacyUploadPath := filepath.Join(legacyData, relUpload)
	canonicalUpload, err := canonicalPath(stored.FilePath)
	must(t, err)

	// Under workspace scope: project A can read its own migrated upload via old path.
	metaA := decodeResponse[fileMetadata](t, f.request("GET",
		baseA+"/files/info?path="+url.QueryEscape("file://"+legacyUploadPath), nil, 200))
	eq(t, metaA.Path, canonicalUpload)
	eq(t, metaA.PreviewKind, "image")
	eq(t, metaA.OutsideWorkspace, false)

	rawA, _ := f.raw("GET", baseA+"/files/raw?path="+url.QueryEscape(legacyUploadPath), nil, nil, 200)
	eq(t, string(rawA), pngBytes)

	// Cross-project isolation: project B must NOT access project A's migrated upload via old path (403).
	f.request("GET", baseB+"/files/info?path="+url.QueryEscape(legacyUploadPath), nil, 403)
	f.request("GET", baseB+"/files/raw?path="+url.QueryEscape(legacyUploadPath), nil, 403)

	// Missing aliased target preserves normal 404/403 behavior without leaking existence.
	missingUploadA := filepath.Join(legacyData, "uploads", pA.Project.ID, "missing.png")
	f.request("GET", baseA+"/files/info?path="+url.QueryEscape(missingUploadA), nil, 404)
	f.request("GET", baseB+"/files/info?path="+url.QueryEscape(missingUploadA), nil, 403)

	// Under workspace scope, symlink inside project A pointing outside workspace via alias is rejected (403).
	escapeLink := filepath.Join(wsA, "escape.txt")
	must(t, os.Symlink(filepath.Join(externalDir, "ext.txt"), escapeLink))
	f.request("GET", baseA+"/files/info?path="+url.QueryEscape(filepath.Join(legacyHome, "ws-a", "escape.txt")), nil, 403)

	// Under workspace scope, home-level and host-only files via alias are rejected (403).
	f.request("GET", baseA+"/files/info?path="+url.QueryEscape(filepath.Join(legacyHome, "home-only.txt")), nil, 403)
	f.request("GET", baseA+"/files/info?path="+url.QueryEscape(filepath.Join(legacySystem, "hosts")), nil, 403)

	// Under home scope, WorkspaceScanRoot files via alias succeed, while files outside scan root and /tmp remain rejected (403).
	f.cfg.FileScope = "home"
	homeMeta := decodeResponse[fileMetadata](t, f.request("GET",
		baseA+"/files/info?path="+url.QueryEscape(filepath.Join(legacyHome, "home-only.txt")), nil, 200))
	eq(t, homeMeta.OutsideWorkspace, true)
	eq(t, *homeMeta.ContentText, "home-note")
	f.request("GET", baseA+"/files/info?path="+url.QueryEscape(filepath.Join(legacySystem, "hosts")), nil, 403)

	// Under host scope, system files outside scan root and /tmp succeed via alias.
	f.cfg.FileScope = "host"
	canonicalHosts, err := canonicalPath("/etc/hosts")
	must(t, err)
	hostMeta := decodeResponse[fileMetadata](t, f.request("GET",
		baseA+"/files/info?path="+url.QueryEscape(filepath.Join(legacySystem, "hosts")), nil, 200))
	eq(t, hostMeta.OutsideWorkspace, true)
	eq(t, hostMeta.Path, canonicalHosts)
}

func TestPathAliasesLiteralLineAnchorFilenames(t *testing.T) {
	legacyHome := filepath.Join(t.TempDir(), "legacy-home")
	existingOld := t.TempDir()
	var currentHome string

	f := setup(t, func(cfg *config.Config) {
		currentHome = cfg.WorkspaceScanRoot
		cfg.FileScope = "workspace"
		cfg.PathAliases = []config.PathAlias{
			{From: legacyHome, To: currentHome},
			{From: existingOld, To: currentHome},
		}
	}, "")

	ws := filepath.Join(currentHome, "ws")
	must(t, os.MkdirAll(ws, 0755))

	// Case 1: destination has BOTH note.txt and literal note.txt#L10.
	bothPlain := filepath.Join(ws, "note.txt")
	bothLiteral := filepath.Join(ws, "note.txt#L10")
	must(t, os.WriteFile(bothPlain, []byte("plain-note"), 0644))
	must(t, os.WriteFile(bothLiteral, []byte("literal-hash-note"), 0644))

	// Case 2: destination has ONLY literal only.txt#L10.
	onlyLiteral := filepath.Join(ws, "only.txt#L10")
	must(t, os.WriteFile(onlyLiteral, []byte("only-literal-file"), 0644))

	// Case 3: destination has ONLY anchor-only.txt (no #L10 file).
	anchorOnly := filepath.Join(ws, "anchor-only.txt")
	must(t, os.WriteFile(anchorOnly, []byte("anchor-target"), 0644))

	// Case 4: original directory has orig.txt while aliased destination has orig.txt#L10.
	must(t, os.MkdirAll(filepath.Join(existingOld, "ws"), 0755))
	origPlain := filepath.Join(existingOld, "ws", "orig.txt")
	must(t, os.WriteFile(origPlain, []byte("from-original-plain"), 0644))
	must(t, os.WriteFile(filepath.Join(ws, "orig.txt#L10"), []byte("from-aliased-literal"), 0644))

	p := decodeResponse[projectResult](t, f.request("POST", "/api/projects", response{
		"name": "LiteralAnchors", "workspace_path": ws, "extra_dirs": []string{filepath.Join(existingOld, "ws")},
	}, 200))
	base := "/api/projects/" + p.Project.ID

	canonicalBothPlain, err := canonicalPath(bothPlain)
	must(t, err)
	canonicalBothLiteral, err := canonicalPath(bothLiteral)
	must(t, err)
	canonicalOnlyLiteral, err := canonicalPath(onlyLiteral)
	must(t, err)
	canonicalAnchorOnly, err := canonicalPath(anchorOnly)
	must(t, err)
	canonicalOrigPlain, err := canonicalPath(origPlain)
	must(t, err)

	// 1a. Both present: plain preview /old/ws/note.txt#L10 returns literal note.txt#L10 with empty line_anchor.
	legacyBothHash := filepath.Join(legacyHome, "ws", "note.txt#L10")
	meta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(legacyBothHash), nil, 200))
	eq(t, meta.Path, canonicalBothLiteral)
	eq(t, meta.LineAnchor, "")
	eq(t, *meta.ContentText, "literal-hash-note")

	rawBoth, _ := f.raw("GET", base+"/files/raw?path="+url.QueryEscape(legacyBothHash), nil, nil, 200)
	eq(t, string(rawBoth), "literal-hash-note")

	// 1b. Both present: literal=1 also returns literal note.txt#L10.
	metaLit := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(legacyBothHash)+"&literal=1", nil, 200))
	eq(t, metaLit.Path, canonicalBothLiteral)
	eq(t, metaLit.LineAnchor, "")
	eq(t, *metaLit.ContentText, "literal-hash-note")

	// 1c. Both present: file:///old/ws/note.txt#L10 preserves URL fragment semantics (returns note.txt with L10).
	metaURL := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape("file://"+legacyBothHash), nil, 200))
	eq(t, metaURL.Path, canonicalBothPlain)
	eq(t, metaURL.LineAnchor, "L10")
	eq(t, *metaURL.ContentText, "plain-note")

	// 2a. Only literal present: plain preview returns only.txt#L10 (200, not 404) with empty line_anchor.
	legacyOnlyHash := filepath.Join(legacyHome, "ws", "only.txt#L10")
	onlyMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(legacyOnlyHash), nil, 200))
	eq(t, onlyMeta.Path, canonicalOnlyLiteral)
	eq(t, onlyMeta.LineAnchor, "")
	eq(t, *onlyMeta.ContentText, "only-literal-file")

	rawOnly, _ := f.raw("GET", base+"/files/raw?path="+url.QueryEscape(legacyOnlyHash), nil, nil, 200)
	eq(t, string(rawOnly), "only-literal-file")

	// 2b. Only literal present: file:// URL still treats #L10 as fragment (404), while %23L10 resolves literal.
	f.request("GET", base+"/files/info?path="+url.QueryEscape("file://"+legacyOnlyHash), nil, 404)
	encodedOnlyURL := "file://" + filepath.Join(legacyHome, "ws", "only.txt%23L10")
	encodedOnlyMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(encodedOnlyURL), nil, 200))
	eq(t, encodedOnlyMeta.Path, canonicalOnlyLiteral)
	eq(t, encodedOnlyMeta.LineAnchor, "")

	// 3. Only base file present: plain preview /old/ws/anchor-only.txt#L10 resolves anchor-only.txt with L10.
	legacyAnchorHash := filepath.Join(legacyHome, "ws", "anchor-only.txt#L10")
	anchorMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(legacyAnchorHash), nil, 200))
	eq(t, anchorMeta.Path, canonicalAnchorOnly)
	eq(t, anchorMeta.LineAnchor, "L10")
	eq(t, *anchorMeta.ContentText, "anchor-target")
	f.request("GET", base+"/files/info?path="+url.QueryEscape(legacyAnchorHash)+"&literal=1", nil, 404)

	// 4. Existing original plain file takes precedence over aliased literal #L10 file.
	origMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape(origPlain+"#L10"), nil, 200))
	eq(t, origMeta.Path, canonicalOrigPlain)
	eq(t, origMeta.LineAnchor, "L10")
	eq(t, *origMeta.ContentText, "from-original-plain")
}

func TestPathAliasesLiteralAnchorSymlinkErrors(t *testing.T) {
	legacyHome := filepath.Join(t.TempDir(), "legacy-home")
	var currentHome string

	f := setup(t, func(cfg *config.Config) {
		currentHome = cfg.WorkspaceScanRoot
		cfg.FileScope = "workspace"
		cfg.PathAliases = []config.PathAlias{{From: legacyHome, To: currentHome}}
	}, "")

	ws := filepath.Join(currentHome, "ws")
	must(t, os.MkdirAll(ws, 0755))

	// 1. Readable note.txt alongside a dangling literal symlink note.txt#L10.
	notePath := filepath.Join(ws, "note.txt")
	must(t, os.WriteFile(notePath, []byte("plain-note"), 0644))
	danglingLiteral := filepath.Join(ws, "note.txt#L10")
	must(t, os.Symlink(filepath.Join(ws, "does-not-exist"), danglingLiteral))

	// 2. Readable loop.txt alongside a cyclic literal symlink loop.txt#L10.
	loopPlain := filepath.Join(ws, "loop.txt")
	must(t, os.WriteFile(loopPlain, []byte("plain-loop"), 0644))
	loopLiteral := filepath.Join(ws, "loop.txt#L10")
	loopOther := filepath.Join(ws, "loop-other")
	must(t, os.Symlink(loopOther, loopLiteral))
	must(t, os.Symlink(loopLiteral, loopOther))

	p := f.project("LiteralAnchorSymlinkErrors", ws)
	base := "/api/projects/" + p.Project.ID

	canonicalNote, err := canonicalPath(notePath)
	must(t, err)

	// Dangling literal symlink must return 404 (not strip #L10 and return 200 with note.txt),
	// matching direct non-aliased access.
	legacyDangling := filepath.Join(legacyHome, "ws", "note.txt#L10")
	f.request("GET", base+"/files/info?path="+url.QueryEscape(danglingLiteral), nil, 404)
	f.request("GET", base+"/files/raw?path="+url.QueryEscape(danglingLiteral), nil, 404)
	f.request("GET", base+"/files/info?path="+url.QueryEscape(legacyDangling), nil, 404)
	f.request("GET", base+"/files/raw?path="+url.QueryEscape(legacyDangling), nil, 404)

	// Explicit file:// URL fragment still targets note.txt with L10.
	urlMeta := decodeResponse[fileMetadata](t, f.request("GET",
		base+"/files/info?path="+url.QueryEscape("file://"+legacyDangling), nil, 200))
	eq(t, urlMeta.Path, canonicalNote)
	eq(t, urlMeta.LineAnchor, "L10")
	eq(t, *urlMeta.ContentText, "plain-note")

	// Symlink loop literal must fail identically to direct access (400, not 200 with loop.txt).
	legacyLoop := filepath.Join(legacyHome, "ws", "loop.txt#L10")
	f.request("GET", base+"/files/info?path="+url.QueryEscape(loopLiteral), nil, 400)
	f.request("GET", base+"/files/raw?path="+url.QueryEscape(loopLiteral), nil, 400)
	f.request("GET", base+"/files/info?path="+url.QueryEscape(legacyLoop), nil, 400)
	f.request("GET", base+"/files/raw?path="+url.QueryEscape(legacyLoop), nil, 400)

	// 3. Permission-denied literal symlink targets and unreadable parent directories.
	if os.Geteuid() != 0 {
		// 3a. Literal symlink pointing into an unreadable directory (canonicalPath fails with EACCES).
		permPlain := filepath.Join(ws, "perm.txt")
		must(t, os.WriteFile(permPlain, []byte("plain-perm"), 0644))
		restrictedDir := filepath.Join(ws, "restricted")
		must(t, os.Mkdir(restrictedDir, 0700))
		secretTarget := filepath.Join(restrictedDir, "secret.txt")
		must(t, os.WriteFile(secretTarget, []byte("secret"), 0600))
		permLiteral := filepath.Join(ws, "perm.txt#L10")
		must(t, os.Symlink(secretTarget, permLiteral))
		must(t, os.Chmod(restrictedDir, 0000))
		t.Cleanup(func() { _ = os.Chmod(restrictedDir, 0700) })

		legacyPerm := filepath.Join(legacyHome, "ws", "perm.txt#L10")
		f.request("GET", base+"/files/info?path="+url.QueryEscape(permLiteral), nil, 403)
		f.request("GET", base+"/files/raw?path="+url.QueryEscape(permLiteral), nil, 403)
		f.request("GET", base+"/files/info?path="+url.QueryEscape(legacyPerm), nil, 403)
		f.request("GET", base+"/files/raw?path="+url.QueryEscape(legacyPerm), nil, 403)

		// 3b. Literal symlink pointing to a chmod 0000 file inside workspace (openRegular fails with EACCES).
		unreadablePlain := filepath.Join(ws, "unreadable.txt")
		must(t, os.WriteFile(unreadablePlain, []byte("plain-unreadable"), 0644))
		unreadableTarget := filepath.Join(ws, "unreadable-target.txt")
		must(t, os.WriteFile(unreadableTarget, []byte("hidden"), 0600))
		unreadableLiteral := filepath.Join(ws, "unreadable.txt#L10")
		must(t, os.Symlink(unreadableTarget, unreadableLiteral))
		must(t, os.Chmod(unreadableTarget, 0000))
		t.Cleanup(func() { _ = os.Chmod(unreadableTarget, 0600) })

		legacyUnreadable := filepath.Join(legacyHome, "ws", "unreadable.txt#L10")
		f.request("GET", base+"/files/info?path="+url.QueryEscape(unreadableLiteral), nil, 403)
		f.request("GET", base+"/files/raw?path="+url.QueryEscape(unreadableLiteral), nil, 403)
		f.request("GET", base+"/files/info?path="+url.QueryEscape(legacyUnreadable), nil, 403)
		f.request("GET", base+"/files/raw?path="+url.QueryEscape(legacyUnreadable), nil, 403)

		// 3c. Unreadable parent directory on aliased path (os.Lstat returns EACCES).
		legacyInRestricted := filepath.Join(legacyHome, "ws", "restricted", "secret.txt#L10")
		f.request("GET", base+"/files/info?path="+url.QueryEscape(legacyInRestricted), nil, 403)
		f.request("GET", base+"/files/raw?path="+url.QueryEscape(legacyInRestricted), nil, 403)
	}
}
