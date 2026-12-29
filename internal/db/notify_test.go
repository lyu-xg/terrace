package db

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

// removeNotifyMigration rewinds schema 37 for upgrade tests.
func removeNotifyMigration(t *testing.T, d *Database) {
	t.Helper()
	removeRuntimeDefaultsMigration(t, d)
	_, err := d.conn.Exec(`DROP TABLE notifications; DROP TABLE notify_settings; DROP TABLE push_subscriptions;
		DELETE FROM schema_migrations WHERE version=37`)
	check(t, err)
}

func TestPushSubscriptionCRUD(t *testing.T) {
	d := openTestDB(t)
	sub := model.PushSubscription{Subject: "sso:alice", Endpoint: "https://web.push.apple.com/QSynthetic-1",
		P256dh: "BKey", Auth: "auth-1", Label: "Phone", Locale: "zh"}
	saved, err := d.UpsertPushSubscription(sub)
	check(t, err)
	if saved.ID == "" || saved.CreatedAt == "" || saved.LastSeenAt != saved.CreatedAt || saved.Locale != "zh" {
		t.Fatalf("saved = %+v", saved)
	}
	check(t, d.RecordPushDelivery(saved.ID, false))
	check(t, d.RecordPushDelivery(saved.ID, false))

	// Refreshing the same endpoint keeps the row and its history.
	time.Sleep(2 * time.Millisecond)
	sub.Label = "Phone (home screen)"
	again, err := d.UpsertPushSubscription(sub)
	check(t, err)
	equal(t, again.ID, saved.ID)
	equal(t, again.CreatedAt, saved.CreatedAt)
	equal(t, again.Label, "Phone (home screen)")
	equal(t, again.Failures, 2)
	if again.LastSeenAt <= saved.LastSeenAt {
		t.Fatalf("last_seen_at not refreshed: %s <= %s", again.LastSeenAt, saved.LastSeenAt)
	}
	// New keys for the endpoint reset the failure count.
	sub.Auth = "auth-2"
	rekeyed, err := d.UpsertPushSubscription(sub)
	check(t, err)
	equal(t, rekeyed.Failures, 0)
	check(t, d.RecordPushDelivery(saved.ID, true))

	// The endpoint moving to another subject starts a new subscription.
	moved, err := d.UpsertPushSubscription(model.PushSubscription{Subject: "sso:bob", Endpoint: sub.Endpoint,
		P256dh: "BKey", Auth: "auth-2", Locale: "en"})
	check(t, err)
	if moved.ID == saved.ID || moved.CreatedAt <= saved.CreatedAt || moved.LastSuccessAt != "" {
		t.Fatalf("moved = %+v", moved)
	}
	alice, err := d.ListPushSubscriptions("sso:alice")
	check(t, err)
	equal(t, len(alice), 0)
	all, err := d.ListPushSubscriptions("")
	check(t, err)
	equal(t, len(all), 1)

	// Owners delete only their own devices.
	gone, err := d.DeletePushSubscription("sso:alice", moved.ID)
	check(t, err)
	equal(t, gone, false)
	gone, err = d.DeletePushSubscription("sso:bob", moved.ID)
	check(t, err)
	equal(t, gone, true)

	stale, err := d.UpsertPushSubscription(model.PushSubscription{Subject: "sso:alice", Endpoint: "https://fcm.googleapis.com/fcm/send/synthetic",
		P256dh: "BKey", Auth: "auth"})
	check(t, err)
	_, err = d.conn.Exec("UPDATE push_subscriptions SET last_seen_at='2000-01-01T00:00:00.000000Z' WHERE id=?", stale.ID)
	check(t, err)
	pruned, err := d.PrunePushSubscriptions(time.Now().Add(-30 * 24 * time.Hour).UTC().Format(timestampLayout))
	check(t, err)
	equal(t, pruned, int64(1))

	// One subject keeps at most MaxPushSubscriptions devices; the least
	// recently seen goes first, and the one being saved always stays.
	_, err = d.UpsertPushSubscription(model.PushSubscription{Subject: "sso:dave",
		Endpoint: "https://fcm.googleapis.com/fcm/send/synthetic-dave", P256dh: "BKey", Auth: "auth"})
	check(t, err)
	_, err = d.conn.Exec("UPDATE push_subscriptions SET last_seen_at='2000-01-01T00:00:00.000000Z' WHERE subject='sso:dave'")
	check(t, err)
	var first model.PushSubscription
	for i := range MaxPushSubscriptions + 1 {
		saved, err := d.UpsertPushSubscription(model.PushSubscription{Subject: "sso:carol",
			Endpoint: fmt.Sprintf("https://fcm.googleapis.com/fcm/send/synthetic-%02d", i), P256dh: "BKey", Auth: "auth"})
		check(t, err)
		if i == 0 {
			first = saved
			_, err = d.conn.Exec("UPDATE push_subscriptions SET last_seen_at='2000-01-01T00:00:00.000000Z' WHERE id=?", saved.ID)
			check(t, err)
		}
	}
	carol, err := d.ListPushSubscriptions("sso:carol")
	check(t, err)
	equal(t, len(carol), MaxPushSubscriptions)
	for _, device := range carol {
		if device.ID == first.ID {
			t.Fatalf("the least recently seen device was kept")
		}
	}
	other, err := d.ListPushSubscriptions("sso:dave")
	check(t, err)
	equal(t, len(other), 1)
}

