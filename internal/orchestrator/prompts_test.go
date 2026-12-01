package orchestrator

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

var updatePromptGoldens = flag.Bool("update-prompt-goldens", false, "update rendered Terrace prompt fixtures")

type promptFixtureStore struct {
	*memoryStore
	memory []model.MemoryItem
}

func (s promptFixtureStore) ListMemory(string, string) ([]model.MemoryItem, error) {
	return s.memory, nil
}

func TestRenderedPromptGoldens(t *testing.T) {
	o, store, _ := testOrchestrator(t, nil)
	o.approvalCards = true
	store.project = model.Project{
		ID: testProject, Name: "Fixture", Description: "A synthetic application.",
		WorkspacePath: "/workspace/fixture", CustomInstructions: "Use test fixtures.",
		WorkerPlaybook: "Run the fixture gate. Keep evidence in the final reply.", ApprovalMode: model.ApprovalModeStandard,
	}
	store.threads[testCoord] = model.Thread{ID: testCoord, ProjectID: testProject, Role: "coordinator",
		Title: "Coordinator", Workdir: "/workspace/fixture"}
	store.threads[testWorker] = model.Thread{ID: testWorker, ProjectID: testProject, Role: "worker",
		Title: "Check SQLite", Workdir: "/workspace/check-sqlite", CheckoutPath: "/workspace/check-sqlite",
		BranchName: "worker/check-sqlite", BaseBranch: "main", Repo: "Default",
		Status: "waiting_user", Driver: "codex", Model: "fixture",
		PendingRequest: &model.ThreadRequest{Status: "pending", Kind: "clarification", Owner: "user", Question: "Which fixture should I check?"},
	}
	store.library = []model.LibraryItem{{ID: "lib_fixture", Title: "Fixture notes", Kind: "note", Tags: []string{"test"}}}
	o.store = promptFixtureStore{store, []model.MemoryItem{
		{ID: "mem_old", Category: "notes", Key: "Old SQLite workflow", Content: "Superseded example.", SupersededBy: "mem_sqlite"},
		{ID: "mem_sqlite", Category: "architecture", Key: "SQLite fixture", Content: "Use synthetic data.", UpdatedAt: "2026-01-02T03:04:05Z"},
	}}
	for _, id := range []string{testCoord, testWorker} {
		thread := store.threads[id]
		t.Run(thread.Role, func(t *testing.T) {
			got, err := o.BuildSystemContext(store.project, thread, "Check the SQLite fixture.")
			if err != nil {
				t.Fatal(err)
			}
			headings := []string{"## Authority and approvals", "## Standing Project Instructions"}
			if thread.Role == "worker" {
				headings = append(headings, "## Worker playbook", "## Final report header")
			}
			headings = append(headings, model.ProjectContextHeading, model.ProjectSnapshotHeading,
				"## Active Project Threads", "## Shared Project Memory", "## Project Library Index")
			rest := got
			for _, heading := range headings {
				var found bool
				_, rest, found = strings.Cut(rest, heading)
				if !found {
					t.Fatalf("missing or out-of-order heading %q", heading)
				}
			}

			path := filepath.Join("testdata", thread.Role+"_prompt.golden")
			if *updatePromptGoldens {
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("rendered prompt changed. Review the diff after regenerating with -update-prompt-goldens.\n%s", got)
			}
			for _, mode := range []string{model.ApprovalModeAutoLocal, model.ApprovalModeAutoAll} {
				t.Run(mode, func(t *testing.T) {
					elevated := store.project
					elevated.ApprovalMode = mode
					rendered, err := o.BuildSystemContext(elevated, thread, "Check the SQLite fixture.")
					if err != nil {
						t.Fatal(err)
					}
					heading := "\n\n## Project Approval Policy: `" + mode + "`"
					before, policy, found := strings.Cut(rendered, heading)
					policy, snapshot, hasSnapshot := strings.Cut(policy, "\n\n"+model.ProjectSnapshotHeading)
					if !found || !hasSnapshot || !strings.Contains(before, model.ProjectContextHeading) ||
						before+"\n\n"+model.ProjectSnapshotHeading+snapshot != got {
						t.Fatalf("policy changed the standing prefix or snapshot: %q", rendered)
					}
					switch mode {
					case model.ApprovalModeAutoAll:
						if !strings.Contains(policy, "Do **not** call `request_approval`") ||
							!strings.Contains(policy, "Proceed directly") ||
							strings.Contains(policy, "audit") {
							t.Fatalf("unexpected auto_all silent policy text: %q", policy)
						}
					case model.ApprovalModeAutoLocal:
						if !strings.Contains(policy, "proceed directly without calling `request_approval`") ||
							!strings.Contains(policy, "Only call `request_approval`") ||
							strings.Contains(policy, "audit") {
							t.Fatalf("unexpected auto_local silent policy text: %q", policy)
						}
					}
				})
			}
		})
	}
}

