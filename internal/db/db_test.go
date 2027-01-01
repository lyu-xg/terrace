package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

func openTestDB(t *testing.T) *Database {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "private", "projects.db"), "")
	check(t, err)
	t.Cleanup(func() { check(t, d.Close()) })
	return d
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equal[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func pointer[T any](value T) *T { return &value }

func createProject(t *testing.T, d *Database) (*model.Project, *model.Thread) {
	t.Helper()
	p, coordinator, err := d.CreateProject(model.Project{Name: " Example ", WorkspacePath: t.TempDir()})
	check(t, err)
	return p, coordinator
}

func TestLegacyMigration(t *testing.T) {
	// The legacy fixture uses Python's initial column order. Its upgraded variant
	// also models Python's independent ALTER TABLE statements.
	for _, appended := range []bool{false, true} {
		name := "missing-columns"
		if appended {
			name = "appended-columns"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "projects.db")
			raw, err := sql.Open("sqlite", path)
			check(t, err)
			t.Cleanup(func() { _ = raw.Close() })
			_, err = raw.Exec(`CREATE TABLE projects (
				id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
				workspace_path TEXT NOT NULL, extra_dirs_json TEXT NOT NULL DEFAULT '[]',
				custom_instructions TEXT NOT NULL DEFAULT '', coordinator_driver TEXT NOT NULL DEFAULT 'claude',
				coordinator_model TEXT NOT NULL DEFAULT 'sonnet',
				worker_driver TEXT NOT NULL DEFAULT 'claude', worker_model TEXT NOT NULL DEFAULT 'sonnet',
				created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
				CREATE TABLE threads (
				id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
				parent_thread_id TEXT, role TEXT NOT NULL DEFAULT 'worker', title TEXT NOT NULL,
				brief TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'idle',
				driver TEXT NOT NULL DEFAULT 'claude', model TEXT NOT NULL DEFAULT '',
				workspace_mode TEXT NOT NULL DEFAULT 'shared', workdir TEXT NOT NULL,
				branch_name TEXT NOT NULL DEFAULT '', base_branch TEXT NOT NULL DEFAULT '',
				remote_session_id TEXT NOT NULL DEFAULT '', unread_count INTEGER NOT NULL DEFAULT 0,
				total_input_tokens INTEGER NOT NULL DEFAULT 0, total_output_tokens INTEGER NOT NULL DEFAULT 0,
				last_summary TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
				CREATE TABLE messages (
				id TEXT PRIMARY KEY, thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				role TEXT NOT NULL, author_label TEXT NOT NULL DEFAULT '', content TEXT NOT NULL DEFAULT '',
				tool_calls_json TEXT NOT NULL DEFAULT '[]', usage_json TEXT NOT NULL DEFAULT '{}',
				status TEXT NOT NULL DEFAULT 'done', created_at TEXT NOT NULL);
				INSERT INTO projects (id, name, workspace_path, extra_dirs_json, created_at, updated_at)
				VALUES ('proj_old', 'Old project', '/workspace', '["/extra"]', 'created', 'updated');
				INSERT INTO threads (id, project_id, role, title, workdir, total_input_tokens, created_at, updated_at)
				VALUES ('thr_old', 'proj_old', 'coordinator', 'Coordinator', '/workspace', 42, 'created', 'updated');
				INSERT INTO threads (id, project_id, role, title, workdir, created_at, updated_at)
				VALUES ('thr_worker', 'proj_old', 'worker', 'Legacy Worker', '/workspace', 'created', 'updated'),
				       ('thr_moved', 'proj_old', 'worker', 'Worker before workspace move', '/old-workspace', 'created', 'updated');
				INSERT INTO threads (id, project_id, title, workdir, created_at, updated_at)
				VALUES ('thr_legacy_worker', 'proj_old', 'Legacy worker', '/workspace', 'created', 'updated');
				INSERT INTO messages (id, thread_id, role, content, status, created_at)
				VALUES ('msg_old', 'thr_old', 'assistant', 'legacy message', 'done', 'created');`)
			check(t, err)
			if appended {
				_, err := raw.Exec(`ALTER TABLE messages ADD COLUMN attachments_json TEXT NOT NULL DEFAULT '[]';
					ALTER TABLE threads ADD COLUMN last_read_message_id TEXT NOT NULL DEFAULT '';
					ALTER TABLE threads ADD COLUMN read_watermark_set INTEGER NOT NULL DEFAULT 0;
					UPDATE threads SET last_read_message_id='msg_old', read_watermark_set=1;
					UPDATE messages SET attachments_json='[{"id":"att_old","filename":"old.txt"}]';`)
				check(t, err)
			}
			check(t, raw.Close())

			for run := range 2 {
				d, err := Open(path, "")
				check(t, err)
				p, err := d.GetProject("proj_old")
				check(t, err)
				if !slices.Equal(p.ExtraDirs, []string{"/extra"}) {
					t.Fatalf("legacy extra dirs: %v", p.ExtraDirs)
				}
				assertJSONCollections(t, p, map[string]string{"worktree_copy_paths": "[]"})
				equal(t, p.WorktreeSetupCmd, "")
				equal(t, p.ApprovalMode, model.ApprovalModeStandard)
				if run == 0 {
					equal(t, p.WorkerPlaybook, "")
					equal(t, p.ThemeColor, "")
					_, err := d.UpdateProject(p.ID, model.ProjectPatch{WorkerPlaybook: pointer("Use the fixture gate."), ThemeColor: pointer("pine")})
					check(t, err)
				} else {
					equal(t, p.WorkerPlaybook, "Use the fixture gate.")
					equal(t, p.ThemeColor, "pine")
				}
				repos, err := d.ListProjectRepos(p.ID)
				check(t, err)
				equal(t, len(repos), 1)
				equal(t, repos[0].IsDefault, true)
				equal(t, repos[0].Path, p.WorkspacePath)
				worker, err := d.GetThread("thr_worker")
				check(t, err)
				equal(t, *worker.RepoID, repos[0].ID)
				equal(t, worker.Repo, repos[0].Name)
				equal(t, worker.RepoPath, repos[0].Path)
				moved, err := d.GetThread("thr_moved")
				check(t, err)
				equal(t, moved.RepoID == nil, true)
				equal(t, moved.GitDir(), "/old-workspace")

				equal(t, p.CheckCmd, "")
				thread, err := d.GetCoordinatorThread(p.ID)
				check(t, err)
				equal(t, thread.TotalInputTokens, 42)
				equal(t, thread.UpdatedAt, "updated")
				legacyWorker, err := d.GetThread("thr_legacy_worker")
				check(t, err)
				steps := []model.PlanStep{{ID: "one", Title: "Carry forward progress", Status: "done"}}
				if run == 0 {
					equal(t, legacyWorker.Plan, nil)
					updated, err := d.UpdateThread(legacyWorker.ID, model.ThreadPatch{Plan: &model.ThreadPlan{Steps: steps}})
					check(t, err)
					equal(t, updated.Plan.UpdatedAt, updated.UpdatedAt)
				} else if legacyWorker.Plan == nil || !slices.Equal(legacyWorker.Plan.Steps, steps) {
					t.Fatalf("legacy worker plan after reopen = %+v", legacyWorker.Plan)
				}
				var watermarkSet bool
				check(t, d.conn.QueryRow("SELECT read_watermark_set FROM threads WHERE id=?", thread.ID).Scan(&watermarkSet))
				equal(t, watermarkSet, appended)
				equal(t, thread.ReadWatermarkSet, appended)
				equal(t, p.SortOrder, 1)
				equal(t, p.Pinned, run > 0)
				if run == 0 {
					_, err := d.UpdateProject(p.ID, model.ProjectPatch{Pinned: pointer(true)})
					check(t, err)
				}
				msg, err := d.GetThreadMessage(thread.ID, "msg_old")
				check(t, err)
				equal(t, msg.Status, "done")
				equal(t, msg.CreatedAt, "created")
				assertJSONCollections(t, msg, map[string]string{"tool_calls": "[]", "usage": "{}"})
				if appended {
					equal(t, thread.LastReadMessageID, msg.ID)
					equal(t, msg.Attachments[0].ID, "att_old")
				} else {
					equal(t, thread.LastReadMessageID, "")
					assertJSONCollections(t, msg, map[string]string{"attachments": "[]"})
				}
				versions, err := collect(d.conn, func(s scanner) (int, error) {
					var version int
					err := s.Scan(&version)
					return version, err
				}, "SELECT version FROM schema_migrations WHERE applied_at <> '' ORDER BY version")
				check(t, err)
				if !slices.Equal(versions, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43, 44, 45, boardVersion, agentBridgeVersion, workerAccessModeVersion, workerComparisonsVersion, federationPolicyVersion, autoBindTopicModeVersion, channelOnReplyVersion, projectTasksVersion, projectSchedulesVersion, chatVersion, execPolicyVersion, outboundModeVersion, autoBindPolicyVersion}) {
					t.Fatalf("migration versions: %v", versions)
				}
				equal(t, len(msg.WorkTrace), 0)
				equal(t, msg.WorkedMS, int64(0))
				var indexName string
				check(t, d.conn.QueryRow("SELECT name FROM pragma_index_list('queued_turns') WHERE name='idx_queued_turns_thread'").Scan(&indexName))
				equal(t, indexName, "idx_queued_turns_thread")
				check(t, d.Close())
			}
		})
	}
}

func TestWorkerPlanWriteRollsBackWhenThreadReadFails(t *testing.T) {
	d := openTestDB(t)
	project, _ := createProject(t, d)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Worker"})
	check(t, err)
	_, err = d.conn.Exec("ALTER TABLE thread_requests RENAME TO temporarily_unavailable_requests")
	check(t, err)

	_, err = d.UpdateThread(worker.ID, model.ThreadPatch{
		Plan: &model.ThreadPlan{Steps: []model.PlanStep{{ID: "read", Title: "Read", Status: "done"}}},
	})
	if err == nil {
		t.Fatal("expected thread projection to fail")
	}

	var rawPlan, updatedAt string
	check(t, d.conn.QueryRow("SELECT plan_json, updated_at FROM threads WHERE id=?", worker.ID).Scan(&rawPlan, &updatedAt))
	equal(t, rawPlan, "null")
	equal(t, updatedAt, worker.UpdatedAt)
}

func TestSQLiteConfigurationAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, "a #? %.db")
	d, err := Open(path, "")
	check(t, err)
	defer d.Close()
	var journal string
	var keys, timeout int
	check(t, d.conn.QueryRow("PRAGMA journal_mode").Scan(&journal))
	check(t, d.conn.QueryRow("PRAGMA foreign_keys").Scan(&keys))
	check(t, d.conn.QueryRow("PRAGMA busy_timeout").Scan(&timeout))
	equal(t, journal, "wal")
	equal(t, keys, 1)
	equal(t, timeout, 5000)
	equal(t, d.conn.Stats().MaxOpenConnections, 1)
	for name, want := range map[string]os.FileMode{dir: 0700, path: 0600, path + "-wal": 0600, path + "-shm": 0600} {
		info, err := os.Stat(name)
		check(t, err)
		equal(t, info.Mode().Perm(), want)
	}
}

