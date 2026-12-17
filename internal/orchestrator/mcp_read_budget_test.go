package orchestrator

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestWorkerAttentionPages(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	statuses := []string{"waiting_user", "running", "error", "idle", "done"}
	// handoffFixture already owns one idle worker.
	for i := range 74 {
		status := "resolved"
		if i < 14 {
			status = statuses[i%len(statuses)]
		}
		_, err := store.CreateThread(model.Thread{ID: fmt.Sprintf("worker-%02d", i), ProjectID: testProject, Status: status})
		if err != nil {
			t.Fatal(err)
		}
	}
	list := func(args map[string]any) map[string]any {
		t.Helper()
		return toolCall(t, o, coord.ID, coord.Role, "list_worker_threads", args)
	}
	page := list(nil)
	active := page["workers"].([]map[string]any)
	if len(active) != 15 || page["total_matched"] != 15 || page["omitted_resolved_count"] != 60 || page["has_more"] != false {
		t.Fatalf("default page: %d workers, %v matched, %v hidden", len(active), page["total_matched"], page["omitted_resolved_count"])
	}
	for i, row := range active {
		rank := slices.Index(statuses, row["status"].(string))
		if rank < 0 {
			t.Fatalf("unexpected status %v", row["status"])
		}
		if i > 0 {
			prev := active[i-1]
			if rank < slices.Index(statuses, prev["status"].(string)) ||
				row["status"] == prev["status"] && row["updated_at"].(string) > prev["updated_at"].(string) {
				t.Fatalf("out of order at %d", i)
			}
		}
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		page := list(map[string]any{"include_resolved": true, "cursor": cursor, "limit": 20})
		rows := page["workers"].([]map[string]any)
		if page["total_matched"] != 75 || page["omitted_resolved_count"] != 0 || len(rows) != min(20, 75-len(seen)) {
			t.Fatalf("page at %q returned %d workers, matched %v", cursor, len(rows), page["total_matched"])
		}
		for _, row := range rows {
			id := row["id"].(string)
			if seen[id] {
				t.Fatalf("duplicate %s", id)
			}
			seen[id] = true
		}
		if page["has_more"] == false {
			break
		}
		cursor = page["next_cursor"].(string)
	}
	if len(seen) != 75 || list(map[string]any{"status": "resolved"})["total_matched"] != 60 ||
		list(map[string]any{"status": "running"})["total_matched"] != 3 ||
		len(list(map[string]any{"status": "all"})["workers"].([]map[string]any)) != 30 ||
		list(map[string]any{"thread_ids": []string{"worker-73"}})["total_matched"] != 1 {
		t.Fatalf("worker filters or pagination failed, visited %d", len(seen))
	}
}

func readBudgetPage(t *testing.T, o *Orchestrator, args map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	args["thread_id"] = testWorker
	result := toolCall(t, o, testCoord, "coordinator", "read_worker_thread", args)
	rows := result["messages"].([]map[string]any)
	if args["message_id"] == nil {
		encoded, err := json.Marshal(rows)
		if err != nil || len(encoded) > 24_000 {
			t.Fatalf("message window has %d bytes: %v", len(encoded), err)
		}
	}
	return result, rows
}

