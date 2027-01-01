package orchestrator

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type bridgeFixture struct {
	dbPath                           string
	localWorkspace                   bool
	execPolicy                       bool
	coordinator, bwrap, turnIdentity bool
	drivers                          []model.BridgeDriverCapability
	nativeSteer                      bool
	t                                *testing.T
	ctx                              context.Context
	d                                *db.Database
	o                                *Orchestrator
	w                                *model.Thread
	client                           *http.Client
	ticket                           bridge.Ticket
	key                              ed25519.PrivateKey
	id                               string
	local                            atomic.Int32
}
type wire = map[string]any

func (f *bridgeFixture) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *bridgeFixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.CommandContext(f.ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

type bridgeTestHooks struct {
	*Orchestrator
	onDisconnect func()
}

func (h bridgeTestHooks) BridgeDisconnected(c *bridge.Session) {
	if h.onDisconnect != nil {
		h.onDisconnect()
	}
	h.Orchestrator.BridgeDisconnected(c)
}

func newBridgeFixture(t *testing.T, mode string) *bridgeFixture {
	t.Helper()
	return newBridgeFixtureWithDisconnect(t, mode, nil)
}

func newBridgeFixtureWithDisconnect(t *testing.T, mode string, onDisconnect func()) *bridgeFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	f := &bridgeFixture{t: t, ctx: ctx, localWorkspace: true}
	t.Setenv("CLAUDE_BIN", "/dev/null")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	f.dbPath = filepath.Join(root, "db", "test.db")
	d, err := db.Open(f.dbPath, "")
	f.check(err)
	f.d = d
	t.Cleanup(func() { d.Close() })
	p, c, err := d.CreateProject(model.Project{Name: "Example", WorkspacePath: root, WorktreeCopyPaths: []string{".env"}})
	f.check(err)
	worker := model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID, Driver: "claude", Model: "example", Workdir: t.TempDir()}
	worker.WorkspaceMode = "shared"
	f.w, err = d.CreateThread(worker)
	f.check(err)
	f.o = New(Options{Store: d, DataDirs: DataDirs{LibraryDir: t.TempDir()}, IsDriverAvailable: func(string) bool { return false }, ValidateModelEffort: func(string, string, string) bool { return false }, Drivers: func(string) (model.AgentDriver, error) {
		f.local.Add(1)
		return nil, fmt.Errorf("unexpected local driver")
	}})
	srv, err := bridge.New(d, bridgeTestHooks{f.o, onDisconnect}, root, "127.0.0.1:0", "")
	f.check(err)
	f.o.SetBridgeServer(srv)
	srv.Start(make(chan error, 1))
	t.Cleanup(func() {
		srv.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		f.check(f.o.StopHubServer(ctx))
	})
	ticket, err := srv.Pairing(model.BridgePairing{Name: "Example", AllowedMode: mode})
	f.check(err)
	data, err := base64.RawURLEncoding.DecodeString(ticket)
	f.check(err)
	f.check(json.Unmarshal(data, &f.ticket))
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(f.ticket.ServerCert)) {
		t.Fatal("missing TLS pin")
	}
	f.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}}
	t.Cleanup(f.client.CloseIdleConnections)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	f.check(err)
	f.key = key
	pk := base64.StdEncoding.EncodeToString(pub)
	proof := fmt.Sprintf("terrace-bridge-pair-v1\n1\n%x\n%s\n%s", sha256.Sum256([]byte(f.ticket.Code)), pk, mode)
	body, _ := json.Marshal(wire{"wire_version": 1, "code": f.ticket.Code, "mode": mode, "public_key_b64": pk, "proof_sig": f.sign(proof)})
	for _, status := range []int{200, 403} {
		req, err := http.NewRequestWithContext(ctx, "POST", f.ticket.Address+"/bridge/v1/pair", bytes.NewReader(body))
		f.check(err)
		req.Header.Set(bridge.WireHeader, "1")
		resp, err := f.client.Do(req)
		f.check(err)
		if resp.StatusCode != status {
			t.Fatalf("pair %d", resp.StatusCode)
		}
		if status == 200 {
			var v wire
			f.check(json.NewDecoder(resp.Body).Decode(&v))
			f.id = v["bridge_id"].(string)
		}
		resp.Body.Close()
	}
	if mode == "runner" {
		_, err = f.d.ConnectBridge(f.id, "test", model.BridgeCapabilities{SupportsLocalWorkspace: true})
		f.check(err)
	}
	_, err = f.o.AssignBridge(f.w.ID, f.id)
	f.check(err)
	return f
}
func (f *bridgeFixture) sign(msg string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(f.key, []byte(msg)))
}
func (f *bridgeFixture) read(c *websocket.Conn, kind string) wire {
	f.t.Helper()
	var v wire
	f.check(wsjson.Read(f.ctx, c, &v))
	if v["type"] != kind {
		f.t.Fatalf("expected %s got %v", kind, v["type"])
	}
	return v
}
func (f *bridgeFixture) send(c *websocket.Conn, v wire) {
	f.t.Helper()
	f.check(wsjson.Write(f.ctx, c, v))
}
func (f *bridgeFixture) connect(boot string, code websocket.StatusCode, inventory ...wire) (*websocket.Conn, wire) {
	f.t.Helper()
	opts := &websocket.DialOptions{HTTPClient: f.client, HTTPHeader: http.Header{bridge.WireHeader: {"1"}}}
	c, _, err := websocket.Dial(f.ctx, "wss"+strings.TrimPrefix(f.ticket.Address, "https")+"/bridge/v1/connect", opts)
	f.check(err)
	f.t.Cleanup(func() { c.CloseNow() })
	v := 1
	if code == 4001 {
		v = 2
	}
	caps := wire{
		"max_concurrent_turns": 2, "supports_git_sync": true, "supports_local_workspace": f.localWorkspace, "supports_native_steer": f.nativeSteer, "exec_policy": f.execPolicy, "coordinator": f.coordinator, "bwrap_sandbox": f.bwrap, "turn_identity": f.turnIdentity,
		"drivers": []model.BridgeDriverCapability{{Name: "claude", LoggedIn: true, Models: []string{"example"}, Efforts: []string{"high"}}},
	}
	if f.drivers != nil {
		caps["drivers"] = f.drivers
	}
	f.send(c, wire{"type": "bridge.hello", "client_version": "v1.4.0", "bridge_id": f.id, "wire_version": v, "mode": f.ticket.Mode, "instance_boot_id": boot, "client_nonce": "nonce", "capabilities": caps})
	if code == 4001 {
		f.read(c, "bridge.error")
	} else {
		h := f.read(c, "bridge.challenge")
		transcript := fmt.Sprintf("terrace-bridge-v1\n%s\nnonce\n%s\n1", f.id, h["server_nonce"])
		key, err := base64.StdEncoding.DecodeString(f.ticket.ServerPub)
		f.check(err)
		sig, err := base64.StdEncoding.DecodeString(h["server_sig"].(string))
		f.check(err)
		if !ed25519.Verify(key, []byte(transcript), sig) {
			f.t.Fatal("invalid server signature")
		}
		if code == 1008 {
			transcript += "changed"
		}
		f.send(c, wire{"type": "bridge.auth", "client_sig": f.sign(transcript)})
	}
	if code != 0 {
		_, _, err = c.Read(f.ctx)
		if websocket.CloseStatus(err) != code {
			f.t.Fatalf("expected close %d, got %v", code, err)
		}
		return nil, nil
	}
	welcome := f.read(c, "bridge.welcome")
	f.send(c, wire{"type": "bridge.inventory", "active_turns": inventory})
	for range inventory {
		f.read(c, "bridge.resume")
	}
	f.read(c, "bridge.retain")
	return c, welcome
}
func TestBridgeVersionsAuthenticationAndCloneTrap(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	for _, header := range []string{"", "2"} {
		req, _ := http.NewRequestWithContext(f.ctx, "GET", f.ticket.Address+"/bridge/v1/connect", nil)
		if header != "" {
			req.Header.Set(bridge.WireHeader, header)
		}
		resp, err := f.client.Do(req)
		f.check(err)
		var data wire
		f.check(json.NewDecoder(resp.Body).Decode(&data))
		resp.Body.Close()
		if resp.StatusCode != 426 || data["error"] != "wire_version_mismatch" || data["server_wire_version"] != float64(1) {
			t.Fatal(data)
		}
	}
	f.connect("one", 4001)
	f.connect("one", 1008)
	first, a := f.connect("one", 0)
	// The first heartbeat is due, but the reply is still in flight. The
	// original boot must retain its lease throughout this window.
	f.read(first, "bridge.ping")
	f.connect("two", 4009)
	b, err := f.d.GetBridge(f.id)
	f.check(err)
	if !strings.Contains(b.LastError, "clone trap") {
		t.Fatal("missing clone trap")
	}
	_, z := f.connect("one", 0)
	if z["conn_epoch"].(float64) != a["conn_epoch"].(float64)+1 {
		t.Fatal("epoch")
	}
	if _, _, err := first.Read(f.ctx); err == nil {
		t.Fatal("superseded socket not closed")
	}
}

