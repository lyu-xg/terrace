package orchestrator

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	terrace "github.com/lyu-xg/terrace"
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
			got, err := o.BuildSystemContext(store.project, thread)
			if err != nil {
				t.Fatal(err)
			}
			headings := []string{"## Authority and approvals", "## Standing Project Instructions"}
			if thread.Role == "worker" {
				headings = append(headings, "## Worker playbook", "## Final report header")
			}
			headings = append(headings, model.ProjectContextHeading)
			rest := got
			for _, heading := range headings {
				var found bool
				_, rest, found = strings.Cut(rest, heading)
				if !found {
					t.Fatalf("missing or out-of-order heading %q", heading)
				}
			}
			// Volatile snapshots must live in TurnContext, never SystemContext.
			for _, volatile := range []string{
				model.ProjectSnapshotHeading,
				"Active Project Threads",
				"Shared Project Memory",
				"Project Library Index",
				"SQLite fixture",
				"Fixture notes",
			} {
				if strings.Contains(got, volatile) {
					t.Fatalf("SystemContext must be turn-invariant, but leaked %q:\n%s", volatile, got)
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

			// Approval policy is enforced server-side in request_approval; toggling
			// ApprovalMode must not mutate SystemContext or inject conflicting rules.
			for _, mode := range []string{model.ApprovalModeAutoLocal, model.ApprovalModeAutoAll} {
				t.Run(mode, func(t *testing.T) {
					elevated := store.project
					elevated.ApprovalMode = mode
					rendered, err := o.BuildSystemContext(elevated, thread)
					if err != nil {
						t.Fatal(err)
					}
					if rendered != got {
						t.Fatalf("approval mode %q mutated static SystemContext:\n%s", mode, rendered)
					}
				})
			}

			// Volatile snapshot in TurnContext carries single-newline sections cleanly.
			snap, err := o.BuildTurnSnapshot(store.project, thread, "Check the SQLite fixture.")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(snap, "\n\n") {
				t.Fatalf("TurnContext snapshot must not contain blank lines:\n%q", snap)
			}
			if !strings.HasPrefix(snap, model.ProjectSnapshotHeading+"\n") ||
				!strings.Contains(snap, "**[architecture] SQLite fixture** (2026-01-02): Use synthetic data.") ||
				strings.Contains(snap, "updated_at:") ||
				strings.Contains(snap, "Old SQLite workflow") ||
				strings.Contains(snap, "entries outside") ||
				strings.Contains(snap, "more entries") ||
				!strings.Contains(snap, "`lib_fixture` — **Fixture notes** (note [test])") {
				t.Fatalf("unexpected %s turn snapshot:\n%s", thread.Role, snap)
			}
			if thread.Role == "coordinator" {
				if !strings.Contains(snap, "### Active Project Threads") || !strings.Contains(snap, "thread://"+testWorker) {
					t.Fatalf("coordinator snapshot missing active worker thread:\n%s", snap)
				}
			} else {
				if strings.Contains(snap, "Active Project Threads") {
					t.Fatalf("worker snapshot must not dump sibling threads:\n%s", snap)
				}
			}
		})
	}

	// Worker turn with zero query matches and zero pinned memories omits snapshot completely.
	unmatchedWorker := store.threads[testWorker]
	unmatchedWorker.Title = "Audit telemetry"
	emptySnap, err := o.BuildTurnSnapshot(store.project, unmatchedWorker, "Inspect metrics pipeline.")
	if err != nil {
		t.Fatal(err)
	}
	if emptySnap != "" {
		t.Fatalf("expected empty snapshot for worker with 0 matches, got:\n%s", emptySnap)
	}
}

