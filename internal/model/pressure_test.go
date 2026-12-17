package model

import "testing"

func TestContextPressure(t *testing.T) {
	for _, tc := range []struct {
		tokens, window int
		burn           int64
		want           string
	}{
		{5, 0, 0, "ok"}, {-1, 100, 0, "ok"}, {101, 100, 0, "ok"},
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
		if got := ContextPressure(tc.tokens, tc.window, tc.burn); got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
	}
}
