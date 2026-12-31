package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func migrateApprovals(tx *sql.Tx) error {
	_, err := tx.Exec(`
		CREATE TABLE approval_rules (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			category TEXT NOT NULL,
			target_pattern TEXT NOT NULL,
			match_mode TEXT NOT NULL CHECK (match_mode IN ('exact', 'glob')),
			expires_at TEXT NOT NULL DEFAULT '',
			max_risk TEXT NOT NULL CHECK (max_risk IN ('low', 'medium')),
			created_by TEXT NOT NULL,
			created_by_subject TEXT NOT NULL,
			created_at TEXT NOT NULL,
			revoked_at TEXT NOT NULL DEFAULT '',
			revoked_by_subject TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX idx_approval_rules_project ON approval_rules(project_id, category);
		CREATE TABLE approvals (
			request_id TEXT PRIMARY KEY REFERENCES thread_requests(id) ON DELETE CASCADE,
			category TEXT NOT NULL,
			action TEXT NOT NULL,
			target TEXT NOT NULL,
			scope TEXT NOT NULL CHECK (scope IN ('once', 'thread', 'project_rule')),
			risk TEXT NOT NULL CHECK (risk IN ('low', 'medium', 'high')),
			alternative TEXT NOT NULL DEFAULT '',
			decision TEXT NOT NULL DEFAULT '' CHECK (decision IN ('', 'approved', 'denied')),
			decision_source TEXT NOT NULL DEFAULT '',
			decision_scope TEXT NOT NULL DEFAULT '',
			decided_by TEXT NOT NULL DEFAULT '',
			decided_by_subject TEXT NOT NULL DEFAULT '',
			decided_at TEXT NOT NULL DEFAULT '',
			rule_id TEXT NOT NULL DEFAULT '',
			grant_request_id TEXT NOT NULL DEFAULT ''
		);`)
	return err
}

const approvalPreviewVersion = 41

const approvalColumns = `r.id, r.project_id, r.thread_id, r.source_message_id,
	a.category, a.action, a.target, a.scope, a.risk, a.alternative, a.preview_json,
	a.decision, a.decision_source, a.decision_scope, a.decided_by, a.decided_by_subject, a.decided_at, a.rule_id, a.grant_request_id,
	r.resolution_summary='` + approvalDeliveryInterrupted + `'`

const approvalQuery = "SELECT " + approvalColumns + " FROM approvals a JOIN thread_requests r ON r.id=a.request_id"

// Keep the existing flat preview format. Reserved keys never pass through
// the agent-facing preview decoder or participate in intent equality.
type storedApprovalPreview struct {
	*model.ApprovalPreview
	HeadSHA      string `json:"_head_sha,omitempty"`
	HeadThreadID string `json:"_head_thread_id,omitempty"`
}

func scanApproval(s scanner) (model.Approval, error) {
	var a model.Approval
	var previewJSON string
	err := s.Scan(&a.ID, &a.ProjectID, &a.ThreadID, &a.SourceMessageID, &a.Category, &a.Action,
		&a.Target, &a.Scope, &a.Risk, &a.Alternative, &previewJSON, &a.Decision, &a.DecisionSource, &a.DecisionScope, &a.DecidedBy,
		&a.DecidedBySubject, &a.DecidedAt, &a.RuleID, &a.GrantRequestID, &a.DeliveryInterrupted)
	if err == nil && previewJSON != "" {
		var preview storedApprovalPreview
		if previewErr := json.Unmarshal([]byte(previewJSON), &preview); previewErr != nil {
			slog.Warn("ignoring invalid approval preview_json", "request_id", a.ID, "thread_id", a.ThreadID, "error", previewErr)
			if a.Category == "git_push" || a.Category == "history_rewrite" {
				// Keep denial available but never approve an unreadable snapshot.
				a.HeadThreadID = a.ThreadID
			}
		} else {
			a.Preview, a.HeadSHA, a.HeadThreadID = preview.ApprovalPreview, preview.HeadSHA, preview.HeadThreadID
		}
	}
	a.Options = []string{"approved", "denied"}
	a.CanSaveRule = a.RuleEligible()
	return a, err
}

