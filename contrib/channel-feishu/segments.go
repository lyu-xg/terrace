package main

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Keep the usual 8 KB split target, but allow an intact fence to use
// more space. Reserve 2 KB of the 30 KB post limit for both envelopes.
const segmentBytes = 8000
const postBudget = 28000

var mentionTag = regexp.MustCompile(`<at user_id="([^"\s]{1,256})">[^<\n]*</at>`)
var fenceStart = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

// content is JSON inside JSON. Budget for both rounds of encoding/json
// escaping (including HTML escaping) and any Markdown currency escapes.
func wireSize(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case '$':
			// Reserve a backslash for every dollar to keep the cost additive.
			n += 5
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

// A cut ends one bubble at end and starts the next at start. Blank lines
// between blocks are skipped only at a cut. A repeated table header moves
// the effective start backwards, so both budgets include its exact cost.
type cut struct {
	end, wireEnd     int
	start, wireStart int
	repeat           string
	penalty          int
	glue             bool
}

type chopper struct {
	text              strings.Builder
	wire              int
	maxBytes, maxWire int
	cuts              []cut
}

func (c *chopper) fits(s string) bool {
	return len(s) <= c.maxBytes && wireSize(s) <= c.maxWire
}

func (c *chopper) write(s string) {
	c.text.WriteString(s)
	c.wire += wireSize(s)
}

const (
	beforeHeading = 0
	betweenBlocks = 64
	insideBlock   = 256
)

func (c *chopper) boundary(gap, repeat string, penalty int) {
	b := cut{end: c.text.Len(), wireEnd: c.wire, repeat: repeat, penalty: penalty}
	c.write(gap)
	b.start = c.text.Len() - len(repeat)
	b.wireStart = c.wire - wireSize(repeat)
	c.cuts = append(c.cuts, b)
}

func (c *chopper) fitsRange(a, b cut) bool {
	return b.end-a.start <= c.maxBytes && b.wireEnd-a.wireStart <= c.maxWire
}

// Remove a break after a heading only if it can travel with the next
// unit. Work backwards so a stack of titles stays with its content.
func (c *chopper) glueHeadings() {
	next := len(c.cuts) - 1
	for i := next - 1; i > 0; i-- {
		if c.cuts[i].glue && c.fitsRange(c.cuts[i-1], c.cuts[next]) {
			continue
		}
		c.cuts[i].glue = false
		next = i
	}
	c.cuts = slices.DeleteFunc(c.cuts, func(b cut) bool { return b.glue })
}

type segmentPath struct {
	prev int
	cost int64
}

func (c *chopper) parts() []string {
	if c.text.Len() == 0 {
		return nil
	}
	c.boundary("", "", 0)
	c.glueHeadings()
	cuts := c.cuts
	dp := make([]segmentPath, len(cuts))
	// Starts and ends are monotone in both budgets, even with repeated
	// headers. Each layer extends the farthest reachable prefix by one
	// bubble. A single unit always fits, including a standalone fence.
	for lo, hi := 0, 0; hi < len(cuts)-1; {
		last := hi + 1
		for last+1 < len(cuts) && c.fitsRange(cuts[hi], cuts[last+1]) {
			last++
		}
		c.balance(dp, hi+1, last, lo, hi)
		lo, hi = hi+1, last
	}
	var parts []string
	text := c.text.String()
	for j := len(cuts) - 1; j > 0; {
		i := dp[j].prev
		b := cuts[i]
		parts = append(parts, b.repeat+text[b.start+len(b.repeat):cuts[j].end])
		j = i
	}
	slices.Reverse(parts)
	return parts
}

// For a fixed bubble count minimize the sum of squared lengths, with a
// small tie-breaker for clean boundaries. For two possible starts, the
// later one only gets cheaper relative to the earlier as the end advances,
// and earlier starts expire first. Thus optimal predecessors are monotone.
// Divide and conquer keeps even a rune per cut at O(n log n) time, O(n) space.
func (c *chopper) balance(dp []segmentPath, left, right, lo, hi int) {
	if left > right {
		return
	}
	mid := (left + right) / 2
	end := c.cuts[mid]
	best := segmentPath{cost: math.MaxInt64}
	for i := hi; i >= lo; i-- {
		start := c.cuts[i]
		if i != mid-1 && !c.fitsRange(start, end) {
			break
		}
		n := int64(end.end - start.start)
		cost := dp[i].cost + n*n + int64(start.penalty)
		if cost < best.cost {
			best = segmentPath{i, cost}
		}
	}
	dp[mid] = best
	c.balance(dp, left, mid-1, lo, best.prev)
	c.balance(dp, mid+1, right, best.prev, hi)
}

// Only a line that cannot fit by itself needs rune-level cuts. An
// exceptionally long display name is optional, the mention ID is not.
func (c *chopper) lines(lines []string) {
	for i, line := range lines {
		if i > 0 {
			c.boundary("", "", insideBlock)
		}
		// A full line of whitespace inside code is data. Keep it in a
		// standalone fence if only the added markers exceed the byte target.
		if c.fits(line) || (c.maxBytes < segmentBytes && len(line) <= segmentBytes && blank(line) && wireSize(line) <= c.maxWire) {
			c.write(line)
			continue
		}
		c.cuts = slices.Grow(c.cuts, utf8.RuneCountInString(line))
		first := true
		add := func(s string) {
			if !first {
				c.boundary("", "", insideBlock)
			}
			c.write(s)
			first = false
		}
		plain := func(s string) {
			for i, r := range s {
				add(s[i : i+utf8.RuneLen(r)])
			}
		}
		start := 0
		for _, m := range mentionTag.FindAllStringSubmatchIndex(line, -1) {
			plain(line[start:m[0]])
			tag := line[m[0]:m[1]]
			if !c.fits(tag) {
				tag = "<at user_id=\"" + line[m[2]:m[3]] + "\"></at>"
			}
			add(tag)
			start = m[1]
		}
		plain(line[start:])
	}
}

func fenceMarker(line string) string {
	if trimmed := strings.TrimLeft(line, " "); !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
		return ""
	}
	m := fenceStart.FindStringSubmatch(line)
	if m == nil || (m[1][0] == '`' && strings.Contains(line[len(m[0]):], "`")) {
		return ""
	}
	return m[1]
}

