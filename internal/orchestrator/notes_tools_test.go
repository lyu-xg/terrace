package orchestrator

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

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

	// list_notes is capped and says so.
	for i := range 3 {
		if _, err := o.notes.Create(testProject, fmt.Sprintf("extra-%d", i), "", "x"); err != nil {
			t.Fatal(err)
		}
	}
	result, err = o.DispatchMCPTool(ctx, asCoord, "list_notes", map[string]any{"limit": float64(2)})
	if err != nil {
		t.Fatal(err)
	}
	page := result.(map[string]any)
	if len(page["notes"].([]notes.Note)) != 2 || page["total"] != 4 || page["truncated"] != true {
		t.Fatalf("limited list_notes = %+v", page)
	}

	readTool := func(args map[string]any) map[string]any {
		t.Helper()
		result, err := o.DispatchMCPTool(ctx, asCoord, "read_note", args)
		if err != nil {
			t.Fatal(err)
		}
		return result.(map[string]any)
	}
	if _, err := o.notes.Create(testProject, "empty", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := readTool(map[string]any{"slug": "empty"}); got["shown_lines"] != "" || got["content"] != "" || got["total_lines"] != 0 {
		t.Fatalf("empty note = %+v", got)
	}
	if _, err := o.DispatchMCPTool(ctx, asCoord, "read_note", map[string]any{"slug": "launch-checklist", "start_line": float64(3), "end_line": float64(2)}); err == nil {
		t.Fatal("read_note accepted end_line before start_line")
	}
	if got := readTool(map[string]any{"slug": "launch-checklist", "start_line": float64(9)}); got["shown_lines"] != "" || got["content"] != "" {
		t.Fatalf("read past the end = %+v", got)
	}

	var long strings.Builder
	for i := 1; i <= 1000; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	if _, err := o.notes.Create(testProject, "long", "", long.String()); err != nil {
		t.Fatal(err)
	}
	got := readTool(map[string]any{"slug": "long", "end_line": float64(5000)})
	if got["shown_lines"] != "1-400" || got["next_start_line"] != 401 || got["truncated"] != true ||
		!strings.HasSuffix(got["content"].(string), "line 400\n[truncated; continue with start_line=401]") {
		t.Fatalf("span cap = %v %v %v", got["shown_lines"], got["next_start_line"], got["truncated"])
	}

	// Paging without end_line walks the whole note in 400-line steps.
	for _, page := range []struct {
		start      int
		shown      string
		next       any
		truncated  bool
		lastSuffix string
	}{
		{1, "1-400", 401, true, "line 400\n[truncated; continue with start_line=401]"},
		{401, "401-800", 801, true, "line 800\n[truncated; continue with start_line=801]"},
		{801, "801-1000", nil, false, "line 1000"},
	} {
		got := readTool(map[string]any{"slug": "long", "start_line": float64(page.start)})
		if got["shown_lines"] != page.shown || got["next_start_line"] != page.next || got["truncated"] != page.truncated ||
			!strings.HasSuffix(got["content"].(string), page.lastSuffix) {
			t.Fatalf("page from %d = shown %v next %v truncated %v", page.start, got["shown_lines"], got["next_start_line"], got["truncated"])
		}
	}

	wide := strings.Repeat("界", 20000) + "\nsecond line\n"
	if _, err := o.notes.Create(testProject, "wide", "", wide); err != nil {
		t.Fatal(err)
	}
	got = readTool(map[string]any{"slug": "wide"})
	content := got["content"].(string)
	if got["cut_line"] != 1 || got["next_start_line"] != 2 || got["shown_lines"] != "1-1" || len(content) > 33<<10 || !utf8.ValidString(content) {
		t.Fatalf("byte cap = cut %v next %v shown %v, %d bytes", got["cut_line"], got["next_start_line"], got["shown_lines"], len(content))
	}
	if got = readTool(map[string]any{"slug": "wide", "start_line": float64(2)}); got["content"] != "second line" || got["truncated"] != false {
		t.Fatalf("continue after a cut line = %+v", got)
	}
}