func TestBridgeCloseDrainsDisconnect(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	f := newBridgeFixtureWithDisconnect(t, "agent", func() {
		close(entered)
		<-release
	})
	f.connect("test", 0)
	done := make(chan struct{})
	go func() {
		f.o.bridges.Close()
		close(done)
	}()
	select {
	case <-entered:
	case <-f.ctx.Done():
		close(release)
		t.Fatal("disconnect hook never started")
	}
	select {
	case <-done:
		close(release)
		t.Fatal("Close returned before disconnect completed")
	case <-time.After(100 * time.Millisecond):
		close(release)
	}
	select {
	case <-done:
	case <-f.ctx.Done():
		t.Fatal("Close did not drain")
	}
	b, err := f.d.GetBridge(f.id)
	f.check(err)
	if b.Status != "offline" {
		t.Fatal("bridge still online after shutdown")
	}
}

func (f *bridgeFixture) offer(c *websocket.Conn) (wire, <-chan struct{}) {
	f.t.Helper()
	effort := "high"
	_, err := f.o.SubmitUserMessageWithOptions(f.ctx, f.w.ID, UserMessageOptions{Prompt: "test prompt", Effort: &effort})
	f.check(err)
	offer := f.read(c, "turn.offer")
	messages, err := f.d.ListMessages(f.w.ID, 10)
	f.check(err)
	queue, err := f.d.ListQueuedTurns(f.w.ID)
	f.check(err)
	if len(messages) != 0 || len(queue) != 1 || f.local.Load() != 0 {
		f.t.Fatal("premature input commit or local execution")
	}
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	return offer, f.o.threads[f.w.ID].active.done
}
func (f *bridgeFixture) wait(done <-chan struct{}) {
	f.t.Helper()
	f.waitWorker(f.w.ID, done)
}