func TestProjectThreadAndMessageLifecycle(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	equal(t, p.Name, "Example")
	equal(t, p.ApprovalMode, model.ApprovalModeStandard)
	equal(t, c.Title, "Coordinator")
	equal(t, c.Role, "coordinator")
	equal(t, c.Workdir, p.WorkspacePath)
	equal(t, c.WorkspaceMode, "shared")
	assertJSONCollections(t, p, map[string]string{"extra_dirs": "[]"})
	p, err := d.UpdateProject(p.ID, model.ProjectPatch{Name: pointer("Edited"), ExtraDirs: pointer([]string{"/extra"})})
	check(t, err)
	equal(t, p.Name, "Edited")
	equal(t, p.ExtraDirs[0], "/extra")

	w, err := d.CreateThread(model.Thread{ID: "thr_worker", ProjectID: p.ID, ParentThreadID: &c.ID})
	check(t, err)
	equal(t, w.ID, "thr_worker")
	equal(t, w.Role, "worker")
	equal(t, *w.ParentThreadID, c.ID)
	w, err = d.UpdateThread(w.ID, model.ThreadPatch{Status: pointer("running"), LastSummary: pointer("summary")})
	check(t, err)
	equal(t, w.LastSummary, "summary")
	check(t, d.AddThreadTokens(w.ID, 12, 3))
	check(t, d.IncrementUnread(w.ID))
	pList, err := d.ListProjects()
	check(t, err)
	equal(t, pList[0].WorkerCount, 1)
	equal(t, pList[0].RunningCount, 1)
	tList, err := d.ListThreads(p.ID)
	check(t, err)
	equal(t, tList[0].ID, c.ID)
	equal(t, tList[1].UnreadCount, 1)
	equal(t, tList[1].TotalInputTokens, 12)
	equal(t, tList[1].TotalOutputTokens, 3)
	_, err = d.UpdateThread(w.ID, model.ThreadPatch{UnreadCount: pointer(0)})
	check(t, err)

	first, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "user", Content: "first"}, nil)
	check(t, err)
	second, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: "streaming"}, nil)
	check(t, err)
	third, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "user", Content: "third"}, nil)
	check(t, err)
	_, err = d.conn.Exec("UPDATE messages SET created_at='same timestamp'")
	check(t, err)
	check(t, d.UpdateMessage(second.ID, model.MessagePatch{
		Content: pointer("updated"), ToolCalls: pointer([]model.ToolCall{{Name: "tool", Status: "done"}}),
		Usage: pointer(map[string]any{"output": 3}),
	}))
	check(t, d.ResetRunningThreadsOnBoot())
	w, err = d.GetThread(w.ID)
	check(t, err)
	equal(t, w.Status, "idle")
	equal(t, w.UnreadCount, 1)
	messages, err := d.ListMessages(w.ID, 2)
	check(t, err)
	equal(t, len(messages), 2)
	equal(t, messages[0].ID, second.ID)
	equal(t, messages[0].Content, "updated")
	equal(t, messages[0].Status, "done")
	equal(t, messages[0].ToolCalls[0].Name, "tool")
	equal(t, messages[0].Usage["output"], any(float64(3)))
	equal(t, messages[1].ID, third.ID)
	crossThread, err := d.GetThreadMessage(c.ID, first.ID)
	check(t, err)
	equal(t, crossThread, nil)
	deleted, err := d.DeleteThread(c.ID)
	check(t, err)
	equal(t, deleted, false)
	deleted, err = d.DeleteThread(w.ID)
	check(t, err)
	equal(t, deleted, true)
	messages, err = d.ListMessages(w.ID, 10)
	check(t, err)
	equal(t, len(messages), 0)
	deleted, err = d.DeleteProject(p.ID)
	check(t, err)
	equal(t, deleted, true)
	tList, err = d.ListThreads(p.ID)
	check(t, err)
	equal(t, len(tList), 0)
}

func TestMarkThreadReadUsesTranscriptOrderAndCountsCompleted(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	appendMessage := func(thread, role, status string) *model.Message {
		t.Helper()
		m, err := d.CreateMessage(model.Message{ThreadID: thread, Role: role, Status: status}, nil)
		check(t, err)
		return m
	}
	assertRead := func(target *string, force bool, marker string, unread int) {
		t.Helper()
		result, err := d.MarkThreadRead(c.ID, target, force)
		check(t, err)
		equal(t, result.LastReadMessageID, marker)
		equal(t, result.UnreadCount, unread)
		equal(t, result.ManualReadMarker, force)
		stored, err := d.GetThread(c.ID)
		check(t, err)
		equal(t, stored.LastReadMessageID, marker)
		equal(t, stored.UnreadCount, unread)
		equal(t, stored.ManualReadMarker, force)
	}
	assertRead(nil, false, "", 0)
	first := appendMessage(c.ID, "assistant", "done")
	appendMessage(c.ID, "user", "done")
	second := appendMessage(c.ID, "worker_report", "done")
	appendMessage(c.ID, "assistant", "error")
	latest := appendMessage(c.ID, "assistant", "interrupted")
	appendMessage(c.ID, "assistant", "streaming")
	_, err := d.conn.Exec("UPDATE messages SET created_at='same timestamp' WHERE thread_id=?", c.ID)
	check(t, err)
	assertRead(&first.ID, false, first.ID, 3)
	assertRead(&second.ID, false, second.ID, 2)
	assertRead(&first.ID, false, second.ID, 2)
	assertRead(&second.ID, true, second.ID, 2)
	stale, err := d.MarkThreadRead(c.ID, &first.ID, false)
	check(t, err)
	equal(t, stale.LastReadMessageID, second.ID)
	equal(t, stale.ManualReadMarker, true)
	assertRead(pointer(""), true, "", 4)
	var watermarkSet bool
	check(t, d.conn.QueryRow("SELECT read_watermark_set FROM threads WHERE id=?", c.ID).Scan(&watermarkSet))
	equal(t, watermarkSet, true)
	assertRead(nil, false, latest.ID, 0)

	other, err := d.CreateThread(model.Thread{ProjectID: p.ID})
	check(t, err)
	foreign := appendMessage(other.ID, "assistant", "done")
	for _, badID := range []string{foreign.ID, "missing"} {
		_, err := d.MarkThreadRead(c.ID, &badID, true)
		if !errors.Is(err, ErrMessageNotFound) {
			t.Fatalf("marking %q: got %v, want %v", badID, err, ErrMessageNotFound)
		}
	}
}

func TestQueueClaimAndAttachmentReferences(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	filePath := filepath.Join(t.TempDir(), "image.png")
	a, err := d.AddAttachment(model.Attachment{
		ProjectID: p.ID, ThreadID: c.ID, Filename: "image.png", FilePath: filePath, IsImage: true,
		ExtractedText: "internal metadata", SizeBytes: 40,
	})
	check(t, err)
	aList, err := d.ListAttachments(p.ID, 1)
	check(t, err)
	equal(t, len(aList), 1)
	equal(t, aList[0].ExtractedText, "")
	aList, err = d.GetAttachmentsByIDs(p.ID, []string{"absent", a.ID, a.ID})
	check(t, err)
	equal(t, len(aList), 2)
	equal(t, aList[0].ExtractedText, "")
	rawAtt, err := json.Marshal(a)
	check(t, err)
	if strings.Contains(string(rawAtt), "extracted_text") {
		t.Fatalf("Attachment JSON must not serialize extracted_text: %s", rawAtt)
	}

	first, err := d.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: p.ID, ThreadID: c.ID, Content: "first",
		AttachmentIDs: []string{a.ID}, Mode: "steer", NotifyCoordinatorOnDone: true})
	check(t, err)
	last, err := d.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: p.ID, ThreadID: c.ID, Content: "last"})
	check(t, err)
	empty, err := d.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: p.ID, ThreadID: c.ID})
	check(t, err)
	_, err = d.conn.Exec("UPDATE queued_turns SET created_at='same timestamp'")
	check(t, err)
	list, err := d.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(list), 3)
	equal(t, list[0].ID, first.ID)
	equal(t, list[0].Attachments[0], a.Public())
	equal(t, list[0].NotifyCoordinatorOnDone, true)
	equal(t, list[1].ID, last.ID)
	assertJSONCollections(t, list[1], map[string]string{"attachment_ids": "[]", "attachments": "[]"})
	peek, err := d.PeekNextQueuedTurn(c.ID)
	check(t, err)
	equal(t, peek.ID, first.ID)
	equal(t, peek.CreatedAt, "same timestamp")

	_, err = d.DeleteAttachment(p.ID, a.ID)
	if !errors.Is(err, ErrAttachmentQueued) {
		t.Fatalf("delete queued attachment: %v", err)
	}
	message := model.Message{ThreadID: c.ID, Role: "user", Content: "stale", Attachments: first.Attachments}
	_, err = d.CreateMessage(message, []string{first.ID, "missing"})
	if !errors.Is(err, ErrQueuedTurnUnavailable) {
		t.Fatalf("claim absent queue entry: %v", err)
	}
	existing, err := d.GetQueuedTurn(c.ID, first.ID)
	check(t, err)
	equal(t, existing.Content, "first")
	msgs, err := d.ListMessages(c.ID, 10)
	check(t, err)
	equal(t, len(msgs), 0)
	edited, err := d.UpdateQueuedTurn(c.ID, first.ID, "edited")
	check(t, err)
	equal(t, edited.Content, "edited")
	equal(t, edited.Attachments[0], a.Public())
	msg, err := d.CreateMessage(message, []string{first.ID, empty.ID, last.ID})
	check(t, err)
	equal(t, msg.Content, "edited\n\nlast")
	stored, err := d.GetThreadMessage(c.ID, msg.ID)
	check(t, err)
	equal(t, stored.Attachments[0], a.Public())
	list, err = d.ListQueuedTurns(c.ID)
	check(t, err)
	equal(t, len(list), 0)

	removed, err := d.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: p.ID, ThreadID: c.ID, AttachmentIDs: []string{a.ID}})
	check(t, err)
	dequeued, err := d.DeleteQueuedTurn(c.ID, removed.ID)
	check(t, err)
	equal(t, dequeued.ID, removed.ID)
	equal(t, dequeued.Attachments[0], a.Public())

	assertReference := func(want bool) {
		t.Helper()
		got, err := d.IsFileReferenced(p.ID, filePath)
		check(t, err)
		equal(t, got, want)
	}
	assertReference(true)
	library, err := d.AddLibraryItem(model.LibraryItem{ProjectID: p.ID, Filename: a.Filename, FilePath: filePath})
	check(t, err)
	deleted, err := d.DeleteAttachment(p.ID, a.ID)
	check(t, err)
	equal(t, deleted.ID, a.ID)
	assertReference(true)
	_, err = d.DeleteLibraryItem(p.ID, library.ID)
	check(t, err)
	assertReference(false)
}

func TestConcurrentQueueClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "projects.db")
	first, err := Open(path, "")
	check(t, err)
	defer first.Close()
	second, err := Open(path, "")
	check(t, err)
	defer second.Close()
	p, c := createProject(t, first)
	turn, err := first.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: p.ID, ThreadID: c.ID, Content: "only once"})
	check(t, err)
	start := make(chan struct{})
	results := make(chan error, 8)
	var group sync.WaitGroup
	for i := range cap(results) {
		group.Go(func() {
			<-start
			d := first
			if i%2 == 1 {
				d = second
			}
			_, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "user"}, []string{turn.ID})
			results <- err
		})
	}
	close(start)
	group.Wait()
	close(results)

	winners := 0
	for err := range results {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrQueuedTurnUnavailable):
		default:
			t.Fatal(err)
		}
	}
	equal(t, winners, 1)
	msgs, err := second.ListMessages(c.ID, 10)
	check(t, err)
	equal(t, len(msgs), 1)
	equal(t, msgs[0].Content, "only once")
}

func TestMemorySnapshotMetadataSurvivesContentUpdates(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	item, err := d.UpsertMemory(p.ID, "notes", "Old workflow", "Searchable historical details.", c.ID,
		model.MemoryPatch{Pinned: pointer(true), SupersededBy: pointer("Current workflow")})
	check(t, err)
	equal(t, item.Pinned, true)
	equal(t, item.SupersededBy, "Current workflow")

	saved, err := d.UpsertMemory(p.ID, "notes", "Old workflow", "Full historical details.", c.ID, model.MemoryPatch{})
	check(t, err)
	equal(t, saved.ID, item.ID)
	equal(t, saved.Pinned, true)
	equal(t, saved.SupersededBy, "Current workflow")
	hits, err := d.SearchMemory(p.ID, "historical details", 2)
	check(t, err)
	equal(t, len(hits), 1)
	equal(t, hits[0].Content, saved.Content)
	equal(t, hits[0].SupersededBy, saved.SupersededBy)

	restored, err := d.UpsertMemory(p.ID, "notes", "Old workflow", saved.Content, c.ID,
		model.MemoryPatch{Pinned: pointer(false), SupersededBy: pointer("")})
	check(t, err)
	equal(t, restored.ID, item.ID)
	equal(t, restored.Pinned, false)
	equal(t, restored.SupersededBy, "")
}

