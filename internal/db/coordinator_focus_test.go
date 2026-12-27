package db

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestDirectoryCharterFallback(t *testing.T) {
	d, b, event := channelFixture(t)
	project, thread := b.ProjectID, b.ThreadID
	get := func(id string) model.DirectoryCoordinator {
		t.Helper()
		dir, err := d.ListCoordinatorDirectoryWithOptions(project, false)
		check(t, err)
		for _, c := range dir.Coordinators {
			if c.ThreadID == id {
				return c
			}
		}
		t.Fatalf("missing coordinator %s", id)
		return model.DirectoryCoordinator{}
	}
	equal(t, get(thread).Charter, "Coordinator")
	long := strings.Repeat("田", 205)
	_, err := d.UpdateProject(project, model.ProjectPatch{Description: &long})
	check(t, err)
	equal(t, get(thread).Charter, strings.Repeat("田", 200))
	event.Conversation.Title = "Release room"
	event.Text = "private topic content"
	topic, err := d.AcceptChannelEvent("mock", event, nil)
	check(t, err)
	for _, id := range []string{thread, topic.ThreadID} {
		equal(t, get(id).Charter, "Release room")
	}
	_, err = d.UpdateThread(topic.ThreadID, model.ThreadPatch{Charter: pointer("  Release planning  ")})
	check(t, err)
	equal(t, get(topic.ThreadID).Charter, "Release planning")
	originalHandle := get(topic.ThreadID).Handle
	for _, bad := range []string{long, "a\nb", "a\u2028b"} {
		_, err = d.UpdateThread(topic.ThreadID, model.ThreadPatch{Handle: pointer("new-handle"), Charter: &bad})
		if !errors.Is(err, model.ErrInvalidCharter) {
			t.Fatalf("accepted invalid charter: %v", err)
		}
	}
	equal(t, get(topic.ThreadID).Handle, originalHandle)
	_, err = d.UpdateThread(topic.ThreadID, model.ThreadPatch{Charter: pointer("")})
	check(t, err)
	equal(t, get(topic.ThreadID).Charter, "Release room")
	check(t, d.ConfigureChannelBinding(project, b.ID, nil, nil, nil, true))
	_, err = d.UpdateProject(project, model.ProjectPatch{Description: pointer("")})
	check(t, err)
	equal(t, get(topic.ThreadID).Charter, get(topic.ThreadID).Handle)
}

func TestDirectoryFinishedTurnAndOwnedWorkers(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	peer, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "coordinator", Title: "Peer"})
	check(t, err)
	for i, w := range []struct {
		title, status string
		parent        *string
	}{
		{"First", "done", &c.ID}, {"Second", "waiting_user", &c.ID}, {"Third", "running", &c.ID}, {"Fourth", "idle", &c.ID},
		{"Closed", "resolved", &c.ID}, {"Unassigned", "idle", nil}, {"Peer task", "idle", &peer.ID},
	} {
		worker, err := d.CreateThread(model.Thread{ProjectID: p.ID, Title: w.title, Status: w.status, ParentThreadID: w.parent})
		check(t, err)
		_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", fmt.Sprintf("2026-01-02T12:00:%02dZ", i), worker.ID)
		check(t, err)
	}
	read := func() model.DirectoryCoordinator {
		t.Helper()
		dir, err := d.ListCoordinatorDirectoryWithOptions(p.ID, false)
		check(t, err)
		return dir.Coordinators[0]
	}
	dir, err := d.ListCoordinatorDirectoryWithOptions(p.ID, false)
	check(t, err)
	if got := dir.Coordinators[1].Workers; got.Count != 1 || !slices.Equal(got.Titles, []string{"Peer task"}) {
		t.Fatal(got)
	}
	entry := read()
	equal(t, entry.LastActiveAt, (*string)(nil))
	equal(t, entry.Current, "")
	equal(t, entry.Workers.Count, 5) // Workers without a valid parent report to the default Coordinator.
	if !slices.Equal(entry.Workers.Titles, []string{"Unassigned", "Fourth", "Third"}) {
		t.Fatal(entry.Workers)
	}
	long := strings.Repeat("🪴", 213)
	_, err = d.UpdateThread(c.ID, model.ThreadPatch{LastSummary: &long})
	check(t, err)
	msg, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Content: "private transcript"}, nil)
	check(t, err)
	_, err = d.conn.Exec("UPDATE messages SET created_at='2026-01-01T10:00:00.000000Z',worked_ms=5250 WHERE id=?", msg.ID)
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "streaming", Content: "unfinished"}, nil)
	check(t, err)
	_, err = d.UpdateThread(c.ID, model.ThreadPatch{Handle: pointer("release")})
	check(t, err)
	entry = read()
	equal(t, entry.Current, strings.Repeat("🪴", 200))
	if entry.LastActiveAt == nil || *entry.LastActiveAt != "2026-01-01T10:00:05.250Z" {
		t.Fatal(entry.LastActiveAt)
	}
	check(t, d.ResetRunningThreadsOnBoot())
	recovered := read()
	equal(t, recovered.Current, entry.Current)
	equal(t, *recovered.LastActiveAt, *entry.LastActiveAt)
	projects, err := d.ListPeerProjects("another-project")
	check(t, err)
	equal(t, projects[0].Description, entry.Current)
}

