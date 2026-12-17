package orchestrator

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const promoteFileTool = "project_library_promote_file"

func evidenceFixture(t *testing.T) (*Orchestrator, *model.Thread) {
	t.Helper()
	o, store, _, _ := handoffFixture(t)
	o.dirs.LibraryDir = t.TempDir()
	checkout := t.TempDir()
	dir := filepath.Join(checkout, "reports")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	worker, err := store.CreateThread(model.Thread{
		ProjectID: testProject, Title: "Evidence worker", WorkspaceMode: "worktree",
		CheckoutPath: checkout, Workdir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	return o, worker
}

func writeEvidence(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func evidenceItem(t *testing.T, o *Orchestrator, id any) *model.LibraryItem {
	t.Helper()
	item, err := o.store.GetLibraryItem(testProject, id.(string))
	if err != nil || item == nil {
		t.Fatalf("missing library item %v: %v", id, err)
	}
	return item
}

func TestPromoteFileSurvivesWorktreeCleanup(t *testing.T) {
	o, worker := evidenceFixture(t)
	events, cancel := o.bus.Subscribe()
	defer cancel()
	files := []struct {
		name, data, mime string
	}{
		{"shot.png", "\x89PNG\r\n\x1a\nfixture", "image/png"},
		{"test.log", "checks passed\n", "text/plain"},
		{"metrics.json", "{\"ok\":true}", "application/json"},
		{"report.pdf", "%PDF-1.7\n%%EOF", "application/pdf"},
	}
	var ids []string
	for i, f := range files {
		fullPath := filepath.Join(worker.Workdir, f.name)
		writeEvidence(t, fullPath, f.data)
		path := f.name
		switch i {
		case 1:
			path = fullPath
		case 2:
			path = "reports/" + f.name
		}
		got := toolCall(t, o, worker.ID, worker.Role, promoteFileTool, map[string]any{
			"path": path, "title": "Run result", "caption": "visualcheck complete",
		})
		id := got["item_id"].(string)
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(f.data)))
		if got["ok"] != true || !strings.HasPrefix(id, "lib_") || got["sha256"] != digest || got["version"] != 1 ||
			got["kind"] != "evidence" || got["mime_type"] != f.mime || got["bytes"] != int64(len(f.data)) ||
			got["title"] != "Run result" || got["superseded_item_id"] != nil || got["notice"] == nil || got["content"] != nil {
			t.Fatalf("bad receipt: %v", got)
		}
		event := receive(t, events)
		if event.Type != "library.updated" || event.Data["project_id"] != testProject || event.Data["item"].(*model.LibraryItem).ID != id {
			t.Fatalf("unexpected library event: %v", event)
		}
		ids = append(ids, id)
	}
	if err := os.RemoveAll(worker.CheckoutPath); err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		item := evidenceItem(t, o, ids[i])
		if item.Filename != f.name || item.Kind != "evidence" || item.MimeType != f.mime ||
			item.SizeBytes != int64(len(f.data)) || item.AuthorThreadID != worker.ID ||
			!slices.Equal(item.Tags, []string{"evidence", "rev:1"}) {
			t.Fatalf("bad metadata: %+v", item)
		}
		prefix := fmt.Sprintf("%x", sha256.Sum256([]byte(f.data)))[:16] + "_"
		if filepath.Dir(item.FilePath) != filepath.Join(o.dirs.LibraryDir, testProject) ||
			!strings.HasPrefix(filepath.Base(item.FilePath), prefix) || filepath.Ext(item.FilePath) != filepath.Ext(f.name) {
			t.Fatalf("invalid storage path: %s", item.FilePath)
		}
		if info, err := os.Stat(item.FilePath); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("unsafe file permissions: %v %v", info, err)
		}
		if got, err := os.ReadFile(item.FilePath); err != nil || string(got) != f.data {
			t.Fatalf("lost evidence for %s: %v", f.name, err)
		}
		want := f.data
		if f.name == "shot.png" || f.name == "report.pdf" {
			want = "visualcheck complete\n" + f.name
		}
		if item.ContentText != want {
			t.Fatalf("unexpected index for %s: %q", f.name, item.ContentText)
		}
		read := toolCall(t, o, worker.ID, worker.Role, "project_library_read", map[string]any{"item_id": item.ID})
		if read["index_truncated"] != false || read["size_bytes"] != item.SizeBytes {
			t.Fatalf("wrong index metadata for %s", f.name)
		}
	}
	if hits, err := o.store.SearchLibrary(testProject, "visualcheck", 8); err != nil || len(hits) != 2 {
		t.Fatalf("caption search: %v %v", hits, err)
	}
}

