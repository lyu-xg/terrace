package server

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestExplainWorkerAPI(t *testing.T) {
	f := setup(t, nil, "")
	ws := f.ws(nil)
	p := f.project("Guide", f.cfg.WorkspaceScanRoot)
	path := "/api/threads/" + p.Coordinator.ID + "/explain-worker"
	other, err := f.store.CreateThread(model.Thread{ProjectID: p.Project.ID, Role: "coordinator", Title: "Other"})
	must(t, err)
	add := func(threadID, role, content string) string {
		t.Helper()
		m, err := f.store.CreateMessage(model.Message{
			ThreadID: threadID, Role: role, Status: "done", Content: content,
			HiddenContext: "hidden text", ToolCalls: []model.ToolCall{{Output: "tool output"}},
		}, nil)
		must(t, err)
		return m.ID
	}
	foreign := add(other.ID, "assistant", "foreign text")
	user := add(p.Coordinator.ID, "user", "old request")
	for _, id := range []string{"", foreign, user} {
		f.request("POST", path, response{"message_id": id, "excerpt": "quote"}, 400)
	}
	for i := range 11 {
		add(p.Coordinator.ID, "user", fmt.Sprintf("row-%02d ", i)+strings.Repeat("界", 1800))
		add(p.Coordinator.ID, "system", "noise")
	}
	remote, err := f.store.CreateMessage(model.Message{
		ThreadID: p.Coordinator.ID, Role: "assistant", Status: "done", Content: "external answer",
		Cause: model.NewRoutingCause().WithExternalOrigin("remote"),
	}, nil)
	must(t, err)
	selected, err := f.store.ExplainMessages(p.Coordinator.ID, remote.ID, 0)
	must(t, err)
	eq(t, len(selected), 1)
	eq(t, selected[0].Content, remote.Content)
	const excerpt = "a selected phrase"
	_, err = f.store.CreateMessage(model.Message{
		ThreadID: p.Coordinator.ID, Role: "user", Status: "done", Content: "Approval denied.", HiddenContext: "Approval request denied",
	}, nil)
	must(t, err)
	target := add(p.Coordinator.ID, "assistant", strings.Repeat("海", 9000)+excerpt+" and the ending")
	add(p.Coordinator.ID, "user", "future text")
	f.request("POST", path, response{"message_id": target, "excerpt": "  "}, 400)
	result := decodeResponse[struct{ Thread model.Thread }](t, f.request("POST", path, response{
		"message_id": target, "excerpt": excerpt, "question": "Why?",
		"workspace_mode": "worktree", "history": "fake text", "driver": "other",
	}, 200))
	worker := result.Thread
	eq(t, worker.ProjectID, p.Project.ID)
	eq(t, *worker.ParentThreadID, p.Coordinator.ID)
	eq(t, worker.Driver, p.Project.WorkerDriver)
	eq(t, worker.Model, p.Project.WorkerModel)
	eq(t, worker.Title, "Explain: "+excerpt)
	eq(t, worker.WorkspaceMode, "shared")
	eq(t, worker.Workdir, f.cfg.WorkspaceScanRoot)
	eq(t, worker.CheckoutPath, "")
	eq(t, worker.BranchName, "")
	if entries, err := os.ReadDir(f.cfg.WorktreesDir); len(entries) > 0 || err != nil && !os.IsNotExist(err) {
		t.Fatalf("unexpected managed checkouts: %v, %v", entries, err)
	}
	req := receiveRun(t, f.run)
	eq(t, req.ThreadID, worker.ID)
	if !strings.Contains(req.SystemContext, "Work read-only") || !strings.Contains(req.Prompt, "Why?") {
		t.Fatal("missing explanation instructions")
	}
	for _, unexpected := range []string{"external answer", "foreign text", "hidden text", "tool output", "noise", "fake text", "future text", "row-00"} {
		if strings.Contains(req.Prompt+req.TurnContext, unexpected) {
			t.Fatalf("unexpected context %q", unexpected)
		}
	}
	_, source, _ := strings.Cut(req.Prompt, "Earlier messages:\n")
	history, message, ok := strings.Cut(source, "\nSelected message:\n")
	if !ok || !utf8.ValidString(req.Prompt) || len(history) > 12<<10 || len(message) > 16<<10 ||
		strings.Count(history, "row-") != 10 || !strings.HasPrefix(history, "user: row-01") ||
		!strings.HasSuffix(message, excerpt+" and the ending") {
		t.Fatalf("unexpected context window (history %d, target %d bytes)", len(history), len(message))
	}
	f.run.finish <- "Here is why"
	event(t, ws, "thread.updated", func(data response) bool {
		row, _ := data["thread"].(map[string]any)
		return row["id"] == worker.ID && row["status"] == "done"
	})
}

func TestExplainNonpositiveBudget(t *testing.T) {
	for _, limit := range []int{0, -1} {
		if got := utf8Prefix("文", limit); got != "" {
			t.Errorf("prefix with limit %d = %q", limit, got)
		}
	}
}

func TestExplainTargetInvalidUTF8(t *testing.T) {
	// No rune starts in the window, even at the very end of the stored text.
	text := strings.Repeat("\x80", explainTargetBytes+1)
	if got := explainTarget(text, "missing"); got != "" {
		t.Fatalf("unexpected target with %d bytes", len(got))
	}
}

func TestExplainWindowUTF8(t *testing.T) {
	s := strings.Repeat("文", 9000)
	excerpt := utf8Prefix(s, explainExcerptBytes)
	if !utf8.ValidString(excerpt) || len(excerpt) != 4095 {
		t.Fatal("invalid excerpt")
	}
	for _, text := range []string{"small message", "start" + s, s + "middle" + s, s + "end"} {
		needle := strings.Trim(text, "文")
		message := explainTarget(text, needle)
		if !utf8.ValidString(message) || len(message) > 16<<10 || !strings.Contains(message, needle) {
			t.Fatalf("lost %q", needle)
		}
	}
}
