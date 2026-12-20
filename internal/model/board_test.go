package model

import (
	"strings"
	"testing"
)

func TestNormalizeBoardTitle(t *testing.T) {
	for _, tc := range []struct{ title, want string }{
		{" \tRelease\n [v1.2.23] \r\n", "Release [v1.2.23]"},
		{"[Q1]\u2003 \u202eRo\x01ad\u200bmap", "[Q1] Roadmap"},
		{"\u2066\t\x07", ""},
		{strings.Repeat("例", 121), strings.Repeat("例", 120)},
	} {
		if got := NormalizeBoardTitle(tc.title); got != tc.want {
			t.Errorf("NormalizeBoardTitle(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}
}