func TestMemoryAndLibrarySearch(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	item, err := d.UpsertMemory(p.ID, " Decisions ", " Search ", "obsolete match", c.ID, model.MemoryPatch{})
	check(t, err)
	same, err := d.UpsertMemory(p.ID, "decisions", "Search", "SQLite uses München and 数据库. Prefix matches.", c.ID, model.MemoryPatch{})
	check(t, err)
	equal(t, same.ID, item.ID)
	items, err := d.ListMemory(p.ID, "decisions")
	check(t, err)
	equal(t, len(items), 1)
	equal(t, items[0].AuthorThreadID, c.ID)
	hits, err := d.SearchMemory(p.ID, "'Münch' 数据库! * [", 10)
	check(t, err)
	equal(t, len(hits), 1)
	if !strings.Contains(hits[0].Snippet, "[München]") || !strings.Contains(hits[0].Snippet, "[数据库]") {
		t.Fatalf("FTS snippet: %q", hits[0].Snippet)
	}
	for _, query := range []string{"obsolete", " \"", "---''_.", "[unclosed:work)"} {
		hits, err := d.SearchMemory(p.ID, query, 10)
		check(t, err)
		equal(t, len(hits), 0)
	}

	memDir := filepath.Join(d.memoryDir, p.ID)
	mirror := filepath.Join(memDir, "MEMORY.md")
	for name, mode := range map[string]os.FileMode{d.memoryDir: 0700, memDir: 0700, mirror: 0600} {
		info, err := os.Stat(name)
		check(t, err)
		equal(t, info.Mode().Perm(), mode)
	}
	data, err := os.ReadFile(mirror)
	check(t, err)
	want := "# Shared Project Memory\n\n\n## Decisions\n\n### Search (`" + same.UpdatedAt + "`)\n" + same.Content + "\n"
	equal(t, string(data), want)
	deleted, err := d.DeleteMemory(p.ID, same.ID)
	check(t, err)
	equal(t, deleted, true)
	data, err = os.ReadFile(mirror)
	check(t, err)
	equal(t, string(data), "# Shared Project Memory\n")
	hits, err = d.SearchMemory(p.ID, "SQLite", 10)
	check(t, err)
	equal(t, len(hits), 0)

	content := "München! " + strings.Repeat("界", 260)
	lib, err := d.AddLibraryItem(model.LibraryItem{ProjectID: p.ID, Title: " SQLite guide ", ContentText: content, Tags: []string{" engine ", " "}})
	check(t, err)
	equal(t, lib.Title, "SQLite guide")
	equal(t, lib.SizeBytes, int64(len(content)))
	equal(t, lib.Tags[0], "engine")
	list, err := d.ListLibrary(p.ID)
	check(t, err)
	equal(t, len(list), 1)
	equal(t, utf8.RuneCountInString(list[0].Preview), 240)
	equal(t, list[0].ContentText, "")
	full, err := d.GetLibraryItem(p.ID, lib.ID)
	check(t, err)
	equal(t, full.ContentText, content)
	libraryHits, err := d.SearchLibrary(p.ID, "engine Münch! 「」", 10)
	check(t, err)
	equal(t, len(libraryHits), 1)
	equal(t, libraryHits[0].ID, lib.ID)
	if !strings.Contains(libraryHits[0].Snippet, "[München]") {
		t.Fatalf("library snippet: %q", libraryHits[0].Snippet)
	}
	for _, query := range []string{"", "* - _ .", "foo:bar (baz) * \"unclosed [x]"} {
		libraryHits, err := d.SearchLibrary(p.ID, query, 10)
		check(t, err)
		equal(t, len(libraryHits), 0)
	}
	_, err = d.DeleteLibraryItem(p.ID, lib.ID)
	check(t, err)
	libraryHits, err = d.SearchLibrary(p.ID, "engine", 10)
	check(t, err)
	equal(t, len(libraryHits), 0)
}

func TestNonNullJSONCollections(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	m, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant"}, nil)
	check(t, err)
	fields := map[string]string{"attachments": "[]", "usage": "{}", "tool_calls": "[]"}
	assertJSONCollections(t, m, fields)
	var nilTools []model.ToolCall
	var nilUsage map[string]any
	check(t, d.UpdateMessage(m.ID, model.MessagePatch{ToolCalls: &nilTools, Usage: &nilUsage}))
	stored, err := d.GetThreadMessage(c.ID, m.ID)
	check(t, err)
	assertJSONCollections(t, stored, fields)
	_, err = d.conn.Exec("UPDATE messages SET usage_json=' null ', tool_calls_json='', attachments_json='null' WHERE id=?", m.ID)
	check(t, err)
	stored, err = d.GetThreadMessage(c.ID, m.ID)
	check(t, err)
	assertJSONCollections(t, stored, fields)

	lib, err := d.AddLibraryItem(model.LibraryItem{ProjectID: p.ID})
	check(t, err)
	assertJSONCollections(t, lib, map[string]string{"tags": "[]"})
	lib, err = d.GetLibraryItem(p.ID, lib.ID)
	check(t, err)
	assertJSONCollections(t, lib, map[string]string{"tags": "[]"})
	empty, err := d.ListMessages("missing", 10)
	check(t, err)
	if !reflect.DeepEqual(empty, []model.Message{}) {
		t.Fatalf("empty message list: %#v", empty)
	}
}

func assertJSONCollections(t *testing.T, item any, expected map[string]string) {
	t.Helper()
	body, err := json.Marshal(item)
	check(t, err)
	var fields map[string]json.RawMessage
	check(t, json.Unmarshal(body, &fields))
	for field, want := range expected {
		if string(fields[field]) != want {
			t.Errorf("JSON field %s: got %s, want %s", field, fields[field], want)
		}
	}
}

func TestPythonToolCallJSON(t *testing.T) {
	d := openTestDB(t)
	_, c := createProject(t, d)
	m, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant"}, nil)
	check(t, err)
	_, err = d.conn.Exec(`UPDATE messages SET tool_calls_json=? WHERE id=?`,
		`[{"id":"t1","name":"inspect","parameters":{"path":"status.txt"},"input":{"filename":"input.txt"},"status":"error","output":"diagnostic","error":{"message":"failure"},"duration_seconds":0.8},
		 {"name":"inspect","parameters":"brief","status":"done"},
		 {"name":"inspect","input":{"path":"input.txt"},"status":"done"},
		 {"name":"inspect","status":"done"},{"name":"inspect","input":["first","second"],"status":"done"},
		 {"name":"inspect","parameters":{"cmd":"ls"},"input":{"cmd":"ls"},"status":"done"}]`, m.ID)
	check(t, err)
	m, err = d.GetThreadMessage(c.ID, m.ID)
	check(t, err)
	// Distinct legacy input + parameters both remain accessible.
	equal(t, m.ToolCalls[0].Input.(map[string]any)["filename"], any("input.txt"))
	equal(t, m.ToolCalls[0].Parameters.(map[string]any)["path"], any("status.txt"))
	equal(t, m.ToolCalls[0].Output, "diagnostic")
	equal(t, m.ToolCalls[0].Error.(map[string]any)["message"], any("failure"))
	equal(t, m.ToolCalls[0].DurationSeconds, any(0.8))
	// Parameters-only and legacy input-only rows normalize into Parameters without duplicating Input.
	equal(t, m.ToolCalls[1].Parameters, any("brief"))
	equal(t, m.ToolCalls[1].Input, nil)
	equal(t, m.ToolCalls[2].Parameters.(map[string]any)["path"], any("input.txt"))
	equal(t, m.ToolCalls[2].Input, nil)
	if m.ToolCalls[3].Parameters == nil || m.ToolCalls[3].Input != nil {
		t.Fatalf("empty tool call decoded unexpectedly: %+v", m.ToolCalls[3])
	}
	equal(t, m.ToolCalls[4].Parameters.([]any)[0], any("first"))
	equal(t, m.ToolCalls[4].Input, nil)
	// Duplicate input == parameters is stripped on read and not written back.
	equal(t, m.ToolCalls[5].Parameters.(map[string]any)["cmd"], any("ls"))
	equal(t, m.ToolCalls[5].Input, nil)

	check(t, d.UpdateMessage(m.ID, model.MessagePatch{ToolCalls: &m.ToolCalls}))
	var parameters string
	check(t, d.conn.QueryRow(`SELECT json_extract(tool_calls_json, '$[0].parameters.path') FROM messages WHERE id=?`, m.ID).Scan(&parameters))
	equal(t, parameters, "status.txt")
	var dupInput sql.NullString
	check(t, d.conn.QueryRow(`SELECT json_extract(tool_calls_json, '$[1].input') FROM messages WHERE id=?`, m.ID).Scan(&dupInput))
	equal(t, dupInput.Valid, false)
	check(t, d.conn.QueryRow(`SELECT json_extract(tool_calls_json, '$[5].input') FROM messages WHERE id=?`, m.ID).Scan(&dupInput))
	equal(t, dupInput.Valid, false)
	stored, err := d.GetThreadMessage(c.ID, m.ID)
	check(t, err)
	if !reflect.DeepEqual(stored.ToolCalls, m.ToolCalls) {
		t.Fatalf("tool calls changed after rewrite: %#v", stored.ToolCalls)
	}
}

func TestClaimMultipleQueuedTurnsJoinsHiddenContext(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	q1, err := d.EnqueueQueuedTurn(model.QueuedTurn{
		ProjectID: p.ID, ThreadID: c.ID, Content: "part one", HiddenContext: "ctx one",
	})
	check(t, err)
	q2, err := d.EnqueueQueuedTurn(model.QueuedTurn{
		ProjectID: p.ID, ThreadID: c.ID, Content: "part two", HiddenContext: "ctx two",
	})
	check(t, err)
	// Caller pre-populating HiddenContext from the first queued turn must not duplicate it.
	msg, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", HiddenContext: q1.HiddenContext}, []string{q1.ID, q2.ID})
	check(t, err)
	equal(t, msg.Content, "part one\n\npart two")
	equal(t, msg.HiddenContext, "ctx one\n\nctx two")
	reloaded, err := d.GetThreadMessage(c.ID, msg.ID)
	check(t, err)
	equal(t, reloaded.HiddenContext, "ctx one\n\nctx two")

	// Single queued turn with pre-populated HiddenContext must remain unchanged (no duplication).
	q3, err := d.EnqueueQueuedTurn(model.QueuedTurn{
		ProjectID: p.ID, ThreadID: c.ID, Content: "only", HiddenContext: "single ctx",
	})
	check(t, err)
	single, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", HiddenContext: q3.HiddenContext}, []string{q3.ID})
	check(t, err)
	equal(t, single.HiddenContext, "single ctx")
}

func TestCreateProjectRollsBackIfCoordinatorInsertFails(t *testing.T) {
	d := openTestDB(t)
	_, err := d.conn.Exec(`CREATE TRIGGER reject_coordinator BEFORE INSERT ON threads
		WHEN NEW.role='coordinator' BEGIN SELECT RAISE(ABORT, 'rejected coordinator'); END;`)
	check(t, err)
	p, c, err := d.CreateProject(model.Project{ID: "proj_atomic", Name: "Atomic"})
	if err == nil || p != nil || c != nil {
		t.Fatalf("project creation: project=%v coordinator=%v err=%v", p, c, err)
	}
	p, err = d.GetProject("proj_atomic")
	check(t, err)
	equal(t, p, nil)
}

func TestProjectOrderBackfillAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "project.db")
	d, err := Open(path, "")
	check(t, err)
	for _, id := range []string{"c", "a", "b"} {
		_, _, err := d.CreateProject(model.Project{ID: id})
		check(t, err)
	}
	// Simulate a database upgraded by another process that added the
	// column without ordering the rows or recording migration four.
	_, err = d.conn.Exec(`DELETE FROM schema_migrations WHERE version=4;
		UPDATE projects SET sort_order=0, created_at=id, updated_at=id || 'recent';`)
	check(t, err)
	check(t, d.Close())

	d, err = Open(path, "")
	check(t, err)
	projects, err := d.ListProjects()
	check(t, err)
	ids := func(items []model.Project) []string {
		result := make([]string, len(items))
		for i, item := range items {
			equal(t, item.SortOrder, i+1)
			result[i] = item.ID
		}
		return result
	}
	if !slices.Equal(ids(projects), []string{"a", "b", "c"}) {
		t.Fatal(projects)
	}
	_, err = d.ReorderProjects([]string{"b", "missing"})
	equal(t, errors.Is(err, ErrInvalidProjectOrder), true)
	projects, err = d.ListProjects()
	check(t, err)
	if !slices.Equal(ids(projects), []string{"a", "b", "c"}) {
		t.Fatal(projects)
	}
	projects, err = d.ReorderProjects([]string{"c"})
	check(t, err)
	if !slices.Equal(ids(projects), []string{"c", "a", "b"}) {
		t.Fatal(projects)
	}
	check(t, d.Close())

	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	projects, err = d.ListProjects()
	check(t, err)
	if !slices.Equal(ids(projects), []string{"c", "a", "b"}) {
		t.Fatal(projects)
	}
}

func TestProjectCoordinatorPatchRollsBackTogether(t *testing.T) {
	d := openTestDB(t)
	project, coordinator := createProject(t, d)
	_, err := d.conn.Exec(`CREATE TRIGGER reject_workdir
		BEFORE UPDATE OF workdir ON threads BEGIN SELECT RAISE(ABORT, 'rejected workdir'); END;`)
	check(t, err)
	path := "/new/workspace"
	_, _, err = d.UpdateProjectWithCoordinators(project.ID, model.ProjectPatch{WorkspacePath: &path}, map[string]model.ThreadPatch{coordinator.ID: {Workdir: &path}})
	equal(t, err != nil, true)
	persisted, err := d.GetProject(project.ID)
	check(t, err)
	equal(t, persisted.WorkspacePath, project.WorkspacePath)
}

func TestListMessagesSummaryProjectsToolCalls(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	for _, tc := range []struct {
		status, raw string
		count       int
	}{
		{"done", `[{"name":"tool","output":"historical"},{"name":"another"}]`, 2},
		{"streaming", `[{"name":"tool","output":"live"}]`, 1},
		{"done", "[]", 0},
		{"done", "", 0},
		{"done", " null ", 0},
		{"done", `{"name":"not an array"}`, 0},
		{"done", "invalid legacy JSON", 0},
	} {
		msg, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Status: tc.status}, nil)
		check(t, err)
		_, err = d.conn.Exec(`UPDATE messages SET tool_calls_json=? WHERE id=?`, tc.raw, msg.ID)
		check(t, err)
		rows, err := d.ListMessagesSummary(thread.ID, 1)
		check(t, err)
		equal(t, len(rows), 1)
		got := rows[0]
		equal(t, got.ID, msg.ID)
		equal(t, got.ToolCallsCount, tc.count)
		equal(t, got.ToolCallsOmitted, tc.status != "streaming" && tc.count > 0)
		equal(t, got.ToolCalls != nil, true)
		if tc.status == "streaming" {
			equal(t, len(got.ToolCalls), tc.count)
			equal(t, got.ToolCalls[0].Output, "live")
		} else {
			equal(t, len(got.ToolCalls), 0)
		}
	}
}

func TestListMessagesSummaryExtractsDispatchedThreads(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)

	heavyPayload := strings.Repeat("heavy tool output payload ", 400)
	mixedCalls := []model.ToolCall{
		{
			ID:   "step_1",
			Name: "call_mcp_tool",
			Parameters: map[string]any{
				"ServerName": "project-hub_project_hub",
				"ToolName":   "spawn_worker_thread",
				"Arguments":  map[string]any{"title": "Fix hover overlap", "brief": "details"},
			},
			Output: `{"ok":true,"thread_id":"thr_spawn_agy","title":"Fix hover overlap"}`,
			Status: "done",
		},
		{
			ID:   "step_2",
			Name: "call_mcp_tool",
			Parameters: map[string]any{
				"ServerName": "project-hub_project_hub",
				"ToolName":   "message_worker_thread",
				"Arguments":  map[string]any{"thread_id": "thr_msg_agy", "message": "also add tests"},
			},
			Output: `{"ok":true,"thread_id":"thr_msg_agy","mode":"steer","status":"steered"}`,
			Status: "done",
		},
		{
			ID:         "tu_3",
			Name:       "mcp__project_hub__spawn_worker_thread",
			Parameters: map[string]any{"title": "Fix context tokens", "brief": "details"},
			Output:     `{"content":[{"type":"text","text":"{\"ok\":true,\"thread_id\":\"thr_spawn_codex\",\"title\":\"Fix context tokens\"}"}]}`,
			Status:     "done",
		},
		{
			// Duplicate dispatch to an already seen thread should be deduplicated.
			ID:         "tu_4",
			Name:       "message_worker_thread",
			Parameters: map[string]any{"thread_id": "thr_spawn_agy", "message": "follow up"},
			Output:     `{"ok":true,"thread_id":"thr_spawn_agy","status":"queued"}`,
			Status:     "done",
		},
		{
			// Failed dispatch calls must not be emitted.
			ID:         "tu_5",
			Name:       "message_worker_thread",
			Parameters: map[string]any{"thread_id": "thr_failed_status", "message": "nope"},
			Output:     `{"ok":true,"thread_id":"thr_failed_status"}`,
			Status:     "error",
		},
		{
			ID:         "tu_6",
			Name:       "message_worker_thread",
			Parameters: map[string]any{"thread_id": "thr_failed_payload", "message": "nope"},
			Output:     `{"ok":false,"thread_id":"thr_failed_payload","error":"not found"}`,
			Status:     "done",
		},
		{
			// Non-dispatch worker tools must be skipped even when they reference thread IDs.
			ID:   "step_7",
			Name: "call_mcp_tool",
			Parameters: map[string]any{
				"ToolName":  "resolve_worker_thread",
				"Arguments": map[string]any{"thread_id": "thr_resolved_only", "summary": "spawn_worker_thread done"},
			},
			Output: `{"ok":true,"thread_id":"thr_resolved_only","status":"resolved"}`,
			Status: "done",
		},
		{
			ID:         "tu_8",
			Name:       "resolve_worker_thread",
			Parameters: map[string]any{"thread_id": "thr_resolved_direct"},
			Output:     `{"ok":true,"thread_id":"thr_resolved_direct","status":"resolved"}`,
			Status:     "done",
		},
		{
			ID:         "tu_9",
			Name:       "list_worker_threads",
			Parameters: map[string]any{},
			Output:     `{"threads":[{"thread_id":"thr_listed_only","title":"Listed"}]}`,
			Status:     "done",
		},
		{
			ID:         "tu_10",
			Name:       "read_worker_thread",
			Parameters: map[string]any{"thread_id": "thr_read_only"},
			Output:     `{"thread_id":"thr_read_only","messages":[]}`,
			Status:     "done",
		},
		{
			ID:         "tu_11",
			Name:       "get_worker_diff",
			Parameters: map[string]any{"thread_id": "thr_diff_only"},
			Output:     `{"thread_id":"thr_diff_only"}`,
			Status:     "done",
		},
		{
			ID:         "tu_12",
			Name:       "read_file",
			Parameters: map[string]any{"path": "static/app.js"},
			Output:     heavyPayload + ` spawn_worker_thread {"thread_id":"thr_in_file_text"}`,
			Status:     "done",
		},
	}

	wantRefs := []model.DispatchedThreadRef{
		{ID: "thr_spawn_agy", Title: "Fix hover overlap"},
		{ID: "thr_msg_agy"},
		{ID: "thr_spawn_codex", Title: "Fix context tokens"},
	}

	created, err := d.CreateMessage(model.Message{
		ThreadID:  thread.ID,
		Role:      "assistant",
		Content:   "Dispatched workers.",
		Status:    "done",
		ToolCalls: mixedCalls,
	}, nil)
	check(t, err)
	if !reflect.DeepEqual(created.DispatchedThreads, wantRefs) {
		t.Fatalf("CreateMessage DispatchedThreads = %+v, want %+v", created.DispatchedThreads, wantRefs)
	}

	// Summary query omits heavy tool_calls while retaining lightweight dispatched_threads.
	summaryRows, err := d.ListMessagesSummary(thread.ID, 10)
	check(t, err)
	equal(t, len(summaryRows), 1)
	gotSummary := summaryRows[0]
	equal(t, gotSummary.ToolCallsOmitted, true)
	equal(t, gotSummary.ToolCallsCount, len(mixedCalls))
	equal(t, gotSummary.ToolCalls != nil, true)
	equal(t, len(gotSummary.ToolCalls), 0)
	if !reflect.DeepEqual(gotSummary.DispatchedThreads, wantRefs) {
		t.Fatalf("ListMessagesSummary DispatchedThreads = %+v, want %+v", gotSummary.DispatchedThreads, wantRefs)
	}
	summaryJSON, err := json.Marshal(gotSummary)
	check(t, err)
	if strings.Contains(string(summaryJSON), heavyPayload) {
		t.Fatal("summary JSON leaked heavy tool output")
	}
	if !strings.Contains(string(summaryJSON), `"dispatched_threads":[{"id":"thr_spawn_agy","title":"Fix hover overlap"},{"id":"thr_msg_agy"},{"id":"thr_spawn_codex","title":"Fix context tokens"}]`) {
		t.Fatalf("unexpected summary JSON dispatched_threads: %s", summaryJSON)
	}

	// Full query, single-message read, and summary context window remain consistent.
	fullRows, err := d.ListMessages(thread.ID, 10)
	check(t, err)
	equal(t, len(fullRows), 1)
	equal(t, len(fullRows[0].ToolCalls), len(mixedCalls))
	if !reflect.DeepEqual(fullRows[0].DispatchedThreads, wantRefs) {
		t.Fatalf("ListMessages DispatchedThreads = %+v, want %+v", fullRows[0].DispatchedThreads, wantRefs)
	}
	fetched, err := d.GetThreadMessage(thread.ID, created.ID)
	check(t, err)
	if !reflect.DeepEqual(fetched.DispatchedThreads, wantRefs) {
		t.Fatalf("GetThreadMessage DispatchedThreads = %+v, want %+v", fetched.DispatchedThreads, wantRefs)
	}
	ctxRows, err := d.ListMessageContext(thread.ID, created.ID, false)
	check(t, err)
	equal(t, len(ctxRows), 1)
	equal(t, ctxRows[0].ToolCallsOmitted, true)
	equal(t, len(ctxRows[0].ToolCalls), 0)
	if !reflect.DeepEqual(ctxRows[0].DispatchedThreads, wantRefs) {
		t.Fatalf("ListMessageContext(summary) DispatchedThreads = %+v, want %+v", ctxRows[0].DispatchedThreads, wantRefs)
	}

	// Messages with only non-dispatch tools omit dispatched_threads completely.
	nonDispatchMsg, err := d.CreateMessage(model.Message{
		ThreadID: thread.ID,
		Role:     "assistant",
		Status:   "done",
		ToolCalls: []model.ToolCall{
			{Name: "resolve_worker_thread", Parameters: map[string]any{"thread_id": "thr_res1"}, Output: `{"ok":true,"thread_id":"thr_res1"}`, Status: "done"},
			{Name: "list_worker_threads", Parameters: map[string]any{}, Output: `{"threads":[{"thread_id":"thr_list1"}]}`, Status: "done"},
			{Name: "read_worker_thread", Parameters: map[string]any{"thread_id": "thr_read1"}, Output: `{"thread_id":"thr_read1"}`, Status: "done"},
		},
	}, nil)
	check(t, err)
	equal(t, len(nonDispatchMsg.DispatchedThreads), 0)
	nonDispatchRows, err := d.ListMessagesSummary(thread.ID, 1)
	check(t, err)
	equal(t, nonDispatchRows[0].ID, nonDispatchMsg.ID)
	equal(t, nonDispatchRows[0].ToolCallsOmitted, true)
	equal(t, nonDispatchRows[0].ToolCallsCount, 3)
	equal(t, len(nonDispatchRows[0].ToolCalls), 0)
	equal(t, len(nonDispatchRows[0].DispatchedThreads), 0)
	nonDispatchJSON, err := json.Marshal(nonDispatchRows[0])
	check(t, err)
	if strings.Contains(string(nonDispatchJSON), "dispatched_threads") {
		t.Fatalf("non-dispatch message unexpectedly serialized dispatched_threads: %s", nonDispatchJSON)
	}

	// Truncated JSON output falls back to regex thread_id + parameter title,
	// and streaming messages keep both live tool_calls and dispatched_threads.
	streamingMsg, err := d.CreateMessage(model.Message{
		ThreadID: thread.ID,
		Role:     "assistant",
		Status:   "streaming",
		ToolCalls: []model.ToolCall{
			{
				Name:       "spawn_worker_thread",
				Parameters: map[string]any{"title": "Truncated output worker"},
				Output:     `{"ok":true,"thread_id":"thr_trunc_123","workdir":"/very/long/truncated`,
				Status:     "done",
			},
		},
	}, nil)
	check(t, err)
	streamingRows, err := d.ListMessagesSummary(thread.ID, 1)
	check(t, err)
	equal(t, streamingRows[0].ID, streamingMsg.ID)
	equal(t, streamingRows[0].ToolCallsOmitted, false)
	equal(t, len(streamingRows[0].ToolCalls), 1)
	wantTrunc := []model.DispatchedThreadRef{{ID: "thr_trunc_123", Title: "Truncated output worker"}}
	if !reflect.DeepEqual(streamingRows[0].DispatchedThreads, wantTrunc) {
		t.Fatalf("streaming DispatchedThreads = %+v, want %+v", streamingRows[0].DispatchedThreads, wantTrunc)
	}

	// Malformed legacy JSON mentioning spawn_worker does not break summary queries.
	corruptMsg, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Status: "done"}, nil)
	check(t, err)
	_, err = d.conn.Exec(`UPDATE messages SET tool_calls_json=? WHERE id=?`, `invalid spawn_worker legacy JSON`, corruptMsg.ID)
	check(t, err)
	corruptRows, err := d.ListMessagesSummary(thread.ID, 1)
	check(t, err)
	equal(t, corruptRows[0].ID, corruptMsg.ID)
	equal(t, len(corruptRows[0].DispatchedThreads), 0)
}

