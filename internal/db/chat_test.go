package db

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeChatMigration(t *testing.T, d *Database) {
	removeExecPolicyMigration(t, d)
	t.Helper()
	_, err := d.conn.Exec(`DROP TRIGGER chat_project_fixed; DROP TRIGGER chat_project_delete;
 DROP TRIGGER chat_project_replace; DROP TRIGGER chat_thread_insert; DROP TRIGGER chat_thread_update;
 DROP INDEX projects_single_chat; DROP INDEX threads_chat_sidebar;
 DELETE FROM projects WHERE kind='chat';
 ALTER TABLE projects DROP COLUMN kind;
 ALTER TABLE threads DROP COLUMN chat_web_search;
 ALTER TABLE threads DROP COLUMN pinned_at;
 DELETE FROM schema_migrations WHERE version=55`)
	check(t, err)
}

func TestChatMigration(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	for range 2 {
		var name, path, at string
		check(t, d.conn.QueryRow("SELECT name,workspace_path,created_at FROM projects WHERE id=? AND kind='chat'", model.ChatProjectID).Scan(&name, &path, &at))
		equal(t, name, "Chat")
		equal(t, path, "")
		_, err := time.Parse(time.RFC3339Nano, at)
		check(t, err)
		chat, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
		check(t, err)
		for _, q := range []string{
			"DELETE FROM projects WHERE kind='chat'",
			"UPDATE projects SET kind='workspace' WHERE kind='chat'",
			"UPDATE threads SET role='chat' WHERE id='" + c.ID + "'",
			"UPDATE threads SET project_id='" + p.ID + "' WHERE id='" + chat.ID + "'",
			"UPDATE threads SET chat_web_search=2 WHERE id='" + chat.ID + "'",
			"INSERT INTO threads(id,project_id,title,workdir,created_at,updated_at) VALUES('bad','prj_system_chat','','','','')",
		} {
			if _, err := d.conn.Exec(q); err == nil {
				t.Fatal(q)
			}
		}
		removeChatMigration(t, d)
		check(t, d.migrate())
		check(t, d.migrate())
	}
	removeChatMigration(t, d)
	_, err := d.conn.Exec("INSERT INTO projects(id,name,workspace_path,created_at,updated_at) VALUES(?,'reserved','','','')", model.ChatProjectID)
	check(t, err)
	if err = d.migrate(); err == nil || !strings.Contains(err.Error(), "reserved project ID") {
		t.Fatal(err)
	}
}

