package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

type pairAcceptance struct {
	InviteID    string `json:"invite_id"`
	Secret      string `json:"secret"`
	InstanceID  string `json:"instance_id"`
	DisplayName string `json:"display_name"`
	EndpointURL string `json:"endpoint_url"`
	PublicKey   string `json:"public_key"`
	Challenge   string `json:"challenge"`
}

type pairVerification struct {
	Challenge string `json:"challenge"`
}

type pingResult struct {
	ProtocolVersion int    `json:"protocol_version"`
	ServerTime      string `json:"server_time"`
}

func strictObject(data []byte, target any) bool {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' || !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(target) == nil
}

// This mux is never registered on the UI/API mux. Every success goes through
// one encoder so the signed bytes are exactly the bytes on the wire.
func (f *Federation) gateway() *http.ServeMux {
	mux := http.NewServeMux()
	for _, name := range []string{"pair/accept", "pair/verify", "ping", "messages", "revoke"} {
		mux.HandleFunc("POST "+federationPrefix+name, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, federation.MaxEnvelopeBytes))
			if err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					writeError(w, r, failure(413, "payload_too_large"))
				} else {
					writeError(w, r, badRequest("invalid_body"))
				}
				return
			}
			result, err := f.receive(r, name, body)
			if err != nil {
				var api *apiError
				if errors.As(err, &api) && api.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "60")
				}
				writeError(w, r, federationError(err))
				return
			}
			raw, err := json.Marshal(result)
			if err != nil {
				writeError(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set(federation.HeaderAck, f.identity.SignAck(http.StatusOK, r.Header.Get(federation.HeaderNonce), raw))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		})
	}
	return mux
}

func (f *Federation) receive(r *http.Request, name string, body []byte) (any, error) {
	unauthorized := failure(401, "invalid_signature")
	var peer *model.FederationPeer
	var accept pairAcceptance
	var key string
	if name == "pair/accept" {
		if !strictObject(body, &accept) {
			return nil, unauthorized
		}
		key = accept.PublicKey
	} else {
		var err error
		peer, err = f.store.FederationSigner(r.Header.Get(federation.HeaderInstance))
		if err != nil {
			return nil, unauthorized
		}
		key = peer.PublicKeyB64
	}
	pub, err := federation.ParsePublicKey(key)
	if err != nil {
		return nil, unauthorized
	}
	auth, err := federation.VerifyRequest(r, f.identity.InstanceID(), pub, body, time.Now())
	if errors.Is(err, federation.ErrTimestampSkew) {
		return nil, failure(401, "timestamp_skew")
	}
	if err != nil || auth.InstanceID == f.identity.InstanceID() {
		return nil, unauthorized
	}
	ok := response{"ok": true}
	if name == "pair/accept" {
		return ok, f.acceptCallback(r.Context(), auth, accept)
	}
	// Consume even a paused peer's signed request so it cannot be replayed after resume.
	fresh, err := f.store.RecordFederationNonce(auth.InstanceID, auth.Nonce, auth.ExpiresAtUnix)
	if err != nil {
		return nil, err
	}
	if !fresh {
		return nil, model.ErrFederationReplay
	}
	if peer.RevokedAt != "" {
		return nil, failure(401, "peer_revoked")
	}
	if peer.State == "paused" && name != "revoke" {
		return nil, failure(503, "peer_paused")
	}
	if (name == "pair/verify" && peer.State != "pairing") ||
		(name != "pair/verify" && peer.State != "active" && !(peer.State == "paused" && name == "revoke")) {
		return nil, unauthorized
	}
	switch name {
	case "pair/verify":
		var v pairVerification
		challenge, pending := f.challenges.Load(peer.ID)
		if !pending || !strictObject(body, &v) || subtle.ConstantTimeCompare([]byte(challenge.(string)), []byte(v.Challenge)) != 1 {
			return nil, unauthorized
		}
		return ok, f.store.ActivateFederationPeer(peer.ID)
	case "ping":
		return pingResult{1, time.Now().UTC().Format(time.RFC3339Nano)}, f.store.MarkFederationPeerSeen(peer.ID)
	case "revoke":
		return ok, f.store.RevokeFederationPeer(peer.ID, auth.InstanceID, true)
	case "messages":
		return ok, f.receiveMessage(r.Context(), *peer, body)
	}
	return nil, unauthorized
}

