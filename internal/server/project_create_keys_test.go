package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type createdProject struct {
	projectResult
	Replayed bool `json:"replayed"`
}

func (f *fixture) createWithKey(key string, body response, status int) createdProject {
	f.t.Helper()
	data, err := json.Marshal(body)
	must(f.t, err)
	var headers map[string]string
	if key != "" {
		headers = map[string]string{"Idempotency-Key": key}
	}
	res, _ := f.raw("POST", "/api/projects", bytes.NewReader(data), headers, status)
	if status != http.StatusOK {
		return createdProject{}
	}
	return decodeResponse[createdProject](f.t, res)
}

func (f *fixture) projectCount() int {
	f.t.Helper()
	return len(decodeResponse[struct{ Projects []any }](f.t, f.request("GET", "/api/projects", nil, 200)).Projects)
}

func TestProjectCreateIdempotencyKey(t *testing.T) {
	f := setup(t, nil, "")
	body := response{"name": "Twice", "workspace_path": f.cfg.WorkspaceScanRoot}

	// A double click sends the same key twice at once: one project, one answer.
	const clicks = 8
	ids := make([]string, clicks)
	replayed := make([]bool, clicks)
	errs := make([]error, clicks)
	data, err := json.Marshal(body)
	must(t, err)
	var wg sync.WaitGroup
	for i := range clicks {
		wg.Go(func() {
			req, err := http.NewRequest("POST", f.web.URL+"/api/projects", bytes.NewReader(data))
			if err != nil {
				errs[i] = err
				return
			}
			req.Header.Set("Idempotency-Key", "dialog-1")
			res, err := f.web.Client().Do(req)
			if err != nil {
				errs[i] = err
				return
			}
			defer res.Body.Close()
			raw, _ := io.ReadAll(res.Body)
			if res.StatusCode != http.StatusOK {
				errs[i] = fmt.Errorf("status %d: %s", res.StatusCode, raw)
				return
			}
			var got createdProject
			errs[i] = json.Unmarshal(raw, &got)
			ids[i], replayed[i] = got.Project.ID, got.Replayed
		})
	}
	wg.Wait()
	created := 0
	for i := range clicks {
		must(t, errs[i])
		eq(t, ids[i], ids[0])
		if !replayed[i] {
			created++
		}
	}
	eq(t, created, 1)
	eq(t, f.projectCount(), 1)

	// A later retry with the same key, such as after a lost response, replays it.
	again := f.createWithKey("dialog-1", body, http.StatusOK)
	eq(t, again.Project.ID, ids[0])
	eq(t, again.Replayed, true)
	eq(t, again.Coordinator.ProjectID, ids[0])
	eq(t, again.Coordinator.Role, "coordinator")

	// Another key or no key is a new request.
	other := f.createWithKey("dialog-2", body, http.StatusOK)
	eq(t, other.Replayed, false)
	if other.Project.ID == ids[0] {
		t.Fatal("a different key must create a different project")
	}
	f.createWithKey("", body, http.StatusOK)
	eq(t, f.projectCount(), 3)

	// A failed create releases its key, so the corrected retry runs.
	f.createWithKey("dialog-3", response{"name": "Missing", "workspace_path": f.cfg.WorkspaceScanRoot + "/missing"}, http.StatusBadRequest)
	fixed := f.createWithKey("dialog-3", body, http.StatusOK)
	eq(t, fixed.Replayed, false)
	eq(t, f.projectCount(), 4)

	// A key whose project was deleted since creates a new one.
	f.request("DELETE", "/api/projects/"+other.Project.ID, nil, 200)
	recreated := f.createWithKey("dialog-2", body, http.StatusOK)
	eq(t, recreated.Replayed, false)
	if recreated.Project.ID == other.Project.ID {
		t.Fatal("a deleted project must not be replayed")
	}
	eq(t, f.projectCount(), 4)

	for _, key := range []string{strings.Repeat("k", maxIdempotencyKeyLen+1), "has space", "é"} {
		f.createWithKey(key, body, http.StatusBadRequest)
	}
	eq(t, f.projectCount(), 4)
}