func getApproval(q queryer, threadID, id string) (*model.Approval, error) {
	return one(q.QueryRow(approvalQuery+" WHERE r.thread_id=? AND r.id=?", threadID, id), scanApproval)
}

func (d *Database) ListThreadApprovals(threadID string) ([]model.Approval, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanApproval, approvalQuery+" WHERE r.thread_id=? ORDER BY r.rowid", threadID)
}

const approvalRuleColumns = `id, project_id, category, target_pattern, match_mode, expires_at, max_risk,
	created_by, created_by_subject, created_at, revoked_at`

func scanApprovalRule(s scanner) (model.ApprovalRule, error) {
	var r model.ApprovalRule
	err := s.Scan(&r.ID, &r.ProjectID, &r.Category, &r.TargetPattern, &r.MatchMode, &r.ExpiresAt, &r.MaxRisk,
		&r.CreatedBy, &r.CreatedBySubject, &r.CreatedAt, &r.RevokedAt)
	return r, err
}

func (d *Database) ListApprovalRules(projectID string) ([]model.ApprovalRule, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanApprovalRule, "SELECT "+approvalRuleColumns+" FROM approval_rules WHERE project_id=? ORDER BY rowid DESC", projectID)
}

func createApprovalRule(q queryer, rule model.ApprovalRule, actor model.ApprovalActor, at time.Time) (*model.ApprovalRule, error) {
	if actor.Name == "" || actor.Subject == "" {
		return nil, model.ErrApprovalUnavailable
	}
	if err := rule.Normalize(at); err != nil {
		return nil, err
	}
	if strings.HasPrefix(rule.TargetPattern, "federation:") && !actor.CanManageFederation() {
		return nil, model.ErrFederationSSO
	}
	created := at.UTC().Format(time.RFC3339Nano)
	existing, err := one(q.QueryRow("SELECT "+approvalRuleColumns+` FROM approval_rules
		WHERE project_id=? AND category=? AND target_pattern=? AND match_mode=? AND expires_at=?
		AND max_risk=? AND created_by_subject=? AND revoked_at='' LIMIT 1`,
		rule.ProjectID, rule.Category, rule.TargetPattern, rule.MatchMode, rule.ExpiresAt, rule.MaxRisk, actor.Subject),
		scanApprovalRule)
	if err != nil || existing != nil {
		return existing, err
	}
	return one(q.QueryRow("INSERT INTO approval_rules ("+approvalRuleColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '') RETURNING "+approvalRuleColumns,
		newID("rule"), rule.ProjectID, rule.Category, rule.TargetPattern, rule.MatchMode, rule.ExpiresAt, rule.MaxRisk,
		actor.Name, actor.Subject, created), scanApprovalRule)
}

func (d *Database) CreateApprovalRule(rule model.ApprovalRule, actor model.ApprovalActor) (*model.ApprovalRule, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return createApprovalRule(d.conn, rule, actor, time.Now())
}

func (d *Database) RevokeApprovalRule(projectID, ruleID string, actor model.ApprovalActor) (*model.ApprovalRule, error) {
	if actor.Name == "" || actor.Subject == "" {
		return nil, model.ErrApprovalUnavailable
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ApprovalRule, error) {
		rule, err := one(tx.QueryRow(`UPDATE approval_rules SET
		revoked_by_subject=CASE WHEN revoked_at='' THEN ? ELSE revoked_by_subject END,
		revoked_at=CASE WHEN revoked_at='' THEN ? ELSE revoked_at END
		WHERE id=? AND project_id=? RETURNING `+approvalRuleColumns, actor.Subject, now(), ruleID, projectID), scanApprovalRule)
		if err == nil && rule == nil {
			err = model.ErrApprovalRuleMissing
		}
		if err == nil && strings.HasPrefix(rule.TargetPattern, "federation:") && !actor.CanManageFederation() {
			return nil, model.ErrFederationSSO
		}
		return rule, err
	})
}