func (f *bridgeFixture) waitWorker(thread string, done <-chan struct{}) {
	f.t.Helper()
	select {
	case <-done:
	case <-f.ctx.Done():
		f.t.Fatal("turn did not settle")
	}
	w, err := f.d.GetBridgeWorker(thread)
	f.check(err)
	if w == nil || w.BridgeID != f.id || f.local.Load() != 0 {
		f.t.Fatalf("worker=%+v local=%d", w, f.local.Load())
	}
}

func (f *bridgeFixture) accept(c *websocket.Conn, offer wire) {
	f.t.Helper()
	id := offer["turn_id"]
	f.send(c, wire{"type": "turn.accept", "turn_id": id})
	f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{
		{"seq": 1, "event": wire{"type": "text_delta", "data": wire{"delta": "result"}}},
	}})
	if ack := f.read(c, "turn.ack"); ack["turn_id"] != id || ack["seq"] != float64(1) {
		f.t.Fatal("wrong turn acknowledged")
	}
}

func TestBridgeCapacityWakesQueuedWorker(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	c, _ := f.connect("test", 0)
	f.check(f.d.UpdateBridge(f.id, "Example", nil, model.BridgePolicy{MaxTurns: 1}))
	modelName := "example"
	second, err := f.o.SpawnWorker(f.ctx, f.w.ProjectID, "Second", "", "shared", "claude", &modelName, "", false, WorkerPlacement{BridgeID: f.id})
	f.check(err)
	first, firstDone := f.offer(c)
	f.accept(c, first)
	_, err = f.o.SubmitUserMessageWithOptions(f.ctx, second.ID, UserMessageOptions{Prompt: "waiting prompt"})
	f.check(err)
	f.o.mu.Lock()
	wait, waiting := f.o.bridgeWaiting[second.ID]
	f.o.mu.Unlock()
	if !waiting || wait.owner != f.id || wait.afterEpoch != 0 {
		t.Fatal("second worker was not waiting for capacity")
	}
	msgs, err := f.d.ListMessages(second.ID, 10)
	f.check(err)
	if len(msgs) != 0 {
		t.Fatal("waiting worker committed input")
	}

	f.send(c, wire{"type": "turn.finished", "turn_id": first["turn_id"]})
	next := f.read(c, "turn.offer")
	if next["thread_id"] != second.ID || next["prompt"] != "waiting prompt" {
		t.Fatal("wrong worker resumed")
	}
	f.o.mu.Lock()
	secondDone := f.o.threads[second.ID].active.done
	f.o.mu.Unlock()
	f.accept(c, next)
	f.send(c, wire{"type": "turn.finished", "turn_id": next["turn_id"]})
	f.wait(firstDone)
	f.waitWorker(second.ID, secondDone)
}

