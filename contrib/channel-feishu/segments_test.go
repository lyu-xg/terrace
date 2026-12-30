package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func checkedParts(t *testing.T, s string) []string {
	t.Helper()
	parts := segments(s)
	if len(parts) == 0 {
		t.Fatal("empty result")
	}
	for i, p := range parts {
		if strings.TrimSpace(p) == "" || !utf8.ValidString(p) || len(p) > segmentBytes || wireSize(p) > postBudget {
			t.Fatalf("part %d: bytes=%d wire=%d", i, len(p), wireSize(p))
		}
		if strings.Count(p, "<at user_id=") != len(mentionTag.FindAllStringIndex(p, -1)) {
			t.Fatalf("partial mention in part %d", i)
		}
	}
	return parts
}

func TestWireSizeDollars(t *testing.T) {
	// Even protected dollars must have the same cost at every possible cut.
	for _, s := range []string{"$1", "$$", "`$1`", `\$1`} {
		without := strings.ReplaceAll(s, "$", "")
		if got := wireSize(s) - wireSize(without); got != 5*strings.Count(s, "$") {
			t.Errorf("dollar cost in %q = %d", s, got)
		}
	}
}

func TestSegmentsSingle(t *testing.T) {
	for _, s := range []string{"", " \t\n", strings.Repeat(" \n", segmentBytes)} {
		if len(segments(s)) != 0 {
			t.Fatal("blank message")
		}
	}
	for _, s := range []string{
		strings.Repeat("x", segmentBytes), strings.Repeat("&", postBudget/7),
		" \n# Title\n\n| A | B |\n| - | - |\n| 1 | 2 |\n\n" + exampleMention + " \n",
		"~~~go\ncode\n~~~\n", "  **Title**\r\n\r\n text \t",
	} {
		if !slices.Equal(checkedParts(t, s), []string{s}) {
			t.Fatal("changed a fitting message")
		}
	}
}

const testTableHeader = "| A | B |\n| :--- | ---: |\n"

func TestSegmentsBalancedSections(t *testing.T) {
	for _, count := range []int{5, 9} {
		var sections []string
		for i := range count {
			section := fmt.Sprintf("## Section %d\n", i) + testTableHeader
			section += "| " + strings.Repeat("x", 2000-len(section)-9) + " | y |\n"
			sections = append(sections, section)
		}
		parts := checkedParts(t, strings.Join(sections, ""))
		if len(parts) != (count+3)/4 || strings.Join(parts, "") != strings.Join(sections, "") {
			t.Fatalf("%d sections became %d parts or content changed", count, len(parts))
		}
		for _, p := range parts {
			if len(p) < 4000 || len(p) > 6000 || !strings.HasPrefix(p, "## Section") || strings.Count(p, testTableHeader)*2000 != len(p) {
				t.Fatalf("unbalanced or broken section: %d bytes", len(p))
			}
		}
	}
}

func TestSegmentsAtomicBlocks(t *testing.T) {
	for _, block := range []string{
		testTableHeader + strings.Repeat("| long | row |\n", 240),
		strings.Repeat("> quoted text\n", 250),
		strings.Repeat("1. list item\n", 260),
		strings.Repeat("- list item\n", 280),
		strings.Repeat("a paragraph\n", 280),
		"```go\n" + strings.Repeat("x\n", 1700) + "```\n",
	} {
		for _, title := range []string{"# Heading\n", "###### Heading\n\n", "**Section 2**\n", "Details:\n\n"} {
			// Moving the title to the first part would improve balance.
			// The heading constraint must still win.
			prefix := strings.Repeat("a", 2800) + "\n"
			content := block + "\n" + strings.Repeat("z", 2200)
			parts := checkedParts(t, prefix+"\n"+title+content)
			if !slices.Equal(parts, []string{prefix, title + content}) {
				t.Fatalf("split %q or orphaned %q", block[:10], title)
			}
		}
		// Without a title the block would straddle the midpoint.
		side := strings.Repeat("x", 3100) + "\n"
		parts := checkedParts(t, side+"\n"+block+"\n"+side)
		if len(parts) != 2 || !strings.Contains(parts[0], block) && !strings.Contains(parts[1], block) {
			t.Fatalf("split fitting block %q", block[:10])
		}
	}
}

func TestSegmentsTableRows(t *testing.T) {
	for _, header := range []string{testTableHeader, "A \\| name | B\n:-: | -:\n", "A | B\r\n--- | :---\r\n"} {
		for _, cell := range []string{strings.Repeat("x", 193), strings.Repeat("&", 120)} {
			const title = "**Results**\n"
			var rows []string
			for i := range 60 {
				rows = append(rows, fmt.Sprintf("%02d | %s\n", i, cell))
			}
			parts := checkedParts(t, title+header+strings.Join(rows, ""))
			if len(parts) != 2 || parts[0] != title+header+strings.Join(rows[:30], "") || parts[1] != header+strings.Join(rows[30:], "") {
				t.Fatalf("unbalanced or incomplete table: header=%q, parts=%d", header, len(parts))
			}
		}
	}
}