func TestDirectoryApprovalDoesNotReplaceFinishedSummary(t *testing.T) {
	d, p, c, _ := approvalFixture(t)
	finished, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Content: "Finished transcript"}, nil)
	check(t, err)
	_, err = d.conn.Exec("UPDATE messages SET created_at='2026-01-01T10:00:00.000000Z',worked_ms=5000 WHERE id=?", finished.ID)
	check(t, err)
	_, err = d.UpdateThread(c.ID, model.ThreadPatch{LastSummary: pointer("Previous turn finished")})
	check(t, err)
	live, err := d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "streaming", Content: "Active turn"}, nil)
	check(t, err)
	_, waiting, err := d.RequestApproval(model.Approval{
		ThreadID: c.ID, ProjectID: p.ID, SourceMessageID: live.ID,
		ApprovalIntent: model.ApprovalIntent{Category: "external_message", Action: "Send external message", Target: "team@example.test", Scope: "once", Risk: "medium"},
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	dir, err := d.ListCoordinatorDirectoryWithOptions(p.ID, false)
	check(t, err)
	equal(t, dir.Coordinators[0].Current, "Previous turn finished")
	// Completing a turn that requested approval does not replace its predecessor's summary.
	done := "done"
	check(t, d.UpdateMessage(live.ID, model.MessagePatch{Status: &done}))
	previous := dir.Coordinators[0]
	dir, err = d.ListCoordinatorDirectoryWithOptions(p.ID, false)
	check(t, err)
	equal(t, dir.Coordinators[0].Current, previous.Current)
	equal(t, *dir.Coordinators[0].LastActiveAt, *previous.LastActiveAt)
	// A pre-upgrade recovery may also have marked an unfinished row done without a duration.
	_, err = d.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Status: "done"}, nil)
	check(t, err)
	// Replay the v35 to v36 upgrade with an old approval in last_summary.
	_, err = d.UpdateThread(c.ID, model.ThreadPatch{LastSummary: &waiting.PendingRequest.Question})
	check(t, err)
	_, err = d.conn.Exec("ALTER TABLE threads DROP COLUMN charter; DELETE FROM schema_migrations WHERE version=36")
	check(t, err)
	check(t, d.migrate())
	dir, err = d.ListCoordinatorDirectoryWithOptions(p.ID, false)
	check(t, err)
	equal(t, dir.Coordinators[0].Current, "")
	unchanged, err := d.GetThread(c.ID)
	check(t, err)
	equal(t, unchanged.LastSummary, waiting.PendingRequest.Question)
}
