// Package notify sends Web Push notifications when Terrace needs a decision:
// a pending approval or a question for the user. It decides who gets what
// (presence, mutes, per-thread rate limit), records every decision durably so
// a restart never sends twice, and retires a notification once its request is
// settled elsewhere.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/webpush"
)

// Store is the persistence the service needs; *db.Database implements it.
type Store interface {
	UpsertPushSubscription(model.PushSubscription) (model.PushSubscription, error)
	RotatePushSubscription(subject, oldEndpoint string, next model.PushSubscription) (model.PushSubscription, error)
	ListPushSubscriptions(subject string) ([]model.PushSubscription, error)
	DeletePushSubscription(subject, id string) (bool, error)
	RecordPushDelivery(id string, ok bool) error
	PrunePushSubscriptions(before string) (int64, error)
	GetNotifySettings(subject string) (model.NotifySettings, error)
	SetProjectMuted(subject, projectID string, muted bool) (model.NotifySettings, error)
	GuardIncidents() ([]model.GuardIncident, error)
	ClaimGuardAlert(string, model.GuardIncident, time.Time) (bool, error)
	ClaimPressureAlert(subject, projectID, threadID string, at time.Time) (bool, error)
	ListPendingAsks() ([]model.PendingAsk, error)
	ListOpenNotifications() ([]model.Notification, error)
	HasNotification(subject, dedupeKey string) (bool, error)
	InsertNotification(model.Notification) (model.Notification, bool, error)
	FinishNotificationAttempt(id string, sent bool, reason string, limit int) error
	ResolveNotification(id string) (bool, error)
	MarkNotificationOpened(subject, id string) (bool, error)
	LastThreadPush(subject, threadID string) (string, error)
	PruneNotifications(before string) (int64, error)
}

// Sender delivers one encrypted message; *webpush.Client implements it.
type Sender interface {
	Allowed(endpoint string) bool
	Send(ctx context.Context, endpoint string, keys webpush.Keys, msg webpush.Message) error
}

// Bus is the event source that wakes the service.
type Bus interface {
	Subscribe() (<-chan model.Event, func())
}

var (
	ErrEndpointNotAllowed = errors.New("This push service is not supported")
	ErrInvalidKeys        = errors.New("The push subscription keys are invalid")
	ErrTestTooSoon        = errors.New("Wait a few seconds before sending another test notification")
	ErrNoDevices          = errors.New("No device has notifications turned on")
	ErrStopped            = errors.New("Push notifications are shutting down")
)

const (
	// ThreadInterval is the per-thread rate limit, so an agent that keeps
	// asking cannot flood the phone.
	ThreadInterval = 60 * time.Second
	// SettleWait bounds how long a question waits for its turn to end, when
	// the report's decision line replaces the raised summary.
	SettleWait    = 5 * time.Minute
	attemptLimit  = 5
	retryInterval = 15 * time.Second
	tickInterval  = 15 * time.Second
	testInterval  = 3 * time.Second
	// A device that no signed-in app open has refreshed for this long is
	// dropped, bounding what is left behind when someone leaves the allowlist.
	subscriptionLifetime = 30 * 24 * time.Hour
	historyLifetime      = 30 * 24 * time.Hour
	askTTL               = 4 * time.Hour
	titleLimit           = 80
	bodyLimit            = 180
	labelLimit           = 60
	timestampLayout      = "2006-01-02T15:04:05.000000Z"
)

type Options struct {
	OwnerSubject string
	Store        Store
	Sender       Sender
	PublicKey    string
	Now          func() time.Time
	Logger       *slog.Logger
}

