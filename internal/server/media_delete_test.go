package server

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestMediaDeleteSucceedsAfterUnlinkFailure(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("media", f.cfg.WorkspaceScanRoot).Project.ID
	base := "/api/projects/" + project
	for _, kind := range []string{"uploads", "library"} {
		t.Run(kind, func(t *testing.T) {
			f := *f
			f.t = t
			root := f.cfg.UploadsDir
			if kind == "library" {
				root = f.cfg.LibraryDir
			}
			// Unlinkat with file flags cannot unlink a directory, even as root.
			path := filepath.Join(root, project, "unremovable-as-file")
			must(t, os.MkdirAll(path, 0700))
			var id string
			if kind == "uploads" {
				a, err := f.store.AddAttachment(model.Attachment{ProjectID: project, Filename: "fixture.txt", FilePath: path})
				must(t, err)
				id = a.ID
			} else {
				item, err := f.store.AddLibraryItem(model.LibraryItem{ProjectID: project, Title: "Fixture", Kind: "upload", FilePath: path})
				must(t, err)
				id = item.ID
			}
			endpoint := base + "/" + kind + "/" + id
			result := decodeResponse[struct{ OK bool }](t, f.request("DELETE", endpoint, nil, http.StatusOK))
			eq(t, result.OK, true)
			f.request("DELETE", endpoint, nil, http.StatusNotFound)
			_, err := os.Stat(path)
			must(t, err)
		})
	}
}

func TestMediaDeleteKeepsAliasedReferences(t *testing.T) {
	f := setup(t, nil, "")
	project := f.project("shared media", f.cfg.WorkspaceScanRoot).Project.ID
	base := "/api/projects/" + project
	path := filepath.Join(f.cfg.UploadsDir, project, "shared.txt")
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte("fixture"), 0600))
	attachment, err := f.store.AddAttachment(model.Attachment{
		ProjectID: project, Filename: "shared.txt", FilePath: path,
	})
	must(t, err)
	item, err := f.store.AddLibraryItem(model.LibraryItem{
		ProjectID: project, Title: "Shared fixture", Kind: "upload",
		FilePath: filepath.Join("legacy-data", filepath.Base(f.cfg.UploadsDir), project, "shared.txt"),
	})
	must(t, err)

	f.request("DELETE", base+"/uploads/"+attachment.ID, nil, http.StatusOK)
	eq(t, string(f.request("GET", base+"/library/"+item.ID+"/download", nil, http.StatusOK)), "fixture")
	f.request("DELETE", base+"/library/"+item.ID, nil, http.StatusOK)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unreferenced fixture still exists: %v", err)
	}
}
