package remote

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func TestRunnerWorkerBoundary(t *testing.T) {
	for _, req := range []model.TurnRequest{
		{Role: "coordinator"}, {Role: "worker", SVP: true},
		{Role: "worker", ScheduledBrief: true}, {Role: "worker", CanForwardAsk: true},
		{Role: "worker", Attachments: []model.Attachment{{}}},
	} {
		if workerRequest(req) {
			t.Fatal("accepted a non-worker capability or attachment")
		}
	}
}

func TestScopedPush(t *testing.T) {
	ref := "refs/terrace/runners/run_a/thr_a/msg_a"
	create := func(name string) string {
		line := strings.Repeat("0", 40) + " " + strings.Repeat("a", 40) + " " + name + "\x00report-status\n"
		return fmt.Sprintf("%04x%s", 4+len(line), line)
	}
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{create(ref) + "0000PACK", true},
		{create("refs/heads/main") + "0000PACK", false},
		{create(ref+"-other") + "0000PACK", false},
		{create(ref) + create("refs/heads/main") + "0000", false},
		{strings.Replace(create(ref), strings.Repeat("a", 40), strings.Repeat("0", 40), 1) + "0000", false},
		{"0000", false},
	} {
		if (checkPush(bufio.NewReader(strings.NewReader(tc.body)), ref) == nil) != tc.ok {
			t.Fatal("unexpected receive-pack scope")
		}
	}
}

// Simulate a body arriving after the request headers passed authentication.
type delayedBody struct {
	*strings.Reader
	onRead func()
}

func (b delayedBody) Read(p []byte) (int, error) {
	b.onRead()
	return b.Reader.Read(p)
}

