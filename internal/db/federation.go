package db

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

const fedInviteColumns = `id, slug_hint, secret_hash, created_by, created_by_subject, created_at, expires_at, redeemed_at,
		redeemed_by_instance_id`

func scanFederationInvite(s scanner) (model.FederationInvite, error) {
	var v model.FederationInvite
	err := s.Scan(&v.ID, &v.SlugHint, &v.SecretHash, &v.CreatedBy, &v.CreatedBySubject, &v.CreatedAt, &v.ExpiresAt,
		&v.RedeemedAt, &v.RedeemedByInstanceID)
	return v, err
}

const fedPeerColumns = `id, slug, instance_id, display_name, endpoint_url, public_key_b64, protocol_version, state,
		allow_private_endpoint, accent_color, rate_limit_per_hour, last_seen_at, last_ping_ms, last_error,
		created_by, created_by_subject, created_at, updated_at, revoked_at`

func scanFederationPeer(s scanner) (model.FederationPeer, error) {
	var v model.FederationPeer
	err := s.Scan(&v.ID, &v.Slug, &v.InstanceID, &v.DisplayName, &v.EndpointURL, &v.PublicKeyB64,
		&v.ProtocolVersion, &v.State, &v.AllowPrivateEndpoint, &v.AccentColor, &v.RateLimitPerHour,
		&v.LastSeenAt, &v.LastPingMS, &v.LastError, &v.CreatedBy, &v.CreatedBySubject, &v.CreatedAt,
		&v.UpdatedAt, &v.RevokedAt)
	return v, err
}

const fedLinkColumns = `id, peer_id, project_id, thread_id, local_alias, remote_alias, direction, reply_policy,
		inbound_mode, max_hops, rate_limit_per_hour, state, created_by, created_by_subject, created_at,
		updated_at, revoked_at`

func scanFederationLink(s scanner) (model.FederationLink, error) {
	var v model.FederationLink
	err := s.Scan(&v.ID, &v.PeerID, &v.ProjectID, &v.ThreadID, &v.LocalAlias, &v.RemoteAlias, &v.Direction,
		&v.ReplyPolicy, &v.InboundMode, &v.MaxHops, &v.RateLimitPerHour, &v.State, &v.CreatedBy,
		&v.CreatedBySubject, &v.CreatedAt, &v.UpdatedAt, &v.RevokedAt)
	return v, err
}

const fedExchangeColumns = `id, link_id, peer_id, direction, kind, root_correlation_id, hop, max_hops, visited_instances_json,
		local_thread_id, request_message_id, reply_message_id, approval_request_id, payload_body,
		payload_sha256, state, attempts, next_attempt_at, last_error, created_at, updated_at, expires_at`

func scanFederationExchange(s scanner) (model.FederationExchange, error) {
	var v model.FederationExchange
	var visited string
	err := s.Scan(&v.ID, &v.LinkID, &v.PeerID, &v.Direction, &v.Kind, &v.RootCorrelationID, &v.Hop, &v.MaxHops,
		&visited, &v.LocalThreadID, &v.RequestMessageID, &v.ReplyMessageID, &v.ApprovalRequestID,
		&v.PayloadBody, &v.PayloadSHA256, &v.State, &v.Attempts, &v.NextAttemptAt, &v.LastError,
		&v.CreatedAt, &v.UpdatedAt, &v.ExpiresAt)
	if err == nil {
		err = json.Unmarshal([]byte(visited), &v.VisitedInstances)
	}
	return v, err
}

// Keep all timestamps in the store's fixed-width UTC format so indexed
// range predicates also work for wire timestamps with offsets or fractions.
func federationTime(value string) (string, error) {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "", model.ErrFederationInvalid
	}
	return at.UTC().Format(timestampLayout), nil
}

