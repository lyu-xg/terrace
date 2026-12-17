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
	ErrFederationSSO         = errors.New("Federation requires an enabled instance and direct SSO")
	ErrApprovalCardsDisabled = errors.New("Approval cards require Terrace's direct-user SSO connection")
	ErrApprovalUnavailable   = errors.New("This approval is no longer available")
	ErrApprovalConflict      = errors.New("A different decision was already recorded for this approval")
	ErrApprovalStale         = errors.New("The context of this approval changed after it was requested")
	ErrApprovalRuleMissing   = errors.New("Approval rule not found")
)

type ApprovalStaleError struct {
	Reason          string
	ExpectedHead    string
	CurrentHead     string
	LatestMessageID string
}

func (e *ApprovalStaleError) Error() string {
	if e.Reason == "branch_head_changed" {
		return "The branch HEAD changed or is unavailable. Deny and ask the agent to request approval again."
	}
	return "Newer messages arrived after this approval was requested. Review before approving."
}

func (e *ApprovalStaleError) Unwrap() error { return ErrApprovalStale }

const (
	MaxApprovalPreviewTitleRunes      = 120
	MaxApprovalPreviewFields          = 8
	MaxApprovalPreviewFieldLabelRunes = 48
	MaxApprovalPreviewFieldValueRunes = 240
	MaxApprovalPreviewBodyRunes       = 4000
	MaxApprovalPreviewDiffRunes       = 6000
)

type ApprovalPreviewField struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type ApprovalPreview struct {
	Title  string                 `json:"title,omitempty"`
	Fields []ApprovalPreviewField `json:"fields,omitempty"`
	Body   string                 `json:"body,omitempty"`
	Diff   string                 `json:"diff,omitempty"`
}

func (p *ApprovalPreview) Equal(other *ApprovalPreview) bool {
	if p == nil || other == nil {
		return p == other
	}
	return p.Title == other.Title &&
		p.Body == other.Body &&
		p.Diff == other.Diff &&
		slices.Equal(p.Fields, other.Fields)
}

func (p *ApprovalPreview) Normalize() (*ApprovalPreview, error) {
	if p == nil {
		return nil, nil
	}
	normalized := ApprovalPreview{
		Title: strings.TrimSpace(p.Title),
		Body:  strings.ReplaceAll(p.Body, "\r\n", "\n"),
		Diff:  strings.ReplaceAll(p.Diff, "\r\n", "\n"),
	}
	if normalized.Title != "" && !approvalText(normalized.Title, MaxApprovalPreviewTitleRunes) {
		return nil, errors.New("Approval preview title must be a single line of at most 120 characters")
	}
	if len(p.Fields) > MaxApprovalPreviewFields {
		return nil, errors.New("Approval preview supports at most 8 fields")
	}
	if len(p.Fields) > 0 {
		fields := make([]ApprovalPreviewField, len(p.Fields))
		for idx, field := range p.Fields {
			label := strings.TrimSpace(field.Label)
			value := strings.TrimSpace(field.Value)
			if !approvalText(label, MaxApprovalPreviewFieldLabelRunes) || !approvalText(value, MaxApprovalPreviewFieldValueRunes) {
				return nil, errors.New("Approval preview fields require single-line label (<=48 chars) and value (<=240 chars)")
			}
			fields[idx] = ApprovalPreviewField{Label: label, Value: value}
		}
		normalized.Fields = fields
	}
	if normalized.Body != "" {
		if err := validateApprovalMultiline(normalized.Body, MaxApprovalPreviewBodyRunes, "body"); err != nil {
			return nil, err
		}
		if strings.TrimSpace(normalized.Body) == "" {
			normalized.Body = ""
		}
	}
	if normalized.Diff != "" {
		if err := validateApprovalMultiline(normalized.Diff, MaxApprovalPreviewDiffRunes, "diff"); err != nil {
			return nil, err
		}
		if strings.TrimSpace(normalized.Diff) == "" {
			normalized.Diff = ""
		}
	}
	if normalized.Title == "" && len(normalized.Fields) == 0 && normalized.Body == "" && normalized.Diff == "" {
		return nil, nil
	}
	return &normalized, nil
}

type ApprovalIntent struct {
	Category    string           `json:"category"`
	Action      string           `json:"action"`
	Target      string           `json:"target"`
	Scope       string           `json:"scope"`
	Risk        string           `json:"risk"`
	Alternative string           `json:"alternative,omitempty"`
	Preview     *ApprovalPreview `json:"preview,omitempty"`
}

func (i ApprovalIntent) Equal(other ApprovalIntent) bool {
	return i.Category == other.Category &&
		i.Action == other.Action &&
		i.Target == other.Target &&
		i.Scope == other.Scope &&
		i.Risk == other.Risk &&
		i.Alternative == other.Alternative &&
		i.Preview.Equal(other.Preview)
}

// Handoff describes a normalized intent without granting it. Keeping the
// complete JSON in the request also distinguishes retries from changed asks.
func (i ApprovalIntent) Handoff() string {
	data, _ := json.Marshal(i)
	return "Authorization required. Review this request before proceeding. " + string(data)
}

type Approval struct {
	ApprovalIntent
	// Only the server can bind a card to a checkout. These fields are outside
	// ApprovalIntent so no agent preview or runtime adapter can supply them.
	HeadSHA             string   `json:"head_sha,omitempty"`
	HeadThreadID        string   `json:"-"`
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
	Name, Subject     string
	FederationEnabled bool
	AcknowledgeStale  bool // explicit consent for newer messages on this request only
}

// The server sets FederationEnabled after authenticating the direct SSO
// request. A local identity never has federation authority.
func (a ApprovalActor) CanManageFederation() bool {
	return a.FederationEnabled && a.Name != "" && a.Subject != "" && !strings.HasPrefix(a.Subject, "local:")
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
		if strings.HasPrefix(i.Target, "federation:") {
			return i.Action == "Send external message" && ValidFederationApprovalTarget(i.Target)
		}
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
	if i.Risk == "high" || (i.Scope == "thread" && strings.HasPrefix(i.Target, "federation:")) {
		i.Scope = "once"
	} else if i.Scope != "once" && !i.RuleEligible() {
		i.Scope = "once"
	}
	preview, err := i.Preview.Normalize()
	if err != nil {
		return err
	}
	i.Preview = preview
	return nil
}

func approvalText(value string, limit int) bool {
	return value != "" && utf8.RuneCountInString(value) <= limit && !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

// ValidMultilineText excludes hidden formatting and control characters,
// including bidirectional overrides. Callers normalize CRLF first.
func ValidMultilineText(value string) bool {
	return !strings.ContainsFunc(value, func(r rune) bool {
		return r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
	})
}

func validateApprovalMultiline(value string, limit int, field string) error {
	if utf8.RuneCountInString(value) > limit {
		return errors.New("Approval preview " + field + " exceeds maximum length")
	}
	if !ValidMultilineText(value) {
		return errors.New("Approval preview " + field + " contains disallowed control characters")
	}
	return nil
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
	if strings.HasPrefix(r.TargetPattern, "federation:") && (r.MatchMode != "exact" || !ValidFederationApprovalTarget(r.TargetPattern)) {
		return errors.New("Federation requires an exact peer and alias")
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
	if r.MatchMode == "glob" && !strings.HasPrefix(i.Target, "federation:") {
		match, _ := path.Match(r.TargetPattern, i.Target)
		return match
	}
	return false
}
