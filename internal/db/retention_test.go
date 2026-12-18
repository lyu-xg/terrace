package db

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestToolWriteLimits(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	long := strings.Repeat("示例<&", 5000)
	body := strings.Repeat("sample", 500)
	args := map[string]any{"content": body, "title": "demo"}
	calls := []model.ToolCall{
		{ID: "start", Name: "fixture", Parameters: long, Input: long},
		{Name: "mcp__hub__project_library_promote_artifact", Parameters: args, Output: `{"ok":true,"item_id":"lib_example","title":"demo"}`},
		{Name: "mcp", Parameters: map[string]any{"ToolName": "project_library_promote_artifact", "Arguments": args},
			Output: `{"id":"envelope","content":[{"type":"text","text":"note"},{"type":"text","text":"{\"ok\":true,\"item_id\":\"lib_wrapped\",\"title\":\"demo\"}"}]}`},
		{Name: "project_library_promote_artifact", Parameters: map[string]any{"content": strings.Repeat("a", 1024)}},
		{Name: "project_library_promote_artifact", Parameters: args, Output: `{"library_item_id":"lib_alternate","id":"fallback"}`},
		{Name: "project_library_promote_artifact", Parameters: args, Output: `{"id":"lib_fallback"}`},
	}
	msg, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", ToolCalls: calls}, nil)
	check(t, err)
	got, err := d.GetThreadToolCalls(thread.ID, msg.ID)
	check(t, err)
	p := got[0].Parameters.(string)
	raw, err := json.Marshal(p)
	check(t, err)
	if len(raw) > 16<<10 || !utf8.ValidString(p) || strings.Contains(p, "�") || !strings.Contains(p, "…truncated ") {
		t.Fatal("unsafe parameter preview")
	}
	equal(t, got[0].ParamsSHA256, fmt.Sprintf("%x", sha256.Sum256([]byte(long))))
	equal(t, got[0].Input, nil)
	metadata := got[1].Parameters.(map[string]any)["content"].(map[string]any)
	equal(t, metadata["omitted"], any(true))
	equal(t, metadata["library_item_id"], any("lib_example"))
	equal(t, metadata["bytes"], any(float64(len(body))))
	wrapped := got[2].Parameters.(map[string]any)["Arguments"].(map[string]any)["content"].(map[string]any)
	equal(t, wrapped["omitted"], any(true))
	equal(t, wrapped["library_item_id"], any("lib_wrapped"))
	equal(t, wrapped["bytes"], any(float64(len(body))))
	equal(t, got[3].Parameters.(map[string]any)["content"], any(strings.Repeat("a", 1024)))
	equal(t, got[4].Parameters.(map[string]any)["content"].(map[string]any)["library_item_id"], any("lib_alternate"))
	equal(t, got[5].Parameters.(map[string]any)["content"].(map[string]any)["library_item_id"], any("lib_fallback"))
	equal(t, args["content"], any(body))
	var encoded string
	check(t, d.conn.QueryRow("SELECT tool_calls_json FROM messages WHERE id=?", msg.ID).Scan(&encoded))
	if strings.Contains(encoded, body) {
		t.Fatal("duplicate artifact body")
	}

	many := make([]model.ToolCall, 600)
	for i := range many {
		many[i] = model.ToolCall{ID: fmt.Sprint(i), Name: "fixture", Status: "done", Parameters: strings.Repeat("z", 4096)}
	}
	check(t, d.UpdateMessage(msg.ID, model.MessagePatch{ToolCalls: &many, Status: pointer("done")}))
	check(t, d.conn.QueryRow("SELECT tool_calls_json FROM messages WHERE id=?", msg.ID).Scan(&encoded))
	if len(encoded) > 2<<20 {
		t.Fatal(len(encoded))
	}
	full, err := d.GetThreadMessage(thread.ID, msg.ID)
	check(t, err)
	summary, err := d.GetThreadMessageSummary(thread.ID, msg.ID)
	check(t, err)
	equal(t, summary.ToolCallsCount, 600)
	equal(t, full.ToolCallsCount, 600)
	got = full.ToolCalls
	equal(t, len(got), 251)
	equal(t, got[50].Name, "_collapsed")
	equal(t, got[50].Status, "done")
	equal(t, got[50].Collapsed, 350)
	equal(t, got[50].ByName["fixture"], 350)
	if got[50].Bytes <= 0 || !reflect.DeepEqual(many[:50], got[:50]) || !reflect.DeepEqual(many[400:], got[51:]) {
		t.Fatal("changed retained tool calls")
	}
	many[0].Output = strings.Repeat("界", 1<<20)
	raw, err = encodeToolCalls(many[:3])
	check(t, err)
	if len(raw) > 2<<20 || !json.Valid(raw) {
		t.Fatal("oversized individual output")
	}
}