func fedRow[T any](row *sql.Row, scan func(scanner) (T, error), missing error) (*T, error) {
	v, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (d *Database) CreateFederationInvite(v model.FederationInvite) (*model.FederationInvite, error) {
	expires, err := federationTime(v.ExpiresAt)
	hash, hashErr := hex.DecodeString(v.SecretHash)
	if err != nil || hashErr != nil || len(hash) != sha256.Size || (v.SlugHint != "" && !federation.ValidSlug(v.SlugHint)) {
		return nil, model.ErrFederationInviteInvalid
	}
	if v.ID == "" {
		v.ID = newID("inv")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return one(d.conn.QueryRow(`INSERT INTO federation_invites
		(id,slug_hint,secret_hash,created_by,created_by_subject,created_at,expires_at)
		VALUES (?,?,?,?,?,?,?) RETURNING `+fedInviteColumns, v.ID, v.SlugHint, v.SecretHash,
		v.CreatedBy, v.CreatedBySubject, now(), expires), scanFederationInvite)
}

func (d *Database) GetFederationInvite(id string) (*model.FederationInvite, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fedRow(d.conn.QueryRow("SELECT "+fedInviteColumns+" FROM federation_invites WHERE id=?", id),
		scanFederationInvite, model.ErrFederationInviteInvalid)
}

func (d *Database) ListActiveFederationInvites() ([]model.FederationInvite, error) {
	return d.ListFederationInvites(false)
}

func (d *Database) ListFederationInvites(includeRedeemed bool) ([]model.FederationInvite, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanFederationInvite, "SELECT "+fedInviteColumns+
		" FROM federation_invites WHERE (redeemed_at='' AND expires_at>?) OR (? AND redeemed_at!='') ORDER BY created_at DESC", now(), includeRedeemed)
}

func (d *Database) DeleteFederationInvite(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	ok, err := affected(d.conn.Exec("DELETE FROM federation_invites WHERE id=? AND redeemed_at=''", id))
	if err == nil && !ok {
		return model.ErrFederationInviteInvalid
	}
	return err
}

// RedeemFederationInvite takes the base64url secret from the signed invite.
// BEGIN IMMEDIATE covers verification and consumption across DB handles.
func (d *Database) RedeemFederationInvite(id, secret, instanceID string) (*model.FederationInvite, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.FederationInvite, error) {
		return redeemFederationInvite(tx, id, secret, instanceID)
	})
}

func redeemFederationInvite(tx *sql.Tx, id, secret, instanceID string) (*model.FederationInvite, error) {
	var stored string
	err := tx.QueryRow("SELECT secret_hash FROM federation_invites WHERE id=?", id).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	hash := federation.HashInviteSecret(secret)
	if subtle.ConstantTimeCompare([]byte(hash), []byte(stored)) != 1 || instanceID == "" {
		return nil, model.ErrFederationInviteInvalid
	}
	at := now()
	return fedRow(tx.QueryRow(`UPDATE federation_invites SET redeemed_at=?, redeemed_by_instance_id=?
			WHERE id=? AND redeemed_at='' AND expires_at>? RETURNING `+fedInviteColumns,
		at, instanceID, id, at), scanFederationInvite, model.ErrFederationInviteInvalid)
}

func (d *Database) RecordFederationNonce(peerInstanceID, nonce string, expiresAtUnix int64) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return recordFederationNonce(d.conn, peerInstanceID, nonce, expiresAtUnix)
}

func recordFederationNonce(q queryer, peerInstanceID, nonce string, expiresAtUnix int64) (bool, error) {
	return affected(q.Exec(`INSERT OR IGNORE INTO federation_seen_nonces(peer_instance_id,nonce,expires_at)
		VALUES (?,?,?)`, peerInstanceID, nonce, expiresAtUnix))
}

// PruneExpiredFederationNonces takes an exclusive cutoff (now minus the replay grace period).
func (d *Database) PruneExpiredFederationNonces(cutoffUnix int64) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := d.conn.Exec("DELETE FROM federation_seen_nonces WHERE expires_at < ?", cutoffUnix)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (d *Database) CreateFederationPeer(p model.FederationPeer) (*model.FederationPeer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return insertFederationPeer(d.conn, p)
}