// Service owns notification policy and delivery.
type Service struct {
	ownerSubject string
	store        Store
	sender       Sender
	publicKey    string
	presence     *Presence
	now          func() time.Time
	log          *slog.Logger

	reconcileMu sync.Mutex
	guardsQuiet bool                 // guarded by reconcileMu
	retryAfter  map[string]time.Time // notification id → earliest next attempt

	testMu   sync.Mutex
	lastTest map[string]time.Time

	// life ends when Run returns; a delayed test that has not fired by then
	// is dropped, and Run waits for one in flight. testMu orders the two.
	life    context.Context
	endLife context.CancelFunc
	delayed sync.WaitGroup

	wake chan struct{}
}

func New(options Options) *Service {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	life, endLife := context.WithCancel(context.Background())
	return &Service{
		ownerSubject: options.OwnerSubject, store: options.Store, sender: options.Sender, publicKey: options.PublicKey,
		presence: NewPresence(), now: now, log: logger,
		retryAfter: map[string]time.Time{}, lastTest: map[string]time.Time{},
		life: life, endLife: endLife,
		wake: make(chan struct{}, 1),
	}
}

func (s *Service) PublicKey() string     { return s.publicKey }
func (s *Service) Presence() *Presence   { return s.presence }
func (s *Service) Allowed(e string) bool { return s.sender.Allowed(e) }

// Wake asks the run loop for a prompt reconcile.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run reconciles on relevant events (debounced) and on a periodic tick until
// ctx ends.
func (s *Service) Run(ctx context.Context, bus Bus) {
	defer func() {
		s.testMu.Lock()
		s.endLife()
		s.testMu.Unlock()
		s.delayed.Wait()
	}()
	events, cancel := bus.Subscribe()
	defer func() { cancel() }()
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	lastPrune := time.Time{}
	run := func() {
		if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("push notifications: reconcile failed", "error", err)
		}
	}
	s.Wake()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				// The bus drops a subscriber that falls behind; rejoin and
				// reconcile, since events may have been missed.
				events, cancel = bus.Subscribe()
				s.invalidateGuards()
				s.Wake()
				continue
			}
			if event.Type == "turn.guardrail" {
				s.invalidateGuards()
			}
			if event.Type == "thread.updated" {
				if thread, ok := event.Data["thread"].(model.Thread); ok && thread.Pressure == model.PressureCritical {
					if err := s.pressureAlert(ctx, thread); err != nil {
						s.log.Warn("push notifications: context alert failed", "error", err)
					}
				}
			}
			if event.Type == "svp.ready" {
				s.briefReady(ctx, event)
			}
			if relevantEvent(event.Type) {
				debounce.Reset(300 * time.Millisecond)
			}
		case <-s.wake:
			debounce.Reset(50 * time.Millisecond)
		case <-debounce.C:
			run()
		case <-ticker.C:
			run()
			if now := s.now(); now.Sub(lastPrune) > time.Hour {
				lastPrune = now
				s.prune(now)
			}
		}
	}
}

func relevantEvent(kind string) bool {
	return kind == "schedule.delta" || kind == "turn.guardrail" || strings.HasPrefix(kind, "thread.") || strings.HasPrefix(kind, "approval.") || strings.HasPrefix(kind, "choice.") ||
		kind == "project.deleted" || kind == "project.updated" || kind == "message.done" || kind == "message.updated"
}

func (s *Service) prune(now time.Time) {
	if n, err := s.store.PrunePushSubscriptions(now.Add(-subscriptionLifetime).UTC().Format(timestampLayout)); err != nil {
		s.log.Warn("push notifications: prune devices failed", "error", err)
	} else if n > 0 {
		s.log.Info("push notifications: dropped devices not opened for 30 days", "count", n)
	}
	if _, err := s.store.PruneNotifications(now.Add(-historyLifetime).UTC().Format(timestampLayout)); err != nil {
		s.log.Warn("push notifications: prune history failed", "error", err)
	}
}

