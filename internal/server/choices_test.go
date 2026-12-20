package server

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestChoiceHTTP(t *testing.T) {
	for _, sso := range []bool{false, true} {
		f := setup(t, func(c *config.Config) {
			c.RequireSSO = sso
			c.TrustedProxies = []string{"127.0.0.1/32"}
			c.ExpectedOrigin = "https://test.example"
		}, "")
		p, c, err := f.store.CreateProject(model.Project{Name: "Reports", WorkspacePath: t.TempDir()})
		must(t, err)
		source, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant"}, nil)
		must(t, err)
		fresh, err := f.store.CreateChoiceRequest(model.ThreadRequest{
			ThreadID: c.ID, ProjectID: p.ID, SourceMessageID: source.ID, Question: "Format?",
			Choice: &model.ChoicePrompt{Options: []model.ChoiceOption{{Label: "Table"}, {Label: "List"}}},
		})
		must(t, err)
		path := "/api/threads/" + c.ID
		route := path + "/choices/" + fresh.PendingRequest.ID + "/answer"
		headers := map[string]string{"Origin": "https://test.example"}
		if sso {
			f.raw("POST", route, strings.NewReader("{}"), headers, 403)
			headers["X-SSO-User"] = "Fixture"
			headers["X-SSO-Sub"] = "sso:fixture"
		}
		f.raw("POST", route, strings.NewReader(`{"other_text":"forbidden"}`), headers, 400)
		for range 2 {
			data, _ := f.raw("POST", route, strings.NewReader(`{"selected_ids":["opt_1"]}`), headers, 200)
			r := decodeResponse[struct{ Request model.ThreadRequest }](t, data).Request
			eq(t, r.Status, "completed")
			eq(t, r.Choice.Answer.AnsweredBy, map[bool]string{false: "You", true: "Fixture"}[sso])
		}
		f.raw("POST", route, strings.NewReader(`{"selected_ids":["opt_2"]}`), headers, 409)
		data, _ := f.raw("GET", path, nil, headers, 200)
		detail := decodeResponse[struct {
			Choices  []model.ThreadRequest
			Messages []model.Message
		}](t, data)
		eq(t, len(detail.Choices), 1)
		eq(t, detail.Choices[0].ResolutionSummary, "Table")
		eq(t, detail.Messages[1].Role, "user")
		eq(t, detail.Messages[1].Content, "Table")
		eq(t, detail.Messages[1].ChoiceRequestID, fresh.PendingRequest.ID)
		eq(t, detail.Messages[1].Cause, nil)
		f.run.finish <- "Done"
	}
}
