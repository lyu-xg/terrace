package db

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestMessageSearchBackfillsLegacyTranscripts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sql.Open("sqlite", path)
	check(t, err)
	_, err = legacy.Exec(schemaSQL)
	check(t, err)
	_, err = legacy.Exec(`
		INSERT INTO projects(id, name, workspace_path, created_at, updated_at)
		VALUES ('project', 'Legacy', '/legacy', 'a', 'a');
		INSERT INTO threads(id, project_id, title, workdir, created_at, updated_at)
		VALUES ('thread', 'project', 'Legacy thread', '/legacy', 'a', 'a');
		INSERT INTO messages(id, thread_id, role, author_label, content, status, created_at)
		VALUES
			('settled', 'thread', 'assistant', 'Author', 'legacy needle', 'interrupted', 'a'),
			('streaming', 'thread', 'assistant', 'Author', 'legacy needle', 'streaming', 'b'),
			('empty', 'thread', 'assistant', 'Author', char(9,10,32), 'done', 'c');
	`)
	check(t, err)
	check(t, legacy.Close())

	// Reopening also proves the migration is idempotent.
	for range 2 {
		d, err := Open(path, "")
		check(t, err)
		hits, err := d.SearchMessages("project", "legacy needle", false, 20)
		check(t, err)
		equal(t, len(hits), 1)
		equal(t, hits[0].MessageID, "settled")
		equal(t, hits[0].ThreadTitle, "Legacy thread")
		equal(t, hits[0].AuthorLabel, "Author")
		equal(t, hits[0].CreatedAt, "a")
		equal(t, strings.Contains(hits[0].Snippet, "needle"), true)
		check(t, d.Close())
	}
}

func TestMessageSearchTracksEditsAndCascades(t *testing.T) {
	d := openTestDB(t)
	project, direct := createProject(t, d)
	otherProject, other := createProject(t, d)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Worker"})
	check(t, err)

	create := func(threadID, content, status string) *model.Message {
		m, err := d.CreateMessage(model.Message{
			ThreadID: threadID, Content: content, Status: status, Role: "assistant", AuthorLabel: "NeedleAuthor",
			HiddenContext: "privatecoordinatormarker",
		}, nil)
		check(t, err)
		return m
	}
	search := func(query string, resolved bool, limit int) []model.MessageSearchResult {
		hits, err := d.SearchMessages(project.ID, query, resolved, limit)
		check(t, err)
		return hits
	}
	m := create(worker.ID, "draftterm needle", "streaming")
	strong := create(direct.ID, "needle needle needle needle", "done")
	create(other.ID, "needle needle needle needle", "done")

	equal(t, len(search("draftterm", false, 20)), 0)
	hits := search("needle", false, 20)
	equal(t, len(hits), 1)
	equal(t, hits[0].MessageID, strong.ID)
	equal(t, hits[0].ThreadID, direct.ID)
	equal(t, hits[0].Role, "assistant")

	check(t, d.UpdateMessage(m.ID, model.MessagePatch{Status: pointer("done")}))
	hits = search("needle", false, 1)
	equal(t, len(hits), 1)
	equal(t, hits[0].MessageID, strong.ID) // BM25 favors the shorter, repeated match.
	hits = search("draftterm", false, 20)
	equal(t, len(hits), 1)
	equal(t, hits[0].MessageID, m.ID)
	check(t, d.UpdateMessage(m.ID, model.MessagePatch{Content: pointer("editedterm")}))
	equal(t, len(search("draftterm", false, 20)), 0)
	equal(t, len(search("editedterm", false, 20)), 1)
	equal(t, len(search("NeedleAuthor", false, 20)), 2)
	equal(t, len(search("privatecoordinatormarker", true, 20)), 0)
	equal(t, len(search(`" * !`, false, 20)), 0)

	_, err = d.UpdateThread(worker.ID, model.ThreadPatch{Status: pointer("resolved")})
	check(t, err)
	equal(t, len(search("editedterm", false, 20)), 0)
	hits = search("editedterm", true, 20)
	equal(t, len(hits), 1)
	equal(t, hits[0].ThreadStatus, "resolved")
	check(t, d.UpdateMessage(m.ID, model.MessagePatch{Content: pointer(" ")}))
	equal(t, len(search("editedterm", true, 20)), 0)
	check(t, d.UpdateMessage(m.ID, model.MessagePatch{Content: pointer("restoredterm")}))
	equal(t, len(search("restoredterm", true, 20)), 1)

	deleted, err := d.DeleteThread(worker.ID)
	check(t, err)
	equal(t, deleted, true)
	deleted, err = d.DeleteProject(project.ID)
	check(t, err)
	equal(t, deleted, true)
	var remaining string
	check(t, d.conn.QueryRow("SELECT group_concat(project_id) FROM messages_fts").Scan(&remaining))
	equal(t, remaining, otherProject.ID)
}