func TestSegmentsInvalidOrUnrepresentableTable(t *testing.T) {
	for _, s := range []string{
		"| a | b |\n| -- | no |\n" + strings.Repeat("| x | y |\n", 1200),
		"| a | b |\n| -- |\n" + strings.Repeat("| x | y |\n", 1200),
		"| " + strings.Repeat("&", 5000) + " | b |\n| - | - |\n",
		testTableHeader + "| " + strings.Repeat("界", 3000) + " | " + exampleMention + " |\n",
		"| " + strings.Repeat("x", 9000) + " | b |\n| - | - |\n| x | y |\n",
	} {
		if strings.Join(checkedParts(t, s), "") != s {
			t.Fatal("unexpected repetition or data loss in line fallback")
		}
	}
}

func TestSegmentsLongLines(t *testing.T) {
	for _, s := range []string{
		strings.Repeat("x", 19000), strings.Repeat("🌿", 4750),
		strings.Repeat("&", 9000), strings.Repeat("x", 6320) + exampleMention + strings.Repeat("x", 12640),
	} {
		parts := checkedParts(t, s)
		if len(parts) != 3 || strings.Join(parts, "") != s {
			t.Fatal("wrong part count or content")
		}
		for _, p := range parts {
			if d := len(p) - len(s)/3; d < -len(exampleMention) || d > len(exampleMention) {
				t.Fatalf("unbalanced %d of %d bytes", len(p), len(s))
			}
		}
	}
	const start = `<at user_id="ou_example123">`
	if got := checkedParts(t, start+strings.Repeat("x", 9000)+"</at>"); !slices.Equal(got, []string{start + "</at>"}) {
		t.Fatal("lost mention ID")
	}
}

func TestSegmentsFenceBudgets(t *testing.T) {
	for _, mark := range []string{"````", "~~~"} {
		open := mark + "go\n"
		intact := open + strings.Repeat("code\n", 2000) + mark + "\n"
		if !slices.Equal(segments("start\n"+intact+"end"), []string{"start\n", intact, "end"}) {
			t.Fatal("split an intact standalone fence")
		}
		body := strings.Repeat(exampleMention+" <&>\n", 800)
		var got strings.Builder
		for _, part := range checkedParts(t, open+body+mark) {
			if !strings.HasPrefix(part, open) || !strings.HasSuffix(part, "\n"+mark) {
				t.Fatal("unbalanced continuation")
			}
			got.WriteString(part[len(open) : len(part)-len(mark)])
		}
		if got.String() != body {
			t.Fatal("changed code")
		}
	}
}

func TestSegmentsManyLines(t *testing.T) {
	s := strings.Repeat("1234567890123456789\n", 5000)
	parts := checkedParts(t, s)
	if len(parts) != 13 || strings.Join(parts, "") != s {
		t.Fatalf("got %d parts or lost content", len(parts))
	}
	for _, p := range parts {
		if len(p) != 7680 && len(p) != 7700 {
			t.Fatalf("unbalanced %d-byte part", len(p))
		}
	}
}

func BenchmarkSegments(b *testing.B) {
	for name, s := range map[string]string{
		"lines":  strings.Repeat("1234567890123456789\n", 5000),
		"tiny":   strings.Repeat("x\n", 50000),
		"single": strings.Repeat("x", 100000),
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(s)))
			for b.Loop() {
				segments(s)
			}
		})
	}
}

// Compare the optimized recurrence against all legal line partitions.
func TestSegmentsOptimal(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		var lines []string
		for range 10 {
			lines = append(lines, strings.Repeat("x", 400+r.IntN(2000))+strings.Repeat("&", r.IntN(1500))+"\n")
		}
		wireSizes := make([]int, len(lines))
		for i, line := range lines {
			wireSizes[i] = wireSize(line)
		}
		bestCount, bestCost := len(lines)+1, 0
		for mask := range 1 << (len(lines) - 1) {
			count, cost, size, wire := 0, 0, 0, 0
			for i, line := range lines {
				size += len(line)
				wire += wireSizes[i]
				if size > segmentBytes || wire > postBudget {
					break
				}
				if i == len(lines)-1 || mask&(1<<i) != 0 {
					count++
					cost += size * size
					size, wire = 0, 0
				}
			}
			if size == 0 && (count < bestCount || count == bestCount && cost < bestCost) {
				bestCount, bestCost = count, cost
			}
		}
		parts := checkedParts(t, strings.Join(lines, ""))
		cost := 0
		for _, p := range parts {
			cost += len(p) * len(p)
		}
		if len(parts) != bestCount || cost != bestCost {
			t.Fatalf("got (%d, %d), want (%d, %d)", len(parts), cost, bestCount, bestCost)
		}
	}
}