func TestMemorySnapshotRankingAndBounds(t *testing.T) {
	memory := []model.MemoryItem{
		{ID: "target", Category: "notes", Key: "SQLite", UpdatedAt: "2026-01-01T00:00:00Z", Content: strings.Repeat("资料", 120)},
		{ID: "obsolete", Category: "notes", Key: "SQLite obsolete", UpdatedAt: "2026-02-01T00:00:00Z", SupersededBy: "target", Pinned: true},
		{ID: "current", Category: "preferences", Key: "Current project fact", UpdatedAt: "2025-01-01T00:00:00Z", Pinned: true},
		{ID: "one", Category: "notes", Key: "Tie B", UpdatedAt: "2026-01-03T00:00:00Z"},
		{ID: "two", Category: "notes", Key: "Tie A", UpdatedAt: "2026-01-03T01:00:00+01:00"},
	}
	for n := 1; n <= 8; n++ {
		memory = append(memory, model.MemoryItem{ID: fmt.Sprint(n), Category: "architecture",
			Key: fmt.Sprintf("Recent %d", n), UpdatedAt: fmt.Sprintf("2026-01-02T00:00:0%dZ", n)})
	}
	snapshot := memoryContext(memory, "Check SQLite 数据库资料")
	lines := strings.Split(snapshot, "\n")
	if len(lines) != 10 || !strings.Contains(lines[1], "**[notes] SQLite** (updated_at: 2026-01-01T00:00:00Z)") ||
		!strings.Contains(lines[2], "Tie A") || !strings.Contains(lines[3], "Tie B") ||
		!strings.Contains(lines[4], "Recent 8") || strings.Contains(snapshot, "obsolete") ||
		!strings.Contains(lines[9], "5 entries outside this snapshot") {
		t.Fatalf("wrong snapshot selection or order:\n%s", snapshot)
	}
	_, preview, _ := strings.Cut(lines[1], "): ")
	if !utf8.ValidString(preview) || utf8.RuneCountInString(preview) != 180 || !strings.HasSuffix(preview, "\u2026") {
		t.Fatalf("bad preview: %q", preview)
	}
	if lines := strings.Split(memoryContext(memory, ""), "\n"); !strings.Contains(lines[1], "Current project fact") {
		t.Fatalf("pinned entry missing from the start of the default snapshot: %v", lines)
	}
}

func TestWorkerReportHeaderAndPreview(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		t.Run(lang, func(t *testing.T) {
			header := "Outcome | I ran the gate.\nCommit | abcdef0 main\nVerification | 2 passed\nRisks | None\nNeeds from user | None"
			if lang == "zh" {
				header = "结果 | 我已验证。\n提交 | abcdef0 main\n验证 | 2 项通过\n风险 | 无\n需用户决定 | 无"
			}
			short := header + "\n\n详情"
			if got := capWorkerReport(short, "thread", "message"); got != short {
				t.Fatalf("short report changed: %q", got)
			}
			line := strings.Repeat("文💡", 900)
			got := capWorkerReport(header+"\n\n"+line+"\n"+strings.Repeat("后", 900), "thread", "message")
			if !strings.HasPrefix(got, header+"\n\n"+line+"\n\n") || strings.Contains(got, "后") ||
				!strings.Contains(got, "message_id=message, full_content=true") || !utf8.ValidString(got) {
				t.Fatalf("wrong localized worker report preview (%d runes)", utf8.RuneCountInString(got))
			}

			oversizeHeader := strings.Replace(header, " | ", " | "+strings.Repeat("字", 161), 1)
			body := strings.Repeat("后", 12_100) + "TAIL"
			got = capWorkerReport(oversizeHeader+"\n\n"+body, "thread", "message")
			if !strings.HasPrefix(got, oversizeHeader) || !strings.HasSuffix(got, "TAIL") ||
				!strings.Contains(got, "message_id=message") {
				t.Fatal("invalid header did not keep the legacy head and tail preview")
			}
		})
	}
}

