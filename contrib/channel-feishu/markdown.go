package main

import (
	"regexp"
	"strings"
	"unicode"
)

// Feishu can interpret the text between two prices as inline math, even
// across bold markers. Only escape prices when building the post payload.
func escapePostMarkdown(s string) string {
	if !strings.Contains(s, "$") {
		return s
	}

	// Inline code may span lines, but cannot cross a blank line or fence.
	var out strings.Builder
	out.Grow(len(s))
	var fence string
	start, end := 0, 0
	for line := range strings.Lines(s) {
		pos := end
		end += len(line)
		if fence != "" {
			if closesFence(line, fence) {
				fence = ""
			}
		} else {
			fence = fenceMarker(line)
			if fence == "" && !blank(line) {
				continue
			}
			escapePostInline(&out, s[start:pos])
		}
		out.WriteString(line)
		start = end
	}
	escapePostInline(&out, s[start:])
	return out.String()
}

var postMention = regexp.MustCompile("^" + mentionTag.String())
var postURLStart = regexp.MustCompile(`(?i)^https?://`)

func escapePostInline(out *strings.Builder, s string) {
	start, openBrackets := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			// Consume escapes in pairs, leaving a dollar after an even
			// number of backslashes available for the next iteration.
			if i+1 < len(s) && strings.ContainsRune("\\$`[]", rune(s[i+1])) {
				i++
			}
		case '`':
			i += codeSpanLen(s[i:]) - 1
		case '<':
			if m := postMention.FindString(s[i:]); m != "" {
				i += len(m) - 1
			}
		case 'h', 'H':
			if postURLStart.MatchString(s[i:]) {
				i += bareURLLen(s[i:]) - 1
			}
		case '[':
			openBrackets++
		case ']':
			if openBrackets > 0 {
				openBrackets--
				i += linkDestinationLen(s[i+1:])
			}
		case '$':
			if i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' && (i == 0 || s[i-1] != '$') {
				out.WriteString(s[start:i])
				out.WriteByte('\\')
				start = i
			}
		}
	}
	out.WriteString(s[start:])
}

// Only a run of exactly the opening length closes a code span. An
// unmatched opener is literal, so skip just that run and keep scanning.
func codeSpanLen(s string) int {
	n := len(s) - len(strings.TrimLeft(s, "`"))
	for i := n; i < len(s); {
		next := strings.IndexByte(s[i:], '`')
		if next < 0 {
			break
		}
		i += next
		run := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		i += run
		if run == n {
			return i
		}
	}
	return n
}

// Keep IRI paths and balanced brackets, but stop at non-ASCII punctuation
// since it often separates a URL from prose without an intervening space.
func bareURLLen(s string) int {
	parens, brackets := 0, 0
	for i, r := range s {
		switch r {
		case '<', '>', '"', '`':
			return i
		case '(':
			parens++
		case ')':
			if parens == 0 {
				return i
			}
			parens--
		case '[':
			brackets++
		case ']':
			if brackets == 0 {
				return i
			}
			brackets--
		default:
			if unicode.IsSpace(r) || (r > unicode.MaxASCII && unicode.IsPunct(r)) {
				return i
			}
		}
	}
	return len(s)
}

// s starts just after the label's ']'. Only skip a complete, single-line
// destination and optional title (a subset of CommonMark §6.3).
func linkDestinationLen(s string) int {
	if !strings.HasPrefix(s, "(") {
		return 0
	}
	rest := strings.TrimLeft(s[1:], " \t")
	if strings.HasPrefix(rest, "<") {
		rest = afterLinkField(rest, '>')
	} else {
		rest = afterLinkPath(rest)
	}

	// A title must be separated from the destination by spaces or tabs.
	tail := strings.TrimLeft(rest, " \t")
	if len(tail) < len(rest) && len(tail) > 0 {
		switch tail[0] {
		case '"', '\'':
			tail = afterLinkField(tail, tail[0])
		case '(':
			tail = afterLinkField(tail, ')')
		}
		tail = strings.TrimLeft(tail, " \t")
	}
	if !strings.HasPrefix(tail, ")") {
		return 0
	}
	return len(s) - len(tail) + 1
}

// Return the suffix after a bare destination, or "" on failure. Each
// additional "](" inside an unfinished path consumes one level of nesting,
// bounding repeated scans of the same text.
func afterLinkPath(s string) string {
	const maxDepth = 32
	depth := 0
	escaped := false
	for i, r := range s {
		if depth == 0 && (r == ' ' || r == '\t') {
			return s[i:]
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ""
		}
		if escaped {
			escaped = false
			continue
		}
		switch r {
		case '\\':
			escaped = true
		case '(':
			depth++
			if depth > maxDepth {
				return ""
			}
		case ')':
			if depth == 0 {
				return s[i:]
			}
			depth--
		}
	}
	return ""
}

// Return the suffix after <...> or a delimited title. An unescaped
// second opener invalidates the field, so repeated "](<" fails locally.
func afterLinkField(s string, close byte) string {
	escaped := false
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '\r' || c == '\n' {
			return ""
		}
		if !escaped {
			if c == close {
				return s[i+1:]
			}
			if c == s[0] {
				return ""
			}
		}
		escaped = !escaped && c == '\\'
	}
	return ""
}
