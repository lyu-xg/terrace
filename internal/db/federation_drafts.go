package db

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

func federationIntent(l model.FederationLink) model.ApprovalIntent {
	return model.ApprovalIntent{Category: "external_message", Action: "Send external message", Target: "federation:" + l.PeerID + "/" + l.RemoteAlias, Scope: "once", Risk: "medium"}
}

func federationRule(q queryer, l model.FederationLink) (bool, error) {
	intent := federationIntent(l)
	rules, err := collect(q, scanApprovalRule, "SELECT "+approvalRuleColumns+` FROM approval_rules
        WHERE project_id=? AND category='external_message' AND match_mode='exact' AND target_pattern=? AND revoked_at=''`, l.ProjectID, intent.Target)
	if err != nil {
		return false, err
	}
	for _, r := range rules {
		if r.Matches(intent, time.Now()) {
			return true, nil
		}
	}
	return false, nil
}

func setFederationRule(tx *sql.Tx, l model.FederationLink, allow *bool, actor model.ApprovalActor) error {
	if allow == nil {
		return nil
	}
	if actor.Name == "" || actor.Subject == "" {
		return model.ErrApprovalUnavailable
	}
	if !actor.CanManageFederation() {
		return model.ErrFederationSSO
	}
	i := federationIntent(l)
	if !*allow {
		_, err := tx.Exec(revokeFedRules+" AND project_id=? AND match_mode='exact' AND target_pattern=?", now(), actor.Subject, l.ProjectID, i.Target)
		return err
	}
	if ok, err := federationRule(tx, l); err != nil || ok {
		return err
	}
	_, err := createApprovalRule(tx, model.ApprovalRule{ProjectID: l.ProjectID, Category: i.Category, TargetPattern: i.Target, MatchMode: "exact", MaxRisk: i.Risk}, actor, time.Now())
	return err
}

func liveFederationLink(tx queryer, linkID, threadID string) (*model.FederationLink, *model.FederationPeer, error) {
	l, err := getFederationLink(tx, linkID)
	if err != nil {
		return nil, nil, err
	}
	if l.State != "active" || l.ThreadID != threadID || threadID == model.SVPID() {
		return nil, nil, model.ErrFederationInactive
	}
	if err := requireActiveCoordinator(tx, l.ProjectID, threadID); err != nil {
		return nil, nil, err
	}
	p, err := fedRow(tx.QueryRow("SELECT "+fedPeerColumns+" FROM federation_peers WHERE id=? AND state='active'", l.PeerID), scanFederationPeer, model.ErrFederationInactive)
	return l, p, err
}

const openFederationAsk = `kind='ask' AND state IN
        ('awaiting_approval','queued_outbound','sent_awaiting_reply','inbound_queued','inbound_running')`

// Reserve space for asks before approval and delivery, so concurrent decisions
// cannot overfill a link between the check and the signed acknowledgement.
func checkFederationQuota(tx *sql.Tx, l *model.FederationLink, p *model.FederationPeer) error {
	var recent, peer, open int
	cutoff := time.Now().Add(-time.Hour).UTC().Format(timestampLayout)
	err := tx.QueryRow(`SELECT count(*) FILTER (WHERE link_id=? AND created_at>?),
      count(*) FILTER (WHERE created_at>?),
      count(*) FILTER (WHERE link_id=? AND `+openFederationAsk+`)
      FROM federation_exchanges WHERE peer_id=?`, l.ID, cutoff, cutoff, l.ID, p.ID).Scan(&recent, &peer, &open)
	if err != nil {
		return err
	}
	if recent >= l.RateLimitPerHour || peer >= p.RateLimitPerHour || open >= 4 {
		return model.ErrFederationRateLimited
	}
	return nil
}

var localReference = regexp.MustCompile(`(?i)(file://|thread://|(?:^|[[:space:](\x60"'])(?:/[^/]|~/|\.\.?/|[a-z]:[\\/]))`)

func federationPreview(p *model.FederationPeer, l *model.FederationLink, e model.FederationExchange, kind string) *model.ApprovalPreview {
	title := "Send federated " + kind + " to " + p.Slug + " / " + l.RemoteAlias
	if utf8.RuneCountInString(title) > model.MaxApprovalPreviewTitleRunes {
		title = "Send federated " + kind
	}
	preview := &model.ApprovalPreview{Title: title, Body: strings.ReplaceAll(e.PayloadBody, "\r\n", "\n"), Fields: []model.ApprovalPreviewField{
		{Label: "Peer", Value: p.Slug + " · " + p.InstanceID}, {Label: "Remote alias", Value: l.RemoteAlias},
		{Label: "Kind", Value: kind}, {Label: "Size", Value: fmt.Sprintf("%d bytes", len(e.PayloadBody))},
		{Label: "Hop", Value: fmt.Sprintf("1 / %d", e.MaxHops)},
	}}
	if localReference.MatchString(e.PayloadBody) {
		preview.Fields = append(preview.Fields, model.ApprovalPreviewField{Label: "Warning", Value: "May include local paths or private links. Check before sending."})
	}
	if utf8.RuneCountInString(preview.Body) > model.MaxApprovalPreviewBodyRunes {
		preview.Body = string([]rune(preview.Body)[:model.MaxApprovalPreviewBodyRunes])
		preview.Fields = append(preview.Fields, model.ApprovalPreviewField{Label: "Preview", Value: "Truncated. Review the full draft before approval."})
	}
	preview.Fields = append(preview.Fields, model.ApprovalPreviewField{Label: "Exchange ID", Value: e.ID})
	return preview
}

