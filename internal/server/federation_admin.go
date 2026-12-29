package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

func (s *Server) federationActor(r *http.Request) (model.ApprovalActor, error) {
	actor, err := s.approvalActor(r)
	if err != nil || !actor.CanManageFederation() {
		return model.ApprovalActor{}, forbidden(model.ErrFederationSSO.Error())
	}
	return actor, nil
}

type federationAdmin func(http.ResponseWriter, *http.Request, model.ApprovalActor) (any, error)

func (s *Server) federationAdminRoutes(mux *http.ServeMux) {
	f := s.federation
	if f == nil {
		return
	}
	register := func(method, path string, handle federationAdmin) {
		route(mux, method+" /api/federation/admin/"+path, func(w http.ResponseWriter, r *http.Request) (any, error) {
			w.Header().Set("Cache-Control", "no-store")
			actor, err := s.federationActor(r)
			if err != nil {
				return nil, err
			}
			value, err := handle(w, r, actor)
			return value, federationError(err)
		})
	}
	register("GET", "status", func(http.ResponseWriter, *http.Request, model.ApprovalActor) (any, error) {
		return response{"enabled": true, "instance_id": f.identity.InstanceID(),
			"public_key_fingerprint": federation.Fingerprint(f.identity.PublicKey()),
			"public_url":             f.publicURL, "display_name": f.displayName}, nil
	})
	register("POST", "invites", f.createInvite)
	register("GET", "invites", func(_ http.ResponseWriter, r *http.Request, _ model.ApprovalActor) (any, error) {
		v, err := f.store.ListFederationInvites(r.URL.Query().Get("include_redeemed") == "1")
		return response{"invites": v}, err
	})
	register("DELETE", "invites/{id}", func(_ http.ResponseWriter, r *http.Request, _ model.ApprovalActor) (any, error) {
		return response{"ok": true}, f.store.DeleteFederationInvite(r.PathValue("id"))
	})
	register("GET", "peers", func(http.ResponseWriter, *http.Request, model.ApprovalActor) (any, error) {
		peers, err := f.store.ListFederationPeers()
		if err != nil {
			return nil, err
		}
		type adminPeer struct {
			model.FederationPeer
			Fingerprint string `json:"public_key_fingerprint"`
		}
		rows := make([]adminPeer, 0, len(peers))
		for _, peer := range peers {
			key, err := federation.ParsePublicKey(peer.PublicKeyB64)
			if err != nil {
				return nil, err
			}
			rows = append(rows, adminPeer{peer, federation.Fingerprint(key)})
		}
		return response{"peers": rows}, nil
	})
	register("POST", "peers/accept", f.acceptInvite)
	register("PATCH", "peers/{id}", f.peerAction("patch"))
	for _, action := range []string{"ping", "pause", "resume", "revoke"} {
		register("POST", "peers/{id}/"+action, f.peerAction(action))
	}
	register("GET", "links", func(_ http.ResponseWriter, r *http.Request, _ model.ApprovalActor) (any, error) {
		v, err := f.store.ListFederationLinks(r.URL.Query().Get("peer_id"), r.URL.Query().Get("thread_id"))
		return response{"links": v}, err
	})
	register("POST", "links", f.saveLink)
	register("PATCH", "links/{id}", f.saveLink)
	register("DELETE", "links/{id}", func(_ http.ResponseWriter, r *http.Request, actor model.ApprovalActor) (any, error) {
		return response{"ok": true}, f.store.RevokeFederationLink(r.PathValue("id"), actor.Subject)
	})
	register("GET", "exchanges", f.listExchanges)
	register("GET", "exchanges/{id}", func(_ http.ResponseWriter, r *http.Request, _ model.ApprovalActor) (any, error) {
		var v *model.FederationExchange
		var err error
		if peer := r.URL.Query().Get("peer_id"); peer != "" {
			v, err = f.store.GetFederationExchange(peer, r.PathValue("id"))
		} else {
			v, err = f.store.LookupFederationExchange(r.PathValue("id"))
			if errors.Is(err, model.ErrFederationConflict) {
				return nil, conflict("Specify peer_id to identify this exchange")
			}
		}
		return response{"exchange": v}, err
	})
}

func adminObject(w http.ResponseWriter, r *http.Request, v any, optional bool) error {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*federation.MaxEnvelopeBytes))
	if err != nil {
		return err
	}
	if optional && len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if !strictObject(data, v) {
		return badRequest("Expected a JSON object with supported fields")
	}
	return nil
}