func TestChatBoundaries(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	t.Setenv("TERRACE_SVP_THREAD", c.ID)
	chat, err := d.CreateChatThread(model.ChatThread{Driver: "codex", Title: "uniquechat"})
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "sharedneedle"}, nil)
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: chat.ID, Role: "assistant", Content: "sharedneedle uniquechat 中文内容", Usage: map[string]any{"input_tokens": 43}}, nil)
	check(t, err)
	chat.Status = "running"
	chat, err = d.UpdateChatThread(*chat)
	check(t, err)
	ctx := t.Context()
	absent := func(v any, e error) {
		t.Helper()
		check(t, e)
		b, e := json.Marshal(v)
		check(t, e)
		if strings.Contains(string(b), chat.ID) || strings.Contains(string(b), "uniquechat") || strings.Contains(string(b), model.ChatProjectID) {
			t.Fatal(string(b))
		}
	}
	absent(d.ListProjects())
	absent(d.ListThreads(model.ChatProjectID))
	absent(d.ListRecentThreads("", true, 10))
	absent(d.TasksOverview(20, []string{chat.ID}))
	absent(d.SVPSnapshot(ctx, c.ID, "", "", 24))
	absent(d.SVPSnapshot(ctx, c.ID, model.ChatProjectID, chat.ID, 24))
	absent(d.ListPeerProjects(""))
	absent(d.HygieneProjectIDs(ctx, ""))
	absent(d.GuardIncidents())
	absent(d.ListOpenNotifications())
	absent(d.SearchMessages(model.ChatProjectID, "uniquechat", true, 10))
	if _, err := d.ListCoordinatorDirectoryWithOptions(model.ChatProjectID, true); err == nil {
		t.Fatal("chat directory")
	}
	if _, err := d.SetProjectMuted("fixture", model.ChatProjectID, true); err != ErrNotifyProjectNotFound {
		t.Fatal(err)
	}
	if _, err := d.SendPeerMessage(model.Thread{ID: chat.ID, ProjectID: model.ChatProjectID, Role: "chat"}, model.PeerSend{}); err == nil {
		t.Fatal("peer send from chat")
	}
	absent(d.UpdateAllProjectsApprovalMode(p.ApprovalMode))
	absent(d.SearchGlobal("uniquechat", "", true, 20))
	absent(d.SearchGlobal("文内", "", true, 20))
	if x, e := d.GetThread(chat.ID); e != nil || x != nil {
		t.Fatal(x, e)
	}
	if x, e := d.GetProject(model.ChatProjectID); e != nil || x != nil {
		t.Fatal(x, e)
	}
	if _, e := d.ReorderProjects([]string{model.ChatProjectID}); e == nil {
		t.Fatal("reordered chat")
	}
	if _, e := d.CreateChannelBinding(model.ChannelBinding{ProjectID: model.ChatProjectID, ThreadID: chat.ID, AdapterID: "a", ConversationID: "b", ConversationKind: "direct"}, false); e == nil {
		t.Fatal("bound chat")
	}
	if _, e := d.CreateFederationLink(model.FederationLink{ThreadID: chat.ID, ProjectID: model.ChatProjectID, LocalAlias: "a", RemoteAlias: "b"}); e == nil {
		t.Fatal("federated chat")
	}
	if _, e := d.SaveSchedule(model.ChatProjectID, "", 0, model.ScheduleConfig{}, time.Now()); e == nil {
		t.Fatal("scheduled chat")
	}
	if _, e := d.CreateProjectTask(model.ProjectTask{ProjectID: model.ChatProjectID, OwnerThreadID: chat.ID}); e == nil {
		t.Fatal("chat task")
	}
	if _, e := d.CompactBoundary(model.Thread{ID: chat.ID, ProjectID: model.ChatProjectID}, nil); e == nil {
		t.Fatal("workspace compact")
	}
	for _, scope := range []string{"workspace", "chat", "all"} {
		r, e := d.SearchGlobalScope("sharedneedle", "", true, 1, scope)
		check(t, e)
		equal(t, len(r.Messages), 1)
		if scope != "all" {
			equal(t, r.Messages[0].Scope, scope)
		}
	}
	r, e := d.SearchChatThreads("文内", 2)
	check(t, e)
	equal(t, len(r.Messages), 1)
	equal(t, r.Messages[0].ProjectID, "")
	ledger, e := d.UsageLedger(ctx, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	check(t, e)
	equal(t, int(ledger.Totals.InputTokens), 43)
	equal(t, ledger.ByProject[0].Kind, "chat")
	equal(t, ledger.ByProject[0].ProjectID, "")
}

