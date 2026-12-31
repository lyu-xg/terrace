package bridge

import (
	"regexp"
	"strings"
	"unicode"
)

const maxReasonBytes = 512

// This header prefix is common to every Terrace turn identity. Also
// cover an echoed offer after the issuing server has reattached.
var turnJWT = regexp.MustCompile(`eyJhbGciOiJFZERTQSIsInR5cCI6IkpXVCIsImtpZCI6I[A-Za-z0-9_.-]*`)

var credential = regexp.MustCompile(`(?i)(bearer\s+|(?:token|password|api[_-]?key)\s*[:=]\s*)\S+`)

// Sanitize at both ends. A peer may send an entire frame as its diagnostic.
func turnReason(raw string, secrets ...string) string {
	raw = raw[:min(len(raw), 8*maxReasonBytes)]
	for _, secret := range secrets {
		if secret != "" {
			raw = strings.ReplaceAll(raw, secret, "[redacted]")
		}
	}
	raw = turnJWT.ReplaceAllString(raw, "[redacted]")
	raw = credential.ReplaceAllString(raw, "$1[redacted]")
	var line strings.Builder
	space := false
	for _, r := range raw {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			space = line.Len() > 0
			continue
		}
		if line.Len()+len(string(r)) >= maxReasonBytes {
			break
		}
		if space {
			line.WriteByte(' ')
			space = false
		}
		line.WriteRune(r)
	}
	return line.String()
}

func (c *Session) TurnReason(raw, token string) string {
	return turnReason(raw, token, c.token)
}