func TestMemorySnapshotRankingAndBounds(t *testing.T) {
	memory := []model.MemoryItem{
		{ID: "target", Category: "notes", Key: "SQLite", UpdatedAt: "2026-01-01T00:00:00Z", Content: strings.Repeat("资料", 200)},
		{ID: "obsolete", Category: "notes", Key: "SQLite obsolete", UpdatedAt: "2026-02-01T00:00:00Z", SupersededBy: "target", Pinned: true},
		{ID: "current", Category: "preferences", Key: "Current project fact", UpdatedAt: "2025-01-01T00:00:00Z", Pinned: true, Content: "Keep caches warm."},
		{ID: "one", Category: "notes", Key: "Tie B", UpdatedAt: "2026-01-03T00:00:00Z"},
		{ID: "two", Category: "notes", Key: "Tie A", UpdatedAt: "2026-01-03T01:00:00+01:00"},
	}
	for n := 1; n <= 8; n++ {
		memory = append(memory, model.MemoryItem{ID: fmt.Sprint(n), Category: "architecture",
			Key: fmt.Sprintf("Recent %d", n), UpdatedAt: fmt.Sprintf("2026-01-02T00:00:0%dZ", n)})
	}
	snapshot := memoryContext(memory, "Check SQLite 数据库资料", false)
	lines := strings.Split(snapshot, "\n")
	// 1 heading + 8 entries + 1 remaining line (12 active entries - 8 shown = 4 more; obsolete excluded).
	if len(lines) != 10 || !strings.Contains(lines[1], "**[notes] SQLite** (2026-01-01):") ||
		!strings.Contains(lines[2], "Current project fact") ||
		!strings.Contains(lines[3], "Tie A") || !strings.Contains(lines[4], "Tie B") ||
		!strings.Contains(lines[5], "Recent 8") || strings.Contains(snapshot, "obsolete") ||
		strings.Contains(snapshot, "updated_at:") ||
		!strings.Contains(lines[9], "4 more entries") {
		t.Fatalf("wrong snapshot selection or order:\n%s", snapshot)
	}
	_, preview, _ := strings.Cut(lines[1], "): ")
	if !utf8.ValidString(preview) || utf8.RuneCountInString(preview) != memoryPreviewLimit || !strings.HasSuffix(preview, "\u2026") {
		t.Fatalf("bad preview (%d runes): %q", utf8.RuneCountInString(preview), preview)
	}
	if lines := strings.Split(memoryContext(memory, "", false), "\n"); !strings.Contains(lines[1], "Current project fact") {
		t.Fatalf("pinned entry missing from the start of the default snapshot: %v", lines)
	}

	// Worker matchedOnly omits unpinned non-matching entries and returns empty when nothing qualifies.
	workerSnap := memoryContext(memory, "Check SQLite 数据库资料", true)
	if !strings.Contains(workerSnap, "SQLite") || !strings.Contains(workerSnap, "Current project fact") ||
		strings.Contains(workerSnap, "Tie A") || strings.Contains(workerSnap, "Recent 8") {
		t.Fatalf("worker memory snapshot leaked unrelated unpinned entries:\n%s", workerSnap)
	}
	unpinnedOnly := []model.MemoryItem{
		{ID: "a", Category: "notes", Key: "Alpha", Content: "Unrelated note.", UpdatedAt: "2026-01-01T00:00:00Z"},
	}
	if got := memoryContext(unpinnedOnly, "Something completely different", true); got != "" {
		t.Fatalf("expected empty worker memory snapshot for 0 matches, got:\n%s", got)
	}

	// Clean sentence/word truncation never slices mid-word or leaves unclosed backticks.
	longProse := "First decision is final and verified across all four drivers. " +
		strings.Repeat("Additional detail with `code_identifier` values. ", 10)
	summary := memorySummary(longProse, 120)
	if strings.Count(summary, "`")%2 != 0 || !strings.HasSuffix(summary, "\u2026") || !strings.Contains(summary, "First decision is final") {
		t.Fatalf("unsafe memory summary truncation: %q", summary)
	}
}