func TestToolMessageHardLimit(t *testing.T) {
	const count = 256
	calls := make([]model.ToolCall, count)
	for i := range calls {
		calls[i] = model.ToolCall{ID: fmt.Sprint(i), Name: "fixture", Status: "done"}
	}
	encode := func(t *testing.T, calls []model.ToolCall) []model.ToolCall {
		t.Helper()
		raw, err := encodeToolCalls(calls)
		check(t, err)
		if len(raw) > 2<<20 || !json.Valid(raw) {
			t.Fatalf("invalid bounded payload (%d bytes)", len(raw))
		}
		var got []model.ToolCall
		check(t, json.Unmarshal(raw, &got))
		equal(t, model.ToolCallCount(got), count)
		return got
	}
	t.Run("retained details alone exceed cap", func(t *testing.T) {
		large := append([]model.ToolCall(nil), calls...)
		params := strings.Repeat("z", 10<<10)
		for i := range large {
			large[i].Parameters = params
		}
		got := encode(t, large)
		equal(t, len(got), 251)
		equal(t, got[50].Name, "_collapsed")
		equal(t, got[50].Collapsed, count-250)
		equal(t, got[50].ByName["fixture"], count-250)
		for i, c := range got {
			if i == 50 {
				continue
			}
			index := i
			if i > 50 {
				index += count - len(got)
			}
			equal(t, c.ID, large[index].ID)
			if c.ParamsSHA256 == "" || !strings.Contains(c.Parameters.(string), "…truncated ") {
				t.Fatalf("unbounded retained details at %d", i)
			}
		}
	})
	t.Run("oversized error", func(t *testing.T) {
		large := append([]model.ToolCall(nil), calls...)
		large[0].Error = strings.Repeat("e", 2<<20)
		got := encode(t, large)
		equal(t, len(got), 1)
		equal(t, got[0].Name, "_collapsed")
		equal(t, got[0].Collapsed, count)
		equal(t, got[0].ByName["fixture"], count)
	})
	t.Run("oversized by_name", func(t *testing.T) {
		large := append([]model.ToolCall(nil), calls...)
		large[50].Name = strings.Repeat("n", 2<<20)
		got := encode(t, large)
		equal(t, len(got), 1)
		equal(t, got[0].Name, "_collapsed")
		equal(t, got[0].Collapsed, count)
		equal(t, len(got[0].ByName), 0)
	})
}

