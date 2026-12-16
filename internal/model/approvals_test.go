package model_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestApprovalPreviewNormalizeAndBounds(t *testing.T) {
	base := func(preview *model.ApprovalPreview) model.ApprovalIntent {
		return model.ApprovalIntent{
			Category: "external_message",
			Action:   "Send external message",
			Target:   "team@example.test",
			Scope:    "once",
			Risk:     "medium",
			Preview:  preview,
		}
	}

	t.Run("valid full preview normalizes whitespace and CRLF", func(t *testing.T) {
		fields := make([]model.ApprovalPreviewField, model.MaxApprovalPreviewFields)
		for i := range fields {
			fields[i] = model.ApprovalPreviewField{
				Label: "  Key " + string(rune('A'+i)) + "  ",
				Value: "  Value " + string(rune('1'+i)) + "  ",
			}
		}
		intent := base(&model.ApprovalPreview{
			Title:  "  Draft rollout notice  ",
			Fields: fields,
			Body:   "Line one\r\n\tIndented line two\r\n<script>alert(1)</script>",
			Diff:   "--- a/config.yaml\r\n+++ b/config.yaml\r\n@@ -1,2 +1,2 @@\r\n unchanged\r\n-old: true\r\n+new: false",
		})
		if err := intent.Normalize(); err != nil {
			t.Fatalf("Normalize failed: %v", err)
		}
		if intent.Preview == nil {
			t.Fatal("expected normalized preview")
		}
		if intent.Preview.Title != "Draft rollout notice" {
			t.Fatalf("Title = %q", intent.Preview.Title)
		}
		if len(intent.Preview.Fields) != model.MaxApprovalPreviewFields || intent.Preview.Fields[0].Label != "Key A" || intent.Preview.Fields[0].Value != "Value 1" {
			t.Fatalf("Fields = %+v", intent.Preview.Fields)
		}
		if intent.Preview.Body != "Line one\n\tIndented line two\n<script>alert(1)</script>" {
			t.Fatalf("Body = %q", intent.Preview.Body)
		}
		if !strings.Contains(intent.Preview.Diff, "\n unchanged\n-old: true\n+new: false") {
			t.Fatalf("Diff lost leading context space or CRLF normalization: %q", intent.Preview.Diff)
		}
	})

	t.Run("exact rune limits accepted including multibyte runes", func(t *testing.T) {
		intent := base(&model.ApprovalPreview{
			Title: strings.Repeat("字", model.MaxApprovalPreviewTitleRunes),
			Fields: []model.ApprovalPreviewField{{
				Label: strings.Repeat("键", model.MaxApprovalPreviewFieldLabelRunes),
				Value: strings.Repeat("值", model.MaxApprovalPreviewFieldValueRunes),
			}},
			Body: strings.Repeat("文", model.MaxApprovalPreviewBodyRunes),
			Diff: strings.Repeat("变", model.MaxApprovalPreviewDiffRunes),
		})
		if err := intent.Normalize(); err != nil {
			t.Fatalf("exact rune limits rejected: %v", err)
		}
	})

	t.Run("empty preview collapses to nil with byte-identical JSON and handoff", func(t *testing.T) {
		legacy := base(nil)
		if err := legacy.Normalize(); err != nil {
			t.Fatal(err)
		}
		legacyJSON, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		for _, empty := range []*model.ApprovalPreview{
			{},
			{Title: "   ", Fields: []model.ApprovalPreviewField{}, Body: " \r\n\t ", Diff: "  \n  "},
		} {
			got := base(empty)
			if err := got.Normalize(); err != nil {
				t.Fatalf("empty preview failed normalize: %v", err)
			}
			if got.Preview != nil {
				t.Fatalf("expected empty preview to drop to nil, got %+v", got.Preview)
			}
			gotJSON, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotJSON) != string(legacyJSON) {
				t.Fatalf("JSON mismatch:\n got: %s\nwant: %s", gotJSON, legacyJSON)
			}
			if got.Handoff() != legacy.Handoff() {
				t.Fatalf("Handoff mismatch:\n got: %s\nwant: %s", got.Handoff(), legacy.Handoff())
			}
		}
	})

	t.Run("validation errors on bounds and control characters", func(t *testing.T) {
		tooManyFields := make([]model.ApprovalPreviewField, model.MaxApprovalPreviewFields+1)
		for i := range tooManyFields {
			tooManyFields[i] = model.ApprovalPreviewField{Label: "K", Value: "V"}
		}
		cases := []struct {
			name    string
			preview *model.ApprovalPreview
		}{
			{"title too long", &model.ApprovalPreview{Title: strings.Repeat("a", model.MaxApprovalPreviewTitleRunes+1)}},
			{"title multiline", &model.ApprovalPreview{Title: "line1\nline2"}},
			{"title control char", &model.ApprovalPreview{Title: "ok\x00bad"}},
			{"title bidi Cf", &model.ApprovalPreview{Title: "ok\u202ebad"}},
			{"too many fields", &model.ApprovalPreview{Fields: tooManyFields}},
			{"empty field label", &model.ApprovalPreview{Fields: []model.ApprovalPreviewField{{Label: "  ", Value: "ok"}}}},
			{"empty field value", &model.ApprovalPreview{Fields: []model.ApprovalPreviewField{{Label: "ok", Value: "  "}}}},
			{"field label too long", &model.ApprovalPreview{Fields: []model.ApprovalPreviewField{{Label: strings.Repeat("a", model.MaxApprovalPreviewFieldLabelRunes+1), Value: "ok"}}}},
			{"field value too long", &model.ApprovalPreview{Fields: []model.ApprovalPreviewField{{Label: "ok", Value: strings.Repeat("a", model.MaxApprovalPreviewFieldValueRunes+1)}}}},
			{"field label newline", &model.ApprovalPreview{Fields: []model.ApprovalPreviewField{{Label: "a\nb", Value: "ok"}}}},
			{"field value control", &model.ApprovalPreview{Fields: []model.ApprovalPreviewField{{Label: "ok", Value: "a\x1bb"}}}},
			{"body too long", &model.ApprovalPreview{Body: strings.Repeat("x", model.MaxApprovalPreviewBodyRunes+1)}},
			{"body NUL control", &model.ApprovalPreview{Body: "hello\x00world"}},
			{"body bare CR", &model.ApprovalPreview{Body: "hello\rworld"}},
			{"body bare CR only", &model.ApprovalPreview{Body: "\r"}},
			{"body vertical tab", &model.ApprovalPreview{Body: "\x0b"}},
			{"body ESC", &model.ApprovalPreview{Body: "\x1b[31mred\x1b[0m"}},
			{"body Cf override", &model.ApprovalPreview{Body: "safe\u202etext"}},
			{"diff too long", &model.ApprovalPreview{Diff: strings.Repeat("+", model.MaxApprovalPreviewDiffRunes+1)}},
			{"diff NUL control", &model.ApprovalPreview{Diff: "+ok\x00"}},
			{"diff bare CR", &model.ApprovalPreview{Diff: "+a\r+b"}},
			{"diff ESC", &model.ApprovalPreview{Diff: "+a\x1b[0m"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				intent := base(tc.preview)
				if err := intent.Normalize(); err == nil {
					t.Fatalf("expected error for %s, got nil (preview=%+v)", tc.name, intent.Preview)
				}
			})
		}
	})
}