func TestWorkerReadBudgetAndExactPages(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	calls := make([]model.ToolCall, 500)
	for i := range calls {
		calls[i] = model.ToolCall{Name: "inspect", Status: "done", Output: fmt.Sprintf("result %d", i)}
	}
	body := strings.Repeat("a界🧪", 13_333) + "z"
	msg, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", Content: body, ToolCalls: calls}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, rows := readBudgetPage(t, o, map[string]any{"last_n": 10})
	thread := result["thread"].(map[string]any)
	if len(thread) != 8 || thread["id"] != testWorker || thread["brief"] != nil || result["queued_count"] != 0 || result["is_running"] != false {
		t.Fatalf("summary: %+v", thread)
	}
	if len(rows) != 1 {
		t.Fatalf("expected one stub, got %d", len(rows))
	}
	stub := rows[0]
	if stub["id"] != msg.ID || stub["sequence"] != msg.Sequence || stub["body_omitted"] != true || stub["body_chars"] != 40_000 ||
		stub["content"] != nil || !strings.Contains(stub["read_hint"].(string), "message_id="+msg.ID) ||
		stub["tool_calls_total"] != 500 || stub["tool_calls_omitted"] != 480 {
		t.Fatal("incomplete oversized message stub")
	}
	tools := stub["tool_calls"].([]map[string]any)
	if len(tools) != 20 || tools[0]["preview"] != "result 480" || tools[19]["preview"] != "result 499" {
		t.Fatalf("unexpected previews: %v", tools)
	}
	var joined strings.Builder
	offset := 0
	for i := range 4 {
		page, rows := readBudgetPage(t, o, map[string]any{"message_id": msg.ID, "offset": offset, "max_chars": 12_000, "max_tool_calls": 80, "include_brief": true})
		content := rows[0]["content"].(string)
		if !utf8.ValidString(content) || page["offset"] != offset || page["total_chars"] != 40_000 ||
			page["next_offset"] != min(offset+12_000, 40_000) || page["has_more"] != (i < 3) ||
			rows[0]["tool_calls_omitted"] != 450 || len(rows[0]["tool_calls"].([]map[string]any)) != 50 ||
			page["thread"].(map[string]any)["brief"] == nil {
			t.Fatalf("bad page %d at offset %d", i, offset)
		}
		offset = page["next_offset"].(int)
		joined.WriteString(content)
	}
	if joined.String() != body {
		t.Fatal("paged UTF-8 body changed")
	}
	page, rows := readBudgetPage(t, o, map[string]any{"message_id": msg.ID, "offset": 1, "max_tool_calls": 0})
	if page["next_offset"] != 12001 || rows[0]["tool_calls_omitted"] != 500 ||
		!strings.HasPrefix(rows[0]["content"].(string), "界🧪") {
		t.Fatal("default exact page size, rune offset or zero preview cap failed")
	}
	for _, args := range []map[string]any{{"max_chars": 99_999}, {"full_content": true}} {
		args["message_id"] = msg.ID
		page, rows := readBudgetPage(t, o, args)
		if page["has_more"] != true || page["next_offset"] != 16_000 || utf8.RuneCountInString(rows[0]["content"].(string)) != 16_000 {
			t.Fatalf("exact page escaped cap: %v", page["next_offset"])
		}
	}
}

func TestWorkerReplayAndLiveCursor(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	create := func(content, status string) *model.Message {
		t.Helper()
		msg, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", Content: content, Status: status}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	first := create("one", "done")
	second := create("two", "done")
	page, rows := readBudgetPage(t, o, map[string]any{"after_seq": float64(0)})
	if len(rows) != 2 || page["next_after_seq"] != second.Sequence || page["has_more"] != false {
		t.Fatalf("initial page: %+v", page)
	}
	again, _ := readBudgetPage(t, o, map[string]any{"after_seq": 0})
	if !reflect.DeepEqual(page, again) {
		t.Fatal("replaying cursor changed page")
	}
	one, _ := readBudgetPage(t, o, map[string]any{"after_seq": 0, "last_n": 1})
	if one["has_more"] != true || one["next_after_seq"] != first.Sequence {
		t.Fatal("row limit failed")
	}
	live := create("stored", "streaming")
	live.Content = "in progress"
	setLive := func(m *model.Message) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if m == nil {
			delete(o.threads, testWorker)
		} else {
			o.threads[testWorker] = &threadState{active: &activeTurn{live: m}}
		}
	}
	setLive(live)
	later := create("later", "done")
	for _, args := range []map[string]any{{"after_seq": page["next_after_seq"]}, {"after_message_id": second.ID}} {
		current, rows := readBudgetPage(t, o, args)
		if len(rows) != 2 || rows[0]["content"] != "in progress" || rows[0]["sequence"] != live.Sequence || current["next_after_seq"] != second.Sequence {
			t.Fatalf("advanced past live row: %+v", current)
		}
	}
	setLive(nil)
	final, status := "completed", "done"
	if err := store.UpdateMessage(live.ID, model.MessagePatch{Content: &final, Status: &status}); err != nil {
		t.Fatal(err)
	}
	settled, rows := readBudgetPage(t, o, map[string]any{"after_seq": second.Sequence})
	if rows[0]["content"] != final || settled["next_after_seq"] != later.Sequence {
		t.Fatalf("lost finalized row: %+v", settled)
	}
	setLive(&model.Message{ID: "pending", ThreadID: testWorker, Status: "streaming", Content: "new"})
	unsaved, rows := readBudgetPage(t, o, map[string]any{"after_seq": later.Sequence})
	setLive(nil)
	if len(rows) != 1 || rows[0]["content"] != "new" || unsaved["next_after_seq"] != later.Sequence {
		t.Fatalf("lost unpersisted stream: %+v", unsaved)
	}
}

