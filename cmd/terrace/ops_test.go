package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpsHygieneReport(t *testing.T) {
	socket := filepath.Join(shortSocketDir(t), "operator")
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/ops/hygiene/report" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		switch r.URL.Query().Get("project") {
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"detail":"Project not found"}`)
			return
		case "plain":
			http.NotFound(w, r)
			return
		}
		if r.URL.RawQuery != "keys=1&project=p%26q&titles=1" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		io.WriteString(w, `{"generated_at":"2026-01-01T00:00:00Z","instance":{"schema":41},"projects":[{"project_id":"p&q","title":"Example","memory":{"keys":["short"]}}]}`)
	}))
	server.Listener.Close()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	defer server.Close()
	t.Setenv("TERRACE_REQUIRE_SSO", "1")
	t.Setenv("TERRACE_SERVER", "http://example.invalid")
	args := []string{"hygiene-report", "--json", "--project", "p&q", "--titles", "--keys"}
	for _, useEnv := range []bool{true, false} {
		t.Setenv("TERRACE_OPERATOR_UDS", socket)
		if !useEnv {
			t.Setenv("TERRACE_OPERATOR_UDS", socket+".missing")
			args = append(args, "--operator-uds", socket)
		}
		var stdout, stderr bytes.Buffer
		if err := runOps(args, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Projects []struct {
				ProjectID string `json:"project_id"`
				Memory    struct{ Keys []string }
			}
		}
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || len(got.Projects) != 1 || got.Projects[0].ProjectID != "p&q" || got.Projects[0].Memory.Keys[0] != "short" || stderr.Len() != 0 {
			t.Fatalf("unexpected output %s: %v", stdout.String(), err)
		}
	}
	t.Setenv("TERRACE_OPERATOR_UDS", socket)
	for project, want := range map[string]string{
		"missing": "operator report: 404 Not Found: Project not found",
		"plain":   "operator report: 404 Not Found",
	} {
		var out bytes.Buffer
		err := runOps([]string{"hygiene-report", "--json", "--project", project}, &out, io.Discard)
		if err == nil || err.Error() != want || out.Len() != 0 {
			t.Errorf("project %q: error %v, stdout %q", project, err, out.String())
		}
	}
	for _, args := range [][]string{{"hygiene-report", "--apply"}, {"hygiene-report", "--operator-uds", "http://example.invalid"}, {"unknown"}} {
		var out bytes.Buffer
		if err := runOps(args, &out, io.Discard); err == nil || out.Len() != 0 {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestOpsNoSocketFallback(t *testing.T) {
	t.Setenv("TERRACE_OPERATOR_UDS", "")
	if err := run([]string{"ops", "hygiene-report", "--json"}); err == nil || !strings.Contains(err.Error(), "TERRACE_OPERATOR_UDS") {
		t.Fatalf("got %v", err)
	}
}
