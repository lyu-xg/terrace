package usage

import (
	"regexp"
	"strings"
	"time"
)

// Exhaustion is independent of the raw provider diagnostic. An estimate is
// when to try again, never a claim about the provider's actual reset.
type Exhaustion struct {
	Until     time.Time
	Estimated bool
}

var quotaFailures = map[string]*regexp.Regexp{
	"codex":  regexp.MustCompile("(?i)" + `\b(usage_limit_reached|usageLimitExceeded|usage limit[^.\n]{0,80}resets at|you[’']ve hit your usage limit|usage limit (reached|exceeded))\b`),
	"claude": regexp.MustCompile("(?i)" + `\b(you[’']ve hit your (claude |session |weekly |[0-9]+[- ]hour )?limit|claude (ai |code )?usage limit reached|usage limit reached)\b`),
	"agy":    regexp.MustCompile("(?i)" + `\b(model quota (exhausted|exceeded)|quota exhausted for (the )?model|exhausted (your |the )?quota for (this |the )?model|usage limit reached)\b`),
	"pi":     regexp.MustCompile("(?i)" + `\b(insufficient_quota|usage_limit_reached|you[’']ve hit your usage limit|usage limit (reached|exceeded)|daily quota exhausted)\b`),
}

var resetPattern = regexp.MustCompile(`(?i)\b(?:resets?(?: at)?|try again (?:at|after)|retry at)\s*:?\s*((?:\d{4}-)?\d{1,2}-\d{1,2}[T ]\d{1,2}:\d{2}(?::\d{2})?(?:Z|[+-]\d\d:\d\d)?|(?:[a-z]{3,9} \d{1,2},? )?\d{1,2}(?::\d{2})?\s?(?:am|pm)|\d{1,2}:\d{2})(?:\s*\(([a-z_+/-]+)\)|\s+(UTC|GMT))?`)

// TerminalLimit is only for terminal driver errors, never tool or assistant text.
func TerminalLimit(driver, diagnostic string, now time.Time) (Exhaustion, bool) {
	pattern := quotaFailures[driver]
	if pattern == nil || !pattern.MatchString(diagnostic) {
		return Exhaustion{}, false
	}
	limit := Exhaustion{Until: now.Add(15 * time.Minute), Estimated: true}
	match := resetPattern.FindStringSubmatch(diagnostic)
	if match == nil {
		return limit, true
	}
	loc := now.Location()
	if zone := match[2] + match[3]; zone != "" {
		v, err := time.LoadLocation(zone)
		if err != nil {
			return limit, true
		}
		loc = v
	}
	now = now.In(loc)
	stamp := strings.ReplaceAll(match[1], ",", "")
	if strings.HasSuffix(strings.ToLower(stamp), "pm") || strings.HasSuffix(strings.ToLower(stamp), "am") {
		stamp = stamp[:len(stamp)-2] + strings.ToUpper(stamp[len(stamp)-2:])
	}
	for _, layout := range []string{time.RFC3339, "2006-1-2 15:04:05", "2006-1-2 15:04", "1-2 15:04", "Jan 2 3:04PM", "January 2 3:04 PM", "Jan 2 3PM", "3:04PM", "3:04 PM", "3PM", "15:04"} {
		at, err := time.ParseInLocation(layout, stamp, loc)
		if err != nil {
			continue
		}
		if at.Year() == 0 {
			y, m, d := now.Date()
			if strings.HasPrefix(layout, "3") || layout == "15:04" {
				at = time.Date(y, m, d, at.Hour(), at.Minute(), 0, 0, loc)
				if !at.After(now) {
					at = at.AddDate(0, 0, 1)
				}
			} else {
				at = at.AddDate(y, 0, 0)
				if !at.After(now) {
					at = at.AddDate(1, 0, 0)
				}
			}
		}
		if at.After(now) && at.Before(now.AddDate(0, 0, 32)) {
			return Exhaustion{Until: at.UTC()}, true
		}
	}
	return limit, true
}

// MeterLimit uses the passive dashboard snapshot without starting any CLI.
func MeterLimit(q Quota, model string, now time.Time) Exhaustion {
	var limit Exhaustion
	if q.Status != "ok" || q.ObservedAt == nil || q.ObservedAt.After(now) || now.Sub(*q.ObservedAt) >= snapshotMaxAge {
		return limit
	}
	if c := q.Credits; c != nil && (c.Unlimited != nil && *c.Unlimited || c.HasCredits != nil && *c.HasCredits || c.Balance != nil && *c.Balance > 0) {
		return limit
	}
	model = strings.ToLower(model)
	for _, m := range q.Meters {
		if m.ResetsAt == nil || !m.ResetsAt.After(now) || !m.ResetsAt.After(limit.Until) {
			continue
		}
		if m.RemainingPercent == nil || *m.RemainingPercent != 0 {
			continue
		}
		switch q.Driver {
		case "codex":
			if m.Meter != "primary" && m.Meter != "secondary" {
				continue
			}
		case "claude":
			switch m.Meter {
			case "five_hour", "seven_day":
			case "seven_day_opus", "seven_day_sonnet":
				if !strings.Contains(model, strings.TrimPrefix(m.Meter, "seven_day_")) {
					continue
				}
			default:
				continue
			}
		case "agy":
			if !(m.Group == "gemini" && strings.HasPrefix(model, "gemini") || m.Group == "claude_gpt" && (strings.HasPrefix(model, "claude") || strings.HasPrefix(model, "gpt"))) {
				continue
			}
		default:
			continue
		}
		limit.Until = *m.ResetsAt
	}
	return limit
}
