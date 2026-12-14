package model

import (
	"encoding/json"
	"errors"
	"net/mail"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrApprovalCardsDisabled = errors.New("Approval cards require Terrace's direct-user SSO connection")
	ErrApprovalUnavailable   = errors.New("This approval is no longer available")
	ErrApprovalConflict      = errors.New("A different decision was already recorded for this approval")
	ErrApprovalRuleMissing   = errors.New("Approval rule not found")
)

type ApprovalIntent struct {
	Category    string `json:"category"`
	Action      string `json:"action"`
	Target      string `json:"target"`
	Scope       string `json:"scope"`
	Risk        string `json:"risk"`
	Alternative string `json:"alternative,omitempty"`
}

// Handoff describes a normalized intent without granting it. Keeping the
// complete JSON in the request also distinguishes retries from changed asks.
func (i ApprovalIntent) Handoff() string {
	data, _ := json.Marshal(i) // string fields only
	return "Authorization required. Review this request before proceeding. " + string(data)
}

type Approval struct {
	ApprovalIntent
	ID                  string   `json:"id"`
	ProjectID           string   `json:"project_id"`
	ThreadID            string   `json:"thread_id"`
	SourceMessageID     string   `json:"source_message_id"`
	Options             []string `json:"options"`
	CanSaveRule         bool     `json:"can_save_rule"`
	Decision            string   `json:"decision,omitempty"`
	DecisionSource      string   `json:"decision_source,omitempty"`
	DecisionScope       string   `json:"decision_scope,omitempty"`
	DecidedBy           string   `json:"decided_by,omitempty"`
	DecidedBySubject    string   `json:"-"`
	DecidedAt           string   `json:"decided_at,omitempty"`
	RuleID              string   `json:"rule_id,omitempty"`
	DeliveryInterrupted bool     `json:"delivery_interrupted,omitempty"`
	GrantRequestID      string   `json:"grant_request_id,omitempty"`
}

type ApprovalRule struct {
	ID               string `json:"id"`
	ProjectID        string `json:"project_id"`
	Category         string `json:"category"`
	TargetPattern    string `json:"target_pattern"`
	MatchMode        string `json:"match_mode"`
	MaxRisk          string `json:"max_risk"`
	ExpiresAt        string `json:"expires_at,omitempty"`
	CreatedBy        string `json:"created_by"`
	CreatedBySubject string `json:"-"`
	CreatedAt        string `json:"created_at"`
	RevokedAt        string `json:"revoked_at,omitempty"`
}

type ApprovalActor struct {
	Name, Subject string
}

const (
	ApprovalModeStandard  = "standard"
	ApprovalModeAutoLocal = "auto_local"
	ApprovalModeAutoAll   = "auto_all"
)

func ValidApprovalMode(mode string) bool {
	switch mode {
	case ApprovalModeStandard, ApprovalModeAutoLocal, ApprovalModeAutoAll:
		return true
	default:
		return false
	}
}

func ApprovalModeCovers(mode, category string) bool {
	switch mode {
	case ApprovalModeAutoAll:
		return true
	case ApprovalModeAutoLocal:
		switch category {
		case "production_restart", "production_change", "git_push", "history_rewrite":
			return true
		}
	}
	return false
}

func ApprovalRuleCategories() []string {
	return []string{"external_message"}
}

func (i ApprovalIntent) RuleEligible() bool {
	if i.Risk == "high" {
		return false
	}
	switch i.Category {
	case "external_message":
		address, err := mail.ParseAddress(i.Target)
		return strings.EqualFold(i.Action, "Send external message") &&
			err == nil && address.Address == i.Target && !strings.ContainsAny(i.Target, ",; ")
	default:
		return false
	}
}

func (i *ApprovalIntent) Normalize() error {
	i.Action, i.Target = strings.TrimSpace(i.Action), strings.TrimSpace(i.Target)
	i.Alternative = strings.TrimSpace(i.Alternative)
	if !approvalText(i.Action, 160) || !approvalText(i.Target, 1024) ||
		(i.Alternative != "" && !approvalText(i.Alternative, 500)) {
		return errors.New("Approval requires a short action and target, with a single-line optional alternative")
	}
	switch i.Scope {
	case "once", "thread", "project_rule":
	default:
		return errors.New("Invalid approval scope")
	}
	switch i.Risk {
	case "low", "medium", "high":
	default:
		return errors.New("Invalid approval risk")
	}
	switch i.Category {
	case "external_message", "other":
	case "git_push", "history_rewrite", "paid_compute", "production_restart", "bulk_delete", "production_change":
		i.Risk = "high"
	default:
		return errors.New("Invalid approval category")
	}
	if i.Risk == "high" {
		i.Scope = "once"
	} else if i.Scope != "once" && !i.RuleEligible() {
		i.Scope = "once"
	}
	return nil
}

func approvalText(value string, limit int) bool {
	return value != "" && utf8.RuneCountInString(value) <= limit && !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

func (r *ApprovalRule) Normalize(at time.Time) error {
	if !slices.Contains(ApprovalRuleCategories(), r.Category) {
		return errors.New("This category requires approval for each request")
	}
	if r.MaxRisk == "" {
		r.MaxRisk = "medium"
	}
	if r.MaxRisk != "low" && r.MaxRisk != "medium" {
		return errors.New("A standing rule can cover low or medium risk")
	}
	r.TargetPattern = strings.TrimSpace(r.TargetPattern)
	if !approvalText(r.TargetPattern, 1024) {
		return errors.New("A target or target pattern is required")
	}
	switch r.MatchMode {
	case "exact":
	case "glob":
		// Go's path matcher supports bounded, slash-aware patterns.
		if _, err := path.Match(r.TargetPattern, ""); err != nil {
			return errors.New("Invalid target glob")
		}
	default:
		return errors.New("Invalid target match mode")
	}
	if r.ExpiresAt != "" {
		expires, err := time.Parse(time.RFC3339, r.ExpiresAt)
		if err != nil || !expires.After(at) {
			return errors.New("Expiry must be an RFC3339 timestamp in the future")
		}
		r.ExpiresAt = expires.UTC().Format(time.RFC3339Nano)
	}
	return nil
}

func (r ApprovalRule) Matches(i ApprovalIntent, at time.Time) bool {
	if r.RevokedAt != "" || r.Category != i.Category || !i.RuleEligible() ||
		(r.MaxRisk == "low" && i.Risk == "medium") {
		return false
	}
	if r.ExpiresAt != "" {
		expires, err := time.Parse(time.RFC3339Nano, r.ExpiresAt)
		if err != nil || !expires.After(at) {
			return false
		}
	}
	if r.MatchMode == "exact" {
		return r.TargetPattern == i.Target
	}
	if r.MatchMode == "glob" {
		match, _ := path.Match(r.TargetPattern, i.Target)
		return match
	}
	return false
}
