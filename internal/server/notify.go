package server

import (
	"errors"
	"net/http"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/notify"
	"github.com/lyu-xg/terrace/internal/webpush"
)

// notifyActor is the subject a push subscription belongs to. Like approval
// decisions it needs a direct SSO user, so an agent running as Terrace's own
// UID cannot register a device and read what is sent to the user.
func (s *Server) notifyActor(r *http.Request) (string, error) {
	if s.notify == nil {
		return "", notFound("Push notifications are not enabled on this server")
	}
	actor, err := s.approvalActor(r)
	if err != nil {
		return "", forbidden("A direct SSO user is required for push notifications")
	}
	return actor.Subject, nil
}

func (s *Server) notifyRoutes(mux *http.ServeMux) {
	route(mux, "GET /api/notify", s.getNotify)
	route(mux, "POST /api/notify/subscriptions", s.subscribePush)
	route(mux, "POST /api/notify/subscriptions/rotate", s.rotatePush)
	route(mux, "DELETE /api/notify/subscriptions/{subscription_id}", s.unsubscribePush)
	route(mux, "PUT /api/notify/projects/{project_id}", s.setProjectNotify)
	route(mux, "POST /api/notify/test", s.testPush)
	route(mux, "POST /api/notify/notifications/{notification_id}/opened", s.pushOpened)
}

func (s *Server) getNotify(_ http.ResponseWriter, r *http.Request) (any, error) {
	subject, err := s.notifyActor(r)
	if err != nil {
		return nil, err
	}
	devices, err := s.notify.Devices(subject)
	if err != nil {
		return nil, err
	}
	settings, err := s.notify.Settings(subject)
	if err != nil {
		return nil, err
	}
	return response{"public_key": s.notify.PublicKey(), "devices": append([]model.PushSubscription{}, devices...), "settings": settings}, nil
}

func (s *Server) subscribePush(w http.ResponseWriter, r *http.Request) (any, error) {
	subject, err := s.notifyActor(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Endpoint string       `json:"endpoint"`
		Keys     webpush.Keys `json:"keys"`
		Label    string       `json:"label"`
		Locale   string       `json:"locale"`
	}
	if err := decodeBody(w, r, &body, 16<<10, false); err != nil {
		return nil, err
	}
	device, err := s.notify.Subscribe(subject, body.Endpoint, body.Keys, body.Label, body.Locale)
	switch {
	case errors.Is(err, notify.ErrEndpointNotAllowed), errors.Is(err, notify.ErrInvalidKeys):
		return nil, badRequest(err.Error())
	case err != nil:
		return nil, err
	}
	return response{"device": device}, nil
}

// rotatePush is the service worker's pushsubscriptionchange report. It only
// updates a device the user still has; it never adds one.
func (s *Server) rotatePush(w http.ResponseWriter, r *http.Request) (any, error) {
	subject, err := s.notifyActor(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		OldEndpoint string       `json:"old_endpoint"`
		Endpoint    string       `json:"endpoint"`
		Keys        webpush.Keys `json:"keys"`
	}
	if err := decodeBody(w, r, &body, 16<<10, false); err != nil {
		return nil, err
	}
	if body.OldEndpoint == "" {
		return nil, badRequest("old_endpoint is required")
	}
	device, err := s.notify.Rotate(subject, body.OldEndpoint, body.Endpoint, body.Keys)
	switch {
	case errors.Is(err, notify.ErrEndpointNotAllowed), errors.Is(err, notify.ErrInvalidKeys):
		return nil, badRequest(err.Error())
	case errors.Is(err, db.ErrPushSubscriptionNotFound):
		return nil, notFound(err.Error())
	case err != nil:
		return nil, err
	}
	return response{"device": device}, nil
}

func (s *Server) unsubscribePush(_ http.ResponseWriter, r *http.Request) (any, error) {
	subject, err := s.notifyActor(r)
	if err != nil {
		return nil, err
	}
	removed, err := s.notify.Unsubscribe(subject, r.PathValue("subscription_id"))
	if err != nil {
		return nil, err
	}
	if !removed {
		return nil, notFound("Device not found")
	}
	return response{"removed": true}, nil
}

func (s *Server) setProjectNotify(w http.ResponseWriter, r *http.Request) (any, error) {
	subject, err := s.notifyActor(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Muted *bool `json:"muted"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if body.Muted == nil {
		return nil, badRequest("muted is required")
	}
	settings, err := s.notify.SetMuted(subject, projectID(r), *body.Muted)
	if errors.Is(err, db.ErrNotifyProjectNotFound) {
		return nil, notFound("Project not found")
	}
	return response{"settings": settings}, err
}

func (s *Server) testPush(w http.ResponseWriter, r *http.Request) (any, error) {
	subject, err := s.notifyActor(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		SubscriptionID string `json:"subscription_id"`
		// A short delay lets you lock the phone or leave the app first, so
		// the test arrives as a lock-screen banner.
		DelaySeconds int `json:"delay_seconds"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, true); err != nil {
		return nil, err
	}
	if body.DelaySeconds < 0 || body.DelaySeconds > 60 {
		return nil, badRequest("delay_seconds must be between 0 and 60")
	}
	results, err := s.notify.SendTest(r.Context(), subject, body.SubscriptionID, time.Duration(body.DelaySeconds)*time.Second)
	switch {
	case errors.Is(err, notify.ErrTestTooSoon):
		return nil, failure(http.StatusTooManyRequests, err.Error())
	case errors.Is(err, notify.ErrNoDevices):
		return nil, notFound(err.Error())
	case errors.Is(err, notify.ErrStopped):
		return nil, failure(http.StatusServiceUnavailable, err.Error())
	case err != nil:
		return nil, err
	}
	return response{"results": results}, nil
}

func (s *Server) pushOpened(_ http.ResponseWriter, r *http.Request) (any, error) {
	subject, err := s.notifyActor(r)
	if err != nil {
		return nil, err
	}
	opened, err := s.notify.Opened(subject, r.PathValue("notification_id"))
	return response{"opened": opened}, err
}

// serveServiceWorker serves the worker from the instance root so its scope
// covers the whole app. Browsers revalidate it on every navigation.
func (s *Server) serveServiceWorker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	s.static.serveAsset(w, r, "sw/sw.js")
}