func TestBridgeRestrictedOwnerSteer(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	f.nativeSteer = true
	f.o.unrestrictedAgents = true
	c, _ := f.connect("test", 0)
	offer, done := f.offer(c)
	if offer["unrestricted_mode"] != false {
		t.Fatal("default Bridge policy allowed unrestricted execution")
	}
	f.accept(c, offer)
	userSend(t, f.o, f.w.ID, "Keep working", "steer", "steered")
	ctl := f.read(c, "turn.control")
	if ctl["kind"] != "steer" || ctl["turn_id"] != offer["turn_id"] || ctl["queue_id"] == nil {
		t.Fatalf("expected a native steer on the same Bridge turn: %v", ctl["kind"])
	}
	f.send(c, wire{"type": "turn.control_ack", "turn_id": offer["turn_id"], "control_id": ctl["control_id"], "accepted": true})
	f.send(c, wire{"type": "turn.events", "turn_id": offer["turn_id"], "records": []wire{
		{"seq": 2, "steer": wire{"id": ctl["queue_id"], "delivered": true}},
	}})
	forget := f.read(c, "turn.control")
	if forget["kind"] != "forget_steer" || forget["queue_id"] != ctl["queue_id"] {
		t.Fatal("missing cleanup for delivered steer")
	}
	f.send(c, wire{"type": "turn.control_ack", "turn_id": offer["turn_id"], "control_id": forget["control_id"], "accepted": true})
	f.read(c, "turn.ack")
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	f.wait(done)
	q, err := f.d.ListQueuedTurns(f.w.ID)
	f.check(err)
	if len(q) != 0 {
		t.Fatal("delivered steer still queued")
	}
}

func TestBridgeSteerDuringOffer(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	c, _ := f.connect("test", 0)
	first, oldDone := f.offer(c)
	_, err := f.o.SubmitUserMessageWithOptions(f.ctx, f.w.ID, UserMessageOptions{Mode: "steer", Prompt: "use the correction"})
	f.check(err)
	next := f.read(c, "turn.offer")
	if first["turn_id"] == next["turn_id"] || next["prompt"] != "test prompt\n\nuse the correction" || next["effort"] != "high" {
		t.Fatalf("unexpected replacement offer prompt %q", next["prompt"])
	}
	select {
	case <-oldDone:
	case <-f.ctx.Done():
		t.Fatal("old offer still reserved")
	}
	f.o.mu.Lock()
	done := f.o.threads[f.w.ID].active.done
	f.o.mu.Unlock()
	f.send(c, wire{"type": "turn.accept", "turn_id": first["turn_id"]})
	f.read(c, "bridge.error")
	msgs, err := f.d.ListMessages(f.w.ID, 10)
	f.check(err)
	queue, err := f.d.ListQueuedTurns(f.w.ID)
	f.check(err)
	if len(msgs) != 0 || len(queue) != 2 {
		t.Fatal("stale acceptance consumed input")
	}
	f.accept(c, next)
	f.send(c, wire{"type": "turn.finished", "turn_id": next["turn_id"]})
	f.wait(done)
	msgs, err = f.d.ListMessages(f.w.ID, 10)
	f.check(err)
	queue, err = f.d.ListQueuedTurns(f.w.ID)
	f.check(err)
	if len(msgs) != 2 || len(queue) != 0 || msgs[0].Content != next["prompt"] {
		t.Fatal("steer did not commit exactly once")
	}
}

