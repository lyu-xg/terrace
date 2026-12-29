package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const notifyVersion = 37

func migrateNotify(tx *sql.Tx) error {
	_, err := tx.Exec(`
		CREATE TABLE push_subscriptions (
			id TEXT PRIMARY KEY,
			subject TEXT NOT NULL,
			endpoint TEXT NOT NULL UNIQUE,
			p256dh TEXT NOT NULL,
			auth TEXT NOT NULL,
			label TEXT NOT NULL DEFAULT '',
			locale TEXT NOT NULL DEFAULT 'en',
			created_at TEXT NOT NULL,
			last_seen_at TEXT NOT NULL,
			last_success_at TEXT NOT NULL DEFAULT '',
			failures INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX idx_push_subscriptions_subject ON push_subscriptions(subject);
		CREATE TABLE notify_settings (
			subject TEXT PRIMARY KEY,
			settings TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE TABLE notifications (
			id TEXT PRIMARY KEY,
			subject TEXT NOT NULL,
			dedupe_key TEXT NOT NULL,
			kind TEXT NOT NULL,
			project_id TEXT NOT NULL,
			thread_id TEXT NOT NULL,
			request_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL,
			body TEXT NOT NULL,
			state TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'suppressed', 'failed', 'resolved')),
			reason TEXT NOT NULL DEFAULT '',
			attempts INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			sent_at TEXT NOT NULL DEFAULT '',
			opened_at TEXT NOT NULL DEFAULT '',
			resolved_at TEXT NOT NULL DEFAULT '',
			UNIQUE (subject, dedupe_key)
		);
		CREATE INDEX idx_notifications_open ON notifications(state) WHERE state IN ('pending', 'sent', 'suppressed');
		CREATE INDEX idx_notifications_thread ON notifications(subject, thread_id, sent_at);
	`)
	return err
}

const subscriptionColumns = `id, subject, endpoint, p256dh, auth, label, locale, created_at, last_seen_at, last_success_at, failures`

func scanSubscription(s scanner) (model.PushSubscription, error) {
	var sub model.PushSubscription
	err := s.Scan(&sub.ID, &sub.Subject, &sub.Endpoint, &sub.P256dh, &sub.Auth, &sub.Label, &sub.Locale,
		&sub.CreatedAt, &sub.LastSeenAt, &sub.LastSuccessAt, &sub.Failures)
	return sub, err
}

// MaxPushSubscriptions caps one subject's devices; saving another drops the
// least recently seen.
const MaxPushSubscriptions = 20

