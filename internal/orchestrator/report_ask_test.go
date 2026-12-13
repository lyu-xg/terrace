package orchestrator

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// The same cases drive the frontend's header check in tests/test_api_and_frontend.py.
func TestReportAskReadsOnlyTheHeaderDecision(t *testing.T) {
	data, err := os.ReadFile("testdata/report_ask_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Name, Content, Ask string }
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := reportAsk(c.Content); got != c.Ask {
			t.Errorf("%s: reportAsk = %q, want %q", c.Name, got, c.Ask)
		}
	}
}

func TestReportAskStaysLinearOnLongLines(t *testing.T) {
	header := "Outcome | Done\nCommit | None\nVerification | ok\nRisks | None\n"
	for _, content := range []string{
		header + "Needs from user | a" + strings.Repeat(" ", 40_000) + "b",
		header + "Needs from user | " + strings.Repeat("*", 40_000) + "a",
		strings.Repeat("x", 40_000),
		header + "Needs from user | Ship it?\n\n" + strings.Repeat("Needs from user | x ", 40_000),
	} {
		start := time.Now()
		reportAsk(content)
		if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
			t.Fatalf("reportAsk took %s on a %d-byte reply", elapsed, len(content))
		}
	}
}

func TestWorkerReportStatesTheOpenAsk(t *testing.T) {
	const status = "Status: the draft is ready, the unit tests pass, and the release notes still need a final read."
	header := "结果 | 草稿已写好\n提交 | 无\n验证 | 单元测试通过\n风险 | 无\n"
	for _, c := range []struct{ name, reply, want string }{
		{"header decision", header + "需用户决定 | 可以发布草稿吗？\n\n> 需用户决定 | 旧问题？", "可以发布草稿吗？"},
		{"header without a decision", header + "需用户决定 | 无", status},
		{"no header", "The draft is ready.\n\n需用户决定 | 可以发布草稿吗？", status},
	} {
		t.Run(c.name, func(t *testing.T) {
			o, store, driver, _ := handoffFixture(t)
			userSend(t, o, testWorker, "Prepare a draft", "auto", "started")
			worker := receive(t, driver.runs)
			toolCall(t, o, testWorker, "worker", "report_to_coordinator", map[string]any{
				"status": "needs_user", "summary": status,
			})
			receive(t, driver.runs)
			o.mu.Lock()
			turn := o.threads[testWorker].active
			o.mu.Unlock()
			worker.finish <- c.reply
			receive(t, turn.done)
			thread, err := store.GetThread(testWorker)
			if err != nil || thread.Status == "waiting_user" || thread.PendingRequest == nil || thread.PendingRequest.Owner != "coordinator" {
				t.Fatalf("worker after report = %+v, %v", thread, err)
			}
			if thread.PendingRequest.Question != c.want || thread.LastSummary != c.want {
				t.Fatalf("question %q, summary %q; want %q", thread.PendingRequest.Question, thread.LastSummary, c.want)
			}
		})
	}
}