func TestLibrarySnapshotRankingAndSupersededFilter(t *testing.T) {
	items := []model.LibraryItem{
		{ID: "lib_old", Title: "Prompt rewrite proposal", Kind: "artifact", Tags: []string{"prompts", "superseded"}, UpdatedAt: "2026-11-30T00:00:00Z"},
		{ID: "lib_recent", Title: "Unrelated release checklist", Kind: "note", Tags: []string{"release"}, UpdatedAt: "2026-11-29T00:00:00Z"},
		{ID: "lib_match", Title: "Prompt caching architecture", Kind: "artifact", Tags: []string{"prompts"}, UpdatedAt: "2026-11-20T00:00:00Z"},
	}
	coordLib := libraryContext(items, "prompt caching", false)
	lines := strings.Split(coordLib, "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "lib_match") || !strings.Contains(lines[2], "lib_recent") ||
		strings.Contains(coordLib, "lib_old") {
		t.Fatalf("unexpected coordinator library ranking:\n%s", coordLib)
	}
	workerLib := libraryContext(items, "prompt caching", true)
	if !strings.Contains(workerLib, "lib_match") || strings.Contains(workerLib, "lib_recent") || strings.Contains(workerLib, "lib_old") {
		t.Fatalf("unexpected worker library filter:\n%s", workerLib)
	}
	if got := libraryContext(items, "totally unmatched", true); got != "" {
		t.Fatalf("expected empty worker library snapshot for 0 matches, got:\n%s", got)
	}
}

func TestWorkerContextUsesListWorkerThreadsHint(t *testing.T) {
	threads := []model.Thread{{ID: testCoord, Role: "coordinator", IsDefault: true}}
	for i := 1; i <= 10; i++ {
		threads = append(threads, model.Thread{
			ID: fmt.Sprintf("thr_w%d", i), Role: "worker", Title: fmt.Sprintf("Task %d", i),
			Status: "running", Driver: "codex", Model: "fixture",
		})
	}
	got := workerContext(testCoord, threads, false)
	if !strings.Contains(got, "2 more active threads. Use `list_worker_threads` for details.") ||
		strings.Contains(got, "Terrace's thread listing") {
		t.Fatalf("unexpected coordinator workerContext overflow hint:\n%s", got)
	}
}

func TestReplyLanguageAndTurnContext(t *testing.T) {
	if got := replyLanguage("请检查缓存逻辑。"); got != "zh" {
		t.Fatalf("Chinese replyLanguage = %q, want zh", got)
	}
	if got := replyLanguage("テストを実行して結果を報告してください。"); got != "ja" {
		t.Fatalf("Japanese replyLanguage = %q, want ja", got)
	}
	if got := replyLanguage("Please verify the release."); got != "other" {
		t.Fatalf("English replyLanguage = %q, want other", got)
	}

	// Coordinator must not receive worker-only report label hints.
	coord := model.Thread{Role: "coordinator"}
	coordJA := turnContext(turnInput{senderRole: "user"}, coord, "テストを実行してください", false, "")
	if !strings.Contains(coordJA, "Japanese") || strings.Contains(coordJA, "English report labels") {
		t.Fatalf("unexpected coordinator Japanese turnContext: %q", coordJA)
	}
	workerJA := turnContext(turnInput{senderRole: "user"}, model.Thread{Role: "worker"}, "テストを実行してください", false, "")
	if !strings.Contains(workerJA, "Japanese") || !strings.Contains(workerJA, "English report labels") {
		t.Fatalf("unexpected worker Japanese turnContext: %q", workerJA)
	}

	// Headless coordinator must not leak Terrace branding or worker report labels.
	headlessUser := turnContext(turnInput{senderRole: "user"}, coord, "Check build", true, "")
	if !strings.HasPrefix(headlessUser, "[Turn origin: direct user message]") ||
		strings.Contains(headlessUser, "Terrace") || strings.Contains(headlessUser, "report labels") {
		t.Fatalf("headless turnContext leaked branding or report labels: %q", headlessUser)
	}
	headlessReport := turnContext(turnInput{senderRole: "worker_report"}, coord, "Check build", true, "")
	if !strings.HasPrefix(headlessReport, "[Turn origin: background task update]") ||
		strings.Contains(headlessReport, "Terrace") || strings.Contains(headlessReport, "worker update") {
		t.Fatalf("headless report turnContext leaked branding: %q", headlessReport)
	}

	// Empty-prompt attachment fallback is clearly marked as runtime-generated.
	attPrompt := formatPromptWithAttachments("   ", []model.Attachment{
		{Filename: "diagram.png", MimeType: "image/png", SizeBytes: 42, FilePath: "/tmp/diagram.png", IsImage: true},
	})
	if !strings.Contains(attPrompt, "[No accompanying message text — inspect the attached file(s).]") ||
		strings.Contains(attPrompt, "Please inspect the attached file(s).") {
		t.Fatalf("unexpected empty-prompt attachment text: %q", attPrompt)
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
				!strings.Contains(got, "message_id=message, offset=0, max_chars=16000") || !utf8.ValidString(got) {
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
	// The entire SystemContext must stay byte-identical across turns to preserve prompt prefix caching.
	if update.request.SystemContext != initial.request.SystemContext {
		t.Fatal("different turn origins or volatile state mutated SystemContext")
	}
	if strings.Contains(update.request.Prompt, "other worker(s) still running") {
		t.Fatalf("worker update still emitted redundant running worker count: %q", update.request.Prompt)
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

	coordPrompt, err := o.BuildSystemContext(store.project, store.threads[testCoord])
	if err != nil {
		t.Fatal(err)
	}
	// Custom persona must appear at the very top, followed by headless delegation rules.
	if !strings.HasPrefix(coordPrompt, "# Persona and Standing Instructions\n\n"+customPersona) {
		t.Fatalf("expected custom persona at top of coordinator prompt:\n%s", coordPrompt)
	}
	for _, want := range []string{
		"# Headless Execution & Parallel Delegation Rules",
		"ordinary internal reply without approval",
		"list_worker_runtimes", "read_board", "update_board", "allows writes",
		"`access_mode=\"read_only\"`", "`base_sha`", "`pin_runtime=true`",
		"read_worker_thread",
		"land_worker_thread",
		"request_approval",
		model.ProjectContextHeading,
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
		model.ProjectSnapshotHeading,
		"Alice timezone",
		"Ops Runbook",
	} {
		if strings.Contains(coordPrompt, forbidden) {
			t.Fatalf("headless coordinator prompt leaked %q:\n%s", forbidden, coordPrompt)
		}
	}
	// Custom persona should not be duplicated when equal to project.CustomInstructions.
	if count := strings.Count(coordPrompt, customPersona); count != 1 {
		t.Fatalf("expected custom persona once, got %d times", count)
	}

	// Headless volatile snapshot carries internal background tasks, memory, and library without thread:// links.
	coordSnap, err := o.BuildTurnSnapshot(store.project, store.threads[testCoord], "Check build status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		model.ProjectSnapshotHeading,
		"### Active Background Tasks",
		"`" + testWorker + "` — Check build status",
		"Alice timezone",
		"Ops Runbook",
	} {
		if !strings.Contains(coordSnap, want) {
			t.Fatalf("headless coordinator snapshot missing %q:\n%s", want, coordSnap)
		}
	}
	if strings.Contains(coordSnap, "thread://") || strings.Contains(coordSnap, "Terrace") {
		t.Fatalf("headless coordinator snapshot leaked branding or thread://:\n%s", coordSnap)
	}

	// Workers must still receive worker.md + worker_report.md, not headless coordinator rules or persona voice.
	workerPrompt, err := o.BuildSystemContext(store.project, store.threads[testWorker])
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

	// Headless worker update payload should not emit thread:// links, Worker Update, or sibling running counts.
	worker := store.threads[testWorker]
	o.mu.Lock()
	update, err := o.workerUpdateLocked(&worker, "done", "All green.")
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(update.PayloadJSON, "thread://") ||
		strings.Contains(update.PayloadJSON, "[Worker Update]") ||
		strings.Contains(update.PayloadJSON, "other worker(s)") ||
		!strings.Contains(update.PayloadJSON, "[Background Task Update]") ||
		!strings.Contains(update.PayloadJSON, testWorker) {
		t.Fatalf("unexpected headless worker update payload: %s", update.PayloadJSON)
	}

	// Switching back to standard mode restores coordinator.md and thread:// links in snapshots.
	o.SetHeadlessPersona(false, "")
	standardPrompt, err := o.BuildSystemContext(store.project, store.threads[testCoord])
	if err != nil {
		t.Fatal(err)
	}
	standardSnap, err := o.BuildTurnSnapshot(store.project, store.threads[testCoord], "Check build status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(standardPrompt, "## Your Role: Project Coordinator") ||
		!strings.Contains(standardSnap, "thread://"+testWorker) {
		t.Fatalf("standard mode did not restore coordinator.md or thread link:\n%s\n%s", standardPrompt, standardSnap)
	}
}

func TestCoordinatorPromptReportingInvariants(t *testing.T) {
	o, store, _ := testOrchestrator(t, nil)
	coord := store.threads[testCoord]
	got, err := o.BuildSystemContext(store.project, coord)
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
		"2-4 short sentences",
		"unrelated running threads",
		"most recent language",
		"in the first person",
		"what remains unverified",
		"save the user's time",
		"no intermediate reviews or merges",
		"UI does not already show",
		"Show local media inline",
	} {
		if !strings.Contains(roleSection, want) {
			t.Fatalf("coordinator role section missing invariant %q:\n%s", want, roleSection)
		}
	}

	for _, want := range []string{
		"## Coordinating work",
		"## Shared project knowledge",
		"compare_workers", "get_comparison", "resolve_comparison",
		"list_worker_runtimes", "read_board", "update_board", "allows writes",
		"`access_mode=\"read_only\"`", "`base_sha`", "`pin_runtime=true`",
		"`request_approval`",
		"`land_worker_thread`",
		"`expected_head`",
		"Decide defaults yourself",
		"no sign-off checklists",
		"One fresh worker per task or PR.",
		"only to answer its question or to correct its same, still-small task",
		"Never poll workers.",
		"`effort` at the project default",
	} {
		if !strings.Contains(afterAuth, want) {
			t.Fatalf("coordinator prompt missing downstream invariant %q", want)
		}
	}

	// Ensure author-personal quirks and redundant tool schema docs stay removed.
	for _, removed := range []string{
		"-1 direct report",
		"detached turns",
		"single-recipient external email",
		"fix a typo in a README",
		"Reuse vs. spawn",
		"resume after a failure",
	} {
		if strings.Contains(got, removed) {
			t.Fatalf("coordinator prompt retained removed boilerplate %q", removed)
		}
	}
}

func TestWorkerPromptEfficiencyInvariants(t *testing.T) {
	o, store, _ := testOrchestrator(t, nil)
	got, err := o.BuildSystemContext(store.project, store.threads[testWorker])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Working efficiently",
		"read_board", "update_board", "`access_mode=\"read_only\"`", "base_sha", "pin_runtime",
		"read line ranges",
		"Never read a whole large file.",
		"tail and failures",
		"one blocking command",
		"Never loop sleep-and-check calls.",
		"before every push",
		"No narration or pasted logs.",
		"Coordinator assignment",
		"direct user message",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("worker prompt missing %q:\n%s", want, got)
		}
	}
}

// Role prompts are re-sent on every model call. They may not grow past their
// size before the efficiency rewrite.
func TestRolePromptSizeBudget(t *testing.T) {
	for file, limit := range map[string]int{
		"coordinator.md":          4968,
		"coordinator_headless.md": 3685,
		"worker.md":               2589,
		"worker_report.md":        686,
	} {
		data, err := terrace.PromptFS.ReadFile(promptDirectory + file)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > limit {
			t.Errorf("%s is %d bytes, over its %d-byte budget", file, len(data), limit)
		}
	}
}

func TestWorkerContextIdleBeforeRecentDone(t *testing.T) {
	threads := []model.Thread{{ID: testCoord, Role: "coordinator", IsDefault: true}}
	for i := 1; i <= 12; i++ {
		threads = append(threads, model.Thread{ID: fmt.Sprintf("thr_done%02d", i), Role: "worker", Status: "done",
			LastMessageAt: fmt.Sprintf("2026-01-%02d", i), UpdatedAt: fmt.Sprintf("2026-02-%02d", 13-i)})
	}
	// Both handoffs must keep their input order, even though the second is newer.
	threads[1].PendingRequest = &model.ThreadRequest{Status: "pending", Owner: "coordinator"}
	threads[2].PendingRequest = &model.ThreadRequest{Status: "pending", Owner: "sibling"}
	threads = append(threads,
		model.Thread{ID: "thr_idle", Role: "worker", Status: "idle"},
		model.Thread{ID: "thr_error", Role: "worker", Status: "error"},
		model.Thread{ID: "thr_running", Role: "worker", Status: "running"},
		model.Thread{ID: "thr_waiting", Role: "worker", Status: "waiting_user", PendingRequest: &model.ThreadRequest{Status: "pending", Owner: "user"}},
	)
	want := []string{"thr_done01", "thr_done02", "thr_waiting", "thr_running", "thr_idle", "thr_error", "thr_done12", "thr_done11"}
	for _, headless := range []bool{false, true} {
		got := workerContext(testCoord, threads, headless)
		last := -1
		for _, id := range want {
			pos := strings.Index(got, id)
			if pos <= last {
				t.Fatalf("missing or misplaced %s in %s", id, got)
			}
			last = pos
		}
		if strings.Contains(got, "thr_done10") || !strings.Contains(got, "8 more active") {
			t.Fatal(got)
		}
	}
}