func TestApprovalPreviewPreservesSecurityInvariantsAndDistinguishesHandoff(t *testing.T) {
	now := time.Now().UTC()
	rule := model.ApprovalRule{
		Category:      "external_message",
		TargetPattern: "team@example.test",
		MatchMode:     "exact",
		MaxRisk:       "medium",
	}
	a := model.ApprovalIntent{
		Category: "external_message",
		Action:   "Send external message",
		Target:   "team@example.test",
		Scope:    "project_rule",
		Risk:     "medium",
		Preview:  &model.ApprovalPreview{Title: "Draft 1", Body: "Version 1"},
	}
	b := model.ApprovalIntent{
		Category: "external_message",
		Action:   "Send external message",
		Target:   "team@example.test",
		Scope:    "project_rule",
		Risk:     "medium",
		Preview:  &model.ApprovalPreview{Title: "Draft 1", Body: "Version 2"},
	}
	if err := a.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := b.Normalize(); err != nil {
		t.Fatal(err)
	}
	if !a.RuleEligible() || !rule.Matches(a, now) || !rule.Matches(b, now) {
		t.Fatal("preview unexpectedly changed rule matching")
	}
	if a.Equal(b) {
		t.Fatal("Equal failed to distinguish changed preview body")
	}
	if a.Handoff() == b.Handoff() {
		t.Fatal("Handoff failed to distinguish changed preview body")
	}
	aCopy := a
	aCopy.Preview = &model.ApprovalPreview{Title: "Draft 1", Body: "Version 1"}
	if !a.Equal(aCopy) {
		t.Fatal("Equal failed value comparison for identical previews")
	}

	// Preview must never loosen high-risk enforcement or scope downgrade.
	highRisk := model.ApprovalIntent{
		Category: "git_push",
		Action:   "Push release branch",
		Target:   "origin/main",
		Scope:    "project_rule",
		Risk:     "low",
		Preview:  &model.ApprovalPreview{Title: "Push summary", Fields: []model.ApprovalPreviewField{{Label: "Remote", Value: "origin/main"}}},
	}
	if err := highRisk.Normalize(); err != nil {
		t.Fatal(err)
	}
	if highRisk.Risk != "high" || highRisk.Scope != "once" || highRisk.RuleEligible() {
		t.Fatalf("high-risk invariants loosened by preview: %+v", highRisk)
	}
}

func TestFederationExactGrants(t *testing.T) {
	intent := model.ApprovalIntent{Action: "Send external message", Target: "federation:peer_bob/research-collab", Risk: "medium", Category: "external_message", Scope: "thread"}
	rule := model.ApprovalRule{Category: "external_message", MatchMode: "exact", TargetPattern: intent.Target, MaxRisk: "medium"}
	at := time.Now()
	if err := intent.Normalize(); err != nil || intent.Scope != "once" || !rule.Matches(intent, at) {
		t.Fatalf("exact rule: %v %+v", err, intent)
	}
	for _, pattern := range []string{"*/*", "federation:*/*", intent.Target} {
		glob := rule
		glob.MatchMode, glob.TargetPattern = "glob", pattern
		if glob.Matches(intent, at) {
			t.Fatalf("glob matched: %s", pattern)
		}
	}
	for _, target := range []string{"federation:peer_X/other", "federation:peer_bob/a/b", "federation:peer_bob/*", "federation:peer_bob/-bad"} {
		other := intent
		other.Target = target
		if other.RuleEligible() {
			t.Fatal(target)
		}
	}
	other := intent
	other.Action = "send external message"
	if other.RuleEligible() {
		t.Fatal("noncanonical action")
	}
	intent.Risk = "high"
	if rule.Matches(intent, at) || intent.RuleEligible() {
		t.Fatal("high risk")
	}
}