func insertFederationPeer(q queryer, p model.FederationPeer) (*model.FederationPeer, error) {
	if p.ID == "" {
		p.ID = newID("peer")
	}
	p.State = defaultString(p.State, "pairing")
	if p.ProtocolVersion == 0 {
		p.ProtocolVersion = 1
	}
	if p.RateLimitPerHour == 0 {
		p.RateLimitPerHour = 60
	}
	endpoint, err := federation.NormalizeEndpointURL(p.EndpointURL)
	if err != nil {
		return nil, err
	}
	pub, err := federation.ParsePublicKey(p.PublicKeyB64)
	if err != nil || !model.ValidFederationPeerID(p.ID) || !federation.ValidSlug(p.Slug) ||
		federation.InstanceID(pub) != p.InstanceID ||
		!federation.ValidAccentColor(p.AccentColor) || p.RateLimitPerHour < 1 ||
		p.ProtocolVersion != 1 || (p.State != "pairing" && p.State != "active") {
		return nil, model.ErrFederationInvalid
	}
	at := now()
	return fedRow(q.QueryRow(`INSERT INTO federation_peers
		(id,slug,instance_id,display_name,endpoint_url,public_key_b64,protocol_version,state,
		allow_private_endpoint,accent_color,rate_limit_per_hour,created_by,created_by_subject,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING RETURNING `+fedPeerColumns,
		p.ID, p.Slug, p.InstanceID, p.DisplayName, endpoint, p.PublicKeyB64, p.ProtocolVersion, p.State,
		p.AllowPrivateEndpoint, p.AccentColor, p.RateLimitPerHour, p.CreatedBy, p.CreatedBySubject, at, at), scanFederationPeer, model.ErrFederationConflict)
}

func (d *Database) federationPeer(where, value string) (*model.FederationPeer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fedRow(d.conn.QueryRow("SELECT "+fedPeerColumns+" FROM federation_peers WHERE "+where, value),
		scanFederationPeer, model.ErrFederationPeerNotFound)
}

func (d *Database) GetFederationPeer(id string) (*model.FederationPeer, error) {
	return d.federationPeer("id=?", id)
}

func (d *Database) GetFederationPeerByInstanceID(instanceID string) (*model.FederationPeer, error) {
	return d.federationPeer("instance_id=? AND revoked_at=''", instanceID)
}

// The gateway can authenticate a revoked sender to return peer_revoked.
// Prefer any current pairing and never use this lookup for dispatch.
func (d *Database) FederationSigner(instanceID string) (*model.FederationPeer, error) {
	return d.federationPeer("instance_id=? ORDER BY (revoked_at='') DESC,created_at DESC LIMIT 1", instanceID)
}

func (d *Database) GetFederationPeerBySlug(slug string) (*model.FederationPeer, error) {
	return d.federationPeer("slug=? AND revoked_at=''", slug)
}

func (d *Database) ListFederationPeers() ([]model.FederationPeer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanFederationPeer, "SELECT "+fedPeerColumns+" FROM federation_peers ORDER BY slug,created_at")
}

func (d *Database) updateFederationPeer(id, fields string, args ...any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	ok, err := affected(d.conn.Exec("UPDATE federation_peers SET "+fields+",updated_at=? WHERE id=? AND revoked_at=''",
		append(args, now(), id)...))
	if err == nil && !ok {
		return model.ErrFederationPeerNotFound
	}
	return err
}

// Revocation must go through RevokeFederationPeer to invalidate grants.
func (d *Database) UpdateFederationPeerState(id, state string) error {
	if state != "active" && state != "paused" {
		return model.ErrFederationInvalid
	}
	return d.transitionFederationPeer(id, state, false)
}

// Promotion is reserved for the callback handshake. Admin resume must never
// turn a pending or revoked peer into a trusted endpoint.
func (d *Database) ActivateFederationPeer(id string) error {
	return d.transitionFederationPeer(id, "active", true)
}

func (d *Database) transitionFederationPeer(id, state string, pairing bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		ok, err := affected(tx.Exec(`UPDATE federation_peers SET state=?,updated_at=?
        WHERE id=? AND revoked_at='' AND (state='pairing')=?`, state, now(), id, pairing))
		if err != nil {
			return false, err
		}
		if !ok {
			return false, model.ErrFederationConflict
		}
		if state == "paused" {
			return true, cancelFedPending(tx, "peer_id", id, false)
		}
		return true, nil
	})
	return err
}

func (d *Database) UpdateFederationPeerSettings(id, displayName, accent string, rate int) error {
	if !federation.ValidAccentColor(accent) || rate < 1 || len(displayName) > 1024 {
		return model.ErrFederationInvalid
	}
	return d.updateFederationPeer(id, "display_name=?,accent_color=?,rate_limit_per_hour=?", displayName, accent, rate)
}