// UpsertPushSubscription stores a subscription by endpoint and refreshes its
// last-seen time. An endpoint that moves to another subject starts over, so
// the new owner receives nothing raised before they subscribed.
func (d *Database) UpsertPushSubscription(sub model.PushSubscription) (model.PushSubscription, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.PushSubscription, error) {
		at := now()
		if _, err := tx.Exec(`INSERT INTO push_subscriptions (`+subscriptionColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0)
			ON CONFLICT(endpoint) DO UPDATE SET
				id=CASE WHEN subject=excluded.subject THEN id ELSE excluded.id END,
				created_at=CASE WHEN subject=excluded.subject THEN created_at ELSE excluded.created_at END,
				last_success_at=CASE WHEN subject=excluded.subject THEN last_success_at ELSE '' END,
				failures=CASE WHEN subject=excluded.subject AND p256dh=excluded.p256dh AND auth=excluded.auth THEN failures ELSE 0 END,
				subject=excluded.subject, p256dh=excluded.p256dh, auth=excluded.auth,
				label=excluded.label, locale=excluded.locale, last_seen_at=excluded.last_seen_at`,
			newID("push"), sub.Subject, sub.Endpoint, sub.P256dh, sub.Auth, sub.Label, sub.Locale, at, at); err != nil {
			return model.PushSubscription{}, err
		}
		saved, err := one(tx.QueryRow("SELECT "+subscriptionColumns+" FROM push_subscriptions WHERE endpoint=?", sub.Endpoint), scanSubscription)
		if err == nil && saved == nil {
			err = sql.ErrNoRows
		}
		if err != nil {
			return model.PushSubscription{}, err
		}
		// Keep the subject's most recently seen devices, this one included.
		if _, err := tx.Exec(`DELETE FROM push_subscriptions WHERE subject=? AND id<>? AND id NOT IN (
			SELECT id FROM push_subscriptions WHERE subject=? AND id<>? ORDER BY last_seen_at DESC, id DESC LIMIT ?)`,
			saved.Subject, saved.ID, saved.Subject, saved.ID, MaxPushSubscriptions-1); err != nil {
			return model.PushSubscription{}, err
		}
		return *saved, nil
	})
}

// ErrPushSubscriptionNotFound means the subscription a rotation names is no
// longer the subject's.
var ErrPushSubscriptionNotFound = errors.New("This device's notifications were turned off")

// RotatePushSubscription moves the subject's subscription at oldEndpoint to
// the endpoint and keys a browser issued in its place, keeping its id, label,
// locale and creation time. It changes nothing unless the subject still has
// oldEndpoint, so a rotation cannot bring back a device that was removed, and
// it never takes an endpoint another subject has. A row of the subject's
// that already holds the new endpoint is merged away.
func (d *Database) RotatePushSubscription(subject, oldEndpoint string, next model.PushSubscription) (model.PushSubscription, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.PushSubscription, error) {
		current, err := one(tx.QueryRow("SELECT "+subscriptionColumns+" FROM push_subscriptions WHERE subject=? AND endpoint=?", subject, oldEndpoint), scanSubscription)
		if err != nil {
			return model.PushSubscription{}, err
		}
		if current == nil {
			return model.PushSubscription{}, ErrPushSubscriptionNotFound
		}
		if next.Endpoint != oldEndpoint {
			holder, err := one(tx.QueryRow("SELECT "+subscriptionColumns+" FROM push_subscriptions WHERE endpoint=?", next.Endpoint), scanSubscription)
			if err != nil {
				return model.PushSubscription{}, err
			}
			if holder != nil && holder.Subject != subject {
				return model.PushSubscription{}, ErrPushSubscriptionNotFound
			}
			if holder != nil {
				if _, err := tx.Exec("DELETE FROM push_subscriptions WHERE id=?", holder.ID); err != nil {
					return model.PushSubscription{}, err
				}
			}
		}
		if _, err := tx.Exec(`UPDATE push_subscriptions SET endpoint=?, p256dh=?, auth=?, last_seen_at=?, last_success_at='', failures=0 WHERE id=?`,
			next.Endpoint, next.P256dh, next.Auth, now(), current.ID); err != nil {
			return model.PushSubscription{}, err
		}
		saved, err := one(tx.QueryRow("SELECT "+subscriptionColumns+" FROM push_subscriptions WHERE id=?", current.ID), scanSubscription)
		if err == nil && saved == nil {
			err = sql.ErrNoRows
		}
		if err != nil {
			return model.PushSubscription{}, err
		}
		return *saved, nil
	})
}

// ListPushSubscriptions lists one subject's subscriptions, or all of them for
// an empty subject.
func (d *Database) ListPushSubscriptions(subject string) ([]model.PushSubscription, error) {
	query := "SELECT " + subscriptionColumns + " FROM push_subscriptions"
	var args []any
	if subject != "" {
		query += " WHERE subject=?"
		args = append(args, subject)
	}
	return collect(d.roConn, scanSubscription, query+" ORDER BY created_at, id", args...)
}

// DeletePushSubscription removes a subscription. A non-empty subject limits
// it to that owner's devices.
func (d *Database) DeletePushSubscription(subject, id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if subject == "" {
		return affected(d.conn.Exec("DELETE FROM push_subscriptions WHERE id=?", id))
	}
	return affected(d.conn.Exec("DELETE FROM push_subscriptions WHERE id=? AND subject=?", id, subject))
}

// RecordPushDelivery notes a send's outcome on its subscription.
func (d *Database) RecordPushDelivery(id string, ok bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var err error
	if ok {
		_, err = d.conn.Exec("UPDATE push_subscriptions SET last_success_at=?, failures=0 WHERE id=?", now(), id)
	} else {
		_, err = d.conn.Exec("UPDATE push_subscriptions SET failures=failures+1 WHERE id=?", id)
	}
	return err
}

// PrunePushSubscriptions drops subscriptions no signed-in app open has
// refreshed since before.
func (d *Database) PrunePushSubscriptions(before string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := d.conn.Exec("DELETE FROM push_subscriptions WHERE last_seen_at<?", before)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (d *Database) GetNotifySettings(subject string) (model.NotifySettings, error) {
	return getNotifySettings(d.roConn, subject)
}

func getNotifySettings(q queryer, subject string) (model.NotifySettings, error) {
	settings := model.NotifySettings{Projects: map[string]model.ProjectNotifySettings{}}
	var raw string
	err := q.QueryRow("SELECT settings FROM notify_settings WHERE subject=?", subject).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return settings, err
	}
	if settings.Projects == nil {
		settings.Projects = map[string]model.ProjectNotifySettings{}
	}
	return settings, nil
}

// SetProjectMuted mutes or unmutes one project for a subject. Unknown
// projects are rejected, and the change is read-modify-write in one
// transaction so two devices cannot lose each other's edits.
func (d *Database) SetProjectMuted(subject, projectID string, muted bool) (model.NotifySettings, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.NotifySettings, error) {
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM projects WHERE kind='workspace' AND id=?)", projectID).Scan(&exists); err != nil {
			return model.NotifySettings{}, err
		}
		if !exists {
			return model.NotifySettings{}, ErrNotifyProjectNotFound
		}
		settings, err := getNotifySettings(tx, subject)
		if err != nil {
			return settings, err
		}
		// Forget projects deleted since the last change.
		for id := range settings.Projects {
			var live bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM projects WHERE kind='workspace' AND id=?)", id).Scan(&live); err != nil {
				return settings, err
			}
			if !live {
				delete(settings.Projects, id)
			}
		}
		if muted {
			settings.Projects[projectID] = model.ProjectNotifySettings{Muted: true}
		} else {
			delete(settings.Projects, projectID)
		}
		raw, err := json.Marshal(settings)
		if err != nil {
			return settings, err
		}
		_, err = tx.Exec(`INSERT INTO notify_settings (subject, settings, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(subject) DO UPDATE SET settings=excluded.settings, updated_at=excluded.updated_at`,
			subject, string(raw), now())
		return settings, err
	})
}

var ErrNotifyProjectNotFound = errors.New("Project not found")

// ListPendingAsks returns every open request that needs the user. An
// approval or choice card is ready immediately. A worker's report may
// still rewrite a plain question until the turn ends.
func (d *Database) ListPendingAsks() ([]model.PendingAsk, error) {
	return collect(d.roConn, func(s scanner) (model.PendingAsk, error) {
		var ask model.PendingAsk
		err := s.Scan(&ask.RequestID, &ask.ProjectID, &ask.ProjectName, &ask.ThreadID, &ask.ThreadTitle,
			&ask.Kind, &ask.Ask, &ask.CreatedAt, &ask.HasChoices, &ask.Settled)
		return ask, err
	}, `SELECT r.id, r.project_id, p.name, r.thread_id, t.title, r.kind,
			CASE WHEN a.request_id IS NOT NULL THEN COALESCE(a.action, '') ELSE r.question END, r.created_at,
			r.choices_json!='',
			a.request_id IS NOT NULL OR r.choices_json!='' OR r.source_message_id='' OR COALESCE(m.status, '')<>'streaming'
		FROM thread_requests AS r
		JOIN threads AS t ON t.id=r.thread_id
		JOIN projects AS p ON p.id=r.project_id AND p.kind='workspace'
		LEFT JOIN approvals AS a ON a.request_id=r.id
		LEFT JOIN messages AS m ON m.id=r.source_message_id
		WHERE r.owner='user' AND r.status='pending' AND t.status!='resolved'
          AND NOT (r.choices_json!='' AND r.channel_origin_json!='')
		ORDER BY r.created_at, r.id`)
}

const notificationColumns = `id, subject, dedupe_key, kind, project_id, thread_id, request_id, title, body,
	state, reason, attempts, created_at, sent_at, opened_at, resolved_at`

func scanNotification(s scanner) (model.Notification, error) {
	var n model.Notification
	err := s.Scan(&n.ID, &n.Subject, &n.DedupeKey, &n.Kind, &n.ProjectID, &n.ThreadID, &n.RequestID, &n.Title, &n.Body,
		&n.State, &n.Reason, &n.Attempts, &n.CreatedAt, &n.SentAt, &n.OpenedAt, &n.ResolvedAt)
	return n, err
}

// ListOpenNotifications returns notifications whose item may still change:
// waiting to send, sent, or suppressed.
func (d *Database) ListOpenNotifications() ([]model.Notification, error) {
	return collect(d.roConn, scanNotification,
		"SELECT "+notificationColumns+" FROM notifications WHERE state IN ('pending', 'sent', 'suppressed') ORDER BY created_at, id")
}

// HasNotification reports whether the subject already has a row for the item.
func (d *Database) HasNotification(subject, dedupeKey string) (bool, error) {
	var exists bool
	err := d.roConn.QueryRow("SELECT EXISTS(SELECT 1 FROM notifications WHERE subject=? AND dedupe_key=?)", subject, dedupeKey).Scan(&exists)
	return exists, err
}

// InsertNotification records a decision for an item. It reports false when
// the subject already has a row for the item.
func (d *Database) InsertNotification(n model.Notification) (model.Notification, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n.ID = newID("ntf")
	n.CreatedAt = now()
	inserted, err := affected(d.conn.Exec(`INSERT INTO notifications (`+notificationColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, '', '', '') ON CONFLICT(subject, dedupe_key) DO NOTHING`,
		n.ID, n.Subject, n.DedupeKey, n.Kind, n.ProjectID, n.ThreadID, n.RequestID, n.Title, n.Body, n.State, n.Reason, n.CreatedAt))
	return n, inserted, err
}