func (f *Federation) acceptCallback(ctx context.Context, auth federation.VerifiedRequest, a pairAcceptance) error {
	challenge, err := base64.RawURLEncoding.Strict().DecodeString(a.Challenge)
	if err != nil || len(challenge) != 32 || auth.InstanceID != a.InstanceID || len(a.DisplayName) > 1024 {
		return failure(401, "invalid_pairing")
	}
	endpoint, err := federation.NormalizeEndpointURL(a.EndpointURL)
	if err != nil {
		return badRequest("invalid_endpoint")
	}
	p, err := f.store.AcceptFederationInvite(a.InviteID, a.Secret, auth, model.FederationPeer{
		DisplayName: a.DisplayName, PublicKeyB64: a.PublicKey, EndpointURL: endpoint,
	})
	if errors.Is(err, model.ErrFederationInviteInvalid) {
		return failure(401, "invalid_invite")
	}
	if err != nil {
		return err
	}
	if _, err = f.post(ctx, *p, "pair/verify", pairVerification{a.Challenge}); err != nil {
		f.abandonPairing(p.ID)
		return failure(502, "callback_verification_failed")
	}
	if err = f.store.ActivateFederationPeer(p.ID); err != nil {
		f.abandonPairing(p.ID)
	}
	return err
}

// InboundMessage carries a signed exchange. A reply keeps the request's IDs
// and starts a new return path with hop=1 and visited_instances=[responder_instance_id].
type InboundMessage struct {
	ExchangeID        string   `json:"exchange_id"`
	RootCorrelationID string   `json:"root_correlation_id"`
	Kind              string   `json:"kind"`
	FromAlias         string   `json:"from_alias"`
	ToAlias           string   `json:"to_alias"`
	Hop               int      `json:"hop"`
	MaxHops           int      `json:"max_hops"`
	VisitedInstances  []string `json:"visited_instances"`
	ContentType       string   `json:"content_type"`
	Body              string   `json:"body"`
}

// InboundMessageHandler must recheck live policy and atomically claim the
// exchange (or correlate a reply) before returning success. No local authority
// or approval can be derived from this untrusted text.
type InboundMessageHandler interface {
	HandleInboundMessage(context.Context, model.FederationPeer, model.FederationLink, InboundMessage) error
}

func (f *Federation) receiveMessage(ctx context.Context, peer model.FederationPeer, raw []byte) error {
	var m InboundMessage
	if !strictObject(raw, &m) {
		return badRequest("invalid_envelope")
	}
	if len(m.Body) > federation.MaxBodyBytes {
		return failure(413, "payload_too_large")
	}
	if (m.Kind != "ask" && m.Kind != "notify" && m.Kind != "reply") ||
		(m.ContentType != "text/markdown" && m.ContentType != "text/plain") ||
		strings.TrimSpace(m.Body) == "" || !federation.ValidExchangeIDs(m.ExchangeID, m.RootCorrelationID) ||
		!federation.ValidSlug(m.FromAlias) || !federation.ValidSlug(m.ToAlias) {
		return badRequest("invalid_envelope")
	}
	if m.Hop < 1 || m.Hop > m.MaxHops || m.MaxHops > 4 || len(m.VisitedInstances) != m.Hop {
		return badRequest("loop_detected")
	}
	seen := map[string]bool{f.identity.InstanceID(): true}
	for _, id := range m.VisitedInstances {
		if seen[id] || !federation.ValidInstanceID(id) {
			return badRequest("loop_detected")
		}
		seen[id] = true
	}
	if m.VisitedInstances[m.Hop-1] != peer.InstanceID {
		return badRequest("invalid_envelope")
	}
	link, err := f.store.InboundFederationLink(peer.ID, m.ToAlias, m.FromAlias)
	if err != nil {
		return forbidden("link_inactive")
	}
	if link.State == "paused" {
		return forbidden("link_paused")
	}
	if link.State != "active" || (m.Kind != "reply" && link.Direction == "outbound_only") ||
		(m.Kind == "reply" && link.Direction == "inbound_only") {
		return forbidden("link_inactive")
	}
	if m.Hop > link.MaxHops {
		return badRequest("loop_detected")
	}
	if err := f.checkCoordinator(*link); err != nil {
		return forbidden("link_inactive")
	}
	if err := f.checkExchange(peer, *link, m); err != nil {
		return err
	}
	if f.Inbound == nil {
		return failure(503, "federation_unavailable")
	}
	m.MaxHops = min(m.MaxHops, link.MaxHops)
	err = f.Inbound.HandleInboundMessage(ctx, peer, *link, m)
	if errors.Is(err, model.ErrFederationRateLimited) {
		return failure(429, "rate_limited")
	}
	return err
}

