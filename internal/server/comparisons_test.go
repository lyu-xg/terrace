package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func TestComparisonBridgeActor(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Review", f.cfg.WorkspaceScanRoot)
	path := "/api/projects/" + p.Project.ID + "/comparisons"
	must(t, f.store.CreateBridgePairing("fixture", model.BridgePairing{Name: "Remote", AllowedMode: "agent"}))
	id, err := f.store.RedeemBridgePairing("fixture", "agent", "public")
	must(t, err)
	candidates := []response{
		{"driver": "codex", "model": "one", "bridge": "local"},
		{"driver": "codex", "model": "two", "bridge": " " + id + " "},
	}
	body := response{"prompt": "Review", "candidates": candidates}
	// Same-origin browser requests without a direct SSO actor cannot use
	// either an explicit remote or the project's default remote.
	f.branchRequest(path, body, 403)
	_, err = f.store.UpdateProject(p.Project.ID, model.ProjectPatch{DefaultBridgeID: &id})
	must(t, err)
	delete(candidates[1], "bridge")
	f.branchRequest(path, body, 403)
	candidates[1]["bridge"] = "  "
	f.branchRequest(path, body, 403)
	threads, err := f.store.ListThreads(p.Project.ID)
	must(t, err)
	eq(t, len(threads), 1)

	candidates[1]["bridge"] = " local "
	data := f.branchRequest(path, body, 200)
	g := decodeResponse[struct{ Comparison model.WorkerComparison }](t, data).Comparison
	f.branchRequest("/api/comparisons/"+g.ID+"/cancel", response{}, 200)
}

type comparisonErrorStore struct {
	*db.Database
	err error
}

func (s comparisonErrorStore) GetCoordinatorThread(string) (*model.Thread, error) {
	return nil, s.err
}

func TestComparisonHTTPErrorClassification(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Review", f.cfg.WorkspaceScanRoot)
	path := "/api/projects/" + p.Project.ID + "/comparisons"
	body := []byte(`{"prompt":"review","candidates":[{"driver":"codex","model":"one"},{"driver":"codex","model":"two"}]}`)
	f.request("POST", "/api/projects/missing/comparisons", response{}, 404)
	f.request("POST", path, response{"prompt": "review"}, 400)
	f.request("POST", path, response{"prompt": "review", "candidates": []response{
		{"driver": "codex", "model": "same"}, {"driver": "codex", "model": "same"},
	}}, 400)
	for _, tc := range []struct {
		err    error
		status int
	}{
		{nil, 404}, // Missing default Coordinator
		{model.ErrCoordinatorInUse, 409},
		{orchestrator.ErrClosed, 503},
		{errors.New("private storage details"), 500},
	} {
		store := comparisonErrorStore{f.store, tc.err}
		s := &Server{store: store, orch: orchestrator.New(orchestrator.Options{Store: store})}
		mux := http.NewServeMux()
		route(mux, "POST /api/projects/{project_id}/comparisons", s.createComparison)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", path, bytes.NewReader(body)))
		eq(t, w.Code, tc.status)
		if tc.status == 500 {
			eq(t, decodeResponse[map[string]string](t, w.Body.Bytes())["detail"], "Internal server error")
		}
	}
}