func TestToolCompactionSkipsMalformedHistory(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	old := time.Now().AddDate(0, 0, -8).UTC().Format(timestampLayout)
	broken := []string{`[{"name":`, `{"unexpected":true}`}
	for i, raw := range broken {
		_, err := d.conn.Exec("INSERT INTO messages(id,thread_id,role,tool_calls_json,created_at) VALUES(?,?,'assistant',?,?)", fmt.Sprint(i), thread.ID, raw, old)
		check(t, err)
	}
	raw, err := encodeToolCalls([]model.ToolCall{{Name: "fixture", Output: strings.Repeat("a", 2048)}})
	check(t, err)
	_, err = d.conn.Exec("INSERT INTO messages(id,thread_id,role,tool_calls_json,created_at) VALUES('valid',?,'assistant',?,?)", thread.ID, string(raw), old)
	check(t, err)
	cutoff := time.Now().AddDate(0, 0, -7)
	for _, apply := range []bool{false, true} {
		count := 0
		check(t, d.ScanToolBatches(t.Context(), cutoff, nil, func(batch ToolBatch) error {
			count += batch.Messages
			if apply {
				done, err := d.ApplyToolBatch(t.Context(), batch, nil)
				check(t, err)
				equal(t, done, batch.CompactStats)
			}
			return nil
		}))
		equal(t, count, 1)
		calls, err := d.GetThreadToolCalls(thread.ID, "valid")
		check(t, err)
		equal(t, calls[0].Compacted, apply)
	}
	for i, want := range broken {
		var got string
		check(t, d.conn.QueryRow("SELECT tool_calls_json FROM messages WHERE id=?", fmt.Sprint(i)).Scan(&got))
		equal(t, got, want)
	}
}

func TestToolCompactionBatchesAndRecheck(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	_, active := createProject(t, d)
	_, detached := createProject(t, d)
	old := time.Now().AddDate(0, 0, -10).UTC().Format(timestampLayout)
	calls := []model.ToolCall{{ID: "x", Name: "fixture", Parameters: strings.Repeat("甲", 1000), Output: strings.Repeat("a", 5000), Preview: strings.Repeat("b", 5000), Error: "detail", DurationSeconds: 1.5, Status: "error"}}
	raw, err := encodeToolCalls(calls)
	check(t, err)
	for _, id := range []string{thread.ID, active.ID, detached.ID} {
		n := 1
		if id == thread.ID {
			n = 201
		}
		_, err = d.conn.Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<?)
			INSERT INTO messages(id,thread_id,role,tool_calls_json,created_at) SELECT ?||x,?,'assistant',?,? FROM n`, n, id, id, string(raw), old)
		check(t, err)
	}
	_, err = d.CreateMessage(model.Message{ThreadID: active.ID, Role: "assistant", Status: "streaming"}, nil)
	check(t, err)
	_, _, err = d.CreateDetachedMessage(model.Message{ThreadID: detached.ID, Role: "assistant"}, model.DetachedTurn{State: "running"}, nil, nil)
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", ToolCalls: calls}, nil)
	check(t, err)
	cutoff := time.Now().AddDate(0, 0, -7)
	var sizes []int
	check(t, d.ScanToolBatches(t.Context(), cutoff, nil, func(b ToolBatch) error {
		sizes = append(sizes, b.Messages)
		skipped, err := d.ApplyToolBatch(t.Context(), b, map[string]bool{thread.ID: true})
		check(t, err)
		equal(t, skipped.Messages, 0)
		done, err := d.ApplyToolBatch(t.Context(), b, map[string]bool{})
		check(t, err)
		equal(t, done, b.CompactStats)
		return nil
	}))
	if !reflect.DeepEqual(sizes, []int{200, 1}) {
		t.Fatal(sizes)
	}
	check(t, d.ScanToolBatches(t.Context(), cutoff, nil, func(b ToolBatch) error { t.Fatal("second pass changed rows"); return nil }))
	got, err := d.GetThreadToolCalls(thread.ID, thread.ID+"1")
	check(t, err)
	c := got[0]
	param, _ := json.Marshal(c.Parameters)
	if !c.Compacted || len(param) > 512 || len(c.Output) > 1024 || len(c.Preview) > 1024 || c.Error != "detail" || c.Status != "error" || c.ID != "x" || c.Name != "fixture" || c.DurationSeconds != 1.5 {
		t.Fatal("bad compact form")
	}
}