func TestCountProjectAssets(t *testing.T) {
	d := openTestDB(t)
	p1, c1 := createProject(t, d)
	p2, c2 := createProject(t, d)

	memCount, libCount, err := d.CountProjectAssets(p1.ID)
	check(t, err)
	equal(t, memCount, 0)
	equal(t, libCount, 0)

	m1, err := d.UpsertMemory(p1.ID, "notes", "k1", "v1", c1.ID, model.MemoryPatch{})
	check(t, err)
	_, err = d.UpsertMemory(p1.ID, "notes", "k1", "v1 updated", c1.ID, model.MemoryPatch{})
	check(t, err)
	_, err = d.UpsertMemory(p1.ID, "decisions", "k2", "v2", c1.ID, model.MemoryPatch{})
	check(t, err)
	_, err = d.UpsertMemory(p2.ID, "notes", "other", "isolated", c2.ID, model.MemoryPatch{})
	check(t, err)

	l1, err := d.AddLibraryItem(model.LibraryItem{ProjectID: p1.ID, Title: "Doc 1", ContentText: "body 1"})
	check(t, err)
	_, err = d.AddLibraryItem(model.LibraryItem{ProjectID: p1.ID, Title: "Doc 2", ContentText: "body 2"})
	check(t, err)
	_, err = d.AddLibraryItem(model.LibraryItem{ProjectID: p1.ID, Title: "Doc 3", ContentText: "body 3"})
	check(t, err)
	_, err = d.AddLibraryItem(model.LibraryItem{ProjectID: p2.ID, Title: "Other", ContentText: "other"})
	check(t, err)

	memCount, libCount, err = d.CountProjectAssets(p1.ID)
	check(t, err)
	equal(t, memCount, 2)
	equal(t, libCount, 3)

	memCount, libCount, err = d.CountProjectAssets(p2.ID)
	check(t, err)
	equal(t, memCount, 1)
	equal(t, libCount, 1)

	_, err = d.DeleteMemory(p1.ID, m1.ID)
	check(t, err)
	_, err = d.DeleteLibraryItem(p1.ID, l1.ID)
	check(t, err)

	memCount, libCount, err = d.CountProjectAssets(p1.ID)
	check(t, err)
	equal(t, memCount, 1)
	equal(t, libCount, 2)
}

func TestMigration18EffortAndContextColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migration18.db")
	d, err := Open(path, "")
	check(t, err)
	_, coord := createProject(t, d)
	equal(t, coord.Effort, "")
	equal(t, coord.ContextTokens, 0)
	equal(t, coord.ContextWindow, 0)

	effort := "high"
	ctxTokens := 42000
	ctxWindow := 200000
	updated, err := d.UpdateThread(coord.ID, model.ThreadPatch{
		Effort:        &effort,
		ContextTokens: &ctxTokens,
		ContextWindow: &ctxWindow,
	})
	check(t, err)
	equal(t, updated.Effort, "high")
	equal(t, updated.ContextTokens, 42000)
	equal(t, updated.ContextWindow, 200000)
	check(t, d.Close())

	reopened, err := Open(path, "")
	check(t, err)
	defer reopened.Close()
	got, err := reopened.GetThread(coord.ID)
	check(t, err)
	equal(t, got.Effort, "high")
	equal(t, got.ContextTokens, 42000)
	equal(t, got.ContextWindow, 200000)
}

func TestResetRunningThreadsOnBootClearsCorruptedContextTokens(t *testing.T) {
	d := openTestDB(t)
	p, coord := createProject(t, d)
	valid, err := d.CreateThread(model.Thread{ProjectID: p.ID, Title: "Valid context"})
	check(t, err)
	negative, err := d.CreateThread(model.Thread{ProjectID: p.ID, Title: "Negative context"})
	check(t, err)
	legacyCumulative, err := d.CreateThread(model.Thread{ProjectID: p.ID, Title: "Legacy cumulative below window"})
	check(t, err)

	_, err = d.CreateMessage(model.Message{
		ThreadID: valid.ID, Role: "assistant", Status: "done",
		Usage: map[string]any{"input_tokens": 500000, "context_tokens": 180000},
	}, nil)
	check(t, err)
	_, err = d.CreateMessage(model.Message{
		ThreadID: legacyCumulative.ID, Role: "assistant", Status: "done",
		Usage: map[string]any{"input_tokens": 49102, "cache_read_tokens": 258827},
	}, nil)
	check(t, err)

	_, err = d.conn.Exec(`UPDATE threads SET context_tokens=205275633, context_window=1000000 WHERE id=?`, coord.ID)
	check(t, err)
	_, err = d.conn.Exec(`UPDATE threads SET context_tokens=180000, context_window=1000000 WHERE id=?`, valid.ID)
	check(t, err)
	_, err = d.conn.Exec(`UPDATE threads SET context_tokens=-10, context_window=1000000 WHERE id=?`, negative.ID)
	check(t, err)
	_, err = d.conn.Exec(`UPDATE threads SET context_tokens=307929, context_window=1000000 WHERE id=?`, legacyCumulative.ID)
	check(t, err)

	check(t, d.ResetRunningThreadsOnBoot())

	gotCoord, err := d.GetThread(coord.ID)
	check(t, err)
	equal(t, gotCoord.ContextTokens, 0)
	equal(t, gotCoord.ContextWindow, 1000000)

	gotValid, err := d.GetThread(valid.ID)
	check(t, err)
	equal(t, gotValid.ContextTokens, 180000)
	equal(t, gotValid.ContextWindow, 1000000)

	gotNeg, err := d.GetThread(negative.ID)
	check(t, err)
	equal(t, gotNeg.ContextTokens, 0)

	gotLegacy, err := d.GetThread(legacyCumulative.ID)
	check(t, err)
	equal(t, gotLegacy.ContextTokens, 0)
	equal(t, gotLegacy.ContextWindow, 1000000)
}