func TestComparisonHTTPAndWebSocket(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Review", f.cfg.WorkspaceScanRoot)
	f.run.usage = map[string]any{"input_tokens": 13, "cache_read_tokens": 3, "cache_creation_tokens": 2, "output_tokens": 7, "cost_usd": 0.125}
	ws := f.ws(nil)
	path := "/api/projects/" + p.Project.ID + "/comparisons"
	body := response{"title": "Review", "prompt": "same prompt", "candidates": []response{{"driver": "codex", "model": "model-one"}, {"driver": "codex", "model": "model-two"}}}
	type detail struct{ Comparison model.WorkerComparison }
	read := func(data []byte) model.WorkerComparison { return decodeResponse[detail](t, data).Comparison }
	post := func(url string, v any, code int) []byte {
		data, err := json.Marshal(v)
		must(t, err)
		raw, _ := f.raw("POST", url, bytes.NewReader(data), map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": f.web.URL}, code)
		return raw
	}
	update := func(status string, blind bool) model.WorkerComparison {
		e := event(t, ws, "comparison.updated", nil)
		data, err := json.Marshal(e.Data)
		must(t, err)
		g := read(data)
		if g.Status != status || len(g.Candidates) != 2 || e.Data["project_id"] != p.Project.ID {
			t.Fatalf("event %s", data)
		}
		for _, key := range []string{"prompt", "raw_output", "turn_snapshot_json", "resolution_summary"} {
			if bytes.Contains(data, []byte(`"`+key+`"`)) {
				t.Fatal("metadata leak", key)
			}
		}
		for _, c := range g.Candidates {
			if (c.Model == "") != blind || (c.Driver == "") != blind {
				t.Fatalf("mask: %s", data)
			}
		}
		return g
	}
	f.request("POST", path, response{"mode": "worktree"}, 400)
	f.request("GET", "/api/comparisons/unknown", nil, 404)
	g := read(f.request("POST", path, body, 200))
	if !g.Blind || g.ID == "" || g.ParentThreadID != p.Coordinator.ID || g.Candidates[0].Model != "" {
		t.Fatal(g)
	}
	update("running", true)
	url := "/api/comparisons/" + g.ID
	f.request("POST", url+"/resolve", response{"winner_candidate_id": "none"}, 403)
	post(url+"/resolve", response{"winner_candidate_id": "none"}, 409)
	for range 2 {
		r := receiveRun(t, f.run)
		if r.Prompt != "same prompt" || !r.ReadOnly {
			t.Fatal("incorrect candidate inputs")
		}
	}
	f.run.finish <- "  First\n"
	update("running", true)
	f.run.finish <- "Second"
	update("ready", true)
	if got := receiveRun(t, f.run); got.ThreadID != p.Coordinator.ID {
		t.Fatal("wrong recipient")
	}
	f.run.finish <- "received"
	listed := decodeResponse[struct{ Comparisons []model.WorkerComparison }](t, f.request("GET", path, nil, 200))
	if len(listed.Comparisons) != 1 || listed.Comparisons[0].Candidates[0].Model != "" || listed.Comparisons[0].Candidates[0].RawOutput != nil {
		t.Fatal(listed)
	}
	ready := read(f.request("GET", url, nil, 200))
	if ready.Status != "ready" || ready.Prompt != "same prompt" {
		t.Fatal(ready)
	}
	outputs := map[string]bool{}
	for _, c := range ready.Candidates {
		if c.Model != "" || c.Driver != "" || c.RawOutput == nil || c.InputTokens != 8 || c.CacheReadTokens != 3 || c.CacheCreationTokens != 2 || c.OutputTokens != 7 || c.CostUSD != 0.125 {
			t.Fatalf("candidate: %+v", c)
		}
		outputs[*c.RawOutput] = true
	}
	if !outputs["  First\n"] || !outputs["Second"] {
		t.Fatal(outputs)
	}
	revealed := read(post(url+"/reveal", response{}, 200))
	update("ready", false)
	again := read(f.request("GET", url, nil, 200))
	if revealed.RevealedAt == "" || revealed.Candidates[0].Driver != "codex" || again.Candidates[1].Model == "" {
		t.Fatal(again)
	}
	post(url+"/resolve", response{"winner_candidate_id": "other"}, 400)
	resolved := read(post(url+"/resolve", response{"winner_candidate_id": "none", "summary": "combine results", "resolve_threads": false}, 200))
	update("resolved", false)
	if resolved.WinnerCandidateID != "none" || resolved.ResolutionSummary != "combine results" {
		t.Fatal(resolved)
	}
	for _, c := range resolved.Candidates {
		w, err := f.store.GetThread(c.ThreadID)
		must(t, err)
		eq(t, w.Status, "done")
	}
	body["blind"] = false
	second := read(f.request("POST", path, body, 200))
	if second.Blind || second.Candidates[0].Model != "model-one" {
		t.Fatal(second)
	}
	update("running", false)
	for range 2 {
		receiveRun(t, f.run)
	}
	stopped := read(post("/api/comparisons/"+second.ID+"/cancel", response{}, 200))
	update("cancelled", false)
	for _, c := range stopped.Candidates {
		eq(t, c.Status, "cancelled")
		if c.FinishedAt == "" {
			t.Fatal("missing cancellation stamp")
		}
	}
}

func TestComparisonBlindThreadSurfaces(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Review", f.cfg.WorkspaceScanRoot)
	must(t, f.store.CreateBridgePairing("fixture", model.BridgePairing{Name: "Remote", AllowedMode: "agent"}))
	bridge, err := f.store.RedeemBridgePairing("fixture", "agent", "public")
	must(t, err)
	w := model.Thread{ProjectID: p.Project.ID, ParentThreadID: &p.Coordinator.ID, Role: "worker", Title: "private-driver:private-model",
		Driver: "private-driver", Model: "private-model", Effort: "private-effort", BridgeID: bridge, WorkspaceMode: "shared", AccessMode: model.AccessReadOnly, PinRuntime: true}
	workers := []model.Thread{w, w}
	workers[1].Model = "other"
	g, err := f.store.CreateComparison(model.WorkerComparison{ProjectID: p.Project.ID, ParentThreadID: p.Coordinator.ID, Title: "Review", Prompt: "Compare", Blind: true}, workers)
	must(t, err)
	w = workers[0]
	m, err := f.store.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", AuthorLabel: w.Title, Content: "verbatim answer", Status: "done", Usage: map[string]any{"model": w.Model, "driver": w.Driver}}, nil)
	must(t, err)
	ws := f.ws(nil)
	check := func(data []byte, revealed, thread bool) {
		t.Helper()
		keys := []string{w.Driver, w.Model}
		if thread {
			keys = append(keys, w.Effort, bridge)
		}
		for _, key := range keys {
			if bytes.Contains(data, []byte(key)) != revealed {
				t.Fatalf("unexpected visibility of %s (revealed %t): %s", key, revealed, data)
			}
		}
		if !revealed && !bytes.Contains(data, []byte("Candidate A")) {
			t.Fatalf("missing blind label: %s", data)
		}
	}
	base := "/api/projects/" + p.Project.ID
	path := "/api/threads/" + w.ID
	for _, revealed := range []bool{false, true} {
		if revealed {
			f.branchRequest("/api/comparisons/"+g.ID+"/reveal", response{}, 200)
			event(t, ws, "thread.updated", func(d response) bool { return d["thread"].(response)["id"] == workers[1].ID })
		}
		for _, url := range []string{base + "/threads", base, base + "?summary=1", path} {
			check(f.request("GET", url, nil, 200), revealed, true)
		}
		for _, url := range []string{path + "/messages", path + "/messages/" + m.ID, path + "/export"} {
			raw := f.request("GET", url, nil, 200)
			check(raw, revealed, false)
			if !bytes.Contains(raw, []byte(m.Content)) {
				t.Fatal("lost answer")
			}
		}
		f.bus.Publish("comparison.test.marker", response{})
		marker := event(t, ws, "comparison.test.marker", nil)
		for _, kind := range []string{"thread.created", "thread.updated", "message.created", "message.updated", "message.done"} {
			isThread := strings.HasPrefix(kind, "thread.")
			payload := response{"project_id": p.Project.ID}
			if isThread {
				payload["thread"] = w
			} else {
				payload["thread_id"], payload["message"] = w.ID, *m
			}
			f.bus.Publish(kind, payload)
			raw, err := json.Marshal(event(t, ws, kind, nil).Data)
			must(t, err)
			check(raw, revealed, isThread)
		}
		// A separate browser must receive the same projection on reconnect.
		replay := f.dialWS("?epoch="+marker.Epoch+"&after_seq="+strconv.FormatUint(marker.Seq, 10), nil)
		for _, kind := range []string{"thread.created", "message.updated"} {
			data, err := json.Marshal(event(t, replay, kind, nil).Data)
			must(t, err)
			check(data, revealed, kind == "thread.created")
		}
	}
}