// Reconcile compares open requests with recorded notifications: it retires
// notifications whose request is settled, records a decision for each new
// request per subscribed user, and delivers what is due.
func (s *Service) Reconcile(ctx context.Context) error {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	subs, err := s.store.ListPushSubscriptions("")
	if err != nil {
		return err
	}
	open, err := s.store.ListOpenNotifications()
	if err != nil {
		return err
	}
	if len(subs) == 0 && len(open) == 0 {
		return nil
	}
	asks, err := s.store.ListPendingAsks()
	if err != nil {
		return err
	}
	now := s.now()
	pending := make(map[string]model.PendingAsk, len(asks))
	pendingThread := map[string]bool{}
	for _, ask := range asks {
		pending[ask.RequestID] = ask
		pendingThread[ask.ThreadID] = true
	}
	bySubject := map[string][]model.PushSubscription{}
	for _, sub := range subs {
		bySubject[sub.Subject] = append(bySubject[sub.Subject], sub)
	}

	if devices := bySubject[s.ownerSubject]; s.ownerSubject != "" && len(devices) > 0 {
		if store, ok := s.store.(interface {
			ClaimHeartbeatAlerts(string, time.Time) ([]model.HeartbeatAlert, error)
		}); ok {
			alerts, err := store.ClaimHeartbeatAlerts(s.ownerSubject, now)
			if err != nil {
				return err
			}
			for _, a := range alerts {
				tag := "heartbeat:" + a.ID
				s.deliver(ctx, devices, func(sub model.PushSubscription) payload {
					title := "Project heartbeat"
					if strings.HasPrefix(sub.Locale, "zh") {
						title = "项目心跳"
					}
					return payload{Type: "heartbeat", Title: title, Body: a.Summary, Tag: tag, URL: threadURL(a.ProjectID, a.ThreadID), ProjectID: a.ProjectID, ThreadID: a.ThreadID}
				}, webpush.Message{TTL: askTTL, Urgency: webpush.UrgencyNormal, Topic: tag})
			}
		}
	}
	if err := s.guardAlerts(ctx, bySubject[s.ownerSubject]); err != nil {
		return err
	}
	// Retire first, so a replaced request's newer ask goes out after it.
	for _, n := range open {
		if _, ok := pending[n.RequestID]; ok {
			continue
		}
		resolved, err := s.store.ResolveNotification(n.ID)
		if err != nil || !resolved {
			if err != nil {
				return err
			}
			continue
		}
		delete(s.retryAfter, n.ID)
		// A sent notification still on the device is replaced by a quiet
		// "handled" one. iOS revokes a subscription whose pushes show
		// nothing, so the retirement must itself be a visible notification.
		// A tapped one is already gone, and a newer ask for the same thread
		// replaces it by tag.
		if n.State == "sent" && n.OpenedAt == "" && !pendingThread[n.ThreadID] {
			s.deliver(ctx, bySubject[n.Subject], func(sub model.PushSubscription) payload {
				return payload{Type: "resolved", Title: n.Title, Body: text(sub.Locale, "resolved"),
					Tag: threadTag(n.ThreadID), URL: threadURL(n.ProjectID, n.ThreadID),
					ProjectID: n.ProjectID, ThreadID: n.ThreadID, RequestID: n.RequestID}
			}, webpush.Message{TTL: askTTL, Urgency: webpush.UrgencyLow, Topic: threadTag(n.ThreadID)})
		}
	}

	for subject, devices := range bySubject {
		if err := s.decide(subject, devices, asks, now); err != nil {
			return err
		}
	}

	open, err = s.store.ListOpenNotifications()
	if err != nil {
		return err
	}
	for _, n := range open {
		if n.State != "pending" || now.Before(s.retryAfter[n.ID]) {
			continue
		}
		// A retry can come much later (Retry-After); drop it if the project
		// was muted or the user came back meanwhile.
		reason, err := s.heldBack(n, now)
		if err != nil {
			return err
		}
		if reason != "" {
			delete(s.retryAfter, n.ID)
			if err := s.store.FinishNotificationAttempt(n.ID, false, reason, 1); err != nil {
				return err
			}
			continue
		}
		s.send(ctx, n, bySubject[n.Subject], now)
	}
	return nil
}

