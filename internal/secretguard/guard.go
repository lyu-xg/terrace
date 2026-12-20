// Package secretguard filters text at the channel delivery boundary.
package secretguard

import (
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

func Mode() string {
	switch mode := strings.ToLower(strings.TrimSpace(os.Getenv("TERRACE_CHANNEL_SECRET_GUARD"))); mode {
	case "off", "block":
		return mode
	default:
		return "redact"
	}
}

// Capture the whole candidate so a token-like prefix of a path or hostname
// cannot be mistaken for a credential. Leave sentence punctuation intact.
var standaloneBearer = regexp.MustCompile(`(?i:\bbearer)[ \t]+([A-Za-z0-9._~+/-]{19,}[A-Za-z0-9_~+/-]=*)`)
var jwt = regexp.MustCompile(`^eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}$`)

func bearerSecret(token string) bool {
	if strings.ContainsAny(token, "./") {
		return jwt.MatchString(token)
	}
	var lower, upper, other bool
	for _, c := range token {
		switch {
		case 'a' <= c && c <= 'z':
			lower = true
		case 'A' <= c && c <= 'Z':
			upper = true
		case c != '_' && c != '-':
			// Digits, padding or token punctuation.
			other = true
		}
	}
	return lower && upper || (lower || upper) && other
}

// Each expression captures exactly the text to remove. Handle envelopes
// first so that a recognizable key inside a password cannot hide its suffix.
var rules = []struct {
	kind    string
	pattern *regexp.Regexp
}{
	{"private_key", regexp.MustCompile(`(?s)(-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----)`)},
	// Truncated PEM may have encryption headers. Only consume whole
	// payload lines so a following sentence stays intact.
	{"private_key", regexp.MustCompile(`(-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[^\r\n]*(?:\r?\n[A-Za-z0-9-]+:[^\r\n]*)*(?:\r?\n[ \t]*)?(?:\r?\n[A-Za-z0-9+/=]+[ \t]*)*)(?:\r?\n|$)`)},
	{"url_password", regexp.MustCompile(`(?i)\bhttps?://[^/\s:?#@]+:([^/\s?#@]{8,})@[^\s/?#]`)},
	{"bearer", regexp.MustCompile(`(?i)\bauthorization[ \t]*:[ \t]*bearer[ \t]+([a-z0-9._~+/-]+=*)`)},
	{"bearer", standaloneBearer},
	{"github", regexp.MustCompile(`\b((?:gh[pousr]_|github_pat_)[a-zA-Z0-9_]{20,})`)},
	{"openai", regexp.MustCompile(`\b(sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{16,}|sk-[A-Za-z0-9]{20,})`)},
	{"anthropic", regexp.MustCompile(`\b(sk-ant-[A-Za-z0-9_-]{16,})`)},
	{"aws", regexp.MustCompile(`\b((?:AKIA|ASIA)[0-9A-Z]{16})\b`)},
	{"google", regexp.MustCompile(`\b(AIza[0-9A-Za-z_-]{35})`)},
	{"slack", regexp.MustCompile(`\b(xox[baprs]-[0-9A-Za-z-]{10,})`)},
	{"stripe", regexp.MustCompile(`\b([sr]k_live_[A-Za-z0-9]{16,})`)},
}

// Outbound returns the delivery copy. Logs contain only fixed labels and counts.
func Outbound(content string) (string, error) {
	mode := Mode()
	if mode == "off" || content == "" {
		return content, nil
	}
	var counts map[string]int
	for _, rule := range rules {
		matches := rule.pattern.FindAllStringSubmatchIndex(content, -1)
		if rule.pattern == standaloneBearer {
			matches = slices.DeleteFunc(matches, func(m []int) bool {
				return !bearerSecret(content[m[2]:m[3]])
			})
		}
		if len(matches) == 0 {
			continue
		}
		if counts == nil {
			counts = make(map[string]int)
		}
		counts[rule.kind] += len(matches)
		var b strings.Builder
		start := 0
		for _, match := range matches {
			b.WriteString(content[start:match[2]])
			b.WriteString("[REDACTED:" + rule.kind + "]")
			start = match[3]
		}
		b.WriteString(content[start:])
		content = b.String()
	}
	if len(counts) > 0 {
		slog.Warn("channel secret guard", "mode", mode, "kind_counts", counts)
		if mode == "block" {
			return "", model.ErrChannelSecretBlocked
		}
	}
	return content, nil
}
