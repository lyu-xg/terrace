package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
)

type createdProject struct {
	projectResult
	Reused bool `json:"reused"`
}

func (f *fixture) createAs(headers map[string]string, key string, body response, status int) createdProject {
	f.t.Helper()
	data, err := json.Marshal(body)
	must(f.t, err)
	all := map[string]string{}
	for name, value := range headers {
		all[name] = value
	}
	if key != "" {
		all["Idempotency-Key"] = key
	}
	res, _ := f.raw("POST", "/api/projects", bytes.NewReader(data), all, status)
	if status != http.StatusOK {
		return createdProject{}
	}
	return decodeResponse[createdProject](f.t, res)
}

func (f *fixture) createWithKey(key string, body response, status int) createdProject {
	f.t.Helper()
	return f.createAs(nil, key, body, status)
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
	reused := make([]bool, clicks)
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
			ids[i], reused[i] = got.Project.ID, got.Reused
		})
	}
	wg.Wait()
	created := 0
	for i := range clicks {
		must(t, errs[i])
		eq(t, ids[i], ids[0])
		if !reused[i] {
			created++
		}
	}
	eq(t, created, 1)
	eq(t, f.projectCount(), 1)

	// A later retry with the same key, such as after a lost response, replays it.
	again := f.createWithKey("dialog-1", body, http.StatusOK)
	eq(t, again.Project.ID, ids[0])
	eq(t, again.Reused, true)
	eq(t, again.Coordinator.ProjectID, ids[0])
	eq(t, again.Coordinator.Role, "coordinator")

	// The same key with another body is a conflict, not a replay.
	f.createWithKey("dialog-1", response{"name": "Other", "workspace_path": f.cfg.WorkspaceScanRoot}, http.StatusConflict)

	// Another key or no key is a new request.
	other := f.createWithKey("dialog-2", body, http.StatusOK)
	eq(t, other.Reused, false)
	if other.Project.ID == ids[0] {
		t.Fatal("a different key must create a different project")
	}
	f.createWithKey("", body, http.StatusOK)
	eq(t, f.projectCount(), 3)

	// A failed create releases its key, so the corrected retry runs.
	missing := response{"name": "Twice", "workspace_path": f.cfg.WorkspaceScanRoot + "/missing"}
	f.createWithKey("dialog-3", missing, http.StatusBadRequest)
	f.createWithKey("dialog-3", missing, http.StatusBadRequest)
	fixed := f.createWithKey("dialog-3", body, http.StatusOK)
	eq(t, fixed.Reused, false)
	eq(t, f.projectCount(), 4)

	// A key whose project was deleted since creates a new one.
	f.request("DELETE", "/api/projects/"+other.Project.ID, nil, 200)
	recreated := f.createWithKey("dialog-2", body, http.StatusOK)
	eq(t, recreated.Reused, false)
	if recreated.Project.ID == other.Project.ID {
		t.Fatal("a deleted project must not be replayed")
	}
	eq(t, f.projectCount(), 4)

	for _, key := range []string{strings.Repeat("k", maxIdempotencyKeyLen+1), "has space", "é"} {
		f.createWithKey(key, body, http.StatusBadRequest)
	}
	for _, values := range [][]string{{""}, {"dialog-4", "dialog-4"}} {
		req, err := http.NewRequest("POST", f.web.URL+"/api/projects", bytes.NewReader(data))
		must(t, err)
		req.Header["Idempotency-Key"] = values
		res, err := f.web.Client().Do(req)
		must(t, err)
		res.Body.Close()
		eq(t, res.StatusCode, http.StatusBadRequest)
	}
	eq(t, f.projectCount(), 4)
}

func TestProjectCreateKeysAreScopedPerUser(t *testing.T) {
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.TrustedProxies = []string{"127.0.0.1/32"}
	}, "")
	body := response{"name": "Shared key", "workspace_path": f.cfg.WorkspaceScanRoot}
	ada := map[string]string{"X-SSO-User": "Ada", "X-SSO-Sub": "sso:ada"}
	bob := map[string]string{"X-SSO-User": "Bob", "X-SSO-Sub": "sso:bob"}
	first := f.createAs(ada, "same-key", body, http.StatusOK)
	second := f.createAs(bob, "same-key", body, http.StatusOK)
	eq(t, second.Reused, false)
	if first.Project.ID == second.Project.ID {
		t.Fatal("one user's key must not replay another user's project")
	}
	eq(t, f.createAs(ada, "same-key", body, http.StatusOK).Project.ID, first.Project.ID)
	eq(t, f.createAs(bob, "same-key", body, http.StatusOK).Project.ID, second.Project.ID)
}

func TestProjectCreateKeysExpireAndStayBounded(t *testing.T) {
	var keys projectCreateKeys
	hash := sha256.Sum256([]byte("body"))
	start := time.Unix(1_700_000_000, 0)

	c, owner, err := keys.claim("k", hash, start)
	must(t, err)
	eq(t, owner, true)
	keys.finish("k", c, "proj_1", start)
	if _, owner, _ := keys.claim("k", hash, start.Add(projectCreateKeyTTL)); owner {
		t.Fatal("a key within its TTL must replay")
	}
	if _, owner, _ := keys.claim("k", hash, start.Add(projectCreateKeyTTL+time.Second)); !owner {
		t.Fatal("an expired key must start a new create")
	}

	// At the cap the oldest finished key goes; a key in flight stays.
	keys = projectCreateKeys{}
	pending, _, err := keys.claim("pending", hash, start)
	must(t, err)
	for i := range maxProjectCreateKeys - 1 {
		key := fmt.Sprint("done-", i)
		c, _, err := keys.claim(key, hash, start)
		must(t, err)
		keys.finish(key, c, "proj", start.Add(time.Duration(i)*time.Millisecond))
	}
	eq(t, len(keys.entries), maxProjectCreateKeys)
	_, owner, err = keys.claim("new", hash, start)
	must(t, err)
	eq(t, owner, true)
	eq(t, len(keys.entries), maxProjectCreateKeys)
	if keys.entries["done-0"] != nil || keys.entries["done-1"] == nil || keys.entries["pending"] != pending {
		t.Fatal("eviction must drop the oldest finished key and keep keys in flight")
	}
}

func TestProjectCreateWaiterCanceled(t *testing.T) {
	f := setup(t, nil, "")
	data := []byte(fmt.Sprintf(`{"name":"Wait","workspace_path":%q}`, f.cfg.WorkspaceScanRoot))
	// Another request holds the key and has not finished.
	held, _, err := f.s.createKeys.claim("\x00held", sha256.Sum256(data), time.Now())
	must(t, err)
	defer f.s.createKeys.finish("\x00held", held, "", time.Now())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/projects", bytes.NewReader(data))
	req.Header.Set("Idempotency-Key", "held")
	rec := httptest.NewRecorder()
	_, err = f.s.createProject(rec, req)
	var api *apiError
	if !errors.As(err, &api) || api.status != statusClientClosedRequest {
		t.Fatalf("canceled waiter error = %v, want status %d", err, statusClientClosedRequest)
	}
	writeError(rec, req, err)
	eq(t, rec.Code, statusClientClosedRequest)
}