func (s *Service) heldBack(n model.Notification, now time.Time) (string, error) {
	settings, err := s.store.GetNotifySettings(n.Subject)
	switch {
	case err != nil:
		return "", err
	case settings.Projects[n.ProjectID].Muted:
		return "muted", nil
	case s.presence.PresentInThread(n.Subject, n.ThreadID, now):
		return "present", nil
	}
	return "", nil
}

func (s *Service) decide(subject string, devices []model.PushSubscription, asks []model.PendingAsk, now time.Time) error {
	if len(asks) == 0 {
		return nil
	}
	// Timestamps are compared as times: request rows use RFC 3339 with
	// trimmed fractions, push rows a fixed six digits, so their strings do
	// not sort together.
	var earliest time.Time
	for _, d := range devices {
		if at, ok := parseTime(d.CreatedAt); ok && (earliest.IsZero() || at.Before(earliest)) {
			earliest = at
		}
	}
	settings, err := s.store.GetNotifySettings(subject)
	if err != nil {
		return err
	}
	for _, ask := range asks {
		key := "req/" + ask.RequestID
		if done, err := s.store.HasNotification(subject, key); err != nil || done {
			if err != nil {
				return err
			}
			continue
		}
		created, ok := parseTime(ask.CreatedAt)
		state, reason := "pending", ""
		switch {
		case !ok:
			state, reason = "suppressed", "bad_timestamp"
		case created.Before(earliest):
			// Raised before this user had any device subscribed.
			state, reason = "suppressed", "before_subscription"
		case !ask.Settled && now.Sub(created) < SettleWait:
			continue
		case settings.Projects[ask.ProjectID].Muted:
			state, reason = "suppressed", "muted"
		case s.presence.PresentInThread(subject, ask.ThreadID, now):
			// A seen request stays suppressed even after the user navigates away.
			state, reason = "suppressed", "present"
		default:
			last, err := s.store.LastThreadPush(subject, ask.ThreadID)
			if err != nil {
				return err
			}
			if sent, ok := parseTime(last); ok && now.Sub(sent) < ThreadInterval {
				continue
			}
		}
		kind := "question"
		if ask.Kind == "authorization" {
			kind = "approval"
		} else if ask.HasChoices {
			kind = "choice"
		}
		_, _, err := s.store.InsertNotification(model.Notification{
			Subject: subject, DedupeKey: key, Kind: kind, ProjectID: ask.ProjectID, ThreadID: ask.ThreadID,
			RequestID: ask.RequestID, Title: title(ask.ProjectName, ask.ThreadTitle), Body: clip(ask.Ask, bodyLimit),
			State: state, Reason: reason,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) send(ctx context.Context, n model.Notification, devices []model.PushSubscription, now time.Time) {
	if len(devices) == 0 {
		delete(s.retryAfter, n.ID)
		if err := s.store.FinishNotificationAttempt(n.ID, false, "no devices", 1); err != nil {
			s.log.Warn("push notifications: record attempt failed", "error", err)
		}
		return
	}
	sent, reason, wait := s.deliver(ctx, devices, func(sub model.PushSubscription) payload {
		body := n.Body
		if body == "" {
			body = text(sub.Locale, n.Kind)
		}
		return payload{Type: "ask", ID: n.ID, Title: n.Title, Body: body, Tag: threadTag(n.ThreadID),
			URL: threadURL(n.ProjectID, n.ThreadID), ProjectID: n.ProjectID, ThreadID: n.ThreadID, RequestID: n.RequestID}
	}, webpush.Message{TTL: askTTL, Urgency: webpush.UrgencyHigh, Topic: threadTag(n.ThreadID)})
	if err := s.store.FinishNotificationAttempt(n.ID, sent > 0, reason, attemptLimit); err != nil {
		s.log.Warn("push notifications: record attempt failed", "error", err)
	}
	if sent > 0 || n.Attempts+1 >= attemptLimit {
		delete(s.retryAfter, n.ID)
	} else {
		s.retryAfter[n.ID] = now.Add(max(retryInterval, wait))
	}
}

// deliver sends to every device and returns how many accepted it, the last
// failure's reason and the longest Retry-After a push service asked for.
// Gone subscriptions are deleted. Endpoints are never logged; subscription
// ids are.
func (s *Service) deliver(ctx context.Context, devices []model.PushSubscription, build func(model.PushSubscription) payload, msg webpush.Message) (int, string, time.Duration) {
	sent, reason, wait := 0, "", time.Duration(0)
	for _, sub := range devices {
		data, err := json.Marshal(build(sub))
		if err == nil {
			msg.Payload = data
			sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err = s.sender.Send(sendCtx, sub.Endpoint, webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth}, msg)
			cancel()
		}
		switch {
		case err == nil:
			sent++
			_ = s.store.RecordPushDelivery(sub.ID, true)
		case errors.Is(err, webpush.ErrGone), errors.Is(err, webpush.ErrEndpointNotAllowed), errors.Is(err, webpush.ErrInvalidKeys):
			reason = "device unsubscribed"
			s.log.Info("push notifications: removing a device the push service no longer accepts", "subscription", sub.ID)
			_, _ = s.store.DeletePushSubscription(sub.Subject, sub.ID)
		default:
			reason = deliveryReason(err)
			var pushErr *webpush.Error
			if errors.As(err, &pushErr) {
				wait = max(wait, pushErr.RetryAfter)
			}
			s.log.Warn("push notifications: delivery failed", "subscription", sub.ID, "error", reason)
			_ = s.store.RecordPushDelivery(sub.ID, false)
		}
	}
	return sent, reason, wait
}

// deliveryReason keeps push-service status and reason text. Anything else
// is reduced to a fixed phrase, so no error text can carry an endpoint.
func deliveryReason(err error) string {
	var pushErr *webpush.Error
	var transportErr *webpush.TransportError
	switch {
	case errors.As(err, &pushErr):
		return pushErr.Error()
	case errors.As(err, &transportErr):
		return transportErr.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "push service timed out"
	}
	return "push failed"
}

// parseTime reads a stored timestamp in any RFC 3339 form.
func parseTime(value string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, value)
	return t, err == nil
}

// payload is the JSON the service worker receives. It carries only what a
// notification shows and where a tap leads.
type payload struct {
	V         int    `json:"v"`
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Tag       string `json:"tag"`
	URL       string `json:"url"`
	ProjectID string `json:"project_id,omitempty"`
	ThreadID  string `json:"thread_id,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

func (p payload) MarshalJSON() ([]byte, error) {
	type plain payload
	p.V = 1
	return json.Marshal(plain(p))
}

func threadTag(threadID string) string { return "terrace:" + threadID }

// threadURL is relative to the service worker's scope, which is the
// instance root, and is built only from server-generated IDs.
func threadURL(projectID, threadID string) string {
	return "./?project=" + url.QueryEscape(projectID) + "#thread/" + url.PathEscape(threadID)
}

func title(project, thread string) string {
	project, thread = clean(project), clean(thread)
	switch {
	case project == "":
		return clip(thread, titleLimit)
	case thread == "":
		return clip(project, titleLimit)
	}
	return clip(project+" · "+thread, titleLimit)
}

// clean collapses whitespace and drops control and bidi-override characters,
// since the text is agent-authored and shown on a lock screen.
func clean(value string) string {
	value = strings.Map(func(r rune) rune {
		switch {
		case r == '‪' || r == '‫' || r == '‬' || r == '‭' || r == '‮' ||
			(r >= '⁦' && r <= '⁩') || r == '‎' || r == '‏':
			return -1
		case unicode.IsControl(r) || r == ' ' || r == ' ':
			return ' '
		}
		return r
	}, value)
	return strings.Join(strings.Fields(value), " ")
}

func clip(value string, limit int) string {
	value = clean(value)
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}

var texts = map[string][2]string{
	"approval": {"Needs your approval", "需要你批准"},
	"choice":   {"Choose an option", "需要你选择"},
	"question": {"Needs your decision", "需要你决定"},
	"resolved": {"Handled. Nothing left to do.", "已处理，无需操作。"},
	"test":     {"Test notification. Notifications are on for this device.", "测试通知：这台设备已开启通知。"},
}

func text(locale, key string) string {
	pair := texts[key]
	if strings.HasPrefix(locale, "zh") {
		return pair[1]
	}
	return pair[0]
}

// Subscribe stores a device for subject after validating its endpoint and
// keys.
func (s *Service) Subscribe(subject, endpoint string, keys webpush.Keys, label, locale string) (model.PushSubscription, error) {
	if !s.sender.Allowed(endpoint) {
		return model.PushSubscription{}, ErrEndpointNotAllowed
	}
	if _, _, err := webpush.ParseKeys(keys); err != nil {
		return model.PushSubscription{}, ErrInvalidKeys
	}
	if !strings.HasPrefix(locale, "zh") {
		locale = "en"
	} else {
		locale = "zh"
	}
	sub, err := s.store.UpsertPushSubscription(model.PushSubscription{
		Subject: subject, Endpoint: endpoint, P256dh: keys.P256dh, Auth: keys.Auth,
		Label: clip(label, labelLimit), Locale: locale,
	})
	if err == nil {
		sub.Service = ServiceName(sub.Endpoint)
		s.Wake()
	}
	return sub, err
}

// Rotate replaces the subject's subscription at oldEndpoint with the one a
// browser issued in its place (pushsubscriptionchange). A device the subject
// no longer has stays off.
func (s *Service) Rotate(subject, oldEndpoint, endpoint string, keys webpush.Keys) (model.PushSubscription, error) {
	if !s.sender.Allowed(endpoint) {
		return model.PushSubscription{}, ErrEndpointNotAllowed
	}
	if _, _, err := webpush.ParseKeys(keys); err != nil {
		return model.PushSubscription{}, ErrInvalidKeys
	}
	sub, err := s.store.RotatePushSubscription(subject, oldEndpoint, model.PushSubscription{Endpoint: endpoint, P256dh: keys.P256dh, Auth: keys.Auth})
	if err == nil {
		sub.Service = ServiceName(sub.Endpoint)
	}
	return sub, err
}

// Devices lists a subject's subscriptions without secrets.
func (s *Service) Devices(subject string) ([]model.PushSubscription, error) {
	subs, err := s.store.ListPushSubscriptions(subject)
	for i := range subs {
		subs[i].Service = ServiceName(subs[i].Endpoint)
	}
	return subs, err
}

func (s *Service) Unsubscribe(subject, id string) (bool, error) {
	return s.store.DeletePushSubscription(subject, id)
}

func (s *Service) Settings(subject string) (model.NotifySettings, error) {
	return s.store.GetNotifySettings(subject)
}

func (s *Service) SetMuted(subject, projectID string, muted bool) (model.NotifySettings, error) {
	return s.store.SetProjectMuted(subject, projectID, muted)
}

// Opened records a tap, which cancels the "handled" replacement later.
func (s *Service) Opened(subject, id string) (bool, error) {
	return s.store.MarkNotificationOpened(subject, id)
}

// TestResult is one device's outcome for a test notification.
type TestResult struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Service string `json:"service"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// SendTest sends a test notification to one of the subject's devices, or to
// all of them when id is empty. It ignores presence: you asked for it. With a
// delay it returns at once with no results, and the outcome shows later in
// the device list (last push, failures).
func (s *Service) SendTest(ctx context.Context, subject, id string, delay time.Duration) ([]TestResult, error) {
	s.testMu.Lock()
	now := s.now()
	if last, ok := s.lastTest[subject]; ok && now.Sub(last) < testInterval {
		s.testMu.Unlock()
		return nil, ErrTestTooSoon
	}
	s.lastTest[subject] = now
	s.testMu.Unlock()
	// Devices are looked up again when a delayed test fires, so one removed
	// or moved to another user in the meantime gets nothing.
	pick := func() ([]model.PushSubscription, error) {
		all, err := s.store.ListPushSubscriptions(subject)
		return slices.DeleteFunc(all, func(sub model.PushSubscription) bool { return id != "" && sub.ID != id }), err
	}
	devices, err := pick()
	if err != nil {
		return nil, err
	}
	if len(devices) == 0 {
		return nil, ErrNoDevices
	}
	send := func(ctx context.Context, devices []model.PushSubscription) []TestResult {
		results := []TestResult{}
		for _, sub := range devices {
			ok, reason, _ := s.deliver(ctx, []model.PushSubscription{sub}, func(sub model.PushSubscription) payload {
				return payload{Type: "test", Title: "Terrace", Body: text(sub.Locale, "test"), Tag: "terrace:test", URL: "./"}
			}, webpush.Message{TTL: 10 * time.Minute, Urgency: webpush.UrgencyHigh})
			results = append(results, TestResult{ID: sub.ID, Label: sub.Label, Service: ServiceName(sub.Endpoint), OK: ok > 0, Error: reason})
		}
		return results
	}
	if delay <= 0 {
		return send(ctx, devices), nil
	}
	s.testMu.Lock()
	if s.life.Err() != nil {
		s.testMu.Unlock()
		return nil, ErrStopped
	}
	s.delayed.Add(1)
	s.testMu.Unlock()
	go func() {
		defer s.delayed.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-s.life.Done():
			return
		case <-timer.C:
		}
		devices, err := pick()
		if err != nil {
			s.log.Warn("push notifications: delayed test failed", "error", err)
			return
		}
		ctx, cancel := context.WithTimeout(s.life, time.Minute)
		defer cancel()
		send(ctx, devices)
	}()
	return []TestResult{}, nil
}

// ServiceName names a subscription's push service for the device list.
func ServiceName(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case strings.HasSuffix(host, ".push.apple.com"):
		return "apple"
	case strings.HasSuffix(host, "googleapis.com"):
		return "fcm"
	case strings.HasSuffix(host, ".mozilla.com"):
		return "mozilla"
	case strings.HasSuffix(host, ".windows.com"):
		return "windows"
	}
	return "other"
}

