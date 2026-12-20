package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestProjectBoardAPI(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Board", f.cfg.WorkspaceScanRoot)
	base := "/api/projects/" + p.Project.ID + "/board"
	ws := f.ws(nil)
	type result struct {
		Board    model.Board
		Conflict bool
		Code     string
		Expected int64 `json:"expected_version"`
		Current  int64 `json:"current_version"`
		Max      int   `json:"max_bytes"`
	}
	headers := func(h http.Header, tag string) {
		t.Helper()
		eq(t, strings.TrimPrefix(h.Get("ETag"), "W/"), tag)
		eq(t, h.Get("Cache-Control"), "no-store")
	}
	data, h := f.raw("GET", base, nil, nil, 200)
	headers(h, `"0"`)
	eq(t, decodeResponse[result](t, data).Board.Version, 0)
	f.request("GET", base+"?scope_kind=thread", nil, 400)
	f.request("GET", "/api/projects/missing/board", nil, 404)
	f.request("PUT", base, response{"content": "a"}, 428)
	for _, body := range []string{
		`{"content":"a","expected_version":null}`, `{"content":"a","expected_version":-1}`,
		`{"content":"a","expected_version":1.2}`, `{"content":"\u0000","expected_version":0}`,
		`{"content":"` + "\xff" + `","expected_version":0}`, `{"content":"a","expected_version":0,"scope_id":"x"}`,
		`{"expected_version":0}`,
	} {
		f.raw("PUT", base, strings.NewReader(body), nil, 400)
	}
	for _, match := range []string{"1", "*", "-1", `"0`, `"0","1"`} {
		f.raw("PUT", base, strings.NewReader(`{"content":"a","expected_version":0}`), map[string]string{"If-Match": match}, 400)
	}
	large := decodeResponse[result](t, f.request("PUT", base, response{"content": strings.Repeat("x", 65537), "expected_version": 0}, 413))
	eq(t, large.Code, "board_too_large")
	eq(t, large.Max, 65536)
	f.raw("PUT", base, bytes.NewReader([]byte(`{"content":"`+strings.Repeat("x", 2<<20)+`"}`)), nil, 413)
	data, h = f.raw("PUT", base, strings.NewReader(`{"content":"hello","updated_by_kind":"worker"}`), map[string]string{"If-Match": `W/"0"`}, 200)
	headers(h, `"1"`)
	first := decodeResponse[result](t, data).Board
	eq(t, first.UpdatedByKind, "user")
	eq(t, first.SizeBytes, 5)
	e := event(t, ws, "board.updated", nil)
	eq(t, e.Data["project_id"], any(p.Project.ID))
	eq(t, e.Data["version"], any(float64(1)))
	if _, ok := e.Data["content"]; ok {
		t.Fatal("event leaked board content")
	}
	data, h = f.raw("PUT", base, strings.NewReader(`{"content":"stale"}`), map[string]string{"If-Match": "0"}, 409)
	headers(h, `"1"`)
	c := decodeResponse[result](t, data)
	eq(t, c.Conflict, true)
	eq(t, c.Code, "board_conflict")
	eq(t, c.Current, 1)
	eq(t, c.Expected, 0)
	eq(t, c.Board, first)
	data, h = f.raw("PUT", base, strings.NewReader(`{"content":"hello","expected_version":1}`), map[string]string{"If-Match": `"1"`}, 200)
	headers(h, `"1"`)
	eq(t, decodeResponse[result](t, data).Board, first)
	forced := decodeResponse[result](t, f.request("PUT", base, response{"content": "hello", "force": true}, 200))
	eq(t, forced.Board.Version, 2)
	// A no-op or conflict event would arrive before v2.
	eq(t, event(t, ws, "board.updated", nil).Data["version"], any(float64(2)))
	last := decodeResponse[result](t, f.request("PUT", base, response{"content": strings.Repeat("<", 65536), "expected_version": 2}, 200))
	eq(t, last.Board.Version, 3)
	eq(t, last.Board.SizeBytes, 65536)
}

func TestBoardUserLabel(t *testing.T) {
	f := setup(t, func(c *config.Config) { c.TrustedProxies = []string{"127.0.0.1/32"} }, "")
	p := f.project("Board", f.cfg.WorkspaceScanRoot)
	path := "/api/projects/" + p.Project.ID + "/board"
	ws := f.ws(nil)
	for _, tc := range []struct{ user, want string }{
		{"[Release]%0Ateam", "Release team"},
		{"[%E2%80%AE]", "dev-local"},
	} {
		headers := map[string]string{"X-SSO-User": tc.user, "X-SSO-Sub": "account-test"}
		body, _ := f.raw("PUT", path, strings.NewReader(`{"content":"update","force":true}`), headers, 200)
		b := decodeResponse[struct{ Board model.Board }](t, body).Board
		eq(t, b.UpdatedByID, "account-test")
		eq(t, b.UpdatedByLabel, tc.want)
		eq(t, event(t, ws, "board.updated", nil).Data["updated_by_label"], any(tc.want))
	}
}

func TestBoardConcurrentRESTAndMCP(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Release", f.cfg.WorkspaceScanRoot)
	id := mcp.Identity{ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID, Role: "coordinator"}
	url := f.web.URL + "/api/projects/" + p.Project.ID + "/board"
	req, err := http.NewRequestWithContext(t.Context(), "PUT", url, strings.NewReader(`{"expected_version":0,"content":"human"}`))
	must(t, err)
	type outcome struct {
		value any
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		value, err := f.s.orch.DispatchMCPTool(t.Context(), id, "update_board", response{"expected_version": 0, "content": "agent"})
		done <- outcome{value, err}
	}()
	res, err := f.web.Client().Do(req)
	agent := <-done
	must(t, err)
	defer res.Body.Close()
	must(t, agent.err)
	result := agent.value.(response)
	var body struct{ Board model.Board }
	must(t, json.NewDecoder(res.Body).Decode(&body))
	current, err := f.store.GetProjectBoard(id.ProjectID)
	must(t, err)
	eq(t, body.Board, current)
	eq(t, current.Version, 1)
	if current.Content == "human" {
		eq(t, res.StatusCode, 200)
		eq(t, result["conflict"], any(true))
		eq(t, result["current_content"], any("human"))
	} else {
		eq(t, current.Content, "agent")
		eq(t, res.StatusCode, 409)
		eq(t, result["ok"], any(true))
	}
}