func closesFence(line, mark string) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || !strings.HasPrefix(trimmed, mark) {
		return false
	}
	return strings.TrimRight(strings.TrimLeft(trimmed, mark[:1]), " \t\r\n") == ""
}

func (c *chopper) fence(lines []string, mark string) int {
	end := 1
	closed := false
	for end < len(lines) {
		line := lines[end]
		end++
		if closesFence(line, mark) {
			closed = true
			break
		}
	}
	block := strings.Join(lines[:end], "")
	if !closed {
		block = strings.TrimSuffix(block, "\n") + "\n" + mark
	}
	if wireSize(block) <= postBudget {
		c.write(block)
		return end
	}

	open := lines[0]
	body := lines[1:end]
	if closed {
		body = body[:len(body)-1]
	}
	if len(open)+len(mark) > segmentBytes/2 || wireSize(open+mark) > segmentBytes {
		// Keep a pathological opener as literal content inside a short fence.
		body = lines[:len(body)+1]
		if mark[0] == '~' {
			mark = "```"
		} else {
			mark = "~~~"
		}
		open = mark + "\n"
	}
	inner := chopper{maxBytes: segmentBytes - len(open) - len(mark) - 1, maxWire: postBudget - wireSize(open+mark+"\n")}
	inner.boundary("", "", 0)
	inner.lines(body)
	parts := inner.parts()
	if len(parts) == 0 {
		parts = []string{""}
	}
	for i, part := range parts {
		if i > 0 {
			c.boundary("\n", "", insideBlock)
		}
		c.write(open)
		c.write(part)
		if !strings.HasSuffix(part, "\n") {
			c.write("\n")
		}
		c.write(mark)
	}
	if closed && strings.HasSuffix(lines[end-1], "\n") {
		c.write("\n")
	}
	return end
}

// GFM allows optional outside pipes, escaped pipes in cells and alignment
// colons. Only the header and delimiter must have the same column count.
func tableColumns(line string, delimiter bool) int {
	line = strings.TrimSpace(line)
	if !strings.Contains(line, "|") {
		return 0
	}
	line = strings.TrimPrefix(line, "|")
	cols, start := 0, 0
	for i := 0; i <= len(line); i++ {
		if i < len(line) {
			if line[i] == '\\' {
				i++
				continue
			}
			if line[i] != '|' {
				continue
			}
		} else if i == start {
			break
		}
		if delimiter {
			cell := strings.TrimSpace(line[start:i])
			cell = strings.TrimSuffix(strings.TrimPrefix(cell, ":"), ":")
			if cell == "" || strings.Trim(cell, "-") != "" {
				return 0
			}
		}
		cols++
		start = i + 1
	}
	return cols
}