func (d *Database) MarkFederationPeerSeen(id string) error {
	return d.updateFederationPeer(id, "last_seen_at=?", now())
}

func (d *Database) UpdateFederationPeerAccent(id, color string) error {
	if !federation.ValidAccentColor(color) {
		return model.ErrFederationInvalid
	}
	return d.updateFederationPeer(id, "accent_color=?", color)
}

func (d *Database) UpdateFederationPeerPing(id string, latencyMS, version int) error {
	if latencyMS < 0 || version < 1 {
		return model.ErrFederationInvalid
	}
	return d.updateFederationPeer(id, "last_seen_at=?,last_ping_ms=?,protocol_version=?,last_error=''", now(), latencyMS, version)
}

func (d *Database) UpdateFederationPeerError(id, message string) error {
	return d.updateFederationPeer(id, "last_error=?", message)
}

func (d *Database) CreateFederationLink(l model.FederationLink) (*model.FederationLink, error) {
	return d.CreateFederationLinkWithPolicy(l, nil, model.ApprovalActor{})
}

func (d *Database) CreateFederationLinkWithPolicy(l model.FederationLink, allow *bool, actor model.ApprovalActor) (*model.FederationLink, error) {
	if l.ThreadID != "" && l.ThreadID == model.SVPID() {
		return nil, model.ErrSVPPeer
	}
	if !federation.ValidSlug(l.LocalAlias) || !federation.ValidSlug(l.RemoteAlias) || l.RateLimitPerHour < 0 {
		return nil, model.ErrFederationInvalid
	}
	if l.ID == "" {
		l.ID = newID("flink")
	}
	if l.MaxHops == 0 {
		l.MaxHops = 3
	}
	if l.RateLimitPerHour == 0 {
		l.RateLimitPerHour = 20
	}
	l.Direction = defaultString(l.Direction, "bidirectional")
	l.ReplyPolicy = defaultString(l.ReplyPolicy, "require_approval")
	l.InboundMode = defaultString(l.InboundMode, "read_only")
	l.State = defaultString(l.State, "active")
	if l.State != "active" && l.State != "paused" {
		return nil, model.ErrFederationInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.FederationLink, error) {
		if err := requireActiveCoordinator(tx, l.ProjectID, l.ThreadID); err != nil {
			return nil, err
		}
		at := now()
		link, err := fedRow(tx.QueryRow(`INSERT INTO federation_links
			(id,peer_id,project_id,thread_id,local_alias,remote_alias,direction,reply_policy,inbound_mode,
			max_hops,rate_limit_per_hour,created_by,created_by_subject,created_at,updated_at,state)
			SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,? FROM federation_peers WHERE id=? AND state='active'
            ON CONFLICT DO NOTHING RETURNING `+fedLinkColumns, l.ID, l.PeerID, l.ProjectID, l.ThreadID, l.LocalAlias, l.RemoteAlias,
			l.Direction, l.ReplyPolicy, l.InboundMode, l.MaxHops, l.RateLimitPerHour, l.CreatedBy, l.CreatedBySubject,
			at, at, l.State, l.PeerID), scanFederationLink, model.ErrFederationInactive)
		if err != nil {
			return nil, err
		}
		if err = setFederationRule(tx, l, allow, actor); err != nil {
			return nil, err
		}
		link.AllowOrdinaryText, err = federationRule(tx, l)
		return link, err
	})
}

func getFederationLink(q queryer, id string) (*model.FederationLink, error) {
	return fedRow(q.QueryRow("SELECT "+fedLinkColumns+" FROM federation_links WHERE id=?", id),
		scanFederationLink, model.ErrFederationLinkNotFound)
}

func (d *Database) GetFederationLink(id string) (*model.FederationLink, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l, err := getFederationLink(d.conn, id)
	if err == nil && l.RevokedAt == "" {
		l.AllowOrdinaryText, err = federationRule(d.conn, *l)
	}
	return l, err
}

// Empty peer and thread filters list all links, including revoked links.
func (d *Database) ListFederationLinks(peerID, threadID string) ([]model.FederationLink, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	links, err := collect(d.conn, scanFederationLink, "SELECT "+fedLinkColumns+` FROM federation_links
		WHERE (?='' OR peer_id=?) AND (?='' OR thread_id=?) ORDER BY created_at,id`, peerID, peerID, threadID, threadID)
	if err != nil {
		return nil, err
	}
	for i, l := range links {
		if l.RevokedAt == "" {
			links[i].AllowOrdinaryText, err = federationRule(d.conn, l)
			if err != nil {
				return nil, err
			}
		}
	}
	return links, nil
}