func applyApprovalGrant(q queryer, a *model.Approval, at time.Time) error {
	if !a.RuleEligible() {
		return nil
	}
	prior, err := one(q.QueryRow(approvalQuery+` WHERE r.thread_id=? AND a.category=? AND a.target=?
		AND a.decision='approved' AND a.decision_scope='thread' AND a.grant_request_id=''
		ORDER BY r.rowid DESC LIMIT 1`, a.ThreadID, a.Category, a.Target), scanApproval)
	if err != nil {
		return err
	}
	if !model.ValidFederationApprovalTarget(a.Target) && prior != nil && (prior.Risk == a.Risk || prior.Risk == "medium") {
		a.Decision, a.DecisionScope, a.GrantRequestID = "approved", "thread", prior.ID
		a.DecisionSource = "thread"
		a.DecidedBy, a.DecidedBySubject = prior.DecidedBy, prior.DecidedBySubject
		return nil
	}
	rules, err := collect(q, scanApprovalRule, "SELECT "+approvalRuleColumns+` FROM approval_rules
		WHERE project_id=? AND category=? AND revoked_at='' ORDER BY (match_mode='exact') DESC, rowid DESC`, a.ProjectID, a.Category)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if rule.Matches(a.ApprovalIntent, at) {
			a.Decision, a.DecisionScope, a.RuleID = "approved", "project_rule", rule.ID
			a.DecisionSource = "project_rule"
			a.DecidedBy, a.DecidedBySubject = rule.CreatedBy, rule.CreatedBySubject
			break
		}
	}
	return nil
}

type approvalResult struct {
	approval *model.Approval
	thread   *model.Thread
	changed  bool
}