func tableStart(lines []string) bool {
	if len(lines) < 2 || !strings.Contains(lines[0], "|") {
		return false
	}
	n := tableColumns(lines[1], true)
	return n > 0 && tableColumns(lines[0], false) == n
}

func (c *chopper) table(lines []string) {
	header := lines[0] + lines[1]
	size := wireSize(header)
	if len(header) > segmentBytes || size > postBudget {
		c.lines(lines)
		return
	}
	for _, row := range lines[2:] {
		if len(header)+len(row) > segmentBytes || size+wireSize(row) > postBudget {
			// Even a one-row table cannot be represented. Fall back to safe lines.
			c.lines(lines)
			return
		}
	}
	c.write(header)
	for i, row := range lines[2:] {
		if i > 0 {
			c.boundary("", header, insideBlock)
		}
		c.write(row)
	}
}

var atxHeading = regexp.MustCompile(`^ {0,3}#{1,6}([ \t]|$)`)
var listItem = regexp.MustCompile(`^ {0,3}([-+*]|[0-9]{1,9}[.)])[ \t]`)

func startsList(line string) bool {
	s := strings.TrimLeft(line, " ")
	return s != "" && strings.IndexByte("-+*0123456789", s[0]) >= 0 && listItem.MatchString(line)
}

func heading(line string) bool {
	if strings.HasPrefix(strings.TrimLeft(line, " "), "#") && atxHeading.MatchString(strings.TrimRight(line, "\r\n")) {
		return true
	}
	line = strings.TrimSpace(line)
	if len(line) > 256 || strings.Contains(line, "|") {
		return false
	}
	if strings.HasSuffix(line, ":") || strings.HasSuffix(line, "：") {
		return !listItem.MatchString(line) && !strings.HasPrefix(line, ">")
	}
	return len(line) > 4 && (strings.HasPrefix(line, "**") && strings.HasSuffix(line, "**") ||
		strings.HasPrefix(line, "__") && strings.HasSuffix(line, "__"))
}

func blank(line string) bool { return strings.TrimSpace(line) == "" }

func (c *chopper) markdown(lines []string) {
	lead := false
	for len(lines) > 0 {
		gap := 0
		for gap < len(lines) && blank(lines[gap]) {
			gap++
		}
		if gap == len(lines) {
			break
		}
		c.boundary(strings.Join(lines[:gap], ""), "", betweenBlocks)
		b := &c.cuts[len(c.cuts)-1]
		b.glue = lead && gap <= 1
		lead = false
		lines = lines[gap:]
		n := 1
		mark := fenceMarker(lines[0])
		switch {
		case mark != "":
			n = c.fence(lines, mark)
		case tableStart(lines):
			n = 2
			for n < len(lines) && strings.Contains(lines[n], "|") && fenceMarker(lines[n]) == "" && !heading(lines[n]) && !tableStart(lines[n:]) {
				n++
			}
			block := strings.Join(lines[:n], "")
			if c.fits(block) {
				c.write(block)
			} else {
				c.table(lines[:n])
			}
		case heading(lines[0]):
			lead = true
			b.penalty = beforeHeading
			c.lines(lines[:1])
		default:
			quote := strings.HasPrefix(strings.TrimSpace(lines[0]), ">")
			list := startsList(lines[0])
			for n < len(lines) && !blank(lines[n]) && fenceMarker(lines[n]) == "" && !tableStart(lines[n:]) && !heading(lines[n]) {
				if strings.HasPrefix(strings.TrimSpace(lines[n]), ">") != quote || !list && startsList(lines[n]) {
					break
				}
				n++
			}
			block := strings.Join(lines[:n], "")
			if c.fits(block) {
				c.write(block)
			} else {
				c.lines(lines[:n])
			}
		}
		lines = lines[n:]
	}
}

func segments(s string) []string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if strings.TrimSpace(s) == "" {
		return nil
	}
	c := chopper{maxBytes: segmentBytes, maxWire: postBudget}
	if c.fits(s) {
		return []string{s}
	}
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	c.text.Grow(len(s))
	c.cuts = make([]cut, 0, len(lines)+1)
	c.markdown(lines)
	return slices.DeleteFunc(c.parts(), blank)
}
