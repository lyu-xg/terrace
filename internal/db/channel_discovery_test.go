package db

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestChannelDiscoveryPrivacyAndBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "projects.db")
	d, err := Open(path, "")
	check(t, err)
	t.Cleanup(func() { check(t, d.Close()) })
	room := model.ChannelConversation{ID: "room", Kind: "group", Title: "Build\n[room]"}
	event := model.ChannelEvent{
		Conversation: room, EventID: "private-batch", MessageIDs: []string{"private-message"}, ReplyToID: "private-message",
		Sender: model.ChannelSender{ID: "private-sender", Name: "private-name"}, Text: "private-body",
		Quoted: []model.ChannelQuote{{Text: "private-quote"}}, Seed: &model.ChannelQuote{Text: "private-seed"},
		AttachmentIDs: []string{"private-attachment"}, Topic: model.ChannelTopic{ID: "private-topic"},
	}
	got, err := d.AcceptChannelEvent("first", event, &model.ChannelEventAdmission{Ready: func(_, _ string, _ bool) error { t.Fatal("started a turn"); return nil }})
	check(t, err)
	equal(t, got.Status, "ignored")
	equal(t, got.Reason, "unbound")
	first, err := d.ListChannelDiscoveries()
	check(t, err)
	equal(t, len(first), 1)
	equal(t, first[0].Title, "Build room")
	equal(t, first[0].Count, int64(1))
	equal(t, first[0].FirstSeen, first[0].LastSeen)
	room.Title = ""
	check(t, d.RecordChannelDiscovery("first", room))
	check(t, d.RecordChannelDiscovery("other", room))
	rows, err := d.ListChannelDiscoveries()
	check(t, err)
	equal(t, len(rows), 2)
	for _, r := range rows {
		if r.AdapterID == "first" && (r.FirstSeen != first[0].FirstSeen || r.LastSeen < r.FirstSeen || r.Count != 2 || r.Title != first[0].Title) {
			t.Fatal(r)
		}
	}
	// Check the SQLite pages, including uncheckpointed writes, for every private field.
	for _, name := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(name)
		check(t, err)
		if bytes.Contains(data, []byte("private-")) {
			t.Fatal("private event data persisted in", filepath.Base(name))
		}
	}
	for _, table := range []string{"projects WHERE kind='workspace'", "threads", "channel_events", "attachments", "messages", "queued_turns", "channel_outbox"} {
		var count int
		check(t, d.conn.QueryRow("SELECT count(*) FROM "+table).Scan(&count))
		equal(t, count, 0)
	}
	p, c := createProject(t, d)
	b := model.ChannelBinding{ProjectID: p.ID, ThreadID: "missing", AdapterID: "first", ConversationID: room.ID, ConversationKind: room.Kind}
	if _, err := d.CreateChannelBinding(b, false); err == nil {
		t.Fatal("bound to missing Coordinator")
	}
	rows, err = d.ListChannelDiscoveries()
	check(t, err)
	equal(t, len(rows), 2)
	b.ThreadID = c.ID
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := d.RecordChannelDiscovery("first", room); err != nil {
				t.Error(err)
			}
		})
	}
	bound, err := d.CreateChannelBinding(b, false)
	check(t, err)
	equal(t, bound.ConversationTitle, "Build room")
	wg.Wait()
	check(t, d.RecordChannelDiscovery("first", room))
	rows, err = d.ListChannelDiscoveries()
	check(t, err)
	equal(t, len(rows), 1)
	equal(t, rows[0].AdapterID, "other")
}

func TestChannelDiscoveryRetention(t *testing.T) {
	d := openTestDB(t)
	room := model.ChannelConversation{ID: "old", Kind: "direct"}
	check(t, d.RecordChannelDiscovery("quiet", room))
	for i := range channelDiscoveryLimit + 1 {
		room.ID = fmt.Sprintf("room-%03d", i)
		check(t, d.RecordChannelDiscovery("busy", room))
	}
	rows, err := d.ListChannelDiscoveries()
	check(t, err)
	equal(t, len(rows), channelDiscoveryLimit+1)
	for _, r := range rows {
		if r.ID == "room-000" {
			t.Fatal("oldest entry survived size cap")
		}
	}
	past := channelTime(time.Now().Add(-channelDiscoveryAge - time.Minute))
	_, err = d.conn.Exec("UPDATE channel_discoveries SET last_seen=?, first_seen=? WHERE adapter_id='quiet'", past, past)
	check(t, err)
	rows, err = d.ListChannelDiscoveries()
	check(t, err)
	equal(t, len(rows), channelDiscoveryLimit)
	check(t, d.PruneChannelDiscoveries())
	var count int
	check(t, d.conn.QueryRow("SELECT count(*) FROM channel_discoveries WHERE adapter_id='quiet'").Scan(&count))
	equal(t, count, 0)
	room.Title = strings.Repeat("界", 400)
	check(t, d.RecordChannelDiscovery("quiet", room))
	rows, err = d.ListChannelDiscoveries()
	check(t, err)
	equal(t, len([]rune(rows[0].Title)), 120)
	_, err = d.conn.Exec("UPDATE channel_discoveries SET last_seen=?, first_seen=? WHERE adapter_id='quiet'", past, past)
	check(t, err)
	check(t, d.RecordChannelDiscovery("quiet", room))
	rows, err = d.ListChannelDiscoveries()
	check(t, err)
	equal(t, rows[0].Count, int64(1))
	equal(t, rows[0].FirstSeen, rows[0].LastSeen)
}

func TestChannelDiscoveryUpgradeFrom28(t *testing.T) {
	d, binding, _ := channelFixture(t)
	removeDeadNoticeMigration(t, d)
	_, err := d.conn.Exec(`DROP TABLE channel_discoveries;
 ALTER TABLE channel_bindings DROP COLUMN conversation_title;
 DELETE FROM schema_migrations WHERE version>=29`)
	check(t, err)
	check(t, d.migrate())
	check(t, d.RecordChannelDiscovery(binding.AdapterID, model.ChannelConversation{ID: "new-room", Kind: "group"}))
	bs, err := d.ListChannelBindings(binding.ProjectID, "")
	check(t, err)
	equal(t, len(bs), 1)
	equal(t, bs[0].ID, binding.ID)
}
