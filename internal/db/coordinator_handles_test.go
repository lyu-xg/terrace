package db

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeCoordinatorHandleMigration(t *testing.T, d *Database) {
	t.Helper()
	removeCoordinatorMessagingMigration(t, d)
	_, err := d.conn.Exec(`DROP TRIGGER retire_coordinator_handle; DROP TABLE coordinator_handles; ALTER TABLE threads DROP COLUMN channel_generated_title; DELETE FROM schema_migrations WHERE version=33`)
	check(t, err)
}

func TestCoordinatorHandleMigrationSequence(t *testing.T) {
	for _, versions := range [][]migration{{{version: 2}}, {{version: 1}, {version: 1}}, {{version: 1}, {version: 3}}} {
		if validateMigrations(versions) == nil {
			t.Fatalf("accepted invalid sequence %v", versions)
		}
	}
}

func TestCoordinatorHandleDirectoryAndTombstones(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	newThread := func(title string) *model.Thread {
		t.Helper()
		thread, err := d.CreateThread(model.Thread{Role: "coordinator", ProjectID: p.ID, Title: title})
		check(t, err)
		return thread
	}
	equal(t, c.Handle, "coordinator")
	a := newThread(" 版本 / Cafe\u0301 !!")
	b := newThread("版本 café")
	equal(t, a.Handle, "版本-café")
	equal(t, b.Handle, "版本-café-2")
	equal(t, newThread("+++").Handle, "coordinator-2")
	equal(t, newThread("PENDING THR Name").Handle, "coordinator-pending-thr-name")
	long := strings.Repeat("甲", 64)
	newThread(long)
	equal(t, utf8.RuneCountInString(newThread(long).Handle), 64)
	remote, desk, err := d.CreateProject(model.Project{Name: "版本-café", WorkspacePath: t.TempDir()})
	check(t, err)
	resolve := func(address, wantID, code string) {
		t.Helper()
		row, err := d.ResolveCoordinatorAddress(p.ID, address)
		if code != "" {
			var problem *model.AddressError
			if !errors.As(err, &problem) || problem.Code != code {
				t.Fatalf("%q: %v", address, err)
			}
			if code == "ambiguous_address" && len(problem.Candidates) < 2 {
				t.Fatalf("missing candidates: %v", problem)
			}
			return
		}
		check(t, err)
		equal(t, row.ThreadID, wantID)
	}
	resolve("版本-café", "", "ambiguous_address")
	resolve(p.ID+"/版本-Cafe\u0301", a.ID, "")
	resolve(remote.ID, desk.ID, "")
	resolve(a.ID, a.ID, "")
	resolve(p.Name, c.ID, "")
	resolve(p.ID+"//", "", "invalid_address")
	resolve("thr_absent", "", "not_found")
	_, _, err = d.CreateProject(model.Project{Name: p.Name, WorkspacePath: t.TempDir()})
	check(t, err)
	resolve(p.Name, "", "ambiguous_address")
	for _, bad := range []string{"", "a/b", "a_b", "a--b", "thr_abc", "proj_x", "Pending-Thr-a", strings.Repeat("q", 65), "a\n"} {
		_, err = d.UpdateThread(a.ID, model.ThreadPatch{Handle: &bad})
		if !errors.Is(err, model.ErrInvalidHandle) {
			t.Fatalf("accepted %q: %v", bad, err)
		}
	}
	_, err = d.UpdateThread(a.ID, model.ThreadPatch{Handle: &b.Handle})
	if !errors.Is(err, model.ErrHandleTaken) {
		t.Fatal(err)
	}
	fresh, err := d.UpdateThread(a.ID, model.ThreadPatch{Handle: pointer("  新地址  ")})
	check(t, err)
	equal(t, fresh.Handle, "新地址")
	resolve(p.ID+"/版本-café", "", "retired_handle")
	resolve("版本-café", "", "retired_handle")
	resolve("新地址", a.ID, "")
	_, err = d.UpdateThread(a.ID, model.ThreadPatch{Title: pointer("Later title"), Status: pointer("resolved")})
	check(t, err)
	dir, err := d.ListCoordinatorDirectoryWithOptions(p.ID, true)
	check(t, err)
	seenResolved := false
	for _, row := range dir.Coordinators {
		if row.ThreadID == a.ID {
			seenResolved = row.Status == "resolved" && row.Handle == "新地址" && !row.ChannelBound
		}
	}
	if !seenResolved {
		t.Fatal("missing resolved Coordinator in directory")
	}
	resolve("新地址", a.ID, "")
	_, err = d.DeleteThread(a.ID)
	check(t, err)
	resolve("新地址", "", "retired_handle")
	_, err = d.UpdateThread(b.ID, model.ThreadPatch{Handle: pointer("新地址")})
	if !errors.Is(err, model.ErrHandleTaken) {
		t.Fatal(err)
	}
	_, err = d.CreateThread(model.Thread{ProjectID: p.ID, Role: "worker", Handle: "desk"})
	if !errors.Is(err, model.ErrInvalidHandle) {
		t.Fatal(err)
	}
	worker, err := d.CreateThread(model.Thread{ProjectID: p.ID})
	check(t, err)
	resolve(worker.ID, "", "not_found")
	_, err = d.UpdateThread(worker.ID, model.ThreadPatch{Handle: pointer("worker")})
	if !errors.Is(err, model.ErrInvalidHandle) {
		t.Fatal(err)
	}
	_, err = d.DeleteProject(p.ID)
	check(t, err)
	var n int
	check(t, d.conn.QueryRow("SELECT COUNT(*) FROM coordinator_handles WHERE project_id=?", p.ID).Scan(&n))
	equal(t, n, 0)
}

