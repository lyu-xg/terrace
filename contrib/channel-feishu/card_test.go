package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestInteractiveCardText(t *testing.T) {
	for _, tc := range []struct{ name, content, want string }{
		{"received", `{"title":"Mail","elements":[[{"tag":"text","text":"From"},{"tag":"at","user_id":"@_user_1"},{"tag":"img","image_key":"hidden"}],[{"tag":"a","href":"https://example.org","text":"Read"}],[{"tag":"a","text":"url","href":"url"}]]}`, "Mail\nFrom @Demo\nRead (https://example.org)\nurl"},
		{"v1", `{"header":{"title":{"tag":"plain_text","content":"Report"}},"elements":[
			{"tag":"div","text":{"tag":"lark_md","content":"intro"},"fields":[{"text":{"content":"field"}}]},
			{"tag":"markdown","content":"line\n \n@_user_1"},
			{"tag":"column_set","columns":[{"elements":[{"tag":"plain_text","content":"left"}]},{"elements":[{"tag":"note","elements":[{"content":"note"}]}]}]},
			{"tag":"action","actions":[{"tag":"button","text":{"content":"Open"},"value":{"text":"hidden"}}]}]}`, "Report\nintro\nfield\nline\n@Demo\nleft\nnote\nOpen"},
		{"v2", `{"schema":"2.0","header":{"title":{"content":"Title"},"subtitle":{"content":"Subtitle"}},"body":{"elements":[{"tag":"collapsible_panel","header":{"title":{"content":"Panel"}},"elements":[{"tag":"markdown","content":"Detail"}]}]}}`, "Title\nSubtitle\nPanel\nDetail"},
		{"empty", `{"title":" ","elements":[[{"tag":"img","image_key":"key"}]]}`, "[interactive]"},
		{"invalid", `{"title":`, "[interactive]"},
		{"depth", strings.Repeat(`{"body":`, 32) + `{"text":"hidden"}` + strings.Repeat("}", 32), "[interactive]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, files := messageContent("interactive", tc.content, mentionNames{"@_user_1": "Demo"})
			if got != tc.want || len(files) != 0 {
				t.Fatalf("got %q, files %v", got, files)
			}
		})
	}
	for _, n := range []int{cardTextLimit, cardTextLimit + 1} {
		body := strings.Repeat("界", n/3) + strings.Repeat("a", n%3)
		got, _ := messageContent("interactive", `{"title":"`+body+`"}`, nil)
		if !utf8.ValidString(got) || len(got) > cardTextLimit || n == cardTextLimit && got != body || n > cardTextLimit && !strings.HasSuffix(got, "…") {
			t.Fatal(len(got))
		}
	}
}

func TestInteractiveCardQuoteAndSeed(t *testing.T) {
	a := adapter{p: testPlatform(t, func(w http.ResponseWriter, r *http.Request) {
		id := filepath.Base(r.URL.Path)
		jsonReply(w, map[string]any{"code": 0, "data": map[string]any{"items": []any{map[string]any{
			"message_id": id, "msg_type": "interactive", "body": map[string]string{"content": `{"title":"` + id + `","elements":[[{"tag":"text","text":"Hello @_user_1"}]]}`},
			"mentions": []any{map[string]string{"key": "@_user_1", "name": "Demo"}},
		}}}})
	})}
	m := directMessage("question")
	m.Root, m.Parent = "root", "parent"
	events, err := a.prepare(t.Context(), draft{ID: "batch", Messages: []incoming{m}}, "on_reply")
	check(t, err)
	e := events[0]
	if e.Seed == nil || e.Seed.Text != "root\nHello @Demo" || len(e.Quoted) != 1 || e.Quoted[0].Text != "parent\nHello @Demo" {
		t.Fatal(e)
	}
}