func TestBridgeOfferRejectedOrExpired(t *testing.T) {
	for _, reject := range []bool{true, false} {
		f := newBridgeFixture(t, "agent")
		c, _ := f.connect("test", 0)
		offer, done := f.offer(c)
		id := offer["turn_id"].(string)
		if reject {
			f.send(c, wire{"type": "turn.reject", "turn_id": id, "reason": "busy"})
		} else {
			f.o.mu.Lock()
			bt := f.o.bridgeTurns[id]
			bt.deadline = time.Time{}
			select {
			case bt.wake <- struct{}{}:
			default:
			}
			f.o.mu.Unlock()
		}
		f.wait(done)
		msgs, err := f.d.ListMessages(f.w.ID, 10)
		f.check(err)
		queue, err := f.d.ListQueuedTurns(f.w.ID)
		f.check(err)
		if len(msgs) != 0 || len(queue) != 1 {
			t.Fatal("rejection lost queue or mutated transcript")
		}
	}
}
func TestBridgeAgentResumeMCPAndRevocation(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		f := newBridgeFixture(t, "agent")
		c, _ := f.connect("test", 0)
		offer, done := f.offer(c)
		id, token := offer["turn_id"], offer["mcp_token"].(string)
		if _, ok := f.o.tokens.Lookup(token); ok {
			t.Fatal("token active before accept")
		}
		f.send(c, wire{"type": "turn.accept", "turn_id": id})
		f.send(c, wire{"type": "mcp.call", "turn_id": id, "call_id": "c1", "token": token, "tool": "update_plan", "spool_seq": 1, "args": wire{"steps": []wire{{"id": "a", "title": "Check", "status": "done"}}}})
		record := wire{"seq": 1, "event": wire{"type": "text_delta", "data": wire{"delta": "result"}}}
		f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{record}})
		f.read(c, "turn.ack")
		if v := f.read(c, "mcp.result"); v["ok"] != true {
			t.Fatalf("MCP: %v", v["error"])
		}
		if revoke {
			f.check(f.o.RevokeBridge(f.id))
			if _, ok := f.o.tokens.Lookup(token); ok {
				t.Fatal("token survived revocation")
			}
			if _, _, err := c.Read(f.ctx); err == nil {
				t.Fatal("socket survived revocation")
			}
			f.wait(done)
			continue
		}
		c, _ = f.connect("test", 0, wire{"turn_id": id, "last_seq": 1, "lease_held": true})
		f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{record, {"seq": 2, "event": wire{"type": "done"}}}})
		f.read(c, "turn.ack")
		f.send(c, wire{"type": "turn.finished", "turn_id": id})
		f.wait(done)
		msgs, err := f.d.ListMessages(f.w.ID, 10)
		f.check(err)
		if len(msgs) != 2 || msgs[1].Content != "result" || msgs[1].Status != "done" {
			t.Fatalf("unexpected transcript %+v", msgs)
		}
	}
}

func TestRunnerLegacyWireAndRemovedGitRoutes(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.o.SetGlobalInstructions("Use short replies.")
	c, welcome := f.connect("test", 0)
	actor := mcp.Identity{ProjectID: f.w.ProjectID, ThreadID: *f.w.ParentThreadID, Role: "coordinator"}
	result, err := f.o.DispatchMCPTool(f.ctx, actor, "spawn_worker_thread", wire{"title": "Remote", "bridge": "Example", "driver": "claude", "model": "example"})
	f.check(err)
	f.w, err = f.d.GetThread(result.(wire)["thread_id"].(string))
	f.check(err)
	if f.w.WorkspaceMode != "shared" || f.w.CheckoutPath != "" || f.w.BranchName != "" || f.w.BaseSHA != "" {
		t.Fatal("runner requested a server checkout")
	}
	offer, done := f.offer(c)
	if !strings.Contains(offer["system_context_template"].(string), "\nUse short replies.\n") {
		t.Fatal("runner missing global instructions")
	}
	id := offer["turn_id"].(string)
	if workspace := offer["workspace"].(wire); workspace["mode"] != "local" || workspace["push_ref"] != nil || workspace["base_sha"] != nil {
		t.Fatalf("unexpected workspace %v", workspace)
	}
	f.accept(c, offer)
	for _, service := range []string{"git-receive-pack", "git-upload-pack"} {
		for method, path := range map[string]string{"GET": "info/refs?service=" + service, "POST": service} {
			req, err := http.NewRequestWithContext(f.ctx, method, f.ticket.Address+"/bridge/v1/turns/"+id+"/git/"+path, nil)
			f.check(err)
			req.Header.Set(bridge.WireHeader, "1")
			req.Header.Set("X-Terrace-Bridge-ID", f.id)
			req.Header.Set("Authorization", "Bearer "+welcome["session_token"].(string))
			resp, err := f.client.Do(req)
			f.check(err)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusForbidden {
				t.Fatalf("%s %s: %d", method, path, resp.StatusCode)
			}
		}
	}
	f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{{"seq": 2, "exit": wire{}}}})
	f.read(c, "turn.ack")
	f.send(c, wire{"type": "turn.pushed", "turn_id": id, "head_sha": "", "dirty": false})
	f.send(c, wire{"type": "turn.finished", "turn_id": id})
	f.wait(done)
}

func TestRunnerLegacySyncState(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	c, _ := f.connect("test", 0)
	legacy, err := sql.Open("sqlite", f.dbPath)
	f.check(err)
	defer legacy.Close()
	_, err = legacy.Exec("UPDATE bridge_workers SET sync_state='unknown' WHERE thread_id=?", f.w.ID)
	f.check(err)
	offer, done := f.offer(c)
	f.accept(c, offer)
	f.send(c, wire{"type": "turn.events", "turn_id": offer["turn_id"], "records": []wire{{"seq": 2, "exit": wire{}}}})
	f.read(c, "turn.ack")
	f.send(c, wire{"type": "turn.finished", "turn_id": offer["turn_id"]})
	f.wait(done)
	resolved, err := f.o.ResolveThread(f.ctx, f.w.ID, "done")
	f.check(err)
	if resolved.Status != "resolved" {
		t.Fatal(resolved.Status)
	}
}