// Change policy only. Remapping either alias or Coordinator requires revoking
// the old link and its exact grant before establishing a new one.
func (d *Database) UpdateFederationLink(l model.FederationLink) error {
	return d.UpdateFederationLinkWithPolicy(l, nil, model.ApprovalActor{})
}

func (d *Database) UpdateFederationLinkWithPolicy(l model.FederationLink, allow *bool, actor model.ApprovalActor) error {
	if l.ThreadID != "" && l.ThreadID == model.SVPID() {
		return model.ErrSVPPeer
	}
	if (l.State != "active" && l.State != "paused") || l.RateLimitPerHour <= 0 {
		return model.ErrFederationInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		ok, err := affected(tx.Exec(`UPDATE federation_links SET direction=?,reply_policy=?,inbound_mode=?,
		max_hops=?,rate_limit_per_hour=?,state=?,updated_at=? WHERE id=? AND revoked_at=''
		AND peer_id=? AND project_id=? AND thread_id=? AND local_alias=? AND remote_alias=?`,
			l.Direction, l.ReplyPolicy, l.InboundMode, l.MaxHops, l.RateLimitPerHour, l.State, now(),
			l.ID, l.PeerID, l.ProjectID, l.ThreadID, l.LocalAlias, l.RemoteAlias))
		if err == nil && !ok {
			return false, model.ErrFederationLinkNotFound
		}
		if err != nil {
			return false, err
		}
		if l.State == "paused" {
			if err := cancelFedPending(tx, "link_id", l.ID, false); err != nil {
				return false, err
			}
		}
		return true, setFederationRule(tx, l, allow, actor)
	})
	return err
}

// Pause discards unclaimed input. Revocation also cancels outbound drafts.
// Replies have already completed their exchange, but their queued turn may
// still be waiting behind another turn on the receiving Coordinator.
func cancelFedPending(tx *sql.Tx, column, id string, revoke bool) error {
	if _, err := tx.Exec(`UPDATE federation_exchanges SET state='cancelled',updated_at=?,next_attempt_at=''
        WHERE (state='inbound_queued' OR (? AND state IN ('awaiting_approval','awaiting_reply_approval','queued_outbound','reply_queued_outbound')))
        AND `+column+"=?", now(), revoke, id); err != nil {
		return err
	}
	return deleteFederationQueue(tx, column+"=?", id)
}

// The predicate is internal SQL. Match message IDs rather than exchange IDs,
// which are unique only within a peer.
func deleteFederationQueue(tx *sql.Tx, predicate string, value string) error {
	_, err := tx.Exec(`DELETE FROM queued_turns WHERE
        (sender_role IN ('remote_peer_request','remote_peer_notify') AND id IN
          (SELECT request_message_id FROM federation_exchanges WHERE direction='inbound' AND `+predicate+`))
        OR (sender_role='remote_peer_reply' AND id IN
          (SELECT reply_message_id FROM federation_exchanges WHERE direction='outbound' AND `+predicate+"))", value, value)
	return err
}

const revokeFedRules = `UPDATE approval_rules SET revoked_at=?,revoked_by_subject=?
	WHERE revoked_at='' AND category='external_message'`

func (d *Database) RevokeFederationPeer(id, subject string, remote bool) error {
	state := "revoked"
	if remote {
		state = "revoked_by_remote"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		at := now()
		var zero struct{}
		ok, err := affected(tx.Exec(`UPDATE federation_peers SET state=?,updated_at=?,revoked_at=?
			WHERE id=? AND revoked_at=''`, state, at, at, id))
		if err != nil {
			return zero, err
		}
		if !ok {
			return zero, model.ErrFederationPeerNotFound
		}
		if _, err := tx.Exec(`UPDATE federation_links SET state=?,updated_at=?,revoked_at=?
			WHERE peer_id=? AND revoked_at=''`, state, at, at, id); err != nil {
			return zero, err
		}
		if err := cancelFedPending(tx, "peer_id", id, true); err != nil {
			return zero, err
		}
		if err := dismissFederationCards(tx); err != nil {
			return zero, err
		}
		// A literal prefix avoids treating the underscore in peer IDs as a wildcard.
		_, err = tx.Exec(revokeFedRules+" AND instr(target_pattern,?)=1", at, subject, "federation:"+id+"/")
		return zero, err
	})
	return err
}

