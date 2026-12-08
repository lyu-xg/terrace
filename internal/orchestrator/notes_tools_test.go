package orchestrator

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/notes"
)

func TestCoordinatorReadsProjectNotes(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	o.notes = notes.New(filepath.Join(t.TempDir(), "notes"))
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil || coord == nil {
		t.Fatalf("coordinator: %v", err)
	}
	if _, err := o.notes.Create(testProject, "", "", "# Launch checklist\none\ntwo\nthree\n"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	asCoord := mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: "coordinator"}
	result, err := o.DispatchMCPTool(ctx, asCoord, "list_notes", map[string]any{"query": "two"})
	if err != nil {
		t.Fatal(err)
	}
	listed := result.(map[string]any)["notes"].([]notes.Note)
	if len(listed) != 1 || listed[0].Slug != "launch-checklist" || listed[0].Title != "Launch checklist" {
		t.Fatalf("list_notes = %+v", listed)
	}
	result, err = o.DispatchMCPTool(ctx, asCoord, "read_note", map[string]any{"slug": "launch-checklist", "start_line": float64(2), "end_line": float64(3)})
	if err != nil {
		t.Fatal(err)
	}
	read := result.(map[string]any)
	if read["content"] != "one\ntwo" || read["total_lines"] != 4 || read["title"] != "Launch checklist" {
		t.Fatalf("read_note = %+v", read)
	}
	if _, err := o.DispatchMCPTool(ctx, asCoord, "read_note", map[string]any{"slug": "../etc/passwd"}); err == nil {
		t.Fatal("read_note accepted a traversal slug")
	}
	asWorker := mcp.Identity{ProjectID: testProject, ThreadID: testWorker, Role: "worker"}
	if _, err := o.DispatchMCPTool(ctx, asWorker, "read_note", map[string]any{"slug": "launch-checklist"}); err == nil ||
		!strings.Contains(err.Error(), "only available to the Coordinator") {
		t.Fatalf("worker read_note: %v", err)
	}
}