func TestUserLanguageAndOriginOutsideSystemContext(t *testing.T) {
	o, store, driver, _ := handoffFixture(t)
	coord, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	zh := "请按改写稿检查并用中文汇报。"
	userSend(t, o, coord.ID, zh, "auto", "started")
	initial := receive(t, driver.runs)
	if !strings.Contains(initial.request.TurnContext, "direct user message") ||
		!strings.Contains(initial.request.TurnContext, "Chinese") ||
		strings.Contains(initial.request.SystemContext, "Terrace turn origin:") {
		t.Fatalf("unexpected initial context: %q", initial.request.TurnContext)
	}
	toolCall(t, o, coord.ID, "coordinator", "message_worker_thread", map[string]any{
		"thread_id": testWorker, "user_message": "请验证汇报。", "context": "Long English internal directions and tests.",
	})
	worker := receive(t, driver.runs)
	if !strings.Contains(worker.request.TurnContext, "Chinese") ||
		!strings.Contains(worker.request.Instruction(), "Coordinator assignment") ||
		!strings.Contains(worker.request.Prompt, "[Coordinator-authored context]\nLong English") {
		t.Fatalf("forwarded intent and brief changed: %q", worker.request.Instruction())
	}
	toolCall(t, o, coord.ID, "coordinator", "message_worker_thread", map[string]any{
		"thread_id": testWorker, "message": "Run the additional verification for this Long English task.",
		"context": "Internal follow-up.", "mode": "queue",
	})
	worker.finish <- "结果 | 我已验证。\n提交 | 无\n验证 | 2 项通过\n风险 | 无\n需用户决定 | 无"
	followup := receive(t, driver.runs)
	if !strings.Contains(followup.request.TurnContext, "Chinese") ||
		strings.Contains(followup.request.Prompt, "[Visible message forwarded") {
		t.Fatalf("internal-only follow-up changed user intent: %q", followup.request.Instruction())
	}
	followup.finish <- "Verified."
	waitIdle(t, o, testWorker)
	initial.finish <- "已收到。"
	update := receive(t, driver.runs)
	if !strings.Contains(update.request.TurnContext, "worker update") ||
		!strings.Contains(update.request.TurnContext, "Chinese") ||
		!strings.Contains(update.request.Prompt, "\n结果 | 我已验证。\n提交 | 无\n验证 | 2 项通过\n风险 | 无\n需用户决定 | 无") {
		t.Fatalf("worker update lost the user's language or report header: %q", update.request.Instruction())
	}
	const boundary = "\n\n" + model.ProjectContextHeading
	prefix, _, _ := strings.Cut(initial.request.SystemContext, boundary)
	updatePrefix, _, _ := strings.Cut(update.request.SystemContext, boundary)
	if updatePrefix != prefix {
		t.Fatal("different turn origins changed the standing prompt")
	}
	update.finish <- "我已核对。"
	waitIdle(t, o, coord.ID)

	userSend(t, o, testWorker, "Please verify the release.", "auto", "started")
	english := receive(t, driver.runs)
	if !strings.Contains(english.request.TurnContext, "English report labels") ||
		strings.Contains(english.request.TurnContext, "hint: Chinese") {
		t.Fatalf("English reply language not selected: %q", english.request.TurnContext)
	}
	english.finish <- "Verified."
	waitIdle(t, o, testWorker)
}

