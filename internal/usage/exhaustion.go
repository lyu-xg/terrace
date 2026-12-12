package usage

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Exhaustion is independent of the raw provider diagnostic. An estimate is
// when to try again, never a claim about the provider's actual reset.
type Exhaustion struct {
	Until     time.Time
	Estimated bool
}

// Match terminal provider diagnostics only. A bare 429 or generic "usage
// limit reached" may describe request throttling or an individual tool.
var quotaFailures = map[string]*regexp.Regexp{
	"codex":  regexp.MustCompile(`(?i)\b(usage_limit_reached|usageLimitExceeded|you[’']ve (hit|reached) your usage limit|you[’']re out of credits)\b`),
	"claude": regexp.MustCompile(`(?i)\b(you[’']ve hit your ((session|weekly|usage) )?limit|opus limit|claude (ai |code )?usage limit reached)\b`),
	"agy":    regexp.MustCompile(`(?i)\b(you have exhausted your quota on this model|5-hour usage limit reached)\b`),
	"pi":     regexp.MustCompile(`(?i)\binsufficient_quota\b`),
}

var nonQuota = regexp.MustCompile(`(?i)\b(mcp|tool calls?|per[- ](?:min(?:ute)?|sec(?:ond)?)|rpm|tpm|rate_limit_(?:error|exceeded)|too many requests)\b`)

const (
	resetClock   = `\d{1,2}(?::\d{2})?\s?(?:am|pm)|\d{1,2}:\d{2}`
	resetDate    = `[a-z]{3,9} \d{1,2}(?:st|nd|rd|th)?,?(?: \d{4},?)? (?:at )?`
	numericReset = `(?:\d{4}-)?\d{1,2}-\d{1,2}[T ]\d{1,2}:\d{2}(?::\d{2})?(?:Z|[+-]\d\d:\d\d)?`
)

var resetPattern = regexp.MustCompile(`(?i)\b(?:resets?(?: at)?|try again (?:at|after)|retry at)\s*:?\s*(` + numericReset + `|(?:` + resetDate + `)?(?:` + resetClock + `))(?:\s*\(([a-z_+/-]+)\)|\s+(UTC|GMT))?`)
var ordinal = regexp.MustCompile(`(?i)(\d)(?:st|nd|rd|th)\b`)
var claudeEpoch = regexp.MustCompile(`(?i)\bclaude ai usage limit reached\|([0-9]{1,12})\b`)
var relativeReset = regexp.MustCompile(`(?i)\b(?:(?:resets?|try again|retry) in|will reset after)\s+((?:\d{1,6}\s*(?:days?|hours?|hrs?|minutes?|mins?|seconds?|secs?|[dhms])\s*)+)\b`)
var durationWords = strings.NewReplacer("days", "d", "day", "d", "hours", "h", "hour", "h", "hrs", "h", "hr", "h", "minutes", "m", "minute", "m", "mins", "m", "min", "m", "seconds", "s", "second", "s", "secs", "s", "sec", "s", " ", "")

func relativeDelay(text string) time.Duration {
	match := relativeReset.FindStringSubmatch(text)
	if match == nil {
		return 0
	}
	value := durationWords.Replace(strings.ToLower(match[1]))
	var delay time.Duration
	if days, rest, ok := strings.Cut(value, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n > 31 {
			return 0
		}
		delay = time.Duration(n) * 24 * time.Hour
		value = rest
	}
	if value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d > 32*24*time.Hour {
			return 0
		}
		delay += d
	}
	return delay
}

// TerminalEventLimit handles the terminal error event in both inline and
// detached turns. A structured rejection does not require English text.
func TerminalEventLimit(driver string, data map[string]any, now time.Time) (Exhaustion, bool) {
	diagnostic, _ := data["error"].(string)
	var limit Exhaustion
	if driver == "claude" && data["quota_exhausted"] == true {
		limit = resetLimit(driver, diagnostic, now)
	} else {
		var ok bool
		limit, ok = TerminalLimit(driver, diagnostic, now)
		if !ok {
			return Exhaustion{}, false
		}
	}
	if reset, ok := data["quota_reset"].(string); ok {
		if at, err := time.Parse(time.RFC3339, reset); err == nil && at.After(now) && at.Before(now.AddDate(0, 0, 32)) {
			return Exhaustion{Until: at.UTC()}, true
		}
	}
	return limit, true
}

// TerminalLimit is only for terminal driver errors, never tool or assistant text.
func TerminalLimit(driver, diagnostic string, now time.Time) (Exhaustion, bool) {
	pattern := quotaFailures[driver]
	if pattern == nil || !pattern.MatchString(diagnostic) || nonQuota.MatchString(diagnostic) {
		return Exhaustion{}, false
	}
	return resetLimit(driver, diagnostic, now), true
}

func resetLimit(driver, diagnostic string, now time.Time) Exhaustion {
	limit := Exhaustion{Until: now.Add(15 * time.Minute), Estimated: true}
	if driver == "claude" {
		if parts := claudeEpoch.FindStringSubmatch(diagnostic); parts != nil {
			seconds, _ := strconv.ParseInt(parts[1], 10, 64)
			if at := time.Unix(seconds, 0).UTC(); at.After(now) && at.Before(now.AddDate(0, 0, 32)) {
				return Exhaustion{Until: at}
			}
		}
	}
	match := resetPattern.FindStringSubmatch(diagnostic)
	if match == nil {
		if d := relativeDelay(diagnostic); d > 0 && d < 32*24*time.Hour {
			return Exhaustion{Until: now.Add(d).UTC()}
		}
		return limit
	}
	loc := now.Location()
	if zone := match[2] + match[3]; zone != "" {
		v, err := time.LoadLocation(zone)
		if err != nil {
			return limit
		}
		loc = v
	}
	now = now.In(loc)
	stamp := ordinal.ReplaceAllString(match[1], "$1")
	stamp = strings.NewReplacer(",", "", " at ", " ").Replace(stamp)
	if strings.HasSuffix(strings.ToLower(stamp), "pm") || strings.HasSuffix(strings.ToLower(stamp), "am") {
		stamp = strings.TrimSpace(stamp[:len(stamp)-2]) + strings.ToUpper(stamp[len(stamp)-2:])
	}
	for _, layout := range []string{
		time.RFC3339, "2006-1-2 15:04:05", "2006-1-2 15:04", "1-2 15:04",
		"Jan 2 2006 3:04PM", "January 2 2006 3:04PM", "Jan 2 2006 3PM", "January 2 2006 3PM",
		"Jan 2 3:04PM", "January 2 3:04PM", "Jan 2 3PM", "January 2 3PM",
		"Jan 2 2006 15:04", "January 2 2006 15:04", "Jan 2 15:04", "January 2 15:04",
		"3:04PM", "3PM", "15:04",
	} {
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
			return Exhaustion{Until: at.UTC()}
		}
	}
	return limit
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
