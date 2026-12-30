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
	"github.com/lyu-xg/terrace/internal/usage"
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
		list(map[string]any{"status": "active", "include_resolved": true})["total_matched"] != 15 ||
		list(map[string]any{"status": "active", "thread_ids": []string{"worker-73"}})["total_matched"] != 0 ||
		list(map[string]any{"status": "resolved", "include_resolved": false})["total_matched"] != 60 ||
		len(list(map[string]any{"status": "all"})["workers"].([]map[string]any)) != 30 ||
		list(map[string]any{"thread_ids": []string{"worker-73"}})["total_matched"] != 1 {
		t.Fatalf("worker filters or pagination failed, visited %d", len(seen))
	}
	past := list(map[string]any{"cursor": "999"})
	if len(past["workers"].([]map[string]any)) != 0 || past["has_more"] != false ||
		past["total_matched"] != 15 || past["next_cursor"] != "15" || past["omitted_resolved_count"] != 60 {
		t.Fatalf("worker cursor past end: %+v", past)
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
	if thread["effort"] == nil || thread["base_branch"] == nil || thread["usage"] == nil || thread["worked_ms"] == nil || thread["id"] != testWorker || thread["brief"] != nil || result["queued_count"] != 0 || result["is_running"] != false {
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
		if rows[0]["truncated_head"] != nil || !utf8.ValidString(content) || page["offset"] != offset || page["total_chars"] != 40_000 ||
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
	var sequences [32]int64
	for i := range sequences {
		msg, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "user", Content: body}, nil)
		if err != nil {
			t.Fatal(err)
		}
		sequences[i] = msg.Sequence
	}
	var after int64
	for i, seq := range sequences {
		page, rows := readBudgetPage(t, o, map[string]any{"after_seq": after, "last_n": 50})
		if len(rows) != 1 || rows[0]["sequence"] != seq || rows[0]["content"] != body || rows[0]["body_omitted"] != nil {
			t.Fatalf("expected only the complete message at sequence %d, got %d rows", seq, len(rows))
		}
		if page["next_after_seq"] != seq || page["has_more"] != (i+1 < len(sequences)) {
			t.Fatalf("bad continuation at sequence %d", seq)
		}
		after = seq
	}
}

func TestWorkerMixedSizePages(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	var messages []*model.Message
	for _, body := range []string{"first", strings.Repeat("界", 10_000), "last"} {
		msg, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", Content: body}, nil)
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, msg)
	}
	first, rows := readBudgetPage(t, o, map[string]any{"after_seq": 0})
	if len(rows) != 1 || rows[0]["content"] != "first" || rows[0]["body_omitted"] != nil ||
		first["next_after_seq"] != messages[0].Sequence || first["has_more"] != true {
		t.Fatal("forward page consumed a row that did not fit")
	}
	second, rows := readBudgetPage(t, o, map[string]any{"after_seq": first["next_after_seq"]})
	if len(rows) != 2 || rows[0]["id"] != messages[1].ID || rows[0]["body_omitted"] != true ||
		rows[0]["body_chars"] != 10_000 || rows[0]["content"] != nil || rows[0]["read_hint"] == nil ||
		rows[1]["content"] != "last" || rows[1]["body_omitted"] != nil ||
		second["next_after_seq"] != messages[2].Sequence || second["has_more"] != false {
		t.Fatal("expected an oversized stub followed by the complete final message")
	}
	recent, rows := readBudgetPage(t, o, map[string]any{"last_n": 3})
	if len(rows) != 1 || rows[0]["content"] != "last" || rows[0]["body_omitted"] != nil || recent["has_more"] != true {
		t.Fatal("recent window consumed an older row that did not fit")
	}
}

func TestWorkerRecentWindowHasMore(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	for i := range 25 {
		if _, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "user", Content: fmt.Sprint(i)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int{10, 25, 26} {
		page, rows := readBudgetPage(t, o, map[string]any{"last_n": limit})
		count := min(25, limit)
		if len(rows) != count || page["has_more"] != (limit < 25) {
			t.Fatalf("last_n=%d returned %d messages, has_more=%v", limit, len(rows), page["has_more"])
		}
		for i, row := range rows {
			if row["content"] != fmt.Sprint(25-count+i) {
				t.Fatalf("last_n=%d included the wrong message at index %d", limit, i)
			}
		}
	}
}

func TestWorkerToolPreviewsPreserveBody(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	calls := make([]model.ToolCall, 50)
	for i := range calls {
		calls[i] = model.ToolCall{Name: "inspect", Status: "done", Output: strings.Repeat("🧪", 120)}
	}
	msg, err := store.CreateMessage(model.Message{ThreadID: testWorker, Role: "assistant", Content: "short", ToolCalls: calls}, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, rows := readBudgetPage(t, o, map[string]any{"after_seq": 0, "max_tool_calls": 50})
	if len(rows) != 1 || rows[0]["content"] != msg.Content || rows[0]["body_omitted"] != nil || rows[0]["read_hint"] != nil ||
		page["has_more"] != false || page["next_after_seq"] != msg.Sequence {
		t.Fatal("tool previews displaced a short body")
	}
	tools, _ := rows[0]["tool_calls"].([]map[string]any)
	if len(tools) >= len(calls) || rows[0]["tool_calls_total"] != len(calls) || rows[0]["tool_calls_omitted"] != len(calls)-len(tools) {
		t.Fatal("missing accounting for omitted previews")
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
		{"offset": 0}, {"after_seq": 0, "max_chars": 500}, {"full_content": false}, {"full_content": true},
	} {
		args["thread_id"] = testWorker
		if _, err := o.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: coord.Role}, "read_worker_thread", args); err == nil {
			t.Fatalf("accepted invalid cursor: %v", args)
		}
	}
}