func TestMessageContextIsBoundedAndThreadScoped(t *testing.T) {
	d := openTestDB(t)
	project, thread := createProject(t, d)
	other, err := d.CreateThread(model.Thread{ProjectID: project.ID})
	check(t, err)
	var ids []string
	for range 15 {
		m, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Content: "context"}, nil)
		check(t, err)
		ids = append(ids, m.ID)
	}
	// Store a common timestamp so the test checks rowid tie-breaking as well.
	_, err = d.conn.Exec("UPDATE messages SET created_at='same'")
	check(t, err)
	window, err := d.ListMessageContext(thread.ID, ids[7], true)
	check(t, err)
	var windowIDs []string
	for _, m := range window {
		windowIDs = append(windowIDs, m.ID)
	}
	if !slices.Equal(windowIDs, ids[3:12]) {
		t.Fatalf("wrong context window: %v", windowIDs)
	}
	window, err = d.ListMessageContext(other.ID, ids[7], true)
	check(t, err)
	equal(t, len(window), 0)
}

func TestListRecentThreadsAcrossProjects(t *testing.T) {
	d := openTestDB(t)
	alpha, alphaCoord, err := d.CreateProject(model.Project{Name: "Alpha", WorkspacePath: "/alpha"})
	check(t, err)
	beta, _, err := d.CreateProject(model.Project{Name: "Beta", WorkspacePath: "/beta"})
	check(t, err)

	w1, err := d.CreateThread(model.Thread{
		ProjectID: alpha.ID, Title: "Alpha Worker", WorkspaceMode: "worktree", BranchName: "feat/alpha",
	})
	check(t, err)
	w2, err := d.CreateThread(model.Thread{
		ProjectID: beta.ID, Title: "Beta Worker", WorkspaceMode: "shared",
	})
	check(t, err)
	resolved, err := d.CreateThread(model.Thread{
		ProjectID: beta.ID, Title: "Beta Resolved", Status: "resolved",
	})
	check(t, err)
	check(t, d.IncrementUnread(w2.ID))

	// Alpha's coordinator receives a message so it becomes active; Beta's coordinator stays untouched.
	_, err = d.CreateMessage(model.Message{
		ThreadID: alphaCoord.ID, Role: "user", Content: "Coordinate alpha", Status: "done",
	}, nil)
	check(t, err)

	// Set deterministic updated_at timestamps.
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-11-24T10:00:00Z", w1.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-11-24T11:00:00Z", alphaCoord.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-11-24T12:00:00Z", w2.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", "2026-11-24T13:00:00Z", resolved.ID)
	check(t, err)

	recent, err := d.ListRecentThreads("", false, 15)
	check(t, err)
	equal(t, len(recent), 3)
	equal(t, recent[0].ID, w2.ID)
	equal(t, recent[0].ProjectID, beta.ID)
	equal(t, recent[0].ProjectName, "Beta")
	equal(t, recent[0].Role, "worker")
	equal(t, recent[0].UnreadCount, 1)
	equal(t, recent[0].WorkspaceMode, "shared")
	equal(t, recent[1].ID, alphaCoord.ID)
	equal(t, recent[1].Role, "coordinator")
	equal(t, recent[2].ID, w1.ID)
	equal(t, recent[2].WorkspaceMode, "worktree")
	equal(t, recent[2].BranchName, "feat/alpha")

	// Excluding Beta before LIMIT keeps Alpha's entries intact even when limit=2.
	excluded, err := d.ListRecentThreads(beta.ID, false, 2)
	check(t, err)
	equal(t, len(excluded), 2)
	equal(t, excluded[0].ID, alphaCoord.ID)
	equal(t, excluded[1].ID, w1.ID)

	limited, err := d.ListRecentThreads("", false, 2)
	check(t, err)
	equal(t, len(limited), 2)

	withResolved, err := d.ListRecentThreads("", true, 15)
	check(t, err)
	equal(t, len(withResolved), 4)
	equal(t, withResolved[0].ID, resolved.ID)
	equal(t, withResolved[0].Status, "resolved")
}