func TestRunnerRejectsServerGitRequirements(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.connect("test", 0)
	name := "example"
	for _, placement := range []WorkerPlacement{{BridgeID: f.id, BaseBranch: "main"}, {BridgeID: f.id, BaseSHA: strings.Repeat("a", 40)}} {
		_, err := f.o.SpawnWorker(f.ctx, f.w.ProjectID, "Remote", "", "", "claude", &name, "", false, placement)
		if !errors.Is(err, ErrInvalidWorkspaceMode) {
			t.Fatalf("expected invalid runner base: %v", err)
		}
	}
	for _, role := range []string{"writer", "reviewer"} {
		req := TaskRequest{Title: "Test", Brief: "Check"}
		if role == "writer" {
			req.Writer.Bridge = f.id
		} else {
			req.Reviewer.Bridge = f.id
		}
		_, err := f.o.CreateProjectTask(f.ctx, f.w.ProjectID, "", req)
		if !errors.Is(err, model.ErrTaskInvalid) || !strings.Contains(err.Error(), "Git landing") {
			t.Fatalf("expected local task requirement for %s: %v", role, err)
		}
	}
}

func TestRunnerLostReason(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"invalid\nworkspace\x00 directory", "bridge turn failed: invalid workspace directory"},
		{"", errMissingExit.Error()},
	} {
		f := newBridgeFixture(t, "runner")
		c, _ := f.connect("test", 0)
		offer, done := f.offer(c)
		f.send(c, wire{"type": "turn.accept", "turn_id": offer["turn_id"]})
		lost := wire{"type": "turn.lost", "turn_id": offer["turn_id"]}
		if tc.reason != "" {
			lost["reason"] = tc.reason
		}
		f.send(c, lost)
		f.wait(done)
		msgs, err := f.d.ListMessages(f.w.ID, 10)
		f.check(err)
		if len(msgs) != 2 || msgs[1].Status != "error" || !strings.Contains(msgs[1].Content, tc.want) || tc.reason != "" && strings.Contains(msgs[1].Content, errMissingExit.Error()) {
			t.Fatalf("lost reason %q: %+v", tc.reason, msgs)
		}
	}
}

func TestSpawnWorkerBridgeModelValidation(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	f.connect("one", 0)
	_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{DefaultBridgeID: &f.id})
	f.check(err)
	// The host has no available drivers and its catalog lacks the bridge model.
	f.o.validateWorkerModel = func(driver, name string) error {
		return fmt.Errorf("unknown local model %s/%s", driver, name)
	}
	spawn := func(name string) (*model.Thread, error) {
		return f.o.SpawnWorker(f.ctx, f.w.ProjectID, "Remote", "", "shared", "claude", &name,
			*f.w.ParentThreadID, false, WorkerPlacement{BridgeID: f.id, Effort: "high"})
	}
	w, err := spawn("example")
	f.check(err)
	if w.BridgeID != f.id || w.Driver != "claude" || w.Model != "example" || w.Effort != "high" {
		t.Fatal("worker did not use the advertised bridge runtime")
	}
	if _, err := spawn("absent"); err != ErrBridgeRuntime {
		t.Fatalf("unadvertised model: got %v, want ErrBridgeRuntime", err)
	}
}

func TestBridgeRuntimeAndControl(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	c, _ := f.connect("one", 0)
	name := "example"
	w, err := f.o.SpawnWorker(f.ctx, f.w.ProjectID, "Remote", "", "shared", "claude", &name, "", false, WorkerPlacement{BridgeID: f.id, Effort: "high", EffortSet: true})
	f.check(err)
	if w.BridgeID != f.id || w.Effort != "high" {
		t.Fatal("remote runtime not selected")
	}
	bad := "absent"
	if _, err = f.o.PatchThreadSettings(w.ID, model.ThreadPatch{Model: &bad}); err == nil {
		t.Fatal("unadvertised model accepted")
	}
	offer, done := f.offer(c)
	id := offer["turn_id"].(string)
	f.send(c, wire{"type": "turn.accept", "turn_id": id})
	f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{{"seq": 1, "event": wire{"type": "text_delta", "data": wire{"delta": "draft"}}}}})
	f.read(c, "turn.ack")
	_, err = f.o.CancelThread(f.ctx, f.w.ID)
	f.check(err)
	ctl := f.read(c, "turn.control")
	if ctl["kind"] != "stop" || ctl["turn_id"] != id {
		t.Fatal("incorrect stop control")
	}
	controls, err := f.d.PendingBridgeControls(f.id, id)
	f.check(err)
	if len(controls) != 1 {
		t.Fatal("missing durable control")
	}
	f.send(c, wire{"type": "turn.control_ack", "turn_id": id, "control_id": ctl["control_id"], "accepted": true})
	f.send(c, wire{"type": "turn.finished", "turn_id": id})
	f.wait(done)
}

