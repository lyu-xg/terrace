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
		{Name: "mcp__hub__project_library_promote_artifact", Parameters: args, Output: `{"id":"lib_example"}`},
		{Name: "mcp", Parameters: map[string]any{"ToolName": "project_library_promote_artifact", "Arguments": args}},
		{Name: "project_library_promote_artifact", Parameters: map[string]any{"content": strings.Repeat("a", 1024)}},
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
	equal(t, got[3].Parameters.(map[string]any)["content"], any(strings.Repeat("a", 1024)))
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