// RevokeFederationLink implements a soft delete, preserving the exchange audit trail.
func (d *Database) RevokeFederationLink(id, subject string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		var zero struct{}
		at := now()
		l, err := fedRow(tx.QueryRow(`UPDATE federation_links SET state='revoked',updated_at=?,revoked_at=?
			WHERE id=? AND revoked_at='' RETURNING `+fedLinkColumns, at, at, id),
			scanFederationLink, model.ErrFederationLinkNotFound)
		if err != nil {
			return zero, err
		}
		target, err := federation.ApprovalTarget(l.PeerID, l.RemoteAlias)
		if err != nil {
			return zero, err
		}
		if err := cancelFedPending(tx, "link_id", id, true); err != nil {
			return zero, err
		}
		if err := dismissFederationCards(tx); err != nil {
			return zero, err
		}
		_, err = tx.Exec(revokeFedRules+" AND project_id=? AND match_mode='exact' AND target_pattern=?",
			at, subject, l.ProjectID, target)
		return zero, err
	})
	return err
}

func getFederationExchange(q queryer, peerID, id string) (*model.FederationExchange, error) {
	return fedRow(q.QueryRow("SELECT "+fedExchangeColumns+" FROM federation_exchanges WHERE peer_id=? AND id=?", peerID, id),
		scanFederationExchange, model.ErrFederationExchangeNotFound)
}

func (d *Database) GetFederationExchange(peerID, id string) (*model.FederationExchange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return getFederationExchange(d.conn, peerID, id)
}

func insertFederationExchange(tx *sql.Tx, e model.FederationExchange) (*model.FederationExchange, error) {
	l, err := getFederationLink(tx, e.LinkID)
	if err != nil {
		return nil, err
	}
	if l.State != "active" || l.PeerID != e.PeerID || l.ThreadID != e.LocalThreadID ||
		(l.Direction == "inbound_only" && e.Direction == "outbound") ||
		(l.Direction == "outbound_only" && e.Direction == "inbound") {
		return nil, model.ErrFederationInactive
	}
	if l.ThreadID == model.SVPID() {
		return nil, model.ErrSVPPeer
	}
	if e.Hop == 0 {
		e.Hop = 1
	}
	if e.MaxHops == 0 {
		e.MaxHops = l.MaxHops
	}
	if e.Hop < 1 || e.Hop > e.MaxHops || e.MaxHops > l.MaxHops ||
		!utf8.ValidString(e.PayloadBody) || len(e.PayloadBody) > federation.MaxBodyBytes {
		return nil, model.ErrFederationInvalid
	}
	sha := sha256.Sum256([]byte(e.PayloadBody))
	hash := hex.EncodeToString(sha[:])
	if e.PayloadSHA256 != "" && e.PayloadSHA256 != hash {
		return nil, model.ErrFederationInvalid
	}
	if e.NextAttemptAt != "" {
		e.NextAttemptAt, err = federationTime(e.NextAttemptAt)
		if err != nil {
			return nil, err
		}
	}
	expires, err := federationTime(e.ExpiresAt)
	if err != nil {
		return nil, err
	}
	visited, err := json.Marshal(nonNil(e.VisitedInstances))
	if err != nil {
		return nil, err
	}
	at := now()
	return fedRow(tx.QueryRow(`INSERT INTO federation_exchanges
		(id,link_id,peer_id,direction,kind,root_correlation_id,hop,max_hops,visited_instances_json,
		local_thread_id,request_message_id,reply_message_id,approval_request_id,payload_body,payload_sha256,
		state,next_attempt_at,created_at,updated_at,expires_at)
		SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,? FROM federation_peers WHERE id=? AND state='active'
		RETURNING `+fedExchangeColumns,
		e.ID, e.LinkID, e.PeerID, e.Direction, e.Kind, e.RootCorrelationID, e.Hop, e.MaxHops, string(visited),
		e.LocalThreadID, e.RequestMessageID, e.ReplyMessageID, e.ApprovalRequestID, e.PayloadBody, hash,
		e.State, e.NextAttemptAt, at, at, expires, e.PeerID), scanFederationExchange, model.ErrFederationInactive)
}