func TestListRejectsInvalidPagingArguments(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	actor := mcp.Identity{ProjectID: testProject, ThreadID: coord.ID, Role: coord.Role}
	for _, tc := range []struct {
		tool, key string
		values    []any
	}{
		{"list_worker_threads", "cursor", []any{-1, "bad", "-1", "1.5", "9223372036854775808"}},
		{"list_worker_threads", "status", []any{false, "", "unknown"}},
		{"list_worker_threads", "include_resolved", []any{1, "false", nil}},
		{"project_memory_list", "cursor", []any{"1", -1, 1.5, float64(1 << 63)}},
	} {
		for _, value := range tc.values {
			_, err := o.DispatchMCPTool(t.Context(), actor, tc.tool, map[string]any{tc.key: value})
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("%s accepted %s=%v or returned an unrelated error: %v", tc.tool, tc.key, value, err)
			}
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
	past, empty := list(map[string]any{"cursor": float64(999)})
	if len(empty) != 0 || past["has_more"] != false || past["total"] != 2 ||
		past["next_cursor"] != 2 || past["superseded_count"] != 2 {
		t.Fatalf("memory cursor past end: %+v", past)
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

func TestWorkerUsageSeparatesCacheAndSessionDeltas(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := store.CreateThread(model.Thread{
		ProjectID: testProject, Driver: "claude", Effort: "high", BaseBranch: "main", ParentThreadID: &coord.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{
		{Role: "user", WorkedMS: 1000, Usage: map[string]any{"input_tokens": 500}},
		{Role: "assistant", AuthorLabel: "claude:sample", WorkedMS: 10, Usage: map[string]any{
			"input_tokens": 20, "cache_read_tokens": 80, "cache_creation_tokens": 5, "output_tokens": 7, "turn_cost_usd": 0.25}},
		{Role: "assistant", AuthorLabel: "codex:sample", WorkedMS: 20, Usage: map[string]any{
			"usage_scope": "session", "session_id": "first", "input_tokens": 100, "cache_read_tokens": 80, "output_tokens": 7}},
		{Role: "assistant", AuthorLabel: "codex:sample", WorkedMS: 30, Usage: map[string]any{
			"usage_scope": "session", "session_id": "first", "input_tokens": 150, "cache_read_tokens": 120, "output_tokens": 10}},
		{Role: "assistant", AuthorLabel: "pi:sample", WorkedMS: 5, Usage: map[string]any{"cache_write_tokens": 3, "cost_usd": 1.5}},
	} {
		m.ThreadID = worker.ID
		if _, err := store.CreateMessage(m, nil); err != nil {
			t.Fatal(err)
		}
	}
	list := toolCall(t, o, coord.ID, coord.Role, "list_worker_threads", map[string]any{"thread_ids": []string{worker.ID}})
	read := toolCall(t, o, coord.ID, coord.Role, "read_worker_thread", map[string]any{"thread_id": worker.ID, "last_n": 1})
	for _, row := range []map[string]any{list["workers"].([]map[string]any)[0], read["thread"].(map[string]any)} {
		u := row["usage"].(usage.ThreadTotals)
		if row["base_branch"] != "main" || row["effort"] != "high" || row["worked_ms"] != int64(65) || u.WorkedMS != 65 ||
			u.Turns != 4 || u.InputTokens != 50 || u.OutputTokens != 17 || u.CacheReadTokens != 200 ||
			u.CacheCreationTokens != 8 || u.ReportedCostUSD != 0.25 {
			t.Fatalf("worker summary: %+v", row)
		}
	}
}

func TestMemoryPatchTool(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	item, err := store.UpsertMemory(testProject, "notes", "release", "original", testWorker, model.MemoryPatch{})
	if err != nil {
		t.Fatal(err)
	}
	events, stop := o.bus.Subscribe()
	defer stop()
	id := mcp.Identity{ThreadID: testWorker, ProjectID: testProject, Role: "worker"}
	const tool = "project_memory_patch"
	for _, args := range []map[string]any{
		{"pinned": true}, {"item_id": item.ID}, {"item_id": item.ID, "pinned": "false"},
		{"item_id": item.ID, "superseded_by": nil}, {"item_id": item.ID, "pinned": true, "expected_updated_at": false},
	} {
		if _, err := o.DispatchMCPTool(t.Context(), id, tool, args); err == nil {
			t.Fatal("accepted invalid patch")
		}
	}
	args := map[string]any{"item_id": item.ID, "pinned": true, "expected_updated_at": item.UpdatedAt, "content": "ignored"}
	reply := toolCall(t, o, testWorker, "worker", tool, args)
	saved := reply["item"].(*model.MemoryItem)
	if reply["ok"] != true || !saved.Pinned || saved.Content != item.Content {
		t.Fatal(reply)
	}
	if e := receive(t, events); e.Type != "memory.updated" || e.Data["project_id"] != testProject || e.Data["item"] != saved {
		t.Fatal(e)
	}
	if _, err = o.DispatchMCPTool(t.Context(), id, tool, args); err != model.ErrMemoryConflict {
		t.Fatal(err)
	}
	select {
	case <-events:
		t.Fatal("conflict emitted an event")
	default:
	}
}