// Cheap admission checks for new exchanges. The handler still owns the
// transactional quota check and deduplication when it persists a message.
func (f *Federation) checkExchange(peer model.FederationPeer, link model.FederationLink, m InboundMessage) error {
	existing, err := f.store.GetFederationExchange(peer.ID, m.ExchangeID)
	if err == nil {
		if existing.LinkID != link.ID || existing.RootCorrelationID != m.RootCorrelationID {
			return model.ErrFederationConflict
		}
		if m.Kind == "reply" && existing.Direction == "outbound" && existing.Kind == "ask" &&
			(existing.State == "sent_awaiting_reply" || existing.State == "completed") {
			return nil
		}
		if existing.Direction == "inbound" && existing.Kind == m.Kind && (existing.RequestMessageID != "" || existing.PayloadBody == m.Body) {
			return nil
		}
		return model.ErrFederationConflict
	}
	if !errors.Is(err, model.ErrFederationExchangeNotFound) {
		return err
	}
	if m.Kind == "reply" {
		return model.ErrFederationConflict
	}
	now := time.Now()
	byPeer, err := f.store.CountRecentFederationPeerExchanges(peer.ID, now)
	if err != nil {
		return err
	}
	byLink, err := f.store.CountRecentFederationLinkExchanges(link.ID, now)
	if err != nil {
		return err
	}
	open, err := f.store.CountOpenFederationExchanges(link.ID)
	if err != nil {
		return err
	}
	if byPeer >= peer.RateLimitPerHour || byLink >= link.RateLimitPerHour || open >= 4 {
		return failure(http.StatusTooManyRequests, "rate_limited")
	}
	return nil
}

type federationReceiver struct{ orch *orchestrator.Orchestrator }

func (r federationReceiver) HandleInboundMessage(ctx context.Context, p model.FederationPeer, l model.FederationLink, m InboundMessage) error {
	return r.orch.ReceiveFederation(ctx, model.FederationExchange{ID: m.ExchangeID, LinkID: l.ID, PeerID: p.ID, LocalThreadID: l.ThreadID,
		RootCorrelationID: m.RootCorrelationID, Kind: m.Kind, Hop: m.Hop, MaxHops: m.MaxHops, VisitedInstances: m.VisitedInstances, PayloadBody: m.Body})
}

func (f *Federation) sendMessage(ctx context.Context, p model.FederationPeer, l model.FederationLink, e model.FederationExchange) error {
	kind := e.Kind
	if e.State == "reply_queued_outbound" {
		kind = "reply"
	}
	_, err := f.post(ctx, p, "messages", InboundMessage{ExchangeID: e.ID, RootCorrelationID: e.RootCorrelationID,
		Kind: kind, FromAlias: l.LocalAlias, ToAlias: l.RemoteAlias, Hop: 1, MaxHops: min(e.MaxHops, l.MaxHops),
		VisitedInstances: []string{f.identity.InstanceID()}, ContentType: "text/markdown", Body: e.PayloadBody})
	return err
}