func TestRunnerLeaseAndIdentity(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	store, err := db.Open(dir+"/state.db", "")
	must(err)
	defer store.Close()
	if _, err := New(store, dir, "0.0.0.0:7777", ""); err == nil {
		t.Fatal("public listener")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	m, err := New(store, dir, l.Addr().String(), "")
	must(err)
	defer m.Close()
	go m.ServeOn(l)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	enroll := func(name string) *client {
		code, _, err := m.Pairing(name)
		must(err)
		b, err := base64.RawURLEncoding.DecodeString(code)
		must(err)
		var join ticket
		must(json.Unmarshal(b, &join))
		host := t.TempDir()
		c, err := connect(host, join)
		must(err)
		t.Cleanup(c.http.CloseIdleConnections)
		if c.post(ctx, "claim", nil, nil) == nil {
			t.Fatal("unknown certificate")
		}
		_, err = Pair(ctx, host, code, "")
		must(err)
		return c
	}
	a, b := enroll("a"), enroll("b")
	names, err := store.Runners()
	must(err)
	var owner string
	for k, v := range names {
		if v == "a" {
			owner = k
		}
	}
	manager, err := runner.New(dir, "", "test", time.Minute)
	must(err)
	id, err := manager.Allocate()
	must(err)
	files, err := manager.Turn(id)
	must(err)
	lease, err := files.OpenLease()
	must(err)
	f, err := os.OpenFile(files.SpoolPath(), os.O_APPEND|os.O_WRONLY, 0600)
	must(err)
	j := &job{offer: offer{ID: id}, owner: owner, files: files, lease: lease, spool: f, until: time.Now().Add(time.Minute)}
	project, _, err := store.CreateProject(model.Project{Name: "fixture", WorkspacePath: dir})
	must(err)
	worker, err := store.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker", Workdir: dir, Driver: "codex"})
	must(err)
	j.Request.ThreadID = worker.ID
	j.Request.MCPToken = "synthetic"
	j.dispatch = func(context.Context, []byte) any { return "ok" }
	m.mu.Lock()
	m.jobs[id] = j
	m.mu.Unlock()
	var o *offer
	must(b.post(ctx, "claim", nil, &o))
	if o != nil {
		t.Fatal("cross-runner claim")
	}
	must(a.post(ctx, "claim", nil, &o))
	if o == nil || o.ID != id {
		t.Fatal("no lease")
	}
	var duplicate *offer
	must(a.post(ctx, "claim", nil, &duplicate))
	if duplicate != nil {
		t.Fatal("claimed turn offered twice")
	}
	if b.post(ctx, id+"/heartbeat", nil, nil) == nil {
		t.Fatal("cross-runner heartbeat")
	}
	must(a.post(ctx, id+"/heartbeat", nil, nil))
	if a.post(ctx, id+"/mcp", map[string]string{"token": "other"}, nil) == nil {
		t.Fatal("cross-turn MCP")
	}
	check := func(token string) error {
		return a.post(ctx, id+"/submit-check", map[string]string{"token": token}, nil)
	}
	if check("synthetic") == nil {
		t.Fatal("submit allowed without placement")
	}
	must(store.PlaceRunner(worker.ID, owner, "", false))
	must(store.SetRunnerUnsynced(worker.ID, owner, true))
	must(check("synthetic"))
	if check("other") == nil {
		t.Fatal("submit allowed with another token")
	}
	must(store.PlaceRunner(worker.ID, "", owner, true))
	if check("synthetic") == nil {
		t.Fatal("submit allowed after reassignment")
	}
	var reply string
	must(a.post(ctx, id+"/mcp", map[string]string{"token": "synthetic"}, &reply))
	if reply != "ok" {
		t.Fatal("MCP response")
	}
	rec := runner.Record{Seq: 1, Start: &runner.Start{PID: 2, Version: "test"}}
	must(a.post(ctx, id+"/record", rec, nil))
	if a.post(ctx, id+"/record", rec, nil) == nil {
		t.Fatal("duplicate record")
	}

	must(store.PlaceRunner(worker.ID, owner, "", false))
	must(store.SetRunnerUnsynced(worker.ID, owner, true))
	cert := a.http.Transport.(*http.Transport).TLSClientConfig.Certificates[0]
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	must(err)
	for _, action := range []string{"mcp", "submit-check"} {
		m.mu.Lock()
		j.until = time.Now().Add(time.Minute)
		m.mu.Unlock()
		must(check("synthetic"))
		body := delayedBody{strings.NewReader(`{"token":"synthetic"}`), func() {
			m.mu.Lock()
			j.until = time.Now().Add(-time.Second)
			m.mu.Unlock()
		}}
		late := httptest.NewRequest(http.MethodPost, prefix+id+"/"+action, body)
		late.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
		late.RemoteAddr = "127.0.0.1:1234"
		result := httptest.NewRecorder()
		m.ServeHTTP(result, late)
		if result.Code != http.StatusConflict {
			t.Fatalf("late %s call returned %d", action, result.Code)
		}
	}
	if a.post(ctx, id+"/heartbeat", nil, nil) == nil {
		t.Fatal("expired lease renewed")
	}
	m.ttl = 10 * time.Millisecond
	m.watch(j, ctx.Done())
	if alive, err := files.Alive(); err != nil || alive {
		t.Fatal("lease still held")
	}
	data, err := os.ReadFile(files.SpoolPath())
	must(err)
	if !strings.Contains(string(data), "interrupted") || !strings.Contains(string(data), "lease expired") {
		t.Fatal("missing interruption")
	}
	must(a.post(ctx, "claim", nil, &duplicate))
	if duplicate != nil || a.post(ctx, id+"/record", rec, nil) == nil {
		t.Fatal("expired turn replayed or accepted a late record")
	}
	must(m.Revoke(owner))
	if a.post(ctx, "claim", nil, nil) == nil {
		t.Fatal("revoked runner still authorized")
	}
	req := httptest.NewRequest(http.MethodPost, prefix+"claim", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	out := httptest.NewRecorder()
	m.ServeHTTP(out, req)
	if out.Code != 403 {
		t.Fatal("plaintext request")
	}
}

// The operator status and runner-side messages are the onboarding contract:
// pending codes, paired versus online, reported build and CLIs, and remedies.
func TestRunnerOnboardingStatus(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	store, err := db.Open(dir+"/state.db", "")
	must(err)
	defer store.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	m, err := New(store, dir, l.Addr().String(), "fixture 1 (abc)")
	must(err)
	defer m.Close()
	go m.ServeOn(l)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	code, expires, err := m.Pairing("studio")
	must(err)
	if d := time.Until(expires); d < 9*time.Minute || d > pairingTime {
		t.Fatalf("expiry %v", d)
	}
	st, err := m.Status("")
	must(err)
	if st.Address != l.Addr().String() || st.Build != "fixture 1 (abc)" || len(st.Runners) != 0 || len(st.Pending) != 1 || st.Pending[0].Name != "studio" {
		t.Fatalf("status before pairing: %+v", st)
	}
	host := t.TempDir()
	p, err := Pair(ctx, host, code, "fixture 2 (def)")
	must(err)
	if p.Name != "studio" || p.Build != "fixture 1 (abc)" || p.Address != l.Addr().String() {
		t.Fatalf("pair result %+v", p)
	}
	if _, err := Pair(ctx, host, code, ""); err == nil || !strings.Contains(err.Error(), "already paired") {
		t.Fatalf("second pair in same directory: %v", err)
	}
	if _, err := Pair(ctx, t.TempDir(), code, ""); err == nil || !strings.Contains(err.Error(), "single-use") {
		t.Fatalf("replayed code: %v", err)
	}
	if _, err := Pair(ctx, t.TempDir(), "not-a-code", ""); err == nil || !strings.Contains(err.Error(), "not a Terrace pairing code") {
		t.Fatalf("garbage code: %v", err)
	}
	st, err = m.Status("")
	must(err)
	if len(st.Pending) != 0 || len(st.Runners) != 1 || st.Runners[0].Online || st.Runners[0].Seen != 0 {
		t.Fatalf("paired runner must not look online before it connects: %+v", st)
	}

	cfg := config.Load()
	cfg.SetDataDir(host)
	checked, err := Check(ctx, host, "fixture 2 (def)", cfg)
	must(err)
	if checked.Name != "studio" {
		t.Fatalf("check result %+v", checked)
	}
	st, err = m.Status("")
	must(err)
	if r := st.Runners[0]; r.Online || r.Build != "fixture 2 (def)" {
		t.Fatalf("a probe reports its build but must not mark the runner online: %+v", r)
	}
	c, err := openClient(host, "fixture 2 (def)", cfg)
	must(err)
	defer c.http.CloseIdleConnections()
	c.drivers = "codex,unknown"
	must(c.post(ctx, "hello", nil, nil))
	st, err = m.Status("")
	must(err)
	if r := st.Runners[0]; !r.Online || r.Seen == 0 || len(r.Drivers) != 1 || r.Drivers[0] != "codex" {
		t.Fatalf("connected runner: %+v", r)
	}

	must(m.Revoke(st.Runners[0].ID))
	if _, err := Check(ctx, host, "", cfg); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("revoked runner: %v", err)
	}
	if err := Run(ctx, host, "", cfg); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("revoked daemon must stop with a remedy: %v", err)
	}
	m.Close()
	if _, err := Check(ctx, host, "", cfg); err == nil || !strings.Contains(err.Error(), "cannot reach") {
		t.Fatalf("unreachable server: %v", err)
	}
	if _, err := Check(ctx, t.TempDir(), "", cfg); err == nil || !strings.Contains(err.Error(), "not paired") {
		t.Fatalf("unpaired directory: %v", err)
	}
}