func TestMigration19ReplyToPersistenceAndSummary(t *testing.T) {
	t.Run("fresh database initializes reply_to_json and round-trips messages and queue", func(t *testing.T) {
		d := openTestDB(t)
		p, coord := createProject(t, d)

		var msgHasCol, queueHasCol bool
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT name FROM pragma_table_info('messages') WHERE name='reply_to_json')").Scan(&msgHasCol))
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT name FROM pragma_table_info('queued_turns') WHERE name='reply_to_json')").Scan(&queueHasCol))
		equal(t, msgHasCol, true)
		equal(t, queueHasCol, true)

		var hasV19 bool
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=19)").Scan(&hasV19))
		equal(t, hasV19, true)

		target, err := d.CreateMessage(model.Message{
			ThreadID: coord.ID, Role: "assistant", AuthorLabel: "claude:sonnet",
			Content: "First block.\n\nSecond block.", Status: "done",
		}, nil)
		check(t, err)

		refWithBlock := &model.ReplyRef{
			MessageID:   target.ID,
			BlockIndex:  pointer(0),
			Excerpt:     "First block.",
			AuthorLabel: "claude:sonnet",
		}
		replyMsg, err := d.CreateMessage(model.Message{
			ThreadID: coord.ID, Role: "user", AuthorLabel: "You",
			Content: "同意", ReplyTo: refWithBlock, Status: "done",
			ToolCalls: []model.ToolCall{{Name: "heavy_tool", Output: strings.Repeat("x", 500), Status: "done"}},
		}, nil)
		check(t, err)
		if !reflect.DeepEqual(replyMsg.ReplyTo, refWithBlock) {
			t.Fatalf("CreateMessage ReplyTo = %+v, want %+v", replyMsg.ReplyTo, refWithBlock)
		}

		// Verify GetThreadMessage, ListMessages, ListMessagesSummary (summary=1), and ListMessageContext.
		fetched, err := d.GetThreadMessage(coord.ID, replyMsg.ID)
		check(t, err)
		if !reflect.DeepEqual(fetched.ReplyTo, refWithBlock) {
			t.Fatalf("GetThreadMessage ReplyTo = %+v, want %+v", fetched.ReplyTo, refWithBlock)
		}
		full, err := d.ListMessages(coord.ID, 10)
		check(t, err)
		if !reflect.DeepEqual(full[1].ReplyTo, refWithBlock) {
			t.Fatalf("ListMessages ReplyTo = %+v, want %+v", full[1].ReplyTo, refWithBlock)
		}
		summary, err := d.ListMessagesSummary(coord.ID, 10)
		check(t, err)
		equal(t, len(summary), 2)
		equal(t, summary[1].ToolCallsOmitted, true)
		equal(t, len(summary[1].ToolCalls), 0)
		if !reflect.DeepEqual(summary[1].ReplyTo, refWithBlock) {
			t.Fatalf("ListMessagesSummary ReplyTo = %+v, want %+v", summary[1].ReplyTo, refWithBlock)
		}
		ctxSummary, err := d.ListMessageContext(coord.ID, replyMsg.ID, false)
		check(t, err)
		equal(t, len(ctxSummary), 2)
		if !reflect.DeepEqual(ctxSummary[1].ReplyTo, refWithBlock) {
			t.Fatalf("ListMessageContext(summary) ReplyTo = %+v, want %+v", ctxSummary[1].ReplyTo, refWithBlock)
		}
		ctxFull, err := d.ListMessageContext(coord.ID, replyMsg.ID, true)
		check(t, err)
		if !reflect.DeepEqual(ctxFull[1].ReplyTo, refWithBlock) {
			t.Fatalf("ListMessageContext(full) ReplyTo = %+v, want %+v", ctxFull[1].ReplyTo, refWithBlock)
		}

		// Verify QueuedTurn persistence, update, peek, list, claim into message, and delete.
		refNoBlock := &model.ReplyRef{
			MessageID:   target.ID,
			Excerpt:     "Second block.",
			AuthorLabel: "Assistant",
		}
		q1, err := d.EnqueueQueuedTurn(model.QueuedTurn{
			ProjectID: p.ID, ThreadID: coord.ID, SenderRole: "user", AuthorLabel: "You",
			Content: "Queued reply", ReplyTo: refNoBlock, Mode: "queue",
		})
		check(t, err)
		if !reflect.DeepEqual(q1.ReplyTo, refNoBlock) {
			t.Fatalf("EnqueueQueuedTurn ReplyTo = %+v, want %+v", q1.ReplyTo, refNoBlock)
		}
		listedQueue, err := d.ListQueuedTurns(coord.ID)
		check(t, err)
		equal(t, len(listedQueue), 1)
		if !reflect.DeepEqual(listedQueue[0].ReplyTo, refNoBlock) {
			t.Fatalf("ListQueuedTurns ReplyTo = %+v, want %+v", listedQueue[0].ReplyTo, refNoBlock)
		}
		peeked, err := d.PeekNextQueuedTurn(coord.ID)
		check(t, err)
		if !reflect.DeepEqual(peeked.ReplyTo, refNoBlock) {
			t.Fatalf("PeekNextQueuedTurn ReplyTo = %+v, want %+v", peeked.ReplyTo, refNoBlock)
		}
		updatedQ, err := d.UpdateQueuedTurn(coord.ID, q1.ID, "Edited queued reply")
		check(t, err)
		equal(t, updatedQ.Content, "Edited queued reply")
		if !reflect.DeepEqual(updatedQ.ReplyTo, refNoBlock) {
			t.Fatalf("UpdateQueuedTurn lost ReplyTo: %+v", updatedQ.ReplyTo)
		}
		claimed, err := d.CreateMessage(model.Message{
			ThreadID: coord.ID, Role: "user", AuthorLabel: "You",
		}, []string{q1.ID})
		check(t, err)
		equal(t, claimed.Content, "Edited queued reply")
		if !reflect.DeepEqual(claimed.ReplyTo, refNoBlock) {
			t.Fatalf("CreateMessage from queued turn lost ReplyTo: %+v", claimed.ReplyTo)
		}
		claimedReload, err := d.GetThreadMessage(coord.ID, claimed.ID)
		check(t, err)
		if !reflect.DeepEqual(claimedReload.ReplyTo, refNoBlock) {
			t.Fatalf("reloaded claimed message ReplyTo = %+v, want %+v", claimedReload.ReplyTo, refNoBlock)
		}

		q2, err := d.EnqueueQueuedTurn(model.QueuedTurn{
			ProjectID: p.ID, ThreadID: coord.ID, SenderRole: "user", Content: "To delete", ReplyTo: refWithBlock,
		})
		check(t, err)
		deletedQ, err := d.DeleteQueuedTurn(coord.ID, q2.ID)
		check(t, err)
		if !reflect.DeepEqual(deletedQ.ReplyTo, refWithBlock) {
			t.Fatalf("DeleteQueuedTurn ReplyTo = %+v, want %+v", deletedQ.ReplyTo, refWithBlock)
		}

		// Graceful degradation on empty, null, malformed, or incomplete JSON.
		for _, badJSON := range []string{"", "null", "{broken", "[]", `{}`} {
			_, err = d.conn.Exec("UPDATE messages SET reply_to_json=? WHERE id=?", badJSON, replyMsg.ID)
			check(t, err)
			got, err := d.GetThreadMessage(coord.ID, replyMsg.ID)
			check(t, err)
			if got.ReplyTo != nil {
				t.Fatalf("expected nil ReplyTo for %q, got %+v", badJSON, got.ReplyTo)
			}
		}
		_, err = d.conn.Exec("UPDATE messages SET reply_to_json=? WHERE id=?",
			`{"message_id":"msg_x","block_index":-3,"excerpt":"ok"}`, replyMsg.ID)
		check(t, err)
		gotNeg, err := d.GetThreadMessage(coord.ID, replyMsg.ID)
		check(t, err)
		if gotNeg.ReplyTo == nil || gotNeg.ReplyTo.MessageID != "msg_x" || gotNeg.ReplyTo.BlockIndex != nil {
			t.Fatalf("negative block_index in stored JSON was not sanitized: %+v", gotNeg.ReplyTo)
		}

		// GetThreadMessageSummary succeeds even if legacy tool_calls_json is corrupted.
		corruptTarget, err := d.CreateMessage(model.Message{
			ThreadID: coord.ID, Role: "assistant", AuthorLabel: "Legacy Bot", Content: "Legacy text",
			ReplyTo: refWithBlock, Status: "done",
		}, nil)
		check(t, err)
		_, err = d.conn.Exec("UPDATE messages SET tool_calls_json=? WHERE id=?", "{corrupt-legacy-tools", corruptTarget.ID)
		check(t, err)
		summaryMsg, err := d.GetThreadMessageSummary(coord.ID, corruptTarget.ID)
		check(t, err)
		equal(t, summaryMsg.Content, "Legacy text")
		equal(t, summaryMsg.AuthorLabel, "Legacy Bot")
		if !reflect.DeepEqual(summaryMsg.ReplyTo, refWithBlock) {
			t.Fatalf("GetThreadMessageSummary ReplyTo = %+v, want %+v", summaryMsg.ReplyTo, refWithBlock)
		}
	})

	t.Run("upgrades pre-19 database without reply_to_json columns", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "v18.db")
		d, err := Open(path, "")
		check(t, err)
		p, coord := createProject(t, d)
		legacyMsg, err := d.CreateMessage(model.Message{
			ThreadID: coord.ID, Role: "assistant", AuthorLabel: "Assistant", Content: "Pre-19 message",
		}, nil)
		check(t, err)
		legacyQueue, err := d.EnqueueQueuedTurn(model.QueuedTurn{
			ProjectID: p.ID, ThreadID: coord.ID, SenderRole: "user", Content: "Pre-19 queued",
		})
		check(t, err)

		// Simulate a version-18 database before Migration 19 existed.
		_, err = d.conn.Exec(`
			ALTER TABLE messages DROP COLUMN reply_to_json;
			ALTER TABLE queued_turns DROP COLUMN reply_to_json;
			DELETE FROM schema_migrations WHERE version = 19;
		`)
		check(t, err)
		check(t, d.Close())

		// Reopen to trigger Migration 19 upgrade, then reopen again for idempotency.
		for run := range 2 {
			upgraded, err := Open(path, "")
			check(t, err)
			msg, err := upgraded.GetThreadMessage(coord.ID, legacyMsg.ID)
			check(t, err)
			equal(t, msg.Content, "Pre-19 message")
			if msg.ReplyTo != nil {
				t.Fatalf("run %d: expected nil ReplyTo on pre-19 message, got %+v", run, msg.ReplyTo)
			}
			q, err := upgraded.GetQueuedTurn(coord.ID, legacyQueue.ID)
			check(t, err)
			equal(t, q.Content, "Pre-19 queued")
			if q.ReplyTo != nil {
				t.Fatalf("run %d: expected nil ReplyTo on pre-19 queued turn, got %+v", run, q.ReplyTo)
			}
			if run == 0 {
				ref := &model.ReplyRef{MessageID: legacyMsg.ID, BlockIndex: pointer(2), Excerpt: "Pre-19", AuthorLabel: "Assistant"}
				_, err := upgraded.CreateMessage(model.Message{
					ThreadID: coord.ID, Role: "user", Content: "Post-19 reply", ReplyTo: ref,
				}, nil)
				check(t, err)
			} else {
				rows, err := upgraded.ListMessagesSummary(coord.ID, 10)
				check(t, err)
				equal(t, len(rows), 2)
				if rows[1].ReplyTo == nil || rows[1].ReplyTo.MessageID != legacyMsg.ID || rows[1].ReplyTo.BlockIndex == nil || *rows[1].ReplyTo.BlockIndex != 2 {
					t.Fatalf("post-19 reply lost across reopen: %+v", rows[1].ReplyTo)
				}
			}
			check(t, upgraded.Close())
		}
	})
}

func TestMigration20ProjectThemeColor(t *testing.T) {
	t.Run("fresh database persists, updates, preserves, and resets project theme_color", func(t *testing.T) {
		d := openTestDB(t)

		var hasCol, hasV20 bool
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT name FROM pragma_table_info('projects') WHERE name='theme_color')").Scan(&hasCol))
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=20)").Scan(&hasV20))
		equal(t, hasCol, true)
		equal(t, hasV20, true)

		pAuto, _ := createProject(t, d)
		equal(t, pAuto.ThemeColor, "")

		pColored, _, err := d.CreateProject(model.Project{
			Name:          "Colored",
			WorkspacePath: t.TempDir(),
			ThemeColor:    "  PINE ",
		})
		check(t, err)
		equal(t, pColored.ThemeColor, "pine")

		fetched, err := d.GetProject(pColored.ID)
		check(t, err)
		equal(t, fetched.ThemeColor, "pine")

		listed, err := d.ListProjects()
		check(t, err)
		equal(t, len(listed), 2)
		equal(t, listed[0].ThemeColor, "")
		equal(t, listed[1].ThemeColor, "pine")

		// Update to another preset.
		updated, err := d.UpdateProject(pAuto.ID, model.ProjectPatch{ThemeColor: pointer("  Blue ")})
		check(t, err)
		equal(t, updated.ThemeColor, "blue")

		// Omitting ThemeColor (nil) leaves existing value intact.
		preserved, err := d.UpdateProject(pAuto.ID, model.ProjectPatch{Description: pointer("keep color")})
		check(t, err)
		equal(t, preserved.ThemeColor, "blue")
		equal(t, preserved.Description, "keep color")

		// Explicit empty string resets back to Auto ("").
		reset, err := d.UpdateProject(pAuto.ID, model.ProjectPatch{ThemeColor: pointer("")})
		check(t, err)
		equal(t, reset.ThemeColor, "")
		reloaded, err := d.GetProject(pAuto.ID)
		check(t, err)
		equal(t, reloaded.ThemeColor, "")
	})

	t.Run("upgrades v19 database without theme_color column idempotently", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "v19.db")
		d, err := Open(path, "")
		check(t, err)
		p, _ := createProject(t, d)

		// Simulate a version-19 database before Migration 20 existed.
		_, err = d.conn.Exec(`
			ALTER TABLE projects DROP COLUMN theme_color;
			DELETE FROM schema_migrations WHERE version = 20;
		`)
		check(t, err)
		check(t, d.Close())

		// Reopen to trigger Migration 20, set a color, reopen again for idempotency, then reset to "".
		for run := range 3 {
			upgraded, err := Open(path, "")
			check(t, err)
			got, err := upgraded.GetProject(p.ID)
			check(t, err)
			switch run {
			case 0:
				equal(t, got.ThemeColor, "")
				var hasV20 bool
				check(t, upgraded.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=20)").Scan(&hasV20))
				equal(t, hasV20, true)
				updated, err := upgraded.UpdateProject(p.ID, model.ProjectPatch{ThemeColor: pointer("teal")})
				check(t, err)
				equal(t, updated.ThemeColor, "teal")
			case 1:
				equal(t, got.ThemeColor, "teal")
				reset, err := upgraded.UpdateProject(p.ID, model.ProjectPatch{ThemeColor: pointer("")})
				check(t, err)
				equal(t, reset.ThemeColor, "")
			case 2:
				equal(t, got.ThemeColor, "")
			}
			check(t, upgraded.Close())
		}
	})
}