// RequestApproval returns a nil approval and the updated worker when an
// uncovered action was handed to its Coordinator. No decision was made.
func (d *Database) RequestApproval(a model.Approval, update model.PendingCoordinatorUpdate, previous *model.PendingCoordinatorUpdate, approvalCards bool) (*model.Approval, *model.Thread, error) {
	if err := a.ApprovalIntent.Normalize(); err != nil {
		return nil, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := transaction(d.conn, func(tx *sql.Tx) (approvalResult, error) {
		return requestApproval(tx, a, update, previous, approvalCards, false)
	})
	return result.approval, result.thread, err
}

// Read the authenticated assistant row in the transaction that authorizes
// the action, including when a federation rule would skip card creation.
func approvalSourceContext(tx *sql.Tx, threadID, sourceID string) (*model.ChannelOrigin, *model.RoutingCause, error) {
	var rawOrigin, rawCause string
	err := tx.QueryRow("SELECT channel_origin_json,cause_json FROM messages WHERE thread_id=? AND id=? AND role='assistant'",
		threadID, sourceID).Scan(&rawOrigin, &rawCause)
	if err == sql.ErrNoRows {
		return nil, nil, ErrMessageNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	var cause *model.RoutingCause
	if err := readCause(rawCause, &cause); err != nil {
		return nil, nil, err
	}
	if model.IsHeartbeatThread(threadID) {
		if err := validateHeartbeat(tx, threadID, sourceID, 0, cause); err != nil {
			return nil, nil, err
		}
		return nil, nil, model.ErrApprovalUnavailable
	}
	var origin *model.ChannelOrigin
	if err := readChannelOrigin(rawOrigin, &origin); err != nil {
		return nil, nil, err
	}
	return origin, cause, nil
}

// Only the server-owned draft path may issue a federation card.
func requestApproval(tx *sql.Tx, a model.Approval, update model.PendingCoordinatorUpdate, previous *model.PendingCoordinatorUpdate, approvalCards, draft bool) (approvalResult, error) {
	if strings.HasPrefix(a.Target, "federation:") && !draft {
		return approvalResult{}, model.ErrApprovalUnavailable
	}
	thread, err := getThread(tx, a.ThreadID)
	if err != nil {
		return approvalResult{}, err
	}
	if thread == nil || thread.ProjectID != a.ProjectID || thread.Status == "resolved" {
		return approvalResult{}, model.ErrApprovalUnavailable
	}
	request := thread.PendingRequest
	if request != nil {
		if existing := request.Approval; !draft && existing != nil && existing.Decision == "" &&
			existing.SourceMessageID == a.SourceMessageID && existing.ApprovalIntent.Equal(a.ApprovalIntent) {
			return approvalResult{approval: existing, thread: thread}, nil
		}
	}
	// Only the active reply can replace a claimed handoff or a decided card.
	if previous != nil {
		if request == nil || previous.RequestID != request.ID || request.Status != "answering" ||
			(request.Approval == nil && thread.Role != "worker") || (request.Approval != nil && request.Approval.Decision == "") {
			return approvalResult{}, model.ErrApprovalUnavailable
		}
	} else if request != nil && request.Owner == "user" {
		return approvalResult{}, model.ErrApprovalUnavailable
	}
	origin, cause, err := approvalSourceContext(tx, a.ThreadID, a.SourceMessageID)
	if err != nil {
		return approvalResult{}, err
	}

	at := time.Now().UTC()
	stamp := at.Format(time.RFC3339Nano)
	a.ID = newID("req")
	// Decision and actor fields are assigned only by grants or the decision transaction.
	a.Decision, a.DecisionScope, a.DecidedBy, a.DecidedBySubject = "", "", "", ""
	a.DecidedAt, a.RuleID, a.GrantRequestID, a.DecisionSource = "", "", "", ""
	// Saved grants apply to both roles even when interactive cards are off.
	if !draft && !cause.SuppressesAutoApproval() {
		if err := applyApprovalGrant(tx, &a, at); err != nil {
			return approvalResult{}, err
		}
	}
	if a.Decision == "" && !draft && !cause.SuppressesAutoApproval() {
		var mode string
		if err := tx.QueryRow("SELECT approval_mode FROM projects WHERE id=?", a.ProjectID).Scan(&mode); err != nil {
			return approvalResult{}, err
		}
		if model.ApprovalModeCovers(mode, a.Category) {
			a.Decision, a.DecisionSource, a.DecisionScope = "approved", "project_policy", "project_policy"
			a.DecidedBy = "policy:" + mode
		}
	}
	// Restricted turns skip both grant paths but still need an interactive
	// decision. Local workers can hand off even when cards are disabled.
	if a.Decision == "" && !approvalCards && (thread.Role != "worker" || cause.IsExternal()) {
		return approvalResult{}, model.ErrApprovalCardsDisabled
	}
	status := "pending"
	summary := a.Action + " — " + a.Target
	handoff := thread.Role == "worker" && request.PendingCoordinatorHandoff() && request.ChannelOrigin.SameRequest(origin)
	if a.Decision != "" {
		status, a.DecidedAt = "completed", stamp
		if handoff && request.Kind == "authorization" {
			if err := dismissReplacedRequest(tx, request.ID, stamp); err != nil {
				return approvalResult{}, err
			}
			thread.PendingRequest = nil
		}
	} else if request != nil && previous == nil {
		if handoff && request.Kind == "authorization" &&
			request.Question == a.ApprovalIntent.Handoff() {
			return approvalResult{thread: thread}, nil
		}
		replaceEarlier := handoff && request.SourceMessageID != a.SourceMessageID
		if !replaceEarlier && (request.Kind != "clarification" || request.Status != "pending" || request.SourceMessageID != a.SourceMessageID) {
			return approvalResult{}, model.ErrApprovalUnavailable
		}
		if err := dismissReplacedRequest(tx, request.ID, stamp); err != nil {
			return approvalResult{}, err
		}
	}
	if status == "pending" && previous != nil {
		if request.Approval == nil {
			// Still blocked. Issue a fresh ID so a duplicate of the first
			// answer cannot satisfy the new check.
			if err := dismissReplacedRequest(tx, previous.RequestID, stamp); err != nil {
				return approvalResult{}, err
			}
		} else if _, err := tx.Exec(`UPDATE thread_requests SET status='completed', resolution_summary='Worker requested another approval',
				updated_at=? WHERE id=?`, stamp, previous.RequestID); err != nil {
			return approvalResult{}, err
		}
		if previous.PayloadJSON != "" && thread.Role == "worker" {
			previous.ProjectID, previous.WorkerThreadID = a.ProjectID, a.ThreadID
			if err := insertCoordinatorUpdate(tx, *previous); err != nil {
				return approvalResult{}, err
			}
		}
	}
	if status == "pending" && thread.Role == "worker" && !cause.IsExternal() {
		blocked, err := insertWorkerRequest(tx, thread, model.ThreadRequest{
			ProjectID: a.ProjectID, ThreadID: a.ThreadID, Kind: "authorization", SourceMessageID: a.SourceMessageID, Question: a.ApprovalIntent.Handoff(),
		}, update, stamp)
		return approvalResult{thread: blocked}, err
	}
	if _, err := tx.Exec("INSERT INTO thread_requests ("+requestInsertColumns+`) VALUES (?, ?, ?, 'authorization', 'user', ?, ?, ?, '', ?, ?, ?, '')`,
		a.ID, a.ProjectID, a.ThreadID, summary, a.SourceMessageID, status, thread.Role == "worker", stamp, stamp); err != nil {
		return approvalResult{}, err
	}
	if err := snapshotRequestContext(tx, a.ID); err != nil {
		return approvalResult{}, err
	}
	var previewJSON string
	if a.Preview != nil || (status == "pending" && a.HeadSHA != "") {
		preview := storedApprovalPreview{ApprovalPreview: a.Preview}
		if status == "pending" {
			preview.HeadSHA, preview.HeadThreadID = a.HeadSHA, a.HeadThreadID
		}
		encoded, err := json.Marshal(preview)
		if err != nil {
			return approvalResult{}, err
		}
		previewJSON = string(encoded)
	}
	if _, err := tx.Exec(`INSERT INTO approvals (request_id, category, action, target, scope, risk, alternative, preview_json,
			decision, decision_source, decision_scope, decided_by, decided_by_subject, decided_at, rule_id, grant_request_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Category, a.Action, a.Target, a.Scope, a.Risk, a.Alternative, previewJSON, a.Decision,
		a.DecisionSource, a.DecisionScope, a.DecidedBy, a.DecidedBySubject, a.DecidedAt, a.RuleID, a.GrantRequestID); err != nil {
		return approvalResult{}, err
	}
	if status == "pending" {
		waiting := "waiting_user"
		// Coordinator discovery keeps showing its last finished turn during an approval.
		patch := model.ThreadPatch{Status: &waiting}
		thread, err = updateThread(tx, thread.ID, patch)
		if err != nil {
			return approvalResult{}, err
		}
	}
	record, err := getApproval(tx, a.ThreadID, a.ID)
	return approvalResult{approval: record, thread: thread, changed: true}, err
}

func (d *Database) DecideApproval(threadID, approvalID, decision string, always bool, actor model.ApprovalActor) (*model.Approval, *model.Thread, bool, error) {
	if actor.Name == "" || actor.Subject == "" || (decision != "approved" && decision != "denied") {
		return nil, nil, false, model.ErrApprovalUnavailable
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := transaction(d.conn, func(tx *sql.Tx) (approvalResult, error) {
		a, err := getApproval(tx, threadID, approvalID)
		if err != nil {
			return approvalResult{}, err
		}
		if a == nil {
			return approvalResult{}, model.ErrApprovalUnavailable
		}
		if strings.HasPrefix(a.Target, "federation:") && !actor.CanManageFederation() {
			return approvalResult{}, model.ErrFederationSSO
		}
		if a.Decision != "" {
			if a.DecisionSource == "direct" && a.Decision == decision &&
				a.DecidedBySubject == actor.Subject && always == (a.RuleID != "") {
				return approvalResult{approval: a}, nil
			}
			return approvalResult{}, model.ErrApprovalConflict
		}
		thread, err := getThread(tx, threadID)
		if err != nil {
			return approvalResult{}, err
		}
		if thread == nil || thread.Status == "resolved" || !thread.PendingRequest.NeedsUserInput() ||
			thread.PendingRequest.ID != approvalID {
			return approvalResult{}, model.ErrApprovalUnavailable
		}
		if always && (decision != "approved" || !a.RuleEligible()) {
			return approvalResult{}, model.ErrApprovalConflict
		}
		if decision == "approved" && !actor.AcknowledgeStale {
			// Pending cards hold new input in the queue. For delivered input,
			// follow transcript order: a native steer advances the assistant's
			// timestamp without changing its rowid.
			var latest string
			err := tx.QueryRow(`SELECT id FROM (
				SELECT id, created_at, rowid AS seq, channel_origin_json FROM messages
				WHERE thread_id=?1 AND role='user' AND hidden_context=''
				  AND (created_at, rowid) > (SELECT created_at, rowid FROM messages WHERE thread_id=?1 AND id=?2)
				UNION ALL
				SELECT id, created_at, rowid AS seq, channel_origin_json FROM queued_turns
				WHERE thread_id=?1 AND sender_role='user' AND hidden_context='' AND request_id=''
			) WHERE channel_origin_json='' OR json_extract(channel_origin_json,'$.source.sender.role')='owner'
			ORDER BY created_at DESC, seq DESC LIMIT 1`, threadID, a.SourceMessageID).Scan(&latest)
			if err == nil {
				return approvalResult{}, &model.ApprovalStaleError{Reason: "newer_user_message", LatestMessageID: latest}
			}
			if err != sql.ErrNoRows {
				return approvalResult{}, err
			}
		}
		at := time.Now().UTC()
		a.Decision, a.DecidedBy, a.DecidedBySubject, a.DecidedAt = decision, actor.Name, actor.Subject, at.Format(time.RFC3339Nano)
		a.DecisionSource, a.DecisionScope = "direct", "once"
		federated := model.ValidFederationApprovalTarget(a.Target)
		if federated {
			if err := decideFederationDraft(tx, a); err != nil {
				return approvalResult{}, err
			}
		}
		if decision == "approved" && a.Scope == "thread" && !federated {
			a.DecisionScope = "thread"
		}
		if always {
			rule, err := createApprovalRule(tx, model.ApprovalRule{
				ProjectID: a.ProjectID, Category: a.Category, TargetPattern: a.Target, MatchMode: "exact", MaxRisk: a.Risk,
			}, actor, at)
			if err != nil {
				return approvalResult{}, err
			}
			a.RuleID, a.DecisionScope = rule.ID, "project_rule"
		}
		if _, err := tx.Exec(`UPDATE approvals SET decision=?, decision_source=?, decision_scope=?, decided_by=?, decided_by_subject=?,
			decided_at=?, rule_id=? WHERE request_id=?`, a.Decision, a.DecisionSource, a.DecisionScope, a.DecidedBy,
			a.DecidedBySubject, a.DecidedAt, a.RuleID, a.ID); err != nil {
			return approvalResult{}, err
		}
		if _, err := tx.Exec(`UPDATE thread_requests SET status='answering', updated_at=? WHERE id=?`,
			a.DecidedAt, a.ID); err != nil {
			return approvalResult{}, err
		}

		intent, err := json.Marshal(a.ApprovalIntent)
		if err != nil {
			return approvalResult{}, err
		}
		hidden := fmt.Sprintf("Approval %s was %s by the authenticated user. Granted scope: %s. Recorded request: %s.",
			a.ID, a.Decision, a.DecisionScope, intent)
		if federated {
			hidden = "Approval " + a.ID + " was " + a.Decision + ". The authenticated owner " + decision + " the federated draft. Terrace handles dispatch automatically only on approval. Do not resend it."
		} else if a.Decision == "denied" {
			hidden += " Leave the requested action unexecuted. Any alternative needs separate approval if it has external or irreversible effects."
		} else {
			hidden += " Proceed only with the recorded action within the granted scope. This decision covers no additional actions."
		}
		if err := insertQueuedTurn(tx, model.QueuedTurn{
			ID: newID("queue"), ProjectID: a.ProjectID, ThreadID: threadID, SenderRole: "user",
			AuthorLabel: actor.Name, Content: "Approval " + a.Decision + ".", Mode: "queue",
			NotifyCoordinatorOnDone: thread.Role == "worker", CreatedAt: a.DecidedAt, HiddenContext: hidden, RequestID: a.ID,
			Cause: thread.PendingRequest.Cause.WithPrincipalFrom(nil), ChannelOrigin: thread.PendingRequest.ChannelOrigin.Inherit(),
		}, "[]"); err != nil {
			return approvalResult{}, err
		}
		status := "idle"
		thread, err = updateThread(tx, threadID, model.ThreadPatch{Status: &status})
		return approvalResult{approval: a, thread: thread, changed: true}, err
	})
	return result.approval, result.thread, result.changed, err
}

const approvalReplyRecorded = "Approval reply recorded: "
const approvalDeliveryInterrupted = "Approval delivery interrupted"

// recoverApprovalReplies restores replies claimed before a runner began
// delivery. Once delivery starts, its external effects are uncertain.
func recoverApprovalReplies(q queryer) error {
	// StartApprovalDelivery precedes supervisor launch. A still-recorded
	// approval with an unstarted reservation can safely retry its existing
	// input. Removing the assistant placeholder also removes the reservation.
	if _, err := q.Exec(`DELETE FROM messages WHERE id IN (
		SELECT d.message_id FROM detached_turns d JOIN thread_requests r ON r.thread_id=d.thread_id
		JOIN approvals a ON a.request_id=r.id
		WHERE r.status='answering' AND r.resolution_summary LIKE ? AND d.pid=0 AND d.sequence=0
		  AND json_extract(d.state, '$.ApprovalReply')=1 AND json_extract(d.state, '$.RequestID')=r.id
		  AND coalesce(json_extract(d.state, '$.Reason'), '')=''
	)`, approvalReplyRecorded+"%"); err != nil {
		return err
	}
	_, err := q.Exec("INSERT INTO queued_turns ("+queueColumns+`)
		SELECT 'queue_resume_'||r.id, r.project_id, r.thread_id, 'user', m.author_label, m.content, '[]',
			'', '', 'queue', r.notify_coordinator, ?, m.hidden_context, r.id, NULL, m.reply_to_json, '', 0,r.channel_origin_json,r.cause_json,''
		FROM thread_requests r JOIN approvals a ON a.request_id=r.id
		JOIN messages m ON m.thread_id=r.thread_id AND m.id=substr(r.resolution_summary, ?)
		WHERE r.status='answering' AND r.resolution_summary LIKE ?
		AND NOT EXISTS (SELECT 1 FROM queued_turns WHERE thread_id=r.thread_id AND request_id=r.id)
		AND NOT EXISTS (SELECT 1 FROM detached_turns WHERE thread_id=r.thread_id)`,
		now(), len(approvalReplyRecorded)+1, approvalReplyRecorded+"%")
	return err
}

func (d *Database) StartApprovalDelivery(threadID, approvalID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed, err := affected(d.conn.Exec(`UPDATE thread_requests SET resolution_summary='Approval delivery started'
		WHERE id=? AND thread_id=? AND status='answering' AND resolution_summary LIKE ?`,
		approvalID, threadID, approvalReplyRecorded+"%"))
	if err == nil && !changed {
		err = model.ErrApprovalUnavailable
	}
	return err
}