func TestWorkerMultiMessageBudget(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	// JSON escaping pushes the combined window over budget.
	body := strings.Repeat("\"\n", 4_000)
	for range 32 {
		if _, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "user", Content: body}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var after int64
	seen := 0
	for {
		page, rows := readBudgetPage(t, o, map[string]any{"after_seq": after, "last_n": 50})
		if len(rows) == 0 || rows[0]["content"] != body {
			t.Fatal("page should start with a complete message")
		}
		for _, row := range rows {
			if row["sequence"].(int64) <= after || (row["content"] != body && row["body_omitted"] != true) {
				t.Fatal("repeated or silently clipped a row")
			}
			after = row["sequence"].(int64)
			seen++
		}
		if page["next_after_seq"] != after || page["has_more"] != (seen < 32) {
			t.Fatalf("bad continuation at %d", seen)
		}
		if seen >= 32 {
			break
		}
	}
}

func TestWorkerRejectsInvalidCursors(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.CreateMessage(model.Message{ThreadID: coord.ID, Role: "user", Content: "other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"after_seq": -1}, {"after_seq": 1.5}, {"after_message_id": foreign.ID}, {"after_seq": 0, "after_message_id": foreign.ID},
		{"after_seq": 0, "message_id": foreign.ID},
	} {
		args["thread_id"] = testWorker
		if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: coord.Role}, "read_worker_thread", args); err == nil {
			t.Fatalf("accepted invalid cursor: %v", args)
		}
	}
}

func TestLibraryByteBudget(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	read := func(text string, start int) map[string]any {
		t.Helper()
		item, err := store.AddLibraryItem(model.LibraryItem{ProjectID: testProject, Title: "Sample", ContentText: text})
		if err != nil {
			t.Fatal(err)
		}
		return toolCall(t, o, testCoord, "coordinator", "project_library_read", map[string]any{"item_id": item.ID, "start_line": start})
	}
	wide := `{"value":"` + strings.Repeat("界", 34_130) + `"}`
	got := read(wide, 1)
	content := got["content"].(string)
	if len(content) > 32<<10 || len(content) < (32<<10)-3 || !utf8.ValidString(content) || !strings.HasPrefix(wide, content) ||
		got["truncated"] != true || got["cut_line"] != 1 || got["next_start_line"] != nil {
		t.Fatalf("single-line page: %d bytes, cut %v, next %v", len(content), got["cut_line"], got["next_start_line"])
	}
	lines := strings.Repeat("a", 32<<10) + "\nsecond"
	if got := read(lines, 1); got["next_start_line"] != 2 || got["cut_line"] != nil || len(got["content"].(string)) != 32<<10 {
		t.Fatal("wrong continuation after a full line")
	}
	if got := read(lines, 2); got["content"] != "second" || got["truncated"] != false {
		t.Fatal("missing second line")
	}
	long := strings.Repeat("row\n", 250) + "last"
	if read(long, 1)["next_start_line"] != 251 || read(long, 251)["content"] != "last" {
		t.Fatal("default range did not advance")
	}
}

func TestMemoryActivePages(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	put := func(category, key string, patch model.MemoryPatch) string {
		t.Helper()
		item, err := store.UpsertMemory(testProject, category, key, "Example", testWorker, patch)
		if err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	replacement := put("notes", "current", model.MemoryPatch{})
	old := put("notes", "earlier", model.MemoryPatch{SupersededBy: &replacement})
	put("status", "archived", model.MemoryPatch{SupersededBy: &replacement})
	put("notes", "second", model.MemoryPatch{})
	list := func(args map[string]any) (map[string]any, []model.MemoryItem) {
		t.Helper()
		got := toolCall(t, o, testCoord, "coordinator", "project_memory_list", args)
		return got, got["items"].([]model.MemoryItem)
	}
	all, items := list(nil)
	if len(items) != 2 || all["total"] != 2 || all["superseded_count"] != 2 || all["has_more"] != false ||
		items[0].SupersededBy != "" || items[1].SupersededBy != "" {
		t.Fatalf("default memory: %+v", all)
	}
	first, items := list(map[string]any{"category": "notes", "limit": 1})
	second, rest := list(map[string]any{"category": "notes", "limit": 1, "cursor": first["next_cursor"]})
	if first["has_more"] != true || first["superseded_count"] != 1 || first["next_cursor"] != 1 ||
		second["has_more"] != false || len(items) != 1 || len(rest) != 1 || items[0].ID == rest[0].ID {
		t.Fatalf("memory pages: %v / %v", first, second)
	}
	included, items := list(map[string]any{"category": "notes", "include_superseded": true})
	if included["total"] != 3 || included["superseded_count"] != 1 || !slices.ContainsFunc(items, func(m model.MemoryItem) bool { return m.ID == old }) {
		t.Fatalf("missing superseded memory: %v", included)
	}
	if raw, err := store.ListMemory(testProject, ""); err != nil || len(raw) != 4 {
		t.Fatalf("unfiltered store read: %d items, %v", len(raw), err)
	}
}