// Briefs are best-effort and never create an approval or expose report text.
func (s *Service) briefReady(ctx context.Context, event model.Event) {
	project, _ := event.Data["project_id"].(string)
	thread, _ := event.Data["thread_id"].(string)
	if project == "" || thread == "" || thread != model.SVPID() {
		return
	}
	subs, err := s.store.ListPushSubscriptions("")
	if err != nil {
		return
	}
	var devices []model.PushSubscription
	for _, sub := range subs {
		settings, err := s.store.GetNotifySettings(sub.Subject)
		if err == nil && !settings.Projects[project].Muted && !s.presence.Present(sub.Subject, s.now()) {
			devices = append(devices, sub)
		}
	}
	s.deliver(ctx, devices, func(sub model.PushSubscription) payload {
		body := "Daily briefing ready"
		if strings.HasPrefix(sub.Locale, "zh") {
			body = "每日简报已就绪"
		}
		return payload{Type: "brief", Title: "SVP", Body: body, Tag: "svp-brief", URL: threadURL(project, thread), ProjectID: project, ThreadID: thread}
	}, webpush.Message{TTL: askTTL, Urgency: webpush.UrgencyNormal, Topic: "svp-brief"})
}

// LowDisk uses the existing per-device delivery and subscription retirement path.
func (s *Service) LowDisk(ctx context.Context, threshold int) bool {
	subs, err := s.store.ListPushSubscriptions("")
	if err != nil {
		return false
	}
	sent, _, _ := s.deliver(ctx, subs, func(sub model.PushSubscription) payload {
		body := fmt.Sprintf("Root disk free space is below %d%%. Check Settings → Disk.", threshold)
		if strings.HasPrefix(sub.Locale, "zh") {
			body = fmt.Sprintf("根分区可用空间低于 %d%%，请查看设置中的磁盘用量。", threshold)
		}
		return payload{Type: "disk", Title: "Terrace", Body: body, Tag: "terrace:disk", URL: "./"}
	}, webpush.Message{TTL: askTTL, Urgency: webpush.UrgencyHigh, Topic: "terrace-disk"})
	return sent > 0
}