// FinishNotificationAttempt records one delivery attempt. sent marks the row
// sent; otherwise it stays pending until attempts reach limit, then fails.
func (d *Database) FinishNotificationAttempt(id string, sent bool, reason string, limit int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if sent {
		_, err := d.conn.Exec("UPDATE notifications SET state='sent', reason='', attempts=attempts+1, sent_at=? WHERE id=? AND state='pending'", now(), id)
		return err
	}
	_, err := d.conn.Exec(`UPDATE notifications SET attempts=attempts+1, reason=?,
		state=CASE WHEN attempts+1>=? THEN 'failed' ELSE state END WHERE id=? AND state='pending'`, reason, limit, id)
	return err
}

// ResolveNotification closes an open row whose item no longer needs the user.
func (d *Database) ResolveNotification(id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return affected(d.conn.Exec(
		"UPDATE notifications SET state='resolved', resolved_at=? WHERE id=? AND state IN ('pending', 'sent', 'suppressed')", now(), id))
}

// MarkNotificationOpened records a tap on a subject's own notification.
func (d *Database) MarkNotificationOpened(subject, id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return affected(d.conn.Exec(
		"UPDATE notifications SET opened_at=? WHERE id=? AND subject=? AND opened_at=''", now(), id, subject))
}

// LastThreadPush is when the subject was last sent a push for the thread, or
// "" if never.
func (d *Database) LastThreadPush(subject, threadID string) (string, error) {
	var last sql.NullString
	err := d.roConn.QueryRow("SELECT MAX(sent_at) FROM notifications WHERE subject=? AND thread_id=? AND sent_at<>''",
		subject, threadID).Scan(&last)
	return last.String, err
}