func (d *Database) CreateFederationExchange(e model.FederationExchange) (*model.FederationExchange, error) {
	if e.Direction == "inbound" {
		e.State = defaultString(e.State, "inbound_queued")
	} else {
		e.Direction = defaultString(e.Direction, "outbound")
		e.State = defaultString(e.State, "awaiting_approval")
		if e.ID == "" {
			e.ID = newID("fex")
		}
	}
	if !federation.ValidExchangeIDs(e.ID, e.RootCorrelationID) {
		return nil, model.ErrFederationInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.FederationExchange, error) {
		return insertFederationExchange(tx, e)
	})
}

// ClaimInboundFederationExchange serializes lookup and creation under BEGIN
// IMMEDIATE. Never dispatch a second turn or overwrite the original payload.
func (d *Database) ClaimInboundFederationExchange(e model.FederationExchange) (*model.FederationExchange, bool, error) {
	if e.PeerID == "" || e.LinkID == "" || !federation.ValidExchangeIDs(e.ID, e.RootCorrelationID) {
		return nil, false, model.ErrFederationInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	created := false
	out, err := transaction(d.conn, func(tx *sql.Tx) (*model.FederationExchange, error) {
		return claimInboundFederationExchange(tx, e, &created)
	})
	return out, created && err == nil, err
}

func claimInboundFederationExchange(tx *sql.Tx, e model.FederationExchange, created *bool) (*model.FederationExchange, error) {
	current, err := getFederationExchange(tx, e.PeerID, e.ID)
	if err == nil {
		if current.Direction != "inbound" || current.LinkID != e.LinkID {
			return nil, model.ErrFederationConflict
		}
		return current, nil
	}
	if !errors.Is(err, model.ErrFederationExchangeNotFound) {
		return nil, err
	}
	e.Direction, e.State = "inbound", "inbound_queued"
	*created = true
	return insertFederationExchange(tx, e)
}

func (d *Database) ListDueFederationExchanges(at time.Time, limit int) ([]model.FederationExchange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	stamp := at.UTC().Format(timestampLayout)
	return collect(d.conn, scanFederationExchange, "SELECT "+fedExchangeColumns+` FROM federation_exchanges e
		WHERE state IN ('queued_outbound','reply_queued_outbound') AND next_attempt_at<=? AND expires_at>?
		AND EXISTS (SELECT 1 FROM federation_links l JOIN federation_peers p ON p.id=l.peer_id
			WHERE l.id=e.link_id AND l.state='active' AND p.state='active' AND l.thread_id<>?
			AND ((e.state='reply_queued_outbound' AND l.direction!='outbound_only') OR (e.state='queued_outbound' AND l.direction!='inbound_only')))
		ORDER BY next_attempt_at,created_at,peer_id,id LIMIT ?`, stamp, stamp, model.SVPID(), limit)
}

// UpdateFederationExchange uses the snapshot read by the caller. A stale
// worker cannot resurrect a cancelled delivery or overwrite a newer retry.
func (d *Database) UpdateFederationExchange(previous model.FederationExchange, state string, attempts int, nextAttempt time.Time, lastError string) error {
	if attempts < previous.Attempts {
		return model.ErrFederationInvalid
	}
	next := ""
	if !nextAttempt.IsZero() {
		next = nextAttempt.UTC().Format(timestampLayout)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ok, err := affected(d.conn.Exec(`UPDATE federation_exchanges SET state=?,attempts=?,next_attempt_at=?,last_error=?,updated_at=?
		WHERE peer_id=? AND id=? AND state=? AND attempts=? AND updated_at=?
		AND state NOT IN ('cancelled','completed','denied','failed','expired')
		AND (? IN ('denied','expired','failed') OR EXISTS (SELECT 1 FROM federation_links l JOIN federation_peers p ON p.id=l.peer_id
            WHERE l.id=federation_exchanges.link_id AND l.state='active' AND p.state='active'))`,
		state, attempts, next, lastError, now(), previous.PeerID, previous.ID, previous.State, previous.Attempts, previous.UpdatedAt, state))
	if err == nil && !ok {
		return model.ErrFederationConflict
	}
	return err
}

func (d *Database) countFedExchanges(where string, args ...any) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var count int
	err := d.conn.QueryRow("SELECT count(*) FROM federation_exchanges WHERE "+where, args...).Scan(&count)
	return count, err
}

func (d *Database) CountRecentFederationLinkExchanges(linkID string, at time.Time) (int, error) {
	return d.countFedExchanges("link_id=? AND created_at>? AND created_at<=?", linkID,
		at.Add(-time.Hour).UTC().Format(timestampLayout), at.UTC().Format(timestampLayout))
}

func (d *Database) CountRecentFederationPeerExchanges(peerID string, at time.Time) (int, error) {
	return d.countFedExchanges("peer_id=? AND created_at>? AND created_at<=?", peerID,
		at.Add(-time.Hour).UTC().Format(timestampLayout), at.UTC().Format(timestampLayout))
}

func (d *Database) CountOpenFederationExchanges(linkID string) (int, error) {
	return d.countFedExchanges("link_id=? AND "+openFederationAsk, linkID)
}

// AcceptFederationInvite commits the nonce, invite consumption and pending
// peer together. Invalid self-signed requests cannot fill the nonce table.
// Only the local invite creator can choose the slug and grant authority.
func (d *Database) AcceptFederationInvite(id, secret string, auth federation.VerifiedRequest, peer model.FederationPeer) (*model.FederationPeer, error) {
	if !federation.ValidInstanceID(auth.InstanceID) {
		return nil, model.ErrFederationInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.FederationPeer, error) {
		fresh, err := recordFederationNonce(tx, auth.InstanceID, auth.Nonce, auth.ExpiresAtUnix)
		if err != nil {
			return nil, err
		}
		if !fresh {
			return nil, model.ErrFederationReplay
		}
		invite, err := redeemFederationInvite(tx, id, secret, auth.InstanceID)
		if err != nil {
			return nil, err
		}
		return insertFederationPeer(tx, model.FederationPeer{
			Slug:       defaultString(invite.SlugHint, "peer-"+auth.InstanceID[len("inst_"):]),
			InstanceID: auth.InstanceID, PublicKeyB64: peer.PublicKeyB64,
			EndpointURL: peer.EndpointURL, DisplayName: peer.DisplayName,
			CreatedBy: invite.CreatedBy, CreatedBySubject: invite.CreatedBySubject,
		})
	})
}