func TestPromoteFileRevisions(t *testing.T) {
	o, worker := evidenceFixture(t)
	path := filepath.Join(worker.CheckoutPath, "source.txt")
	writeEvidence(t, path, "unchanged")
	args := map[string]any{"path": "source.txt", "title": "Status", "tags": []any{" audit "}}
	promote := func() map[string]any { return toolCall(t, o, worker.ID, worker.Role, promoteFileTool, args) }
	first := evidenceItem(t, o, promote()["item_id"])
	args["supersedes_item_id"] = first.ID
	second := promote()
	next := evidenceItem(t, o, second["item_id"])
	if next.ID == first.ID || next.FilePath == first.FilePath || second["version"] != 2 || second["superseded_item_id"] != first.ID ||
		!slices.Equal(next.Tags, []string{"audit", "supersedes:" + first.ID, "rev:2"}) || !reflect.DeepEqual(first, evidenceItem(t, o, first.ID)) {
		t.Fatalf("bad lineage: %+v %+v", first, next)
	}
	writeEvidence(t, path, "new report")
	args["supersedes_item_id"] = next.ID
	third := promote()
	if third["version"] != 3 || !slices.Contains(evidenceItem(t, o, third["item_id"]).Tags, "rev:3") {
		t.Fatalf("revision did not advance: %v", third)
	}
	other, _, err := o.store.CreateProject(model.Project{Name: "Elsewhere", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := o.store.AddLibraryItem(model.LibraryItem{ProjectID: other.ID, Title: "Other project"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{foreign.ID, "lib_missing"} {
		args["supersedes_item_id"] = id
		if _, err := peerTool(o, worker, promoteFileTool, args); err == nil {
			t.Fatal("accepted missing or cross-project revision")
		}
	}
}

func TestPromoteFileRejectsUnsafePathsAndTypes(t *testing.T) {
	o, worker := evidenceFixture(t)
	dir := worker.Workdir
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeEvidence(t, outside, "outside")
	writeEvidence(t, filepath.Join(dir, "safe.txt"), "safe")
	for link, target := range map[string]string{
		"outside.txt": outside, "alias.txt": "safe.txt", "sub": "../reports", "external": filepath.Dir(outside),
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "folder.txt"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.txt"), 0600); err != nil {
		t.Fatal(err)
	}
	writeEvidence(t, filepath.Join(dir, "executable.txt"), "#!fixture")
	if err := os.Chmod(filepath.Join(dir, "executable.txt"), 0700); err != nil {
		t.Fatal(err)
	}
	paths := []string{"", "../outside.txt", "reports/../reports/safe.txt", outside, "outside.txt", "alias.txt", "sub/safe.txt",
		"external/outside.txt", "folder.txt", "pipe.txt", "executable.txt"}
	for _, name := range []string{"empty.txt", "empty.json", "empty.png"} {
		writeEvidence(t, filepath.Join(dir, name), "")
		_, err := peerTool(o, worker, promoteFileTool, map[string]any{"path": name, "title": "Test"})
		if err == nil || !strings.Contains(err.Error(), "empty") {
			t.Errorf("expected empty file rejection for %s, got %v", name, err)
		}
	}
	for name, data := range map[string]string{
		"a.html": "text", "a.htm": "text", "a.svg": "text", "a.sh": "text", "a.js": "text",
		"line\nbreak.log": "text", "control\u0085name.txt": "text",
		"null.txt": "ok\x00", "bad.md": "\xff", "fake.png": "not a PNG", "fake.pdf": "GIF89a",
		"fake.jpg": "%PDF-", "fake.webp": "RIFF", "fake.gif": "not a GIF", "large.log": strings.Repeat("x", 11<<20),
	} {
		writeEvidence(t, filepath.Join(dir, name), data)
		paths = append(paths, name)
	}
	for _, path := range paths {
		if _, err := peerTool(o, worker, promoteFileTool, map[string]any{"path": path, "title": "Test"}); err == nil {
			t.Errorf("accepted unsafe path %q", path)
		}
	}
	if items, err := o.store.ListLibrary(testProject); err != nil || len(items) != 0 {
		t.Fatalf("unexpected evidence: %v %v", items, err)
	}
}

func TestPromoteFileSecretGuard(t *testing.T) {
	o, worker := evidenceFixture(t)
	for _, name := range []string{".env", ".ENV.local.txt", "prefix_id_rsa.txt", "id_ed25519.pub.md", "a.pem", "b.KEY", ".netrc", ".npmrc", ".pypirc", ".pgpass"} {
		if rule := containsSecretEvidence(name, nil); rule != "sensitive filename" {
			t.Errorf("missed sensitive filename: %s", name)
		}
		writeEvidence(t, filepath.Join(worker.Workdir, name), "fixture")
		if _, err := peerTool(o, worker, promoteFileTool, map[string]any{"path": name, "title": "Test"}); err == nil || strings.Contains(err.Error(), name) {
			t.Errorf("sensitive filename accepted or echoed: %s", name)
		}
	}
	secrets := []string{
		"-----BEGIN " + "PRIVATE KEY-----", "-----BEGIN RSA " + "PRIVATE KEY-----",
		"sk-" + strings.Repeat("fake", 5), "github_pat_" + strings.Repeat("test_", 4),
		"AKIA" + strings.Repeat("0", 16), "ASIA" + strings.Repeat("X", 16),
		"eyJfixture.payload.signature", "aUThorization: Basic " + strings.Repeat("Q", 16),
	}
	for _, prefix := range []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"} {
		secrets = append(secrets, prefix+strings.Repeat("abc", 10))
	}
	args := map[string]any{"path": "result.log", "title": "Test"}
	for i, secret := range secrets {
		writeEvidence(t, filepath.Join(worker.Workdir, "result.log"), "fixture "+secret)
		_, err := peerTool(o, worker, promoteFileTool, args)
		if err == nil || !strings.Contains(err.Error(), "secret guard") || strings.Contains(err.Error(), secret) {
			t.Errorf("secret fixture %d accepted or exposed", i)
		}
	}
	// Include both a split credential and one entirely beyond the old scan limit.
	for _, offset := range []int{(1 << 20) - 8, (1 << 20) + 1} {
		secret := secrets[2]
		writeEvidence(t, filepath.Join(worker.Workdir, "result.log"), strings.Repeat(" ", offset)+secret)
		_, err := peerTool(o, worker, promoteFileTool, args)
		if err == nil || !strings.Contains(err.Error(), "secret guard") || strings.Contains(err.Error(), secret) {
			t.Errorf("secret at byte %d accepted or exposed", offset)
		}
	}
	writeEvidence(t, filepath.Join(worker.Workdir, "result.log"), "safe")
	args["caption"] = secrets[2]
	if _, err := peerTool(o, worker, promoteFileTool, args); err == nil || strings.Contains(err.Error(), secrets[2]) {
		t.Fatal("unsafe metadata accepted or echoed")
	}
	if files, err := os.ReadDir(o.dirs.LibraryDir); err != nil || len(files) != 0 {
		t.Fatalf("rejected evidence reached disk: %v %v", files, err)
	}
}

func TestPromoteFileIndexLimit(t *testing.T) {
	o, worker := evidenceFixture(t)
	const limit = 256 << 10
	data := []byte(strings.Repeat("x ", 1<<20))
	copy(data, "Run output ")
	copy(data[limit-1:], "界 beyondlimit ")
	writeEvidence(t, filepath.Join(worker.Workdir, "run.log"), string(data))
	receipt := toolCall(t, o, worker.ID, worker.Role, promoteFileTool, map[string]any{"path": "run.log", "title": "Run"})
	item := evidenceItem(t, o, receipt["item_id"])
	if item.SizeBytes != 2<<20 || len(item.ContentText) > limit || item.ContentText != string(data[:limit-1]) || !utf8.ValidString(item.ContentText) {
		t.Fatalf("wrong byte counts: original=%d index=%d", item.SizeBytes, len(item.ContentText))
	}
	if stored, err := os.ReadFile(item.FilePath); err != nil || !bytes.Equal(stored, data) {
		t.Fatalf("stored evidence truncated or lost: %v", err)
	}
	if hits, err := o.store.SearchLibrary(testProject, "beyondlimit", 5); err != nil || len(hits) != 0 {
		t.Fatalf("indexed past limit: %v %v", hits, err)
	}
	read := toolCall(t, o, worker.ID, worker.Role, "project_library_read", map[string]any{"item_id": item.ID})
	content, _ := read["content"].(string)
	if read["index_truncated"] != true || read["size_bytes"] != item.SizeBytes || read["notice"] == nil || !strings.HasPrefix(content, "Run output ") {
		t.Fatal("read did not identify the bounded index and return its prefix")
	}
}

func TestPromoteFileRestrictedTurns(t *testing.T) {
	o, worker := evidenceFixture(t)
	writeEvidence(t, filepath.Join(worker.Workdir, "result.txt"), "ok")
	for _, tc := range []struct {
		name, id, want string
		input          turnInput
	}{
		{"ExternalReadOnly", worker.ID, "external_origin_restricted", turnInput{cause: &model.RoutingCause{ExternalOrigin: "external", ExternalReadOnly: true}}},
		{"ScheduledBrief", worker.ID, "scheduled briefing is read-only", turnInput{hiddenContext: dailyBrief}},
		{"ExplainWorker", model.ExplainWorkerPrefix + "test", "Explain Workers can only read", turnInput{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			thread := *worker
			thread.ID = tc.id
			o.mu.Lock()
			state := o.stateLocked(thread.ID)
			state.active = &activeTurn{input: tc.input}
			o.mu.Unlock()
			_, err := peerTool(o, &thread, promoteFileTool, map[string]any{"path": "result.txt", "title": "Result"})
			o.mu.Lock()
			state.active = nil
			o.mu.Unlock()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wrong permission result: %v", err)
			}
		})
	}
}

type failEvidenceInsert struct{ model.Store }

func (failEvidenceInsert) AddLibraryItem(model.LibraryItem) (*model.LibraryItem, error) {
	return nil, errors.New("fixture insert failure")
}

func TestPromoteFileValidationAndCleanup(t *testing.T) {
	o, worker := evidenceFixture(t)
	writeEvidence(t, filepath.Join(worker.Workdir, "status.md"), "ok")
	for _, invalid := range []map[string]any{
		{"title": "   "}, {"title": strings.Repeat("界", 201)}, {"title": "ok", "caption": strings.Repeat("界", 1001)},
		{"title": "ok", "caption": 123}, {"title": "ok", "supersedes_item_id": 12}, {"title": "ok", "tags": []any{12}},
		{"title": "ok", "tags": []string{"rev:90"}}, {"title": "ok", "tags": []any{" supersedes:lib_fake"}},
		{"title": "ok", "tags": []string{" REV:90 "}}, {"title": "ok", "tags": []any{"SuPeRsEdEs:lib_fake"}},
	} {
		invalid["path"] = "status.md"
		if _, err := peerTool(o, worker, promoteFileTool, invalid); err == nil {
			t.Fatal("invalid metadata accepted")
		}
	}
	o.store = failEvidenceInsert{o.store}
	_, err := peerTool(o, worker, promoteFileTool, map[string]any{"path": "status.md", "title": strings.Repeat("界", 200), "caption": strings.Repeat("界", 1000)})
	if err == nil || err.Error() != "fixture insert failure" {
		t.Fatalf("expected database failure: %v", err)
	}
	if files, err := os.ReadDir(filepath.Join(o.dirs.LibraryDir, testProject)); err != nil || len(files) != 0 {
		t.Fatalf("orphaned files: %v %v", files, err)
	}
}