// Only a configured direct SSO subject may receive context alerts. An empty
// subject would select every subscriber, including other users of the instance.
func (s *Service) pressureAlert(ctx context.Context, thread model.Thread) error {
	if s.ownerSubject == "" || thread.Status == "resolved" {
		return nil
	}
	if s.presence.PresentInThread(s.ownerSubject, thread.ID, s.now()) {
		return nil
	}
	devices, err := s.store.ListPushSubscriptions(s.ownerSubject)
	if err != nil || len(devices) == 0 {
		return err
	}
	settings, err := s.store.GetNotifySettings(s.ownerSubject)
	if err != nil || settings.Projects[thread.ProjectID].Muted {
		return err
	}
	claimed, err := s.store.ClaimPressureAlert(s.ownerSubject, thread.ProjectID, thread.ID, s.now())
	if err != nil || !claimed {
		return err
	}
	tag := "context:" + thread.ID
	s.deliver(ctx, devices, func(sub model.PushSubscription) payload {
		body := "Thread context nearly full. Save a summary before continuing."
		if strings.HasPrefix(sub.Locale, "zh") {
			body = "对话上下文即将用尽，请先保存摘要。"
		}
		return payload{Type: "context_pressure", Title: "Terrace", Body: body, Tag: tag, URL: threadURL(thread.ProjectID, thread.ID), ProjectID: thread.ProjectID, ThreadID: thread.ID}
	}, webpush.Message{TTL: askTTL, Urgency: webpush.UrgencyNormal, Topic: tag})
	return nil
}