func TestNotifySettingsMute(t *testing.T) {
	d := openTestDB(t)
	project, _ := createProject(t, d)
	other, _ := createProject(t, d)
	settings, err := d.GetNotifySettings("sso:alice")
	check(t, err)
	equal(t, len(settings.Projects), 0)
	settings, err = d.SetProjectMuted("sso:alice", project.ID, true)
	check(t, err)
	equal(t, settings.Projects[project.ID].Muted, true)
	_, err = d.SetProjectMuted("sso:alice", other.ID, true)
	check(t, err)
	if _, err := d.SetProjectMuted("sso:alice", "proj_missing", true); !errors.Is(err, ErrNotifyProjectNotFound) {
		t.Fatalf("unknown project err = %v", err)
	}
	bob, err := d.GetNotifySettings("sso:bob")
	check(t, err)
	equal(t, len(bob.Projects), 0)

	_, err = d.DeleteProject(other.ID)
	check(t, err)
	settings, err = d.SetProjectMuted("sso:alice", project.ID, false)
	check(t, err)
	if len(settings.Projects) != 0 {
		t.Fatalf("unmute and deleted-project cleanup left %+v", settings.Projects)
	}
	reloaded, err := d.GetNotifySettings("sso:alice")
	check(t, err)
	equal(t, len(reloaded.Projects), 0)
}