func TestMigration21CoordinatorRunningMode(t *testing.T) {
	t.Run("fresh database defaults to steer, persists queue, and preserves value across partial updates", func(t *testing.T) {
		d := openTestDB(t)

		var hasCol, hasV21 bool
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT name FROM pragma_table_info('projects') WHERE name='coordinator_running_mode')").Scan(&hasCol))
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=21)").Scan(&hasV21))
		equal(t, hasCol, true)
		equal(t, hasV21, true)

		pDefault, _ := createProject(t, d)
		equal(t, pDefault.CoordinatorRunningMode, model.CoordinatorRunningModeSteer)

		pQueue, _, err := d.CreateProject(model.Project{
			Name:                   "Queue Project",
			WorkspacePath:          t.TempDir(),
			CoordinatorRunningMode: model.CoordinatorRunningModeQueue,
		})
		check(t, err)
		equal(t, pQueue.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)

		fetched, err := d.GetProject(pQueue.ID)
		check(t, err)
		equal(t, fetched.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)

		listed, err := d.ListProjects()
		check(t, err)
		equal(t, len(listed), 2)
		equal(t, listed[0].CoordinatorRunningMode, model.CoordinatorRunningModeSteer)
		equal(t, listed[1].CoordinatorRunningMode, model.CoordinatorRunningModeQueue)

		// Update default project to queue.
		updated, err := d.UpdateProject(pDefault.ID, model.ProjectPatch{
			CoordinatorRunningMode: pointer(model.CoordinatorRunningModeQueue),
		})
		check(t, err)
		equal(t, updated.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)

		// Partial update omitting CoordinatorRunningMode preserves queue.
		preserved, err := d.UpdateProject(pDefault.ID, model.ProjectPatch{Description: pointer("keep queue")})
		check(t, err)
		equal(t, preserved.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)
		equal(t, preserved.Description, "keep queue")

		// Switch back to steer.
		backToSteer, err := d.UpdateProject(pDefault.ID, model.ProjectPatch{
			CoordinatorRunningMode: pointer(model.CoordinatorRunningModeSteer),
		})
		check(t, err)
		equal(t, backToSteer.CoordinatorRunningMode, model.CoordinatorRunningModeSteer)
	})

	t.Run("upgrades v20 database without coordinator_running_mode column idempotently", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "v20.db")
		d, err := Open(path, "")
		check(t, err)
		p, _ := createProject(t, d)

		// Simulate a version-20 database before Migration 21 existed.
		_, err = d.conn.Exec(`
			ALTER TABLE projects DROP COLUMN coordinator_running_mode;
			DELETE FROM schema_migrations WHERE version = 21;
		`)
		check(t, err)
		check(t, d.Close())

		for run := range 3 {
			upgraded, err := Open(path, "")
			check(t, err)
			got, err := upgraded.GetProject(p.ID)
			check(t, err)
			switch run {
			case 0:
				equal(t, got.CoordinatorRunningMode, model.CoordinatorRunningModeSteer)
				var hasV21 bool
				check(t, upgraded.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=21)").Scan(&hasV21))
				equal(t, hasV21, true)
				updated, err := upgraded.UpdateProject(p.ID, model.ProjectPatch{
					CoordinatorRunningMode: pointer(model.CoordinatorRunningModeQueue),
				})
				check(t, err)
				equal(t, updated.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)
			case 1:
				equal(t, got.CoordinatorRunningMode, model.CoordinatorRunningModeQueue)
				back, err := upgraded.UpdateProject(p.ID, model.ProjectPatch{
					CoordinatorRunningMode: pointer(model.CoordinatorRunningModeSteer),
				})
				check(t, err)
				equal(t, back.CoordinatorRunningMode, model.CoordinatorRunningModeSteer)
			case 2:
				equal(t, got.CoordinatorRunningMode, model.CoordinatorRunningModeSteer)
			}
			check(t, upgraded.Close())
		}
	})
}

func TestMigration22QueuedTurnEffortColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migration22.db")
	d, err := Open(path, "")
	check(t, err)
	var hasV22 bool
	check(t, d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=22)").Scan(&hasV22))
	equal(t, hasV22, true)
	p, coord := createProject(t, d)

	queued, err := d.EnqueueQueuedTurn(model.QueuedTurn{
		ProjectID: p.ID,
		ThreadID:  coord.ID,
		Content:   "Run with codex xhigh",
		Driver:    "codex",
		Model:     "gpt-5.4",
		Effort:    "xhigh",
		EffortSet: true,
		Mode:      "queue",
	})
	check(t, err)
	equal(t, queued.Effort, "xhigh")
	equal(t, queued.EffortSet, true)
	check(t, d.Close())

	reopened, err := Open(path, "")
	check(t, err)
	defer reopened.Close()
	items, err := reopened.ListQueuedTurns(coord.ID)
	check(t, err)
	equal(t, len(items), 1)
	equal(t, items[0].Driver, "codex")
	equal(t, items[0].Effort, "xhigh")
	equal(t, items[0].EffortSet, true)
}

func TestMigration23MessageWorkTraceAndWorkedMS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migration23.db")
	d, err := Open(path, "")
	check(t, err)
	var hasV23 bool
	check(t, d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=23)").Scan(&hasV23))
	equal(t, hasV23, true)
	_, coord := createProject(t, d)

	trace := []model.WorkTraceItem{
		{ID: "r1", Kind: "thinking", Text: "Checking host status"},
		{ID: "c1", Kind: "commentary", Text: "Checking port 443 now."},
		{Kind: "tool", ToolID: "t1", ToolName: "run_command"},
	}
	tools := []model.ToolCall{{ID: "t1", Name: "run_command", Parameters: map[string]any{"command": "curl"}, Output: "200 OK", Status: "done"}}
	created, err := d.CreateMessage(model.Message{
		ThreadID: coord.ID, Role: "assistant", AuthorLabel: "codex:gpt-5.4",
		Content: "Service recovered.", ToolCalls: tools, WorkTrace: trace, WorkedMS: 71_000, Status: "done",
	}, nil)
	check(t, err)
	equal(t, created.WorkedMS, int64(71_000))
	if !reflect.DeepEqual(created.WorkTrace, trace) {
		t.Fatalf("created WorkTrace = %+v, want %+v", created.WorkTrace, trace)
	}

	// Summary projection omits heavy tool_calls but preserves lightweight work_trace and worked_ms.
	summaryMsgs, err := d.ListMessagesSummary(coord.ID, 10)
	check(t, err)
	equal(t, len(summaryMsgs), 1)
	equal(t, summaryMsgs[0].ToolCallsOmitted, true)
	equal(t, summaryMsgs[0].WorkedMS, int64(71_000))
	if !reflect.DeepEqual(summaryMsgs[0].WorkTrace, trace) {
		t.Fatalf("summary WorkTrace = %+v, want %+v", summaryMsgs[0].WorkTrace, trace)
	}

	// Simulate pre-Migration 23 schema and verify upgrade is idempotent.
	_, err = d.conn.Exec(`
		ALTER TABLE messages DROP COLUMN work_trace_json;
		ALTER TABLE messages DROP COLUMN worked_ms;
		DELETE FROM schema_migrations WHERE version = 23;
	`)
	check(t, err)
	check(t, d.Close())

	reopened, err := Open(path, "")
	check(t, err)
	defer reopened.Close()
	legacy, err := reopened.GetThreadMessage(coord.ID, created.ID)
	check(t, err)
	equal(t, len(legacy.WorkTrace), 0)
	equal(t, legacy.WorkedMS, int64(0))

	worked := int64(18_500)
	check(t, reopened.UpdateMessage(created.ID, model.MessagePatch{WorkTrace: &trace, WorkedMS: &worked}))
	updated, err := reopened.GetThreadMessage(coord.ID, created.ID)
	check(t, err)
	equal(t, updated.WorkedMS, int64(18_500))
	if !reflect.DeepEqual(updated.WorkTrace, trace) {
		t.Fatalf("updated WorkTrace = %+v, want %+v", updated.WorkTrace, trace)
	}
}

func TestMigration24ProjectEffortColumns(t *testing.T) {
	t.Run("fresh db defaults, normalization, coordinator init, and partial updates", func(t *testing.T) {
		d := openTestDB(t)
		var hasV24 bool
		check(t, d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=24)").Scan(&hasV24))
		equal(t, hasV24, true)

		pDefault, coordDefault := createProject(t, d)
		equal(t, pDefault.CoordinatorDriver, "claude")
		equal(t, pDefault.CoordinatorModel, "")
		equal(t, pDefault.WorkerDriver, "claude")
		equal(t, pDefault.WorkerModel, "")
		equal(t, coordDefault.Driver, "claude")
		equal(t, coordDefault.Model, "")
		equal(t, pDefault.CoordinatorEffort, "")
		equal(t, pDefault.WorkerEffort, "")
		equal(t, coordDefault.Effort, "")

		pEffort, coordEffort, err := d.CreateProject(model.Project{
			Name:              "Effort Project",
			WorkspacePath:     t.TempDir(),
			CoordinatorDriver: "codex",
			CoordinatorModel:  "gpt-5.4",
			CoordinatorEffort: "  HIGH ",
			WorkerDriver:      "claude",
			WorkerModel:       "opus",
			WorkerEffort:      " XHigh ",
		})
		check(t, err)
		equal(t, pEffort.CoordinatorEffort, "high")
		equal(t, pEffort.WorkerEffort, "xhigh")
		equal(t, coordEffort.Effort, "high")

		fetched, err := d.GetProject(pEffort.ID)
		check(t, err)
		equal(t, fetched.CoordinatorEffort, "high")
		equal(t, fetched.WorkerEffort, "xhigh")

		fetchedCoord, err := d.GetCoordinatorThread(pEffort.ID)
		check(t, err)
		equal(t, fetchedCoord.Effort, "high")

		listed, err := d.ListProjects()
		check(t, err)
		equal(t, len(listed), 2)
		equal(t, listed[0].CoordinatorEffort, "")
		equal(t, listed[0].WorkerEffort, "")
		equal(t, listed[1].CoordinatorEffort, "high")
		equal(t, listed[1].WorkerEffort, "xhigh")

		// Update both efforts (normalized).
		updated, err := d.UpdateProject(pDefault.ID, model.ProjectPatch{
			CoordinatorEffort: pointer("  Medium "),
			WorkerEffort:      pointer(" LOW "),
		})
		check(t, err)
		equal(t, updated.CoordinatorEffort, "medium")
		equal(t, updated.WorkerEffort, "low")

		// Omitting effort fields preserves existing values.
		preserved, err := d.UpdateProject(pDefault.ID, model.ProjectPatch{Description: pointer("keep efforts")})
		check(t, err)
		equal(t, preserved.CoordinatorEffort, "medium")
		equal(t, preserved.WorkerEffort, "low")

		// Explicit empty strings reset efforts back to "".
		reset, err := d.UpdateProject(pDefault.ID, model.ProjectPatch{
			CoordinatorEffort: pointer(""),
			WorkerEffort:      pointer(""),
		})
		check(t, err)
		equal(t, reset.CoordinatorEffort, "")
		equal(t, reset.WorkerEffort, "")
	})

	t.Run("upgrade from pre-migration-24 schema is idempotent", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "migration24.db")
		d, err := Open(path, "")
		check(t, err)
		p, _ := createProject(t, d)

		_, err = d.conn.Exec(`
			ALTER TABLE projects DROP COLUMN coordinator_effort;
			ALTER TABLE projects DROP COLUMN worker_effort;
			DELETE FROM schema_migrations WHERE version = 24;
		`)
		check(t, err)
		check(t, d.Close())

		for run := range 3 {
			upgraded, err := Open(path, "")
			check(t, err)
			got, err := upgraded.GetProject(p.ID)
			check(t, err)
			switch run {
			case 0:
				equal(t, got.CoordinatorEffort, "")
				equal(t, got.WorkerEffort, "")
				var hasV24 bool
				check(t, upgraded.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=24)").Scan(&hasV24))
				equal(t, hasV24, true)
				updated, err := upgraded.UpdateProject(p.ID, model.ProjectPatch{
					CoordinatorEffort: pointer("high"),
					WorkerEffort:      pointer("medium"),
				})
				check(t, err)
				equal(t, updated.CoordinatorEffort, "high")
				equal(t, updated.WorkerEffort, "medium")
			case 1:
				equal(t, got.CoordinatorEffort, "high")
				equal(t, got.WorkerEffort, "medium")
				reset, err := upgraded.UpdateProject(p.ID, model.ProjectPatch{
					CoordinatorEffort: pointer(""),
					WorkerEffort:      pointer(""),
				})
				check(t, err)
				equal(t, reset.CoordinatorEffort, "")
				equal(t, reset.WorkerEffort, "")
			case 2:
				equal(t, got.CoordinatorEffort, "")
				equal(t, got.WorkerEffort, "")
			}
			var integrity string
			check(t, upgraded.conn.QueryRow("PRAGMA integrity_check").Scan(&integrity))
			equal(t, integrity, "ok")
			rows, err := upgraded.conn.Query("PRAGMA foreign_key_check")
			check(t, err)
			fkViolations := 0
			for rows.Next() {
				fkViolations++
			}
			rows.Close()
			equal(t, fkViolations, 0)
			check(t, upgraded.Close())
		}
	})
}