// DraftFederationMessage decides authorization and persists exactly the bytes
// represented by the card in a single write transaction. A reply reuses the
// inbound exchange. Its original request remains in the transcript.
func (d *Database) DraftFederationMessage(e model.FederationExchange, sourceID string, previous *model.PendingCoordinatorUpdate, approvalCards bool) (model.FederationDraft, error) {
	var result model.FederationDraft
	// Validate the entire draft, including the suffix omitted from a long preview.
	// Preserve the original bytes for hashing and dispatch.
	if len(e.PayloadBody) > federation.MaxBodyBytes || !utf8.ValidString(e.PayloadBody) || strings.TrimSpace(e.PayloadBody) == "" ||
		!model.ValidMultilineText(strings.ReplaceAll(e.PayloadBody, "\r\n", "\n")) {
		return result, model.ErrFederationInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (model.FederationDraft, error) {
		l, p, err := liveFederationLink(tx, e.LinkID, e.LocalThreadID)
		if err != nil {
			return result, err
		}
		kind := e.Kind
		reply := kind == "reply"
		if reply {
			prior, err := getFederationExchange(tx, p.ID, e.ID)
			if err != nil {
				return result, err
			}
			if prior.LinkID != l.ID || prior.Direction != "inbound" || prior.Kind != "ask" || prior.State != "inbound_running" || prior.ExpiresAt <= now() || l.Direction == "outbound_only" {
				return result, model.ErrFederationConflict
			}
			prior.PayloadBody = e.PayloadBody
			prior.MaxHops = min(l.MaxHops, prior.MaxHops)
			e = *prior
		} else {
			if kind != "ask" && kind != "notify" || l.Direction == "inbound_only" {
				return result, model.ErrFederationInactive
			}
			if err := checkFederationQuota(tx, l, p); err != nil {
				return result, err
			}
			e.ID, e.PeerID, e.Direction, e.RootCorrelationID = "fex_"+rand.Text(), p.ID, "outbound", "corr_"+rand.Text()
			e.Hop, e.MaxHops = 1, l.MaxHops
			e.ExpiresAt = time.Now().Add(24 * time.Hour).UTC().Format(timestampLayout)
		}
		e.PayloadSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(e.PayloadBody)))
		_, cause, err := approvalSourceContext(tx, l.ThreadID, sourceID)
		if err != nil {
			return result, err
		}
		// Explicit link policy never bypasses a mandatory approval floor.
		allow := (l.ReplyPolicy == "auto_allow_all" || reply && l.ReplyPolicy == "auto_allow_replies") &&
			(cause == nil || cause.ApprovalFloor == "")
		if !allow && !cause.SuppressesAutoApproval() {
			var mode string
			if err := tx.QueryRow("SELECT approval_mode FROM projects WHERE id=?", l.ProjectID).Scan(&mode); err != nil {
				return result, err
			}
			allow = model.ApprovalModeCovers(mode, "external_message")
			if !allow {
				allow, err = federationRule(tx, *l)
				if err != nil {
					return result, err
				}
			}
		}
		if allow {
			e.State = "queued_outbound"
			if reply {
				e.State = "reply_queued_outbound"
			}
		} else {
			intent := federationIntent(*l)
			intent.Preview = federationPreview(p, l, e, kind)
			if err := intent.Normalize(); err != nil {
				return result, err
			}
			card, err := requestApproval(tx, model.Approval{ApprovalIntent: intent, ThreadID: l.ThreadID, ProjectID: l.ProjectID, SourceMessageID: sourceID}, model.PendingCoordinatorUpdate{}, previous, approvalCards, true)
			if err != nil {
				return result, err
			}
			result.Approval, result.Thread = card.approval, card.thread
			e.State, e.ApprovalRequestID = "awaiting_approval", card.approval.ID
			if reply {
				e.State = "awaiting_reply_approval"
			}
		}
		if reply {
			_, err = tx.Exec(`UPDATE federation_exchanges SET payload_body=?,payload_sha256=?,state=?,max_hops=?,approval_request_id=?,updated_at=? WHERE peer_id=? AND id=?`, e.PayloadBody, e.PayloadSHA256, e.State, e.MaxHops, e.ApprovalRequestID, now(), e.PeerID, e.ID)
		} else {
			_, err = insertFederationExchange(tx, e)
		}
		result.Exchange = e
		return result, err
	})
}

func decideFederationDraft(tx *sql.Tx, a *model.Approval) error {
	e, err := fedRow(tx.QueryRow("SELECT "+fedExchangeColumns+` FROM federation_exchanges WHERE approval_request_id=? AND local_thread_id=? AND state IN ('awaiting_approval','awaiting_reply_approval')`, a.ID, a.ThreadID), scanFederationExchange, model.ErrApprovalUnavailable)
	if err != nil {
		return err
	}
	next := "denied"
	if a.Decision == "approved" {
		l, _, err := liveFederationLink(tx, e.LinkID, a.ThreadID)
		if err != nil {
			return err
		}
		reply := e.State == "awaiting_reply_approval"
		if a.Target != federationIntent(*l).Target || e.ExpiresAt <= now() || fmt.Sprintf("%x", sha256.Sum256([]byte(e.PayloadBody))) != e.PayloadSHA256 ||
			reply && l.Direction == "outbound_only" || !reply && l.Direction == "inbound_only" {
			return model.ErrApprovalConflict
		}
		next = "queued_outbound"
		if reply {
			next = "reply_queued_outbound"
		}
	}
	_, err = tx.Exec("UPDATE federation_exchanges SET state=?,updated_at=? WHERE peer_id=? AND id=?", next, now(), e.PeerID, e.ID)
	return err
}