func TestRotatePushSubscription(t *testing.T) {
	d := openTestDB(t)
	phone, err := d.UpsertPushSubscription(model.PushSubscription{Subject: "sso:alice", Endpoint: "https://web.push.apple.com/QOld",
		P256dh: "BKey", Auth: "auth-1", Label: "Phone", Locale: "zh"})
	check(t, err)
	check(t, d.RecordPushDelivery(phone.ID, true))
	check(t, d.RecordPushDelivery(phone.ID, false))
	bobs, err := d.UpsertPushSubscription(model.PushSubscription{Subject: "sso:bob", Endpoint: "https://web.push.apple.com/QBob",
		P256dh: "BKey", Auth: "auth-b", Locale: "en"})
	check(t, err)
	next := model.PushSubscription{Endpoint: "https://web.push.apple.com/QNew", P256dh: "BKey2", Auth: "auth-2"}

	// Only the owner of the old endpoint can rotate it.
	if _, err := d.RotatePushSubscription("sso:bob", phone.Endpoint, next); !errors.Is(err, ErrPushSubscriptionNotFound) {
		t.Fatalf("another subject rotated the device: %v", err)
	}
	if _, err := d.RotatePushSubscription("sso:alice", "https://web.push.apple.com/QMissing", next); !errors.Is(err, ErrPushSubscriptionNotFound) {
		t.Fatalf("an unknown endpoint was rotated: %v", err)
	}
	// Nor can a rotation take another subject's endpoint.
	if _, err := d.RotatePushSubscription("sso:alice", phone.Endpoint, model.PushSubscription{Endpoint: bobs.Endpoint, P256dh: "BKey", Auth: "auth"}); !errors.Is(err, ErrPushSubscriptionNotFound) {
		t.Fatalf("a rotation took another subject's endpoint: %v", err)
	}

	rotated, err := d.RotatePushSubscription("sso:alice", phone.Endpoint, next)
	check(t, err)
	equal(t, rotated.ID, phone.ID)
	equal(t, rotated.Label, "Phone")
	equal(t, rotated.Locale, "zh")
	equal(t, rotated.CreatedAt, phone.CreatedAt)
	equal(t, rotated.Endpoint, next.Endpoint)
	equal(t, rotated.Auth, "auth-2")
	equal(t, rotated.Failures, 0)
	equal(t, rotated.LastSuccessAt, "")

	// A row the page already saved for the new endpoint is merged away.
	dup, err := d.UpsertPushSubscription(model.PushSubscription{Subject: "sso:alice", Endpoint: "https://web.push.apple.com/QNewer",
		P256dh: "BKey", Auth: "auth-3"})
	check(t, err)
	merged, err := d.RotatePushSubscription("sso:alice", next.Endpoint, model.PushSubscription{Endpoint: dup.Endpoint, P256dh: "BKey", Auth: "auth-3"})
	check(t, err)
	equal(t, merged.ID, phone.ID)
	alice, err := d.ListPushSubscriptions("sso:alice")
	check(t, err)
	equal(t, len(alice), 1)

	// Once removed, the device stays off.
	gone, err := d.DeletePushSubscription("sso:alice", phone.ID)
	check(t, err)
	equal(t, gone, true)
	if _, err := d.RotatePushSubscription("sso:alice", dup.Endpoint, next); !errors.Is(err, ErrPushSubscriptionNotFound) {
		t.Fatalf("a removed device came back: %v", err)
	}
	alice, err = d.ListPushSubscriptions("sso:alice")
	check(t, err)
	equal(t, len(alice), 0)
}