func TestChatClaimAtomic(t *testing.T) {
	d := openTestDB(t)
	a, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
	check(t, err)
	b, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
	check(t, err)
	file, err := d.AddAttachment(model.Attachment{ProjectID: model.ChatProjectID, ThreadID: a.ID, Filename: "a.txt", ExtractedText: "body"})
	check(t, err)
	q := model.QueuedTurn{ProjectID: model.ChatProjectID, ThreadID: b.ID, AttachmentIDs: []string{file.ID}, Content: "test"}
	if _, err := d.EnqueueQueuedTurn(q); err == nil {
		t.Fatal("queued another chat's attachment")
	}
	q.ThreadID = a.ID
	saved, err := d.EnqueueQueuedTurn(q)
	check(t, err)
	input := model.Message{ID: saved.ID, ThreadID: a.ID, Role: "user", Content: q.Content, Attachments: saved.Attachments}
	_, err = d.conn.Exec("UPDATE attachments SET thread_id=? WHERE id=?", b.ID, file.ID)
	check(t, err)
	if _, err := d.BeginChatTurn(*a, input, true); err == nil {
		t.Fatal("claimed attachment after ownership changed")
	}
	_, err = d.conn.Exec("UPDATE attachments SET thread_id=? WHERE id=?", a.ID, file.ID)
	check(t, err)
	_, err = d.conn.Exec(`CREATE TRIGGER reject_chat_assistant BEFORE INSERT ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(ABORT,'test'); END;`)
	check(t, err)
	if _, err := d.BeginChatTurn(*a, input, true); err == nil {
		t.Fatal("missing assistant failure")
	}
	current, err := d.GetChatThread(a.ID)
	check(t, err)
	equal(t, current.MessageCount, 0)
	equal(t, current.IsRunning, false)
	pending, err := d.PeekNextQueuedTurn(a.ID)
	check(t, err)
	equal(t, pending.ID, saved.ID)
}

func TestPromoteChatRollback(t *testing.T) {
	d := openTestDB(t)
	c, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
	check(t, err)
	_, err = d.conn.Exec("CREATE TRIGGER fail_promotion BEFORE DELETE ON threads WHEN OLD.role='chat' BEGIN SELECT RAISE(ABORT,'injected failure'); END")
	check(t, err)
	_, err = d.PromoteChat(c.ID, model.Project{ID: "proj_failed", Name: "Rollback", WorkspacePath: t.TempDir()}, model.LibraryItem{ContentText: "conversation"}, []model.Attachment{{Filename: "a.txt"}}, true)
	if err == nil {
		t.Fatal("expected rollback")
	}
	current, err := d.GetChatThread(c.ID)
	check(t, err)
	if current == nil {
		t.Fatal("source lost")
	}
	for _, q := range []string{"SELECT count(*) FROM projects WHERE id='proj_failed'", "SELECT count(*) FROM library_items WHERE project_id='proj_failed'", "SELECT count(*) FROM attachments WHERE project_id='proj_failed'", "SELECT count(*) FROM threads WHERE project_id='proj_failed'"} {
		var n int
		check(t, d.conn.QueryRow(q).Scan(&n))
		equal(t, n, 0)
	}
}

func TestPromoteChatBusy(t *testing.T) {
	d := openTestDB(t)
	c, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET status='running' WHERE id=?", c.ID)
	check(t, err)
	_, err = d.PromoteChat(c.ID, model.Project{}, model.LibraryItem{}, nil, false)
	if err != model.ErrChatBusy {
		t.Fatalf("promotion returned %v, want ErrChatBusy", err)
	}
}

func TestRecoverChatStreamingAndQueue(t *testing.T) {
	d := openTestDB(t)
	chat, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
	check(t, err)
	chat.RemoteSessionID = "stale"
	start, err := d.BeginChatTurn(*chat, model.Message{ThreadID: chat.ID, Role: "user", Content: "question"}, false)
	check(t, err)
	_, err = d.EnqueueChatTurn(model.QueuedTurn{ThreadID: chat.ID, ProjectID: model.ChatProjectID, Content: "pending"}, &start.Thread)
	check(t, err)
	check(t, d.ResetRunningThreadsOnBoot())
	saved, err := d.GetChatThread(chat.ID)
	check(t, err)
	equal(t, saved.Status, "idle")
	equal(t, saved.RemoteSessionID, "")
	m, err := d.GetThreadMessage(chat.ID, start.Assistant.ID)
	check(t, err)
	equal(t, m.Status, "interrupted")
	head, err := d.PeekChatTurn(chat.ID)
	check(t, err)
	equal(t, head.Driver, "codex")
	equal(t, head.Content, "pending")
}
