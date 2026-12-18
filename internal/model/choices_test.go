package model

import (
	"strings"
	"testing"
)

func TestChoiceValidation(t *testing.T) {
	valid := func() ThreadRequest {
		return ThreadRequest{Question: strings.Repeat("文", 240), Choice: &ChoicePrompt{Options: []ChoiceOption{
			{Label: " One ", ID: "untrusted", Description: strings.Repeat("文", 240)}, {Label: strings.Repeat("文", 80)},
		}, AllowOther: true}}
	}
	r := valid()
	if err := r.NormalizeChoice(); err != nil || r.Choice.Options[0].ID != "opt_1" || r.Choice.Options[0].Label != "One" {
		t.Fatal(err, r)
	}
	for _, change := range []func(*ThreadRequest){
		func(r *ThreadRequest) { r.Question = " " }, func(r *ThreadRequest) { r.Question += "x" },
		func(r *ThreadRequest) { r.Question = "one\ntwo" }, func(r *ThreadRequest) { r.Question = "abc\u202e" },
		func(r *ThreadRequest) { r.Choice.Options = r.Choice.Options[:1] },
		func(r *ThreadRequest) { r.Choice.Options = make([]ChoiceOption, 7) },
		func(r *ThreadRequest) { r.Choice.Options[1].Label = "oNE" },
		func(r *ThreadRequest) { r.Choice.Options[1].Label += "x" },
		func(r *ThreadRequest) { r.Choice.Options[0].Description += "x" },
		func(r *ThreadRequest) { r.Choice.Options[0].Description = "test\u0000" },
	} {
		bad := valid()
		change(&bad)
		if bad.NormalizeChoice() == nil {
			t.Fatal("invalid prompt", bad)
		}
	}
	for _, tc := range []struct {
		multi, other bool
		ids          string
		text, want   string
	}{
		{false, true, "", " ", ""}, {true, true, "opt_1 opt_1", "", ""}, {true, true, "bad", "", ""},
		{false, true, "opt_1 opt_2", "", ""}, {false, true, "opt_1", "custom", ""},
		{true, false, "opt_1", "custom", ""}, {false, false, "opt_1", "", "One"},
		{true, true, "opt_1", " custom\r\ntext ", "One\ncustom\ntext"},
		{false, true, "", "a\u200fb", ""}, {true, true, "", strings.Repeat("文", 2001), ""},
		{false, true, "", strings.Repeat("文", 2000), strings.Repeat("文", 2000)},
	} {
		r.Choice.AllowMultiple, r.Choice.AllowOther = tc.multi, tc.other
		got, err := r.Choice.NormalizeAnswer(&ChoiceAnswer{SelectedIDs: strings.Fields(tc.ids), OtherText: tc.text})
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Fatal(tc, got, err)
		}
	}
}
