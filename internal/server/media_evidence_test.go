package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
)

func TestLibraryEvidenceDownload(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Evidence", f.cfg.WorkspaceScanRoot)
	id := mcp.Identity{ThreadID: p.Coordinator.ID, ProjectID: p.Project.ID, Role: "coordinator"}
	base := "/api/projects/" + id.ProjectID + "/library/"
	promote := func(name, parent string) string {
		t.Helper()
		got, err := f.s.orch.DispatchMCPTool(t.Context(), id, "project_library_promote_file", map[string]any{
			"title": "Fixture", "path": name, "supersedes_item_id": parent,
		})
		must(t, err)
		return got.(map[string]any)["item_id"].(string)
	}
	for _, tc := range []struct{ name, data, preview string }{
		{"test.txt", "%PDF-1.7\n", ""}, {"test.md", "# Report", ""}, {"test.csv", "a,b", ""},
		{"test.log", "GIF89a", ""}, {"test.json", "{}", ""},
		{"test.png", "\x89PNG\r\n\x1a\n", "image/png"}, {"test.jpg", "\xff\xd8\xff", "image/jpeg"},
		{"test.jpeg", "\xff\xd8\xff", "image/jpeg"}, {"test.gif", "GIF89a", "image/gif"},
		{"test.webp", "RIFF\x00\x00\x00\x00WEBPVP8 ", "image/webp"}, {"test.pdf", "%PDF-1.7\n", "application/pdf"},
	} {
		must(t, os.WriteFile(filepath.Join(p.Coordinator.Workdir, tc.name), []byte(tc.data), 0600))
		item := promote(tc.name, "")
		endpoint := base + item + "/download"
		for _, query := range []string{"", "?inline=1"} {
			disposition, mime := "attachment", "application/octet-stream"
			if query != "" && tc.preview != "" {
				disposition, mime = "inline", tc.preview
			}
			body, header := f.raw("GET", endpoint+query, nil, nil, http.StatusOK)
			eq(t, string(body), tc.data)
			eq(t, header.Get("X-Content-Type-Options"), "nosniff")
			eq(t, header.Get("Content-Type"), mime)
			if !strings.HasPrefix(header.Get("Content-Disposition"), disposition+";") {
				t.Fatalf("unsafe headers for %s%s: %v", tc.name, query, header)
			}
		}
		if tc.name == "test.png" {
			next := promote(tc.name, item)
			f.request("DELETE", base+item, nil, http.StatusOK)
			eq(t, string(f.request("GET", base+next+"/download", nil, http.StatusOK)), tc.data)
			record, err := f.store.GetLibraryItem(id.ProjectID, next)
			must(t, err)
			must(t, os.Remove(record.FilePath))
			f.request("GET", base+next+"/download", nil, http.StatusNotFound)
		}
	}
}