func (f *Federation) createInvite(w http.ResponseWriter, r *http.Request, actor model.ApprovalActor) (any, error) {
	req := struct {
		SlugHint string `json:"slug_hint"`
		Minutes  int    `json:"ttl_minutes"`
	}{Minutes: 15}
	if err := adminObject(w, r, &req, true); err != nil {
		return nil, err
	}
	id := "inv_" + rand.Text()
	if req.Minutes < 1 || req.Minutes > 15 {
		return nil, badRequest("Invite lifetime must be 1–15 minutes")
	}
	expiry := time.Now().UTC().Add(time.Duration(req.Minutes) * time.Minute)
	bundle, hash, err := f.identity.SignInvite(id, f.displayName, f.publicURL, expiry)
	if err != nil {
		return nil, err
	}
	invite, err := f.store.CreateFederationInvite(model.FederationInvite{ID: id, SlugHint: req.SlugHint,
		SecretHash: hash, ExpiresAt: expiry.Format(time.RFC3339Nano), CreatedBy: actor.Name, CreatedBySubject: actor.Subject})
	if err != nil {
		return nil, err
	}
	return response{"invite": bundle, "id": invite.ID, "expires_at": invite.ExpiresAt}, nil
}

func (f *Federation) acceptInvite(w http.ResponseWriter, r *http.Request, actor model.ApprovalActor) (any, error) {
	var req struct {
		Invite       string `json:"invite"`
		Slug         string `json:"slug"`
		DisplayName  string `json:"display_name"`
		Accent       string `json:"accent_color"`
		AllowPrivate bool   `json:"allow_private_endpoint"`
	}
	if err := adminObject(w, r, &req, false); err != nil {
		return nil, err
	}
	b, err := federation.ParseInvite(req.Invite, time.Now())
	if err != nil || b.InstanceID == f.identity.InstanceID() {
		return nil, model.ErrFederationInviteInvalid
	}
	if len(req.DisplayName) > 1024 {
		return nil, model.ErrFederationInvalid
	}
	if req.DisplayName == "" {
		req.DisplayName = b.DisplayName
	}
	if req.Slug == "" {
		req.Slug = "peer-" + b.InstanceID[len("inst_"):]
	}
	p, err := f.store.CreateFederationPeer(model.FederationPeer{Slug: req.Slug, AccentColor: req.Accent,
		DisplayName: req.DisplayName, InstanceID: b.InstanceID, EndpointURL: b.EndpointURL, PublicKeyB64: b.PublicKey,
		AllowPrivateEndpoint: req.AllowPrivate, CreatedBy: actor.Name, CreatedBySubject: actor.Subject})
	if err != nil {
		return nil, err
	}
	var random [32]byte
	rand.Read(random[:])
	challenge := base64.RawURLEncoding.EncodeToString(random[:])
	f.challenges.Store(p.ID, challenge)
	defer f.challenges.Delete(p.ID)
	_, err = f.post(r.Context(), *p, "pair/accept", pairAcceptance{
		InviteID: b.InviteID, Secret: b.Secret, InstanceID: f.identity.InstanceID(), PublicKey: f.identity.PublicKeyBase64(),
		DisplayName: f.displayName, EndpointURL: f.publicURL, Challenge: challenge,
	})
	if err == nil {
		verified, getErr := f.store.GetFederationPeer(p.ID)
		if getErr == nil && verified.State == "active" {
			return response{"peer": verified}, nil
		}
	}
	f.abandonPairing(p.ID)
	return nil, failure(502, "Pairing failed. Check the invite, endpoint reachability and callback signature.")
}

func (f *Federation) peerAction(action string) federationAdmin {
	return func(w http.ResponseWriter, r *http.Request, actor model.ApprovalActor) (any, error) {
		p, err := f.store.GetFederationPeer(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		if p.State != "active" && p.State != "paused" {
			return nil, model.ErrFederationInactive
		}
		switch action {
		case "patch":
			settings := struct {
				Name  string `json:"display_name"`
				Color string `json:"accent_color"`
				Rate  int    `json:"rate_limit_per_hour"`
			}{p.DisplayName, p.AccentColor, p.RateLimitPerHour}
			if err = adminObject(w, r, &settings, false); err != nil {
				return nil, err
			}
			err = f.store.UpdateFederationPeerSettings(p.ID, settings.Name, settings.Color, settings.Rate)
		case "ping":
			if p.State != "active" {
				return nil, model.ErrFederationInactive
			}
			start := time.Now()
			raw, postErr := f.post(r.Context(), *p, "ping", response{})
			var result pingResult
			if postErr != nil || json.Unmarshal(raw, &result) != nil || result.ProtocolVersion != 1 || result.ServerTime == "" {
				_ = f.store.UpdateFederationPeerError(p.ID, "Ping failed")
				return nil, failure(502, "Ping failed")
			}
			err = f.store.UpdateFederationPeerPing(p.ID, int(time.Since(start).Milliseconds()), result.ProtocolVersion)
		case "pause":
			err = f.store.UpdateFederationPeerState(p.ID, "paused")
		case "resume":
			err = f.store.UpdateFederationPeerState(p.ID, "active")
		case "revoke":
			err = f.store.RevokeFederationPeer(p.ID, actor.Subject, false)
			if err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				_, _ = f.post(ctx, *p, "revoke", response{})
			}
		}
		if err != nil {
			return nil, err
		}
		p, err = f.store.GetFederationPeer(p.ID)
		return response{"peer": p}, err
	}
}