func TestBridgeLocalWorkerLifecycle(t *testing.T) {
	for _, end := range []string{"finish", "lost", "disconnect", "revoke", "cancel", "legacy"} {
		t.Run(end, func(t *testing.T) {
			f := newBridgeFixture(t, "runner")
			f.localWorkspace = end != "legacy"
			c, _ := f.connect("test", 0)
			bin := t.TempDir()
			marker := filepath.Join(bin, "called")
			f.check(os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho called >\"$MARKER\"\nexit 1\n"), 0700))
			t.Setenv("MARKER", marker)
			t.Setenv("PATH", bin)
			name := "example"
			worker, err := f.o.SpawnWorker(f.ctx, f.w.ProjectID, "Remote", "", "shared", "claude", &name, *f.w.ParentThreadID, false, WorkerPlacement{BridgeID: f.id})
			if end == "legacy" {
				if err != ErrBridgeRuntime {
					t.Fatalf("legacy runner accepted: %v", err)
				}
				return
			}
			f.check(err)
			f.w = worker
			if _, err := os.Stat(filepath.Join(worker.Workdir, ".git")); !os.IsNotExist(err) {
				t.Fatal("expected a non-Git workspace")
			}
			_, err = f.o.AssignBridge(worker.ID, f.id)
			f.check(err)
			offer, done := f.offer(c)
			w := offer["workspace"].(wire)
			if w["mode"] != "local" || w["project_name"] != "Example" || w["subdir"] != "." {
				t.Fatalf("unexpected workspace %v", w)
			}
			f.accept(c, offer)
			id := offer["turn_id"]
			switch end {
			case "revoke":
				f.check(f.o.RevokeBridge(f.id))
			case "disconnect":
				f.connect("test", 0)
			case "lost":
				f.send(c, wire{"type": "turn.lost", "turn_id": id})
			case "cancel":
				f.o.mu.Lock()
				err = f.o.cancelLocked(f.o.threads[worker.ID], "stop")
				f.o.mu.Unlock()
				f.check(err)
				f.send(c, wire{"type": "turn.lost", "turn_id": id})
			default:
				f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{{"seq": 2, "exit": wire{}}}})
				f.read(c, "turn.ack")
				f.send(c, wire{"type": "turn.finished", "turn_id": id})
			}
			f.wait(done)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("shared runner invoked git")
			}
		})
	}
}

