package driver

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

// planSnapshot translates whole native lists so each update replaces the previous
// list. Codex exec and the Pi todo extension expose only a completion flag.
func (s *turnStream) planSnapshot(raw any, titleKey, doneKey string) {
	items, ok := raw.([]any)
	if !ok {
		return
	}
	if len(items) > model.MaxPlanSteps {
		s.send("plan", object{"error": fmt.Sprintf("native plan exceeds %d steps", model.MaxPlanSteps)})
		return
	}
	steps := make([]model.PlanStep, 0, len(items))
	occurrences := make(map[string]int, len(items))
	active := false
	for _, rawItem := range items {
		item := asObject(rawItem)
		fullTitle := strings.TrimSpace(s.redact(asString(item[titleKey])))
		title := planText(fullTitle, model.MaxPlanTitle)
		if title == "" {
			return
		}
		occurrences[fullTitle]++
		id := nativePlanID(fullTitle, occurrences[fullTitle])
		if nativeID, ok := item["id"].(float64); ok && doneKey == "done" {
			id = fmt.Sprintf("pi-%g", nativeID)
		}
		status := nativePlanStatus(item, doneKey, active)
		if status == "" {
			return
		}
		active = active || status == "in_progress"
		steps = append(steps, model.PlanStep{ID: id, Title: title, Status: status})
	}
	s.send("plan", object{"steps": steps})
}

// Codex and Claude snapshots lack step IDs. Keep an unchanged title's ID when
// unrelated steps are inserted or moved and distinguish repeated titles.
func nativePlanID(title string, occurrence int) string {
	hash := sha256.Sum256([]byte(title))
	return fmt.Sprintf("native-%x-%d", hash[:8], occurrence)
}

func nativePlanStatus(item object, doneKey string, active bool) string {
	if doneKey != "" {
		done, ok := item[doneKey].(bool)
		switch {
		case !ok:
			return ""
		case done:
			return "done"
		case !active:
			return "in_progress"
		default:
			return "pending"
		}
	}
	switch status := asString(item["status"]); status {
	case "completed", "done":
		return "done"
	case "in_progress", "inProgress":
		if !active {
			return "in_progress"
		}
		return "pending"
	case "pending", "skipped", "blocked":
		return status
	default:
		return ""
	}
}

func planText(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}
