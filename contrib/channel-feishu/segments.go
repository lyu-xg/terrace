package main

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Keep the usual 8 KB split target, but allow an intact fence to use
// more space. Reserve 2 KB of the 30 KB post limit for both envelopes.
const segmentBytes = 8000
const postBudget = 28000

var mentionTag = regexp.MustCompile(`<at user_id="([^"\s]{1,256})">[^<\n]*</at>`)
var fenceStart = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

// content is JSON inside JSON. Count the wire bytes of each rune after
// both rounds of encoding/json escaping (including HTML escaping).
func wireSize(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case '"', '\\':
			n += 4
		case '\n', '\r', '\t', '\b', '\f':
			n += 3
		case '<', '>', '&', '\u2028', '\u2029':
			n += 7
		default:
			if r < 32 {
				n += 7
			} else {
				n += utf8.RuneLen(r)
			}
		}
	}
	return n
}

type splitter struct {
	parts              []string
	buf                strings.Builder
	size, limit        int
	preserveWhitespace bool
}

func (b *splitter) flush() {
	if b.buf.Len() > 0 {
		if part := b.buf.String(); b.preserveWhitespace || strings.TrimSpace(part) != "" {
			b.parts = append(b.parts, part)
		}
		b.buf.Reset()
		b.size = 0
	}
}

func (b *splitter) add(s string) {
	size := wireSize(s)
	if b.buf.Len()+len(s) > segmentBytes || b.size+size > b.limit {
		b.flush()
	}
	b.buf.WriteString(s)
	b.size += size
}

// Prefer whole lines and keep Feishu's native inline mentions atomic.
func (b *splitter) line(s string) {
	if len(s) <= segmentBytes && wireSize(s) <= b.limit {
		b.add(s)
		return
	}
	start := 0
	for _, m := range mentionTag.FindAllStringSubmatchIndex(s, -1) {
		b.plain(s[start:m[0]])
		tag := s[m[0]:m[1]]
		if wireSize(tag) > b.limit {
			// The display name is optional. Keep the ID even for a pathological name.
			tag = `<at user_id="` + s[m[2]:m[3]] + `"></at>`
		}
		b.add(tag)
		start = m[1]
	}
	b.plain(s[start:])
}

func (b *splitter) plain(s string) {
	for len(s) > 0 {
		end := min(segmentBytes, len(s))
		for {
			for end < len(s) && !utf8.RuneStart(s[end]) {
				end--
			}
			if wireSize(s[:end]) <= b.limit {
				break
			}
			end /= 2
		}
		b.add(s[:end])
		s = s[end:]
	}
}

// A block that cannot fit even in its own bubble needs continuation
// fences. Reserve room for the language header and closing marker.
func (b *splitter) block(open, body, close, mark string) {
	if wireSize(open)+wireSize(body)+wireSize(close) <= b.limit {
		b.add(open + body + close)
		return
	}
	b.flush()
	if wireSize(open+mark) > segmentBytes {
		// Preserve a pathological header as literal content inside a short fence.
		body = open + body
		mark = "~~~"
		open = mark + "\n"
	}
	inner := splitter{
		limit:              b.limit - wireSize(open+mark+"\n"),
		preserveWhitespace: true,
	}
	for line := range strings.SplitAfterSeq(body, "\n") {
		inner.line(line)
	}
	inner.flush()
	for _, part := range inner.parts {
		if !strings.HasSuffix(part, "\n") {
			part += "\n"
		}
		b.parts = append(b.parts, open+part+mark)
	}
}

func segments(s string) []string {
	b := splitter{limit: postBudget}
	for len(s) > 0 {
		first, _, _ := strings.Cut(s, "\n")
		end := min(len(first)+1, len(s))
		open := s[:end]
		m := fenceStart.FindStringSubmatch(first)
		if m == nil || (m[1][0] == '`' && strings.Contains(first[len(m[0]):], "`")) {
			b.line(open)
			s = s[end:]
			continue
		}
		mark, close := m[1], ""
		for line := range strings.SplitAfterSeq(s[end:], "\n") {
			end += len(line)
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(line, "    ") && strings.HasPrefix(trimmed, mark) && strings.Trim(trimmed, mark[:1]) == "" {
				close = line
				break
			}
		}
		b.block(open, s[len(open):end-len(close)], close, mark)
		s = s[end:]
	}
	b.flush()
	return b.parts
}