func TestCoordinatorHandleBindingUpgradeAndBackfill(t *testing.T) {
	d, b, ev := channelFixture(t)
	get := func(id string) *model.Thread { t.Helper(); c, err := d.GetThread(id); check(t, err); return c }
	equal(t, get(b.ThreadID).Handle, "pending-thr-"+strings.TrimPrefix(b.ThreadID, "thr_"))
	send := func(topic, title string) string {
		t.Helper()
		ev.EventID = topic + title
		ev.ReplyToID = ev.EventID
		ev.MessageIDs = []string{ev.EventID}
		ev.Topic.RootID = topic
		ev.Conversation.Title = title
		r, err := d.AcceptChannelEvent("mock", ev, nil)
		check(t, err)
		return r.ThreadID
	}
	older := send("old", "")
	manual := send("manual", "")
	_, err := d.UpdateThread(manual, model.ThreadPatch{Handle: pointer("chosen")})
	check(t, err)
	newest := send("new", "Release Room")
	equal(t, get(b.ThreadID).Handle, "release-room")
	equal(t, get(older).Handle, "release-room-2")
	equal(t, get(newest).Handle, "release-room-3")
	equal(t, get(manual).Handle, "chosen")
	send("new", "A new name")
	equal(t, get(newest).Handle, "release-room-3")
	dir, err := d.ListCoordinatorDirectoryWithOptions(b.ProjectID, false)
	check(t, err)
	for _, row := range dir.Coordinators {
		if !row.ChannelBound {
			t.Fatal(row)
		}
	}

	removeCoordinatorHandleMigration(t, d)
	var seq int
	var schema, path string
	check(t, d.conn.QueryRow("PRAGMA database_list").Scan(&seq, &schema, &path))
	check(t, d.Close())
	for range 2 {
		reopened, err := Open(path, "")
		check(t, err)
		dir, err := reopened.ListCoordinatorDirectoryWithOptions(b.ProjectID, false)
		check(t, err)
		check(t, reopened.Close())
		equal(t, len(dir.Coordinators), 4)
		equal(t, dir.Coordinators[0].Handle, "a-new-name")
		for _, row := range dir.Coordinators {
			if !row.ChannelBound || !strings.HasPrefix(row.Handle, "a-new-name") {
				t.Fatal(row)
			}
		}
	}
}

func TestDirectoryLiteralProjectNamesAndLegacyIDs(t *testing.T) {
	d := openTestDB(t)
	create := func(id, name string) *model.Project {
		t.Helper()
		p, _, err := d.CreateProject(model.Project{ID: id, Name: name})
		check(t, err)
		return p
	}
	legacy := create("legacy", "Alpha")
	create("", "legacy")
	for _, p := range []*model.Project{legacy, create("", "研发/平台"), create("", "proj_docs"), create("", "q"+strings.Repeat("\u0301", 31)), create("", "q"+strings.Repeat("\u0301", 30)+"\u034f\u0301")} {
		selector := p.Name
		if p == legacy {
			selector = p.ID
		}
		dir, err := d.ListCoordinatorDirectoryWithOptions(selector, false)
		check(t, err)
		equal(t, dir.Project.ID, p.ID)
		row, err := d.ResolveCoordinatorAddress(p.ID, dir.Coordinators[0].Address)
		check(t, err)
		equal(t, row.ProjectID, p.ID)
	}
}

func TestEquivalentHandleDoesNotPinWebName(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	topic, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "coordinator", Title: "Café"})
	check(t, err)
	_, err = d.UpdateThread(topic.ID, model.ThreadPatch{Handle: pointer("CAFE\u0301")})
	check(t, err)
	b, err := d.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: topic.ID, AdapterID: "test", ConversationID: "group", ConversationKind: "group"}, false)
	check(t, err)
	thread, err := d.GetThread(b.ThreadID)
	check(t, err)
	equal(t, thread.Handle, "pending-thr-"+strings.TrimPrefix(topic.ID, "thr_"))
}

func TestTopicDirectoryTitle(t *testing.T) {
	d, b, ev := channelFixture(t)
	ev.Text = "private conversation excerpt"
	result, err := d.AcceptChannelEvent("mock", ev, nil)
	check(t, err)
	read := func() *model.CoordinatorEntry {
		t.Helper()
		row, err := d.ResolveCoordinatorAddress(b.ProjectID, result.ThreadID)
		check(t, err)
		return row
	}
	thread, err := d.GetThread(result.ThreadID)
	check(t, err)
	equal(t, thread.Title, ev.Text)
	equal(t, read().Title, thread.Handle)
	check(t, d.ConfigureChannelBinding(b.ProjectID, b.ID, nil, nil, nil, true))
	removeCoordinatorHandleMigration(t, d)
	check(t, d.migrate())
	row := read()
	if row.ChannelBound || row.Handle == "private-conversation-excerpt" || row.Title == ev.Text {
		t.Fatal(row)
	}
	_, err = d.UpdateThread(result.ThreadID, model.ThreadPatch{Title: pointer("Curated topic")})
	check(t, err)
	equal(t, read().Title, "Curated topic")
}

func TestConcurrentCoordinatorHandles(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	var wg sync.WaitGroup
	handles := make(chan string, 8)
	for range cap(handles) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			row, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "coordinator", Title: "Review"})
			if err != nil {
				t.Error(err)
				return
			}
			handles <- row.Handle
		}()
	}
	wg.Wait()
	close(handles)
	set := map[string]bool{}
	for key := range handles {
		set[key] = true
	}
	if len(set) != 8 || !set["review"] || !set["review-8"] {
		t.Fatal(set)
	}
}