// An empty ID clears abandoned handshakes at exclusive startup. Active peers
// (including peers with links) are never deleted by handshake cleanup.
func (d *Database) DiscardFederationPairing(id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return affected(d.conn.Exec("DELETE FROM federation_peers WHERE state='pairing' AND (?='' OR id=?)", id, id))
}

func (d *Database) InboundFederationLink(peerID, localAlias, remoteAlias string) (*model.FederationLink, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fedRow(d.conn.QueryRow("SELECT "+fedLinkColumns+` FROM federation_links WHERE peer_id=?
		AND local_alias=? AND remote_alias=? AND revoked_at=''
		AND EXISTS (SELECT 1 FROM federation_peers WHERE id=? AND state='active')`,
		peerID, localAlias, remoteAlias, peerID), scanFederationLink, model.ErrFederationLinkNotFound)
}

// Exchange IDs are unique within a peer. A draft URL without a peer filter
// must resolve unambiguously, even if another peer used the same ID.
func (d *Database) LookupFederationExchange(id string) (*model.FederationExchange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, err := collect(d.conn, scanFederationExchange, "SELECT "+fedExchangeColumns+" FROM federation_exchanges WHERE id=? LIMIT 2", id)
	if err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		return nil, model.ErrFederationExchangeNotFound
	case 1:
		return &rows[0], nil
	default:
		return nil, model.ErrFederationConflict
	}
}

func (d *Database) ListFederationExchanges(peerID, linkID, approvalID string, limit, offset int) ([]model.FederationExchange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanFederationExchange, "SELECT "+fedExchangeColumns+` FROM federation_exchanges
		WHERE (?='' OR peer_id=?) AND (?='' OR link_id=?) AND (?='' OR approval_request_id=?)
		ORDER BY created_at DESC,peer_id,id LIMIT ? OFFSET ?`, peerID, peerID, linkID, linkID, approvalID, approvalID, limit, offset)
}
