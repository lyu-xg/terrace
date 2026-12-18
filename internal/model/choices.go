package model

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const ChoiceSuperseded = "Superseded by user message"

var ErrInvalidChoice = errors.New("invalid choice")

type ChoiceOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

type ChoiceAnswer struct {
	SelectedIDs []string `json:"selected_ids"`
	OtherText   string   `json:"other_text,omitempty"`
	AnsweredBy  string   `json:"answered_by"`
	AnsweredAt  string   `json:"answered_at"`
}

type ChoicePrompt struct {
	Options       []ChoiceOption `json:"options"`
	AllowMultiple bool           `json:"allow_multiple"`
	AllowOther    bool           `json:"allow_other"`
	Answer        *ChoiceAnswer  `json:"answer,omitempty"`
}

func choiceLine(s string, limit int) bool {
	return approvalText(s, limit) && !strings.ContainsAny(s, "\u2028\u2029")
}

// NormalizeChoice assigns option IDs in display order. A prompt cannot
// supply a pre-filled answer or choose identifiers for later submissions.
func (r *ThreadRequest) NormalizeChoice() error {
	r.Question = strings.TrimSpace(r.Question)
	if !choiceLine(r.Question, 240) {
		return fmt.Errorf("%w: question must be one line of 1–240 characters", ErrInvalidChoice)
	}
	p := r.Choice
	if p == nil || p.Answer != nil || len(p.Options) < 2 || len(p.Options) > 6 {
		return fmt.Errorf("%w: provide 2–6 options", ErrInvalidChoice)
	}
	for i := range p.Options {
		o := &p.Options[i]
		o.ID = fmt.Sprintf("opt_%d", i+1)
		o.Label = strings.TrimSpace(o.Label)
		o.Description = strings.TrimSpace(o.Description)
		if !choiceLine(o.Label, 80) || o.Description != "" && !choiceLine(o.Description, 240) {
			return fmt.Errorf("%w: each option needs a short label (1–80 characters) and optional description (up to 240 characters)", ErrInvalidChoice)
		}
		for _, prev := range p.Options[:i] {
			if strings.EqualFold(prev.Label, o.Label) {
				return fmt.Errorf("%w: duplicate label", ErrInvalidChoice)
			}
		}
	}
	return nil
}

// NormalizeAnswer returns the human-readable reply for the transcript.
func (p ChoicePrompt) NormalizeAnswer(a *ChoiceAnswer) (string, error) {
	a.OtherText = strings.TrimSpace(strings.ReplaceAll(a.OtherText, "\r\n", "\n"))
	n := len(a.SelectedIDs)
	if a.OtherText != "" {
		if !p.AllowOther || utf8.RuneCountInString(a.OtherText) > 2000 || !ValidMultilineText(a.OtherText) {
			return "", fmt.Errorf("%w: invalid custom answer", ErrInvalidChoice)
		}
		n++
	}
	if n == 0 || !p.AllowMultiple && n > 1 || len(a.SelectedIDs) > len(p.Options) {
		return "", fmt.Errorf("%w: invalid number of selections", ErrInvalidChoice)
	}
	labels := make(map[string]string, len(p.Options))
	for _, o := range p.Options {
		labels[o.ID] = o.Label
	}
	parts := make([]string, 0, n)
	for _, id := range a.SelectedIDs {
		label, ok := labels[id]
		if !ok {
			return "", fmt.Errorf("%w: unknown or repeated option", ErrInvalidChoice)
		}
		parts = append(parts, label)
		delete(labels, id)
	}
	if a.OtherText != "" {
		parts = append(parts, a.OtherText)
	}
	return strings.Join(parts, "\n"), nil
}