func TestListMessagesAfterSequence(t *testing.T) {
	d := openTestDB(t)
	project, coord := createProject(t, d)
	other, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Other thread"})
	check(t, err)
	create := func(threadID string) *model.Message {
		t.Helper()
		msg, err := d.CreateMessage(model.Message{ThreadID: threadID, Role: "assistant",
			ToolCalls: []model.ToolCall{{Name: "inspect", Output: "sample"}}}, nil)
		check(t, err)
		return msg
	}
	first, foreign, last := create(coord.ID), create(other.ID), create(coord.ID)
	_, err = d.conn.Exec("UPDATE messages SET created_at='2000-01-01' WHERE id=?", last.ID)
	check(t, err)
	if first.Sequence <= 0 || first.Sequence >= foreign.Sequence || foreign.Sequence >= last.Sequence {
		t.Fatal("non-increasing sequence")
	}
	rows, more, err := d.ListMessagesAfter(coord.ID, 0, 1, false)
	check(t, err)
	if !more || len(rows) != 1 || rows[0].Sequence != first.Sequence || len(rows[0].ToolCalls) != 0 || rows[0].ToolCallsCount != 1 {
		t.Fatalf("summary page: %+v, more=%v", rows, more)
	}
	seq, err := d.GetThreadMessageSequence(coord.ID, first.ID)
	check(t, err)
	equal(t, seq, first.Sequence)
	if _, err := d.GetThreadMessageSequence(coord.ID, foreign.ID); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("foreign ID: %v", err)
	}
	rows, more, err = d.ListMessagesAfter(coord.ID, seq, 1, true)
	check(t, err)
	if more || len(rows) != 1 || rows[0].Sequence != last.Sequence || len(rows[0].ToolCalls) != 1 {
		t.Fatalf("full page: %+v, more=%v", rows, more)
	}
}

func TestListMessagesBeforePagination(t *testing.T) {
	d := openTestDB(t)
	project, coord := createProject(t, d)
	other, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Other thread"})
	check(t, err)
	otherMsg, err := d.CreateMessage(model.Message{ThreadID: other.ID, Role: "user", Content: "other"}, nil)
	check(t, err)

	var ids []string
	for i := range 10 {
		tools := []model.ToolCall{}
		if i == 2 {
			tools = []model.ToolCall{{Name: "read_file", Output: "heavy output"}}
		}
		m, err := d.CreateMessage(model.Message{
			ThreadID:  coord.ID,
			Role:      "assistant",
			Content:   fmt.Sprintf("msg-%02d", i),
			ToolCalls: tools,
		}, nil)
		check(t, err)
		ids = append(ids, m.ID)
	}
	// Force identical timestamps on a middle slice to exercise (created_at, rowid) tie-breaking.
	const sameTS = "2026-11-29T10:00:00Z"
	for _, idx := range []int{3, 4, 5, 6} {
		_, err := d.conn.Exec(`UPDATE messages SET created_at=? WHERE id=?`, sameTS, ids[idx])
		check(t, err)
	}
	for _, idx := range []int{0, 1, 2} {
		_, err := d.conn.Exec(`UPDATE messages SET created_at=? WHERE id=?`, "2026-11-29T09:59:00Z", ids[idx])
		check(t, err)
	}
	for _, idx := range []int{7, 8, 9} {
		_, err := d.conn.Exec(`UPDATE messages SET created_at=? WHERE id=?`, "2026-11-29T10:01:00Z", ids[idx])
		check(t, err)
	}

	// Page backwards from ids[7] in chunks of 3 (asking limit=4 to detect has_more).
	page1, err := d.ListMessagesBefore(coord.ID, ids[7], 3, false)
	check(t, err)
	equal(t, len(page1), 3)
	equal(t, slices.Equal([]string{page1[0].ID, page1[1].ID, page1[2].ID}, []string{ids[4], ids[5], ids[6]}), true)

	// Next page before ids[4] crosses timestamp boundary and checks summary tool projection on ids[2].
	page2, err := d.ListMessagesBefore(coord.ID, ids[4], 3, false)
	check(t, err)
	equal(t, len(page2), 3)
	equal(t, slices.Equal([]string{page2[0].ID, page2[1].ID, page2[2].ID}, []string{ids[1], ids[2], ids[3]}), true)
	equal(t, page2[1].ToolCallsCount, 1)
	equal(t, page2[1].ToolCallsOmitted, true)
	equal(t, len(page2[1].ToolCalls), 0)

	// Full tool-call projection returns the full output.
	page2Full, err := d.ListMessagesBefore(coord.ID, ids[4], 3, true)
	check(t, err)
	equal(t, len(page2Full[1].ToolCalls), 1)
	equal(t, page2Full[1].ToolCalls[0].Output, "heavy output")

	// Final page before ids[1] returns only ids[0].
	page3, err := d.ListMessagesBefore(coord.ID, ids[1], 3, false)
	check(t, err)
	equal(t, len(page3), 1)
	equal(t, page3[0].ID, ids[0])

	// Before the oldest message returns an empty non-error slice.
	empty, err := d.ListMessagesBefore(coord.ID, ids[0], 3, false)
	check(t, err)
	equal(t, len(empty), 0)

	// Unknown cursor or cursor from another thread returns ErrMessageNotFound.
	for _, bad := range []string{"msg_missing", otherMsg.ID} {
		_, err := d.ListMessagesBefore(coord.ID, bad, 3, false)
		equal(t, errors.Is(err, ErrMessageNotFound), true)
	}
}

func TestProjectUnreadCount(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	_, other := createProject(t, d)
	check(t, d.IncrementUnread(other.ID))
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID})
	check(t, err)
	assertCount := func(want int) {
		t.Helper()
		got, err := d.GetProject(p.ID)
		check(t, err)
		equal(t, got.UnreadCount, want)
		list, err := d.ListProjects()
		check(t, err)
		for _, item := range list {
			if item.ID == p.ID {
				equal(t, item.UnreadCount, want)
				return
			}
		}
		t.Fatal("project missing from list")
	}
	assertCount(0)
	for _, id := range []string{c.ID, w.ID, w.ID} {
		_, err := d.CreateMessage(model.Message{ThreadID: id, Role: "assistant", Status: "done"}, nil)
		check(t, err)
		check(t, d.IncrementUnread(id))
	}
	assertCount(1)
	_, err = d.MarkThreadRead(w.ID, nil, false)
	check(t, err)
	assertCount(1)
	_, err = d.MarkThreadRead(w.ID, pointer(""), true)
	check(t, err)
	assertCount(1)
	_, err = d.UpdateThread(w.ID, model.ThreadPatch{Status: pointer("resolved")})
	check(t, err)
	assertCount(1)
	_, err = d.UpdateThread(w.ID, model.ThreadPatch{Status: pointer("idle")})
	check(t, err)
	assertCount(1)
	worker, err := d.GetThread(w.ID)
	check(t, err)
	equal(t, worker.UnreadCount, 2)
	_, err = d.MarkThreadRead(c.ID, nil, false)
	check(t, err)
	assertCount(0)
	peer, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "coordinator"})
	check(t, err)
	check(t, d.IncrementUnread(peer.ID))
	assertCount(1)
	_, err = d.UpdateThread(peer.ID, model.ThreadPatch{Status: pointer("resolved")})
	check(t, err)
	assertCount(0)
	_, err = d.DeleteThread(w.ID)
	check(t, err)
	assertCount(0)
}

func TestPatchMemory(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	other, _ := createProject(t, d)
	original, err := d.UpsertMemory(p.ID, "status", "release", "Searchable details", c.ID, model.MemoryPatch{})
	check(t, err)
	pin := model.MemoryPatch{Pinned: pointer(true)}
	for _, patch := range []model.MemoryPatch{{}, {SupersededBy: pointer(" " + original.ID + " ")}} {
		if _, err = d.PatchMemory(p.ID, original.ID, patch, ""); err == nil {
			t.Fatal("accepted invalid patch")
		}
	}
	for _, key := range [][2]string{{other.ID, original.ID}, {p.ID, "absent"}} {
		_, err = d.PatchMemory(key[0], key[1], pin, "stale")
		equal(t, err, model.ErrMemoryNotFound)
	}
	// Two competing writes with the same version must have a single winner.
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := d.PatchMemory(p.ID, original.ID, pin, original.UpdatedAt)
			results <- err
		}()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	check(t, first)
	equal(t, second, model.ErrMemoryConflict)
	saved, err := d.PatchMemory(p.ID, original.ID, model.MemoryPatch{SupersededBy: pointer(" next ")}, "")
	check(t, err)
	want := *original
	want.Pinned, want.SupersededBy, want.UpdatedAt = true, "next", saved.UpdatedAt
	equal(t, *saved, want)
	_, err = d.PatchMemory(p.ID, original.ID, model.MemoryPatch{Pinned: pointer(false)}, original.UpdatedAt)
	equal(t, err, model.ErrMemoryConflict)
	hits, err := d.SearchMemory(p.ID, "Searchable", 1)
	check(t, err)
	equal(t, len(hits), 1)
	equal(t, hits[0].Pinned, true)
	equal(t, hits[0].SupersededBy, "next")
	restored, err := d.PatchMemory(p.ID, original.ID, model.MemoryPatch{Pinned: pointer(false), SupersededBy: pointer("")}, saved.UpdatedAt)
	check(t, err)
	if restored.UpdatedAt <= saved.UpdatedAt {
		t.Fatal("version did not advance")
	}
	original.UpdatedAt = restored.UpdatedAt
	equal(t, *restored, *original)
}
