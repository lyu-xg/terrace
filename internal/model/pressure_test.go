package model

import "testing"

func TestContextPressure(t *testing.T) {
	for _, tc := range []struct {
		tokens, window int
		burn           int64
		want           string
	}{
		{5, 0, 0, "ok"}, {-1, 100, 0, "ok"}, {101, 100, 0, "critical"}, {0, 100, 2000, "ok"},
		{499, 1000, 20000, "ok"}, {500, 1000, 19999, "ok"},
		{500, 1000, 20000, "recommend"}, {599, 1000, 0, "ok"},
		{600, 1000, 0, "warn"}, {749, 1000, 20000, "recommend"},
		{749, 1000, 0, "warn"}, {750, 1000, 0, "recommend"},
		{899, 1000, 0, "recommend"}, {900, 1000, 20000, "critical"},
		{1000, 1000, 0, "critical"},
		{50, 101, 2020, "ok"}, {51, 101, 2020, "recommend"},
		{60, 101, 0, "ok"}, {61, 101, 0, "warn"},
		{75, 101, 0, "warn"}, {76, 101, 0, "recommend"},
		{90, 101, 0, "recommend"}, {91, 101, 0, "critical"},
	} {
		got := ComputeContextPressure(tc.tokens, tc.window, tc.burn)
		reason := "ratio"
		if tc.want == "ok" {
			reason = ""
		} else if tc.want == "recommend" && tc.tokens*4 < tc.window*3 {
			reason = "burn"
		}
		if got.Level != tc.want || got.Reason != reason || got.Tokens != tc.tokens || got.Window != tc.window || got.Burn24h != tc.burn {
			t.Errorf("%+v got %+v", tc, got)
		}
	}
}