func TestBridgeRemoteEvidence(t *testing.T) {
	for _, mode := range []string{"local", "readonly"} {
		t.Run(mode, func(t *testing.T) {
			f := newBridgeFixture(t, "runner")
			c, welcome := f.connect("test", 0)
			name := "example"
			placement := WorkerPlacement{BridgeID: f.id}
			if mode == "readonly" {
				placement.AccessMode = model.AccessReadOnly
			}
			var err error
			f.w, err = f.o.SpawnWorker(f.ctx, f.w.ProjectID, "Shared", "", "shared", "claude", &name, *f.w.ParentThreadID, false, placement)
			f.check(err)
			offer, done := f.offer(c)
			id := offer["turn_id"].(string)
			f.accept(c, offer)
			upload := func(name string, data []byte, status int) string {
				t.Helper()
				req, err := http.NewRequestWithContext(f.ctx, "POST", f.ticket.Address+"/bridge/v1/turns/"+id+"/evidence", bytes.NewReader(data))
				f.check(err)
				req.Header.Set(bridge.WireHeader, "1")
				req.Header.Set("X-Terrace-Bridge-ID", f.id)
				req.Header.Set("Authorization", "Bearer "+welcome["session_token"].(string))
				req.Header.Set("X-Terrace-Evidence-Name", name)
				hash := fmt.Sprintf("%x", sha256.Sum256(data))
				req.Header.Set("X-Terrace-Evidence-SHA256", hash)
				resp, err := f.client.Do(req)
				f.check(err)
				defer resp.Body.Close()
				if resp.StatusCode != status {
					t.Fatalf("upload %s: got %d, want %d", name, resp.StatusCode, status)
				}
				if status != 200 {
					return ""
				}
				var receipt wire
				f.check(json.NewDecoder(resp.Body).Decode(&receipt))
				if receipt["size_bytes"] != float64(len(data)) || receipt["sha256"] != hash {
					t.Fatalf("bad receipt %v", receipt)
				}
				return receipt["upload_id"].(string)
			}
			call := func(name, uploadID, parent, wantErr string) string {
				t.Helper()
				f.send(c, wire{"type": "mcp.call", "turn_id": id, "call_id": "call", "token": offer["mcp_token"], "tool": "project_library_promote_file", "evidence_upload_id": uploadID, "args": wire{"path": name, "title": "Evidence", "caption": "Example", "tags": []string{"sample"}, "supersedes_item_id": parent, "evidence_upload_id": "forged"}})
				v := f.read(c, "mcp.result")
				if wantErr != "" {
					if v["ok"] != false || !strings.Contains(fmt.Sprint(v["error"]), wantErr) {
						t.Fatalf("want %s, got %v", wantErr, v)
					}
					return ""
				}
				if v["ok"] != true {
					t.Fatalf("promotion failed: %v", v)
				}
				receipt := v["result"].(wire)
				if parent != "" && receipt["version"] != float64(2) {
					t.Fatalf("missing revision %v", receipt)
				}
				return receipt["item_id"].(string)
			}
			if mode == "readonly" {
				upload("test.txt", []byte("example"), 403)
			} else {
				f.check(os.WriteFile(filepath.Join(f.w.Workdir, "server.txt"), []byte("server only"), 0600))
				call("server.txt", "", "", "requires a runner upload")
				call("server.txt", "bogus", "", "invalid or consumed")
				f.check(os.Remove(filepath.Join(f.w.Workdir, "server.txt")))
				upload("big.txt", make([]byte, (10<<20)+1), 413)
				call("test.txt", upload("test.txt", []byte("sk-"+strings.Repeat("a", 32)), 200), "", "secret guard")
				call("test.png", upload("test.png", []byte("bad image"), 200), "", "signature")
				call("test.txt", upload("other.txt", []byte("hello"), 200), "", "mismatched")
				var parent string
				for _, tc := range []struct{ name, content string }{{"result.txt", "new value"}, {"image.png", "\x89PNG\r\n\x1a\nexample"}} {
					handle := upload(tc.name, []byte(tc.content), 200)
					parent = call(tc.name, handle, parent, "")
					item, err := f.d.GetLibraryItem(f.w.ProjectID, parent)
					f.check(err)
					if item == nil || item.Filename != tc.name || item.AuthorThreadID != f.w.ID {
						t.Fatal("missing evidence")
					}
					saved, err := os.ReadFile(item.FilePath)
					f.check(err)
					if string(saved) != tc.content {
						t.Fatal("wrong evidence bytes")
					}
					call(tc.name, handle, "", "consumed")
				}
			}
			f.send(c, wire{"type": "turn.events", "turn_id": id, "records": []wire{{"seq": 2, "exit": wire{}}}})
			f.read(c, "turn.ack")
			f.send(c, wire{"type": "turn.finished", "turn_id": id})
			f.wait(done)
		})
	}
}

func TestBridgeAgyLegacyRuntime(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.drivers = []model.BridgeDriverCapability{{Name: "agy", LoggedIn: true, Models: []string{"sample-high"}, Efforts: []string{"high", "medium"}}}
	f.o.cachedDrivers = func() []config.DriverOption {
		return []config.DriverOption{{ID: "agy", Models: []config.ModelOption{{ID: "sample-high", EffortModels: map[string]string{"medium": "sample-medium", "high": "sample-high"}}}}}
	}
	c, _ := f.connect("one", 0)
	for _, tc := range []struct{ name, effort string }{{"unknown", ""}, {"sample-medium", "high"}, {"sample-high", "unsupported"}, {"sample-medium", ""}} {
		_, err := f.d.UpdateThread(f.w.ID, model.ThreadPatch{Driver: new("agy"), Model: &tc.name, Effort: &tc.effort})
		f.check(err)
		_, err = f.o.SubmitUserMessageWithOptions(f.ctx, f.w.ID, UserMessageOptions{Prompt: "test"})
		if tc.name != "sample-medium" || tc.effort != "" {
			if !errors.Is(err, ErrBridgeRuntime) {
				t.Fatal(tc, err)
			}
			continue
		}
		f.check(err)
		offer := f.read(c, "turn.offer")
		if offer["model"] != "sample-high" || offer["effort"] != "medium" {
			t.Fatal(offer["model"], offer["effort"])
		}
	}
}