// Only policy is mutable. Remapping an alias or a Coordinator requires
// revocation so a previous grant cannot silently change scope.
type linkPolicy struct {
	Direction         string `json:"direction"`
	ReplyPolicy       string `json:"reply_policy"`
	InboundMode       string `json:"inbound_mode"`
	MaxHops           int    `json:"max_hops"`
	RateLimit         int    `json:"rate_limit_per_hour"`
	State             string `json:"state"`
	AllowOrdinaryText *bool  `json:"allow_ordinary_text"`
}

func (f *Federation) saveLink(w http.ResponseWriter, r *http.Request, actor model.ApprovalActor) (any, error) {
	var link model.FederationLink
	var policy linkPolicy
	create := r.Method == "POST"
	if create {
		req := struct {
			PeerID      string `json:"peer_id"`
			ProjectID   string `json:"project_id"`
			ThreadID    string `json:"thread_id"`
			LocalAlias  string `json:"local_alias"`
			RemoteAlias string `json:"remote_alias"`
			linkPolicy
		}{linkPolicy: linkPolicy{Direction: "bidirectional", ReplyPolicy: "require_approval", InboundMode: "read_only", MaxHops: 3, RateLimit: 20, State: "active"}}
		if err := adminObject(w, r, &req, false); err != nil {
			return nil, err
		}
		policy = req.linkPolicy
		link = model.FederationLink{PeerID: req.PeerID, ProjectID: req.ProjectID, ThreadID: req.ThreadID, LocalAlias: req.LocalAlias,
			RemoteAlias: req.RemoteAlias, CreatedBy: actor.Name, CreatedBySubject: actor.Subject}
	} else {
		l, err := f.store.GetFederationLink(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		link = *l
		policy = linkPolicy{link.Direction, link.ReplyPolicy, link.InboundMode, link.MaxHops, link.RateLimitPerHour, link.State, nil}
		if err = adminObject(w, r, &policy, false); err != nil {
			return nil, err
		}
	}
	if policy.Direction != "bidirectional" && policy.Direction != "inbound_only" && policy.Direction != "outbound_only" ||
		policy.ReplyPolicy != "require_approval" && policy.ReplyPolicy != "auto_allow_replies" && policy.ReplyPolicy != "auto_allow_all" ||
		policy.InboundMode != "read_only" && policy.InboundMode != "standard" && policy.InboundMode != "trusted" ||
		policy.State != "active" && policy.State != "paused" ||
		policy.MaxHops < 1 || policy.MaxHops > 4 || policy.RateLimit < 1 {
		return nil, badRequest("Invalid link policy")
	}
	link.Direction, link.ReplyPolicy, link.InboundMode = policy.Direction, policy.ReplyPolicy, policy.InboundMode
	link.MaxHops, link.RateLimitPerHour, link.State = policy.MaxHops, policy.RateLimit, policy.State
	if err := f.checkCoordinator(link); err != nil {
		return nil, err
	}
	if create {
		l, err := f.store.CreateFederationLinkWithPolicy(link, policy.AllowOrdinaryText, actor)
		return response{"link": l}, err
	}
	if err := f.store.UpdateFederationLinkWithPolicy(link, policy.AllowOrdinaryText, actor); err != nil {
		return nil, err
	}
	l, err := f.store.GetFederationLink(link.ID)
	return response{"link": l}, err
}

func (f *Federation) checkCoordinator(link model.FederationLink) error {
	if link.ThreadID != "" && link.ThreadID == model.SVPID() {
		return model.ErrSVPPeer
	}
	t, err := f.store.GetThread(link.ThreadID)
	if err != nil {
		return err
	}
	if t == nil || t.Role != "coordinator" || t.Status == "resolved" || t.ProjectID != link.ProjectID {
		return badRequest("Choose an active Coordinator in this project")
	}
	if f.cfg.IsDriverDisabled(t.Driver) {
		return badRequest("Switch the Coordinator to an enabled driver")
	}
	if t.Driver == "agy" && link.InboundMode == "read_only" {
		var strict []string
		for _, name := range []string{"claude", "codex", "pi"} {
			if !f.cfg.IsDriverDisabled(name) {
				strict = append(strict, name)
			}
		}
		hint := "No strict read-only drivers are enabled."
		if len(strict) > 0 {
			hint = "Strict read-only drivers: " + strings.Join(strict, ", ") + "."
		}
		return badRequest("agy cannot enforce read_only. " + hint + " Switch the Coordinator or explicitly choose Standard (inbound_mode=standard) or Trusted (inbound_mode=trusted).")
	}
	return nil
}

func (f *Federation) listExchanges(_ http.ResponseWriter, r *http.Request, _ model.ApprovalActor) (any, error) {
	q := r.URL.Query()
	limit, offset := 50, 0
	var err error
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
	}
	if err == nil && q.Has("offset") {
		offset, err = strconv.Atoi(q.Get("offset"))
	}
	if err != nil || limit < 1 || limit > 100 || offset < 0 {
		return nil, badRequest("Invalid limit or offset")
	}
	rows, err := f.store.ListFederationExchanges(q.Get("peer_id"), q.Get("link_id"), q.Get("approval_request_id"), limit, offset)
	return response{"exchanges": rows}, err
}