func TestSearchGlobalThreadsAndMessagesAcrossProjects(t *testing.T) {
	d := openTestDB(t)
	alpha, alphaCoord, err := d.CreateProject(model.Project{Name: "Solaris", WorkspacePath: "/solaris"})
	check(t, err)
	beta, _, err := d.CreateProject(model.Project{Name: "Polaris", WorkspacePath: "/polaris"})
	check(t, err)

	wAlpha, err := d.CreateThread(model.Thread{
		ProjectID: alpha.ID, Title: "École Auth Refactor", LastSummary: "Migrated session cookies",
		WorkspaceMode: "worktree", BranchName: "feat/auth-refactor",
	})
	check(t, err)
	wBeta, err := d.CreateThread(model.Thread{
		ProjectID: beta.ID, Title: "Billing Sync", LastSummary: "Handled prismneedle webhook",
		WorkspaceMode: "shared",
	})
	check(t, err)
	wResolved, err := d.CreateThread(model.Thread{
		ProjectID: beta.ID, Title: "Archived Prismneedle Task", Status: "resolved",
	})
	check(t, err)

	_, err = d.CreateMessage(model.Message{
		ThreadID: alphaCoord.ID, Role: "assistant", AuthorLabel: "Coord",
		Content: "Confirmed prismneedle integration details.", HiddenContext: "supersecretinternal", Status: "done",
	}, nil)
	check(t, err)
	_, err = d.CreateMessage(model.Message{
		ThreadID: wAlpha.ID, Role: "assistant", AuthorLabel: "Worker",
		Content: "全文检索 已上线", Status: "done",
	}, nil)
	check(t, err)
	_, err = d.CreateMessage(model.Message{
		ThreadID: wBeta.ID, Role: "assistant", AuthorLabel: "Worker",
		Content: "正在验证跨项目全文检索功能。", Status: "done",
	}, nil)
	check(t, err)
	_, err = d.CreateMessage(model.Message{
		ThreadID: wAlpha.ID, Role: "assistant", AuthorLabel: "Worker",
		Content: "streaming prismneedle draft", Status: "streaming",
	}, nil)
	check(t, err)
	_, err = d.CreateMessage(model.Message{
		ThreadID: wResolved.ID, Role: "assistant", AuthorLabel: "Worker",
		Content: "resolved prismneedle log", Status: "done",
	}, nil)
	check(t, err)

	// Cross-project search matches thread summary + settled message across projects, excluding streaming/resolved.
	res, err := d.SearchGlobal("prismneedle", "", false, 25)
	check(t, err)
	equal(t, len(res.Threads), 1)
	equal(t, res.Threads[0].ID, wBeta.ID)
	equal(t, res.Threads[0].ProjectName, "Polaris")
	equal(t, len(res.Messages), 1)
	equal(t, res.Messages[0].ProjectID, alpha.ID)
	equal(t, res.Messages[0].ProjectName, "Solaris")
	equal(t, res.Messages[0].ThreadID, alphaCoord.ID)

	// Excluding Solaris before LIMIT filters out alphaCoord while preserving Beta hits.
	resExcl, err := d.SearchGlobal("prismneedle", alpha.ID, false, 25)
	check(t, err)
	equal(t, len(resExcl.Threads), 1)
	equal(t, resExcl.Threads[0].ID, wBeta.ID)
	equal(t, len(resExcl.Messages), 0)

	// Including resolved reveals both resolved thread and resolved message.
	resAll, err := d.SearchGlobal("prismneedle", "", true, 25)
	check(t, err)
	equal(t, len(resAll.Threads), 2)
	equal(t, len(resAll.Messages), 2)

	// Unicode case-folding matches "École" with lowercase query "école".
	uni, err := d.SearchGlobal("école", "", false, 25)
	check(t, err)
	equal(t, len(uni.Threads), 1)
	equal(t, uni.Threads[0].ID, wAlpha.ID)

	// Hidden context must never match.
	hidden, err := d.SearchGlobal("supersecretinternal", "", true, 25)
	check(t, err)
	equal(t, len(hidden.Threads), 0)
	equal(t, len(hidden.Messages), 0)

	// CJK query combines FTS token hit + substring fallback hit without duplicating message IDs.
	cjk, err := d.SearchGlobal("全文检索", "", false, 25)
	check(t, err)
	equal(t, len(cjk.Messages), 2)
	cjkThreads := map[string]bool{cjk.Messages[0].ThreadID: true, cjk.Messages[1].ThreadID: true}
	equal(t, cjkThreads[wAlpha.ID] && cjkThreads[wBeta.ID], true)

	// Empty query returns empty non-nil slices.
	blank, err := d.SearchGlobal("   ", "", false, 25)
	check(t, err)
	equal(t, len(blank.Threads), 0)
	equal(t, len(blank.Messages), 0)

	// SQL thread pushdown ranks title matches above summary/branch matches and enforces LIMIT.
	wTitle, err := d.CreateThread(model.Thread{
		ProjectID: alpha.ID, Title: "Prismneedle Title Match", LastSummary: "older summary",
	})
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at='2026-01-01T00:00:00Z' WHERE id=?", wTitle.ID)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at='2026-12-01T00:00:00Z' WHERE id=?", wBeta.ID)
	check(t, err)
	ranked, err := d.SearchGlobal("prismneedle", "", false, 1)
	check(t, err)
	equal(t, len(ranked.Threads), 1)
	equal(t, ranked.Threads[0].ID, wTitle.ID)

	// Multi-token AND query matches across title + project name.
	multi, err := d.SearchGlobal("solaris école", "", false, 25)
	check(t, err)
	equal(t, len(multi.Threads), 1)
	equal(t, multi.Threads[0].ID, wAlpha.ID)
}