// PruneNotifications deletes settled rows created before the cutoff.
func (d *Database) PruneNotifications(before string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := d.conn.Exec("DELETE FROM notifications WHERE state IN ('resolved', 'failed') AND created_at<?", before)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ClaimPressureAlert records a one-shot decision, outside the request lifecycle.
// Use a rolling 24 hours across restarts, including across midnight.
func (d *Database) ClaimPressureAlert(subject, projectID, threadID string, at time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	stamp := at.UTC().Format(timestampLayout)
	return affected(d.conn.Exec(`INSERT INTO notifications
	(id, subject, dedupe_key, kind, project_id, thread_id, title, body, state, created_at, resolved_at)
	SELECT ?, ?, ?, 'context_pressure', project_id, id, '', '', 'resolved', ?, ?
	FROM threads WHERE role!='chat' AND project_id=? AND id=? AND status!='resolved' AND NOT EXISTS (
	SELECT 1 FROM notifications WHERE subject=? AND project_id=? AND thread_id=?
	AND kind='context_pressure' AND created_at>?)`,
		newID("ntf"), subject, "context_pressure:"+threadID+":"+stamp, stamp, stamp,
		projectID, threadID, subject, projectID, threadID, at.Add(-24*time.Hour).UTC().Format(timestampLayout)))
}
