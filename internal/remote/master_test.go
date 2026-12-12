package remote

import (
	"bufio"
	"context"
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

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/runner"
)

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
	if _, err := New(store, dir, "0.0.0.0:7777"); err == nil {
		t.Fatal("public listener")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	m, err := New(store, dir, l.Addr().String())
	must(err)
	defer m.Close()
	go m.ServeOn(l)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	enroll := func(name string) *client {
		code, err := m.Pairing(name)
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
		must(Pair(ctx, host, code))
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
	if b.post(ctx, id+"/heartbeat", nil, nil) == nil {
		t.Fatal("cross-runner heartbeat")
	}
	must(a.post(ctx, id+"/heartbeat", nil, nil))
	if a.post(ctx, id+"/mcp", map[string]string{"token": "other"}, nil) == nil {
		t.Fatal("cross-turn MCP")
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
	m.mu.Lock()
	j.until = time.Now().Add(-time.Second)
	m.mu.Unlock()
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
	must(m.Revoke(owner))
	if a.post(ctx, "claim", nil, nil) == nil {
		t.Fatal("revoked runner still authorized")
	}
	req := httptest.NewRequest(http.MethodPost, prefix+"claim", nil)
	out := httptest.NewRecorder()
	m.ServeHTTP(out, req)
	if out.Code != 403 {
		t.Fatal("plaintext request")
	}
}