func (s *Service) invalidateGuards() {
	s.reconcileMu.Lock()
	s.guardsQuiet = false
	s.reconcileMu.Unlock()
}

func (s *Service) guardAlerts(ctx context.Context, devices []model.PushSubscription) error {
	if s.guardsQuiet || s.ownerSubject == "" || len(devices) == 0 {
		return nil
	}
	items, err := s.store.GuardIncidents()
	if err != nil {
		return err
	}
	s.guardsQuiet = true
	for _, i := range items {
		if !i.Acknowledged {
			s.guardsQuiet = false
			break
		}
	}
	if s.guardsQuiet {
		return nil
	}
	settings, err := s.store.GetNotifySettings(s.ownerSubject)
	if err != nil {
		return err
	}
	for _, i := range items {
		if i.Acknowledged || settings.Projects[i.ProjectID].Muted {
			continue
		}
		claimed, err := s.store.ClaimGuardAlert(s.ownerSubject, i, s.now())
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		tag := "guardrail:" + i.Incident
		s.deliver(ctx, devices, func(sub model.PushSubscription) payload {
			return payload{Type: "guardrail", Title: "Terrace", Body: i.Alert(strings.HasPrefix(sub.Locale, "zh")), Tag: tag, URL: threadURL(i.ProjectID, i.ThreadID), ProjectID: i.ProjectID, ThreadID: i.ThreadID}
		}, webpush.Message{TTL: askTTL, Urgency: webpush.UrgencyNormal, Topic: tag})
	}
	return nil
}
