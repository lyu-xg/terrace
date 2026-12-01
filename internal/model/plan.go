package model

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	MaxPlanSteps  = 30
	MaxPlanTitle  = 120
	MaxPlanNote   = 500
	MaxPlanStepID = 80
)

type PlanStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

type ThreadPlan struct {
	Steps     []PlanStep `json:"steps"`
	UpdatedAt string     `json:"updated_at"`
}

func ValidatePlan(steps []PlanStep) error {
	if len(steps) > MaxPlanSteps {
		return fmt.Errorf("a plan can contain at most %d steps", MaxPlanSteps)
	}
	seen := make(map[string]bool, len(steps))
	active := false
	for i, step := range steps {
		if step.ID == "" || strings.TrimSpace(step.ID) != step.ID || utf8.RuneCountInString(step.ID) > MaxPlanStepID {
			return fmt.Errorf("step %d needs a nonblank id of at most %d characters with no surrounding whitespace", i+1, MaxPlanStepID)
		}
		if seen[step.ID] {
			return fmt.Errorf("duplicate step id %q", step.ID)
		}
		seen[step.ID] = true
		if strings.TrimSpace(step.Title) == "" || utf8.RuneCountInString(step.Title) > MaxPlanTitle {
			return fmt.Errorf("step %d needs a title of 1 to %d characters", i+1, MaxPlanTitle)
		}
		if utf8.RuneCountInString(step.Note) > MaxPlanNote {
			return fmt.Errorf("step %d note exceeds %d characters", i+1, MaxPlanNote)
		}
		switch step.Status {
		case "in_progress":
			if active {
				return errors.New("only one step can be in_progress")
			}
			active = true
		case "pending", "done", "skipped", "blocked":
		default:
			return fmt.Errorf("step %d has invalid status %q", i+1, step.Status)
		}
	}
	return nil
}