func TestPendingAsksAndNotificationRows(t *testing.T) {
	d := openTestDB(t)
	project, coordinator := createProject(t, d)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Example worker"})
	check(t, err)

	// A worker's question is not settled while its turn streams.
	source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Status: "streaming"}, nil)
	check(t, err)
	_, err = d.UpsertThreadRequest(model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, Kind: "clarification",
		Owner: "user", Question: "Status: still checking.", SourceMessageID: source.ID}, model.PendingCoordinatorUpdate{})
	check(t, err)
	// Coordinator-owned requests never reach the user.
	sibling, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Sibling"})
	check(t, err)
	_, err = d.UpsertThreadRequest(model.ThreadRequest{ProjectID: project.ID, ThreadID: sibling.ID, Kind: "dependency",
		Owner: "coordinator", Question: "Need the schema."}, model.PendingCoordinatorUpdate{})
	check(t, err)
	approval := recordApproval(t, d, coordinator, model.ApprovalIntent{Category: "external_message",
		Action: "May I send the example update (one message)?", Target: "team@example.test", Scope: "once", Risk: "low"})

	asks, err := d.ListPendingAsks()
	check(t, err)
	equal(t, len(asks), 2)
	byThread := map[string]model.PendingAsk{}
	for _, ask := range asks {
		byThread[ask.ThreadID] = ask
	}
	question := byThread[worker.ID]
	equal(t, question.HasChoices, false)
	equal(t, question.Settled, false)
	equal(t, question.Ask, "Status: still checking.")
	equal(t, question.ThreadTitle, "Example worker")
	equal(t, question.ProjectName, project.Name)
	equal(t, question.Kind, "clarification")
	ask := byThread[coordinator.ID]
	equal(t, ask.HasChoices, false)
	equal(t, ask.Settled, true)
	equal(t, ask.Ask, "May I send the example update (one message)?")
	equal(t, ask.RequestID, approval.ID)

	// When the turn ends, the report's decision line becomes the ask.
	done := "done"
	content := "Outcome | Checked\nCommit | None\nVerification | ok\nRisks | None\nNeeds from user | May I archive the example table?"
	check(t, d.UpdateMessage(source.ID, model.MessagePatch{Status: &done, Content: &content, RequestAsk: "May I archive the example table?"}))
	asks, err = d.ListPendingAsks()
	check(t, err)
	for _, a := range asks {
		if a.ThreadID == worker.ID && (!a.Settled || a.Ask != "May I archive the example table?") {
			t.Fatalf("settled ask = %+v", a)
		}
	}

	row := model.Notification{Subject: "sso:alice", DedupeKey: "req/" + approval.ID, Kind: "approval",
		ProjectID: project.ID, ThreadID: coordinator.ID, RequestID: approval.ID, Title: "t", Body: "b", State: "pending"}
	first, inserted, err := d.InsertNotification(row)
	check(t, err)
	equal(t, inserted, true)
	_, inserted, err = d.InsertNotification(row)
	check(t, err)
	equal(t, inserted, false)
	has, err := d.HasNotification("sso:alice", row.DedupeKey)
	check(t, err)
	equal(t, has, true)
	has, err = d.HasNotification("sso:bob", row.DedupeKey)
	check(t, err)
	equal(t, has, false)

	last, err := d.LastThreadPush("sso:alice", coordinator.ID)
	check(t, err)
	equal(t, last, "")
	check(t, d.FinishNotificationAttempt(first.ID, false, "push service returned 500", 3))
	open, err := d.ListOpenNotifications()
	check(t, err)
	equal(t, len(open), 1)
	equal(t, open[0].State, "pending")
	equal(t, open[0].Attempts, 1)
	check(t, d.FinishNotificationAttempt(first.ID, true, "", 3))
	last, err = d.LastThreadPush("sso:alice", coordinator.ID)
	check(t, err)
	if last == "" {
		t.Fatal("sent_at not recorded")
	}
	opened, err := d.MarkNotificationOpened("sso:bob", first.ID)
	check(t, err)
	equal(t, opened, false)
	opened, err = d.MarkNotificationOpened("sso:alice", first.ID)
	check(t, err)
	equal(t, opened, true)
	opened, err = d.MarkNotificationOpened("sso:alice", first.ID)
	check(t, err)
	equal(t, opened, false)

	resolved, err := d.ResolveNotification(first.ID)
	check(t, err)
	equal(t, resolved, true)
	resolved, err = d.ResolveNotification(first.ID)
	check(t, err)
	equal(t, resolved, false)
	open, err = d.ListOpenNotifications()
	check(t, err)
	equal(t, len(open), 0)

	failing, _, err := d.InsertNotification(model.Notification{Subject: "sso:alice", DedupeKey: "req/other", Kind: "question",
		ProjectID: project.ID, ThreadID: worker.ID, Title: "t", Body: "b", State: "pending"})
	check(t, err)
	for range 3 {
		check(t, d.FinishNotificationAttempt(failing.ID, false, "timeout", 3))
	}
	var state string
	check(t, d.conn.QueryRow("SELECT state FROM notifications WHERE id=?", failing.ID).Scan(&state))
	equal(t, state, "failed")
	pruned, err := d.PruneNotifications("9999")
	check(t, err)
	equal(t, pruned, int64(2))
}