func TestHeadlessPersonaPromptMode(t *testing.T) {
	o, store, _ := testOrchestrator(t, nil)
	o.approvalCards = false
	store.project = model.Project{
		ID: testProject, Name: "chat:dm:alice", Description: "Direct message workspace.",
		WorkspacePath: "/workspace/ops-bot", CustomInstructions: "You are the operations assistant for this workspace.",
		WorkerPlaybook: "Verify changes before reporting.", ApprovalMode: model.ApprovalModeStandard,
	}
	store.threads[testCoord] = model.Thread{
		ID: testCoord, ProjectID: testProject, Role: "coordinator",
		Title: "Coordinator", Workdir: "/workspace/ops-bot",
	}
	store.threads[testWorker] = model.Thread{
		ID: testWorker, ProjectID: testProject, Role: "worker",
		Title: "Check build status", Workdir: "/workspace/ops-bot",
		Status: "running", Driver: "codex", Model: "gpt-5.4",
		LastSummary: "Checking CI logs",
	}
	store.library = []model.LibraryItem{{ID: "lib_doc", Title: "Ops Runbook", Kind: "note", Tags: []string{"ops"}}}
	o.store = promptFixtureStore{store, []model.MemoryItem{
		{ID: "mem_pref", Category: "preferences", Key: "Alice timezone", Content: "UTC+8", UpdatedAt: "2026-01-02T03:04:05Z"},
	}}

	customPersona := "You are the operations assistant for this workspace."
	o.SetHeadlessPersona(true, customPersona)

	coordPrompt, err := o.BuildSystemContext(store.project, store.threads[testCoord], "Check build status")
	if err != nil {
		t.Fatal(err)
	}
	// Custom persona must appear at the very top, followed by headless delegation rules.
	if !strings.HasPrefix(coordPrompt, "# Persona and Standing Instructions\n\n"+customPersona) {
		t.Fatalf("expected custom persona at top of coordinator prompt:\n%s", coordPrompt)
	}
	for _, want := range []string{
		"# Headless Execution & Parallel Delegation Rules",
		"spawn_worker_thread",
		"Omit `mode` in `message_worker_thread` for new requirements, scope changes, or corrections.",
		"Pass `mode=\"queue\"` only for an unrelated next step",
		"read_worker_thread",
		"land_worker_thread",
		"project_memory_write",
		model.ProjectContextHeading,
		model.ProjectSnapshotHeading,
		"## Active Background Tasks",
		"`" + testWorker + "` — Check build status",
		"Alice timezone",
		"Ops Runbook",
	} {
		if !strings.Contains(coordPrompt, want) {
			t.Fatalf("headless coordinator prompt missing %q:\n%s", want, coordPrompt)
		}
	}
	for _, forbidden := range []string{
		"thread://",
		"## Your Role: Project Coordinator",
		"Approval cards are disabled for this runtime",
		"Terrace's thread listing",
	} {
		if strings.Contains(coordPrompt, forbidden) {
			t.Fatalf("headless coordinator prompt leaked %q:\n%s", forbidden, coordPrompt)
		}
	}
	// Custom persona should not be duplicated when equal to project.CustomInstructions.
	if count := strings.Count(coordPrompt, customPersona); count != 1 {
		t.Fatalf("expected custom persona once, got %d times", count)
	}

	// Workers must still receive worker.md + worker_report.md, not headless coordinator rules or persona voice.
	workerPrompt, err := o.BuildSystemContext(store.project, store.threads[testWorker], "Check build status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Your Role: Worker Thread",
		"## Worker playbook",
		"## Final report header",
	} {
		if !strings.Contains(workerPrompt, want) {
			t.Fatalf("worker prompt missing %q:\n%s", want, workerPrompt)
		}
	}
	if strings.Contains(workerPrompt, customPersona) {
		t.Fatalf("worker prompt leaked coordinator persona:\n%s", workerPrompt)
	}

	// Headless worker update payload should not emit thread:// links.
	worker := store.threads[testWorker]
	o.mu.Lock()
	update, err := o.workerUpdateLocked(&worker, "done", "All green.")
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(update.PayloadJSON, "thread://") || !strings.Contains(update.PayloadJSON, testWorker) {
		t.Fatalf("unexpected headless worker update payload: %s", update.PayloadJSON)
	}

	// Switching back to standard mode restores coordinator.md unchanged.
	o.SetHeadlessPersona(false, "")
	standardPrompt, err := o.BuildSystemContext(store.project, store.threads[testCoord], "Check build status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(standardPrompt, "## Your Role: Project Coordinator") ||
		!strings.Contains(standardPrompt, "thread://"+testWorker) {
		t.Fatalf("standard mode did not restore coordinator.md:\n%s", standardPrompt)
	}
}

func TestCoordinatorPromptReportingInvariants(t *testing.T) {
	o, store, _ := testOrchestrator(t, nil)
	coord := store.threads[testCoord]
	got, err := o.BuildSystemContext(store.project, coord, "Summarize worker update")
	if err != nil {
		t.Fatal(err)
	}
	_, afterRole, found := strings.Cut(got, "## Your Role: Project Coordinator\n")
	if !found {
		t.Fatalf("coordinator prompt missing role heading:\n%s", got)
	}
	roleSection, afterAuth, found := strings.Cut(afterRole, "## Authority and approvals\n")
	if !found {
		t.Fatalf("coordinator prompt missing authority heading:\n%s", got)
	}

	for _, want := range []string{
		"-1 direct report",
		"2-4 short sentences or lines",
		"Never re-list root-cause inventories, file-by-file change lists, per-test counts or commands, or long worker sections",
		"unrelated running threads",
		"most recent language",
		"Write in the first person, use short complete sentences",
		"Say which facts remain unverified.",
		"Do not repeat thread titles or [Thread Title](thread://<id>) links in prose",
		"Use inline [Thread Title](thread://<id>) links only when",
		"Use Markdown inline media",
	} {
		if !strings.Contains(roleSection, want) {
			t.Fatalf("coordinator role section missing invariant %q:\n%s", want, roleSection)
		}
	}

	for _, want := range []string{
		"## Coordinating work",
		"## Shared project knowledge",
		"`land_worker_thread`",
		"omit it for new requirements, scope changes, or corrections.",
		"The default, `steer`, lets a running worker adjust immediately.",
		"Pass `mode=\"queue\"` only for an unrelated next step",
	} {
		if !strings.Contains(afterAuth, want) {
			t.Fatalf("coordinator prompt missing downstream invariant %q", want)
		}
	}
}
