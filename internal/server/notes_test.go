package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/notes"
)

type noteResult struct {
	Note notes.Note `json:"note"`
}

type noteConflict struct {
	Conflict bool        `json:"conflict"`
	Deleted  bool        `json:"deleted"`
	Current  *notes.Note `json:"current"`
}

func TestProjectNotesAPI(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Notes", f.cfg.WorkspaceScanRoot)
	base := "/api/projects/" + p.Project.ID + "/notes"
	events := f.ws(nil)

	created := decodeResponse[noteResult](t, f.request("POST", base, response{"content": "# Design Review\n\n$e=mc^2$\n"}, 201)).Note
	eq(t, created.Slug, "design-review")
	eq(t, created.Title, "Design Review")
	event(t, events, "notes.updated", nil)
	onDisk, err := os.ReadFile(filepath.Join(f.cfg.NotesDir, p.Project.ID, "design-review.md"))
	must(t, err)
	eq(t, string(onDisk), "# Design Review\n\n$e=mc^2$\n")
	// Notes never land in the project's workspace.
	if _, err := os.Stat(filepath.Join(f.cfg.WorkspaceScanRoot, "design-review.md")); !os.IsNotExist(err) {
		t.Fatal("note was written into the workspace")
	}

	second := decodeResponse[noteResult](t, f.request("POST", base, response{"slug": "scratch", "content": ""}, 201)).Note
	eq(t, second.Title, "scratch")
	f.request("POST", base, response{"slug": "scratch", "content": "x"}, 409)
	f.request("POST", base, response{"slug": "../escape", "content": "x"}, 400)
	f.request("POST", base, response{"slug": "UPPER", "content": "x"}, 400)

	list := decodeResponse[struct{ Notes []notes.Note }](t, f.request("GET", base, nil, 200)).Notes
	eq(t, len(list), 2)
	eq(t, list[0].Slug, "scratch")
	eq(t, len(decodeResponse[struct{ Notes []notes.Note }](t, f.request("GET", base+"?q=mc%5E2", nil, 200)).Notes), 1)

	data, headers := f.raw("GET", base+"/design-review", nil, nil, 200)
	got := decodeResponse[noteResult](t, data).Note
	// The gzip middleware weakens the ETag; If-Match accepts either form.
	eq(t, strings.TrimPrefix(headers.Get("ETag"), "W/"), `"`+got.Version+`"`)
	eq(t, *got.Content, "# Design Review\n\n$e=mc^2$\n")
	f.request("GET", base+"/missing", nil, 404)
	f.request("GET", base+"/..%2Fsecret", nil, 404)

	// Saving requires the version the client edited.
	f.request("PUT", base+"/design-review", response{"content": "v2"}, http.StatusPreconditionRequired)
	saved := decodeResponse[noteResult](t, f.request("PUT", base+"/design-review", response{"content": "# Design Review\nv2", "version": got.Version}, 200)).Note
	event(t, events, "notes.updated", nil)
	body, _ := json.Marshal(response{"content": "stale tab"})
	data, _ = f.raw("PUT", base+"/design-review", bytes.NewReader(body), map[string]string{"If-Match": `"` + got.Version + `"`}, 409)
	stale := decodeResponse[noteConflict](t, data)
	if !stale.Conflict || stale.Deleted || stale.Current == nil || *stale.Current.Content != "# Design Review\nv2" || stale.Current.Version != saved.Version {
		t.Fatalf("conflict body: %s", data)
	}
	f.request("PUT", base+"/design-review", response{"content": "overwrite", "version": got.Version, "force": true}, 200)

	renamed := decodeResponse[noteResult](t, f.request("PATCH", base+"/design-review", response{"slug": "review"}, 200)).Note
	eq(t, renamed.Slug, "review")
	f.request("PATCH", base+"/review", response{"slug": "scratch"}, 409)
	f.request("PATCH", base+"/review", response{"slug": "a/b"}, 400)

	f.request("DELETE", base+"/review?version=stale", nil, 409)
	f.request("DELETE", base+"/review?version="+renamed.Version, nil, 200)
	data = f.request("PUT", base+"/review", response{"content": "late autosave", "version": renamed.Version}, 409)
	if gone := decodeResponse[noteConflict](t, data); !gone.Conflict || !gone.Deleted || gone.Current != nil {
		t.Fatalf("deleted conflict body: %s", data)
	}
	f.request("DELETE", base+"/review", nil, 404)

	// Restoring a deleted note with force reuses the old version but still tells other tabs.
	restored := decodeResponse[noteResult](t, f.request("PUT", base+"/review", response{"content": *renamed.Content, "version": renamed.Version, "force": true}, 200)).Note
	eq(t, restored.Version, renamed.Version)
	event(t, events, "notes.updated", func(data response) bool {
		_, rename := data["old_slug"]
		return !rename && data["slug"] == "review" && data["version"] == renamed.Version
	})

	// Same-origin rules apply to every write.
	_, _ = f.raw("POST", base, bytes.NewReader([]byte(`{"content":"x"}`)), map[string]string{"Origin": "https://evil.example"}, 403)
	f.request("GET", "/api/projects/missing/notes", nil, 404)
	f.request("POST", "/api/projects/missing/notes", response{"content": "x"}, 404)

	// Project deletion removes its notes.
	f.request("DELETE", "/api/projects/"+p.Project.ID, nil, 200)
	if _, err := os.Stat(filepath.Join(f.cfg.NotesDir, p.Project.ID)); !os.IsNotExist(err) {
		t.Fatalf("notes survived project deletion: %v", err)
	}
}
