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

func TestOpsROIReport(t *testing.T) {
	socket := filepath.Join(shortSocketDir(t), "operator")
	const sample = `{"window":"7d","efficiency":{"completed_turns":3,"failed_turns":1,"fallback_switches":1,"total_tokens":80,"wasted_tokens":20,"waste_ratio":0.25,"workers":{"resolved":1,"done":1,"failed":1,"completion_rate":0.6666667,"avg_tokens_per_completed_worker":30},"by_model":[{"driver":"pi","model":"sample\nmodel","completed_turns":3,"failed_turns":1,"pass_rate":0.75,"avg_tokens_per_turn":20,"total_tokens":80,"wasted_tokens":20}]}}`
	const empty = `{"window":"today","efficiency":{"by_model":[]},"extra":true}`
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/ops/usage/efficiency" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		switch r.URL.RawQuery {
		case "window=7d":
			io.WriteString(w, sample)
		case "window=today":
			io.WriteString(w, empty)
		case "window=all":
			io.WriteString(w, `{"window":"all","efficiency":{"total_tokens":80,
				"workers":{"done":1,"completion_rate":1,"avg_tokens_per_completed_worker":0},
				"by_model":[{"driver":"pi","model":"sample","completed_turns":1,"pass_rate":1,"total_tokens":0},
				{"driver":"pi","model":"other","completed_turns":1,"pass_rate":1,"total_tokens":80,"avg_tokens_per_turn":80}]}}`)
		default:
			t.Errorf("unexpected query %q", r.URL.RawQuery)
		}
	}))
	server.Listener.Close()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	defer server.Close()
	t.Setenv("TERRACE_OPERATOR_UDS", socket+".missing")
	t.Setenv("TERRACE_SERVER", "http://example.invalid")
	var out bytes.Buffer
	if err := runOps([]string{"roi-report", "--server", socket}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"7d", "3 completed", "1 fallback", "20 wasted (25.0%)", "66.7%", "30.0 tokens", "75.0%", `sample\nmodel`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	t.Setenv("TERRACE_OPERATOR_UDS", socket)
	out.Reset()
	if err := runOps([]string{"roi-report", "--window", "today", "--json"}, &out, io.Discard); err != nil || out.String() != empty+"\n" {
		t.Fatalf("JSON: %q, %v", out.String(), err)
	}
	for _, window := range []string{"today", "all"} {
		out.Reset()
		if err := runOps([]string{"roi-report", "--window", window}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		plain := strings.Join(strings.Fields(out.String()), " ")
		if !strings.Contains(plain, "— tokens per completed worker") {
			t.Errorf("missing worker empty state for %s: %s", window, plain)
		}
		if window == "all" && (!strings.Contains(plain, `"sample" 1 0 100.0% — — —`) ||
			!strings.Contains(plain, `"other" 1 0 100.0% 80 80.0 0`)) {
			t.Errorf("unexpected model token columns: %s", plain)
		}
	}
	for _, args := range [][]string{{"--server", "http://example.invalid"}, {"--window", "24h"}, {"--project", "other"}, {"--apply"}} {
		if err := runOps(append([]string{"roi-report"}, args...), io.Discard, io.Discard); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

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
		io.WriteString(w, `{"generated_at":"2026-01-01T00:00:00Z","instance":{"schema":42},"projects":[{"project_id":"p&q","title":"Example","memory":{"keys":["short"]}}]}`)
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

func TestOpsResolveDone(t *testing.T) {
	for _, command := range []string{"resolve-done", "resolve-stale-topics"} {
		t.Run(command, func(t *testing.T) {
			socket := filepath.Join(shortSocketDir(t), "operator")
			t.Setenv("TERRACE_OPERATOR_UDS", socket)
			t.Setenv("TERRACE_REQUIRE_SSO", "1")
			requests := make(chan map[string]any, 4)
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/ops/hygiene/"+command || r.Header.Get("Authorization") != "" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				var opts map[string]any
				if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
					t.Error(err)
				}
				requests <- opts
				key := "workers"
				if command == "resolve-stale-topics" {
					key = "topics"
				}
				io.WriteString(w, `{"`+key+`":[{"thread_id":"example","decision":"skipped","reason":"locked"}]}`)
			}))
			s.Listener.Close()
			l, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			s.Listener = l
			s.Start()
			defer s.Close()
			for _, mode := range []string{"", "--dry-run", "--apply"} {
				args := []string{command, "--project", "p&q", "--older-than", "9d", "--json"}
				if mode != "" {
					args = append(args, mode)
				}
				var out bytes.Buffer
				if err := runOps(args, &out, io.Discard); err != nil {
					t.Fatal(err)
				}
				q := <-requests
				if len(q) != 3 || q["apply"] != (mode == "--apply") || q["project_id"] != "p&q" || q["older_than_days"] != float64(9) || !strings.Contains(out.String(), `"reason":"locked"`) {
					t.Fatal(q, out.String())
				}
			}
			for _, args := range [][]string{{"--apply", "--dry-run"}, {"--project", " "}, {"--older-than", "1h"}, {"--older-than", "0d"}, {"--older-than", "-1d"}, {"--older-than", "3651d"}, {"--keys"}} {
				if err := runOps(append([]string{command}, args...), io.Discard, io.Discard); err == nil {
					t.Fatalf("accepted %q", args)
				}
			}
		})
	}
}

