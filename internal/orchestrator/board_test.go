package orchestrator

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestBoardTools(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := o.bus.Subscribe()
	defer cancel()
	worker := mcp.Identity{ThreadID: testWorker, ProjectID: testProject, Role: "worker"}
	for _, args := range []map[string]any{
		{"content": "missing version"}, {"expected_version": 0}, {"expected_version": -1, "content": "negative"},
		{"expected_version": 0.5, "content": "fraction"}, {"expected_version": 0, "content": "force", "force": true},
		{"expected_version": 0, "content": "\x00"}, {"expected_version": 0, "content": strings.Repeat("x", 65537)},
	} {
		if _, err := o.DispatchMCPTool(t.Context(), worker, "update_board", args); err == nil {
			t.Fatal("accepted invalid update")
		}
	}
	content := strings.Repeat("例", 12000) + "\n" + strings.Repeat("item\n", 401)
	put := map[string]any{"content": content, "expected_version": float64(0), "updated_by_id": "fake", "updated_by_kind": "coordinator", "title": "Schedule"}
	result := toolCall(t, o, testWorker, "worker", "update_board", put)
	if result["changed"] != true || result["version"] != int64(1) {
		t.Fatal(result)
	}
	ev := <-events
	if ev.Type != "board.updated" || ev.Data["content"] != nil || ev.Data["updated_by_id"] != testWorker || ev.Data["updated_by_kind"] != "worker" || ev.Data["updated_by_label"] != "Worker" {
		t.Fatal(ev)
	}
	stale := toolCall(t, o, coord.ID, coord.Role, "update_board", put)
	prefix := stale["current_content"].(string)
	if stale["ok"] != false || stale["conflict"] != true || stale["current_version"] != int64(1) || stale["current_truncated"] != true || len(prefix) > 32768 || !utf8.ValidString(prefix) || !strings.HasPrefix(content, prefix) {
		t.Fatal("bad conflict")
	}
	var all strings.Builder
	start := 1
	for {
		page := toolCall(t, o, coord.ID, coord.Role, "read_board", map[string]any{"start_line": start})
		part := page["content"].(string)
		if len(part) > 32768 || !utf8.ValidString(part) || page["version"] != int64(1) || page["title"] != "Schedule" {
			t.Fatal("bad page")
		}
		all.WriteString(part)
		if page["truncated"] != true {
			break
		}
		next := page["next_start_line"].(int)
		if next <= start || next-start > 400 {
			t.Fatal("bad continuation", next)
		}
		start = next
	}
	if all.String() != content {
		t.Fatal("lost board data between pages")
	}
	put["expected_version"] = 1
	if toolCall(t, o, coord.ID, coord.Role, "update_board", put)["changed"] != false || len(events) != 0 {
		t.Fatal("no-op published an update")
	}
	put["content"] = "merge"
	toolCall(t, o, coord.ID, coord.Role, "update_board", put)
	if (<-events).Data["updated_by_id"] != coord.ID {
		t.Fatal("wrong actor")
	}
}

func TestBoardAgentLabel(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	events, cancel := o.bus.Subscribe()
	defer cancel()
	for i, tc := range []struct{ title, want string }{
		{"[Release]\n  notes", "Release notes"},
		{"[\u202e]", "worker"},
	} {
		if _, err := store.UpdateThread(testWorker, model.ThreadPatch{Title: &tc.title}); err != nil {
			t.Fatal(err)
		}
		toolCall(t, o, testWorker, "worker", "update_board", map[string]any{"content": tc.title, "expected_version": i})
		board := toolCall(t, o, testWorker, "worker", "read_board", nil)
		if board["updated_by_label"] != tc.want || (<-events).Data["updated_by_label"] != tc.want {
			t.Fatalf("incorrect board author for %q, want %q", tc.title, tc.want)
		}
	}
}

func TestBoardRoleGates(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	cause := model.NewRoutingCause().WithExternalOrigin("federation:peer/example")
	cause.ExternalReadOnly = true
	for _, tc := range []struct {
		name, thread, role string
		input              turnInput
		read               bool
	}{
		{"explain", model.ExplainWorkerPrefix + "test", "worker", turnInput{}, true},
		{"external", coord.ID, coord.Role, turnInput{cause: cause}, true},
		{"scheduled", coord.ID, coord.Role, turnInput{hiddenContext: dailyBrief}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o.mu.Lock()
			o.threads[tc.thread] = &threadState{active: &activeTurn{input: tc.input}}
			o.mu.Unlock()
			defer func() { o.mu.Lock(); delete(o.threads, tc.thread); o.mu.Unlock() }()
			id := mcp.Identity{ProjectID: testProject, ThreadID: tc.thread, Role: tc.role}
			if _, err := o.DispatchMCPTool(t.Context(), id, "read_board", nil); (err == nil) != tc.read {
				t.Fatal("read", err)
			}
			if _, err := o.DispatchMCPTool(t.Context(), id, "update_board", map[string]any{"content": "x", "expected_version": 0}); err == nil || err == ErrThreadNotFound {
				t.Fatal("write gate", err)
			}
		})
	}
}

func TestBoardTurnSnapshot(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	project, _ := store.GetProject(testProject)
	coord, _ := store.GetCoordinatorThread(testProject)
	worker, _ := store.GetThread(testWorker)
	system, err := o.BuildSystemContext(*project, *coord)
	if err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"", " [check]\x01\u202e\n" + strings.Repeat("例", 800), strings.Repeat("task\n", 50), " \n "} {
		if i > 0 {
			_, _, err := store.UpdateProjectBoard(testProject, model.BoardUpdate{ExpectedVersion: int64(i - 1), Content: content, UpdatedByKind: "user", UpdatedByLabel: "Team\n[Label]"})
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, thread := range []*model.Thread{coord, worker} {
			s, err := o.BuildTurnSnapshot(*project, *thread, "")
			if err != nil {
				t.Fatal(err)
			}
			_, summary, found := strings.Cut(s, "### Status Board")
			if found != (i == 1 || i == 2) {
				t.Fatal(s)
			}
			if !found {
				continue
			}
			if strings.ContainsAny(summary, "\x01\u202e") || !utf8.ValidString(summary) || !strings.Contains(summary, "Team ［Label］") {
				t.Fatal(s)
			}
			if thread == worker {
				if strings.Contains(summary, "\n") || !strings.Contains(summary, "call read_board") {
					t.Fatal(s)
				}
			} else if !strings.Contains(summary, "Untrusted") || !strings.Contains(summary, "truncated") || len("### Status Board")+len(summary) > 1024 || strings.Count(summary, "\n") >= 12 {
				t.Fatal(s)
			}
		}
		if current, err := o.BuildSystemContext(*project, *coord); err != nil || current != system {
			t.Fatal("system context changed", err)
		}
	}
}