func TestOpsRetention(t *testing.T) {
	socket := filepath.Join(shortSocketDir(t), "retention")
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/ops/hygiene/retention" || r.URL.RawQuery != "" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		var payload map[string]bool
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload["vacuum"] && payload["apply"] {
			w.WriteHeader(409)
			io.WriteString(w, `{"detail":"VACUUM requires all turns to be idle"}`)
			return
		}
		json.NewEncoder(w).Encode(payload)
	}))
	server.Listener.Close()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	defer server.Close()
	t.Setenv("TERRACE_OPERATOR_UDS", socket)
	for _, args := range [][]string{{"retention"}, {"retention", "--dry-run", "--vacuum"}, {"retention", "--apply", "--compact", "--rotate-backups", "--json"}} {
		var out bytes.Buffer
		if err := runOps(args, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		var got map[string]bool
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for flag, key := range map[string]string{"--vacuum": "vacuum", "--apply": "apply", "--compact": "compact", "--rotate-backups": "rotate_backups"} {
			if got[key] != strings.Contains(strings.Join(args, " "), flag) {
				t.Fatal(args, got)
			}
		}
	}
	for _, args := range [][]string{{"retention", "--apply"}, {"retention", "--dry-run", "--compact", "--apply"}, {"retention", "--vacuum", "--apply"}} {
		if err := runOps(args, io.Discard, io.Discard); err == nil || args[1] == "--vacuum" && !strings.Contains(err.Error(), "idle") {
			t.Fatal(args, err)
		}
	}
}

func TestOpsBridge(t *testing.T) {
	socket := filepath.Join(shortSocketDir(t), "operator")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /ops/bridges/pairings", func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if json.NewDecoder(r.Body).Decode(&p) != nil || p["mode"] != "agent" || p["name"] != "example" || p["ephemeral"] != true {
			t.Error("invalid pairing")
		}
		io.WriteString(w, `{"ticket":"example-ticket"}`)
	})
	mux.HandleFunc("GET /ops/bridges", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"bridges":[]}`) })
	mux.HandleFunc("POST /ops/bridges/brg_example/revoke", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"ok":true}`) })
	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	defer server.Close()
	t.Setenv("TERRACE_OPERATOR_UDS", socket)
	for _, tc := range []struct{ args, want string }{
		{"bridge pair --name example --mode agent --ephemeral", "example-ticket"},
		{"bridge list", `{"bridges":[]}`},
		{"bridge revoke brg_example", `{"ok":true}`},
	} {
		var out bytes.Buffer
		if err := runOps(strings.Fields(tc.args), &out, io.Discard); err != nil || strings.TrimSpace(out.String()) != tc.want {
			t.Fatalf("%s: %v", tc.args, err)
		}
	}
}
