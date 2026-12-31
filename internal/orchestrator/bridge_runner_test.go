package orchestrator

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type interruptedBridge struct {
	*Orchestrator
	ready             chan struct{}
	dropped, replayed atomic.Bool
	callSeq           atomic.Int64
}

func (h *interruptedBridge) BridgeFrame(s *bridge.Session, f bridge.Frame) error {
	if f.Type == "turn.events" && len(f.Records) > 0 && f.Records[len(f.Records)-1].Exit != nil {
		if h.dropped.CompareAndSwap(false, true) {
			// Drop the unacknowledged exit batch after the MCP call. The client
			// must replay from a nonzero checkpoint before finishing.
			s.Send(make(chan int))
			return nil
		}
		h.replayed.Store(true)
	}
	if f.Type == "mcp.call" {
		h.callSeq.Store(f.SpoolSeq)
	}
	err := h.Orchestrator.BridgeFrame(s, f)
	if f.Type == "bridge.inventory" && s.Epoch == 1 {
		close(h.ready)
	}
	return err
}

func TestBridgeRunnerEndToEnd(t *testing.T) { runBridgeE2E(t, false) }
func TestBwrapCoordinatorEndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap unavailable")
	}
	runBridgeE2E(t, true)
}
func runBridgeE2E(t *testing.T, sandbox bool) {
	t.Setenv("CLAUDE_BIN", "/dev/null")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir, repo := t.TempDir(), t.TempDir()
	binary := filepath.Join(dir, "terrace")
	build := exec.CommandContext(t.Context(), "go", "build", "-race", "-o", binary, "../../cmd/terrace")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %s", out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	f := &bridgeFixture{t: t, ctx: ctx}
	f.git(repo, "init", "-q", "-b", "main")
	f.git(repo, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-qm", "root")
	d, err := db.Open(filepath.Join(dir, "db", "test.db"), "")
	f.check(err)
	defer d.Close()
	f.d = d
	p, coord, err := d.CreateProject(model.Project{Name: "Example", WorkspacePath: repo, WorkerDriver: "claude", CoordinatorDriver: "claude"})
	f.check(err)
	signer, err := identity.Open(filepath.Join(dir, identity.KeyFile), filepath.Join(dir, identity.PubFile), 15*time.Minute)
	f.check(err)
	f.o = New(Options{TurnSigner: signer, Store: d, Worktrees: &worktree.Manager{TempDir: dir}, DataDirs: DataDirs{WorktreesDir: filepath.Join(dir, "worktrees")}, IsDriverAvailable: func(string) bool { return false }})
	h := &interruptedBridge{Orchestrator: f.o, ready: make(chan struct{})}
	srv, err := bridge.New(d, h, dir, "127.0.0.1:0", "")
	f.check(err)
	f.o.SetBridgeServer(srv)
	srv.Start(make(chan error, 1))
	defer f.o.StopHubServer(context.Background())
	defer srv.Close()
	ticket, err := srv.Pairing(model.BridgePairing{Name: "Studio", AllowedMode: "runner"})
	f.check(err)
	raw, err := base64.RawURLEncoding.DecodeString(ticket)
	f.check(err)
	f.check(json.Unmarshal(raw, &f.ticket))
	root := filepath.Join(dir, "client")
	pair := exec.CommandContext(ctx, binary, "bridge", "pair", "--server", f.ticket.Address, "--code", ticket, "--data-dir", root)
	output, err := pair.CombinedOutput()
	if err != nil || bytes.Contains(output, []byte(ticket)) {
		t.Fatalf("pair failed or exposed ticket (%v)", err)
	}
	id, err := bridge.LoadIdentity(root)
	f.check(err)
	tools := filepath.Join(dir, "tools")
	f.check(os.MkdirAll(filepath.Join(tools, "bin"), 0700))
	f.check(os.MkdirAll(filepath.Join(tools, "lib"), 0700))
	f.check(os.Symlink("../lib/cli", filepath.Join(tools, "bin", "claude")))
	cli := filepath.Join(tools, "bin", "claude")
	f.check(os.WriteFile(cli, []byte(`#!/usr/bin/env python3
import json, os, subprocess, sys
assert os.environ['HOME'].endswith('/cli-home') or os.environ['HOME']=='/run/terrace-turn/home'
if '--version' in sys.argv:
    print('1.2.3')
    sys.exit()
if 'auth' in sys.argv:
    print('{"loggedIn":true}')
    sys.exit()
frame = json.loads(input())
cfg = json.load(open(sys.argv[sys.argv.index('--mcp-config')+1]))['mcpServers']['project_hub']
req = dict(jsonrpc='2.0', id=1, method='tools/call', params=dict(name='update_plan', arguments=dict(steps=[dict(id='a',title='Check',status='done')])))
if os.environ['HOME']=='/run/terrace-turn/home':
    assert os.path.realpath(__file__) == '/opt/tools/lib/cli'
    session = os.path.expanduser('~/.claude/session')
    if os.path.exists(session):
        assert sys.argv[sys.argv.index('--resume')+1] == open(session).read()
        open('resumed', 'w').write('yes')
    else:
        assert '--resume' not in sys.argv
        open(session,'w').write('fixture-session')
    assert cfg['env']['TERRACE_THREAD_ROLE']=='coordinator'
    assert os.getcwd()=='/workspace' and 'BRIDGE_PRIVATE' not in os.environ
    assert os.environ['TURN_TEST']=='ok'
    token=os.environ['TERRACE_TURN_IDENTITY_TOKEN']
    assert token and all(token not in arg for arg in sys.argv) and token not in json.dumps(cfg)
    with open(os.path.expanduser('~/.claude/credential'), 'w') as probe:
        probe.write(token)
    req['params']=dict(name='project_memory_list',arguments={})
out = subprocess.check_output([cfg['command'], *cfg['args']], input=json.dumps(req)+'\n', text=True, env={**os.environ, **cfg['env']})
assert not json.loads(out)['result'].get('isError'), out
open('result','w').write('local')
print(json.dumps(dict(type='result',session_id='fixture-session',result='Remote success',is_error=False,user_message_uuids=[frame['uuid']])), flush=True)
`), 0700))
	workspace := t.TempDir()
	cmd := exec.CommandContext(ctx, binary, "bridge", "run", "--isolated-cli-home", "--data-dir", root, "--workspace", p.ID+"="+workspace)
	if sandbox {
		sessions := filepath.Join(root, "cli-home", ".claude")
		f.check(os.MkdirAll(sessions, 0700))
		cmd.Args = append(cmd.Args, "--sandbox=bwrap", "--sandbox-ro-bind", tools+":/opt/tools", "--sandbox-rw-bind", sessions+":/run/terrace-turn/home/.claude")
	}
	// The fixture's fake CLI must be advertised even on hosts that disable Claude.
	cmd.Env = append(os.Environ(), "BRIDGE_PRIVATE=hidden", "PATH="+dir+":"+os.Getenv("PATH"), "CLAUDE_BIN="+cli, "TERRACE_DISABLE_DRIVERS=", "PI_BIN=/dev/null", "CODEX_BIN=/dev/null", "AGY_BIN=/dev/null")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	f.check(cmd.Start())
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	defer func() {
		cancel()
		<-exited
		if t.Failed() {
			t.Log(stderr.String())
		}
	}()
	select {
	case <-ctx.Done():
		t.Fatal("runner timeout")
	case <-exited:
		t.Fatal("runner exited")
	case <-h.ready:
	}
	actor := mcp.Identity{ProjectID: p.ID, ThreadID: coord.ID, Role: "coordinator"}
	call := func(tool string, args wire) any {
		t.Helper()
		result, err := f.o.DispatchMCPTool(ctx, actor, tool, args)
		f.check(err)
		return result
	}
	listed := call("list_worker_runtimes", nil).(wire)["bridges"].([]wire)
	if len(listed) != 1 || listed[0]["id"] != id.ID || listed[0]["status"] != "online" {
		t.Fatal("missing remote inventory")
	}
	if sandbox {
		b, err := d.GetBridge(id.ID)
		f.check(err)
		if !b.Capabilities.SupportsTurnIdentity || !b.Capabilities.SupportsCoordinator || !b.Capabilities.SupportsBwrapSandbox || !b.Capabilities.CanResume("claude") {
			t.Fatal("missing sandbox capabilities")
		}
		policy := &model.ExecutionPolicy{RunnerBridge: "Studio", SandboxMode: "bwrap", TurnIdentityAudience: "example", EnvMode: "allowlist", EnvSet: map[string]string{"TURN_TEST": "ok"}}
		_, err = d.UpdateProject(p.ID, model.ProjectPatch{ExecPolicy: policy})
		f.check(err)
		_, err = f.o.SubmitUserMessageWithOptions(ctx, coord.ID, UserMessageOptions{Prompt: "Read project memory", SSOSubject: "subject"})
		f.check(err)
		f.o.mu.Lock()
		done := f.o.threads[coord.ID].active.done
		f.o.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("coordinator did not settle")
		}
		msgs, err := d.ListMessages(coord.ID, 10)
		f.check(err)
		if !h.replayed.Load() || h.callSeq.Load() < 1 || len(msgs) != 2 || !strings.Contains(msgs[1].Content, "Remote success") {
			t.Fatalf("coordinator failed: %+v", msgs)
		}
		data, err := os.ReadFile(filepath.Join(dir, identity.PubFile))
		f.check(err)
		block, _ := pem.Decode(data)
		if block == nil {
			t.Fatal("missing public key")
		}
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		f.check(err)
		checkIdentity := func(turnID, subject, kind string) identity.Claims {
			t.Helper()
			token, err := os.ReadFile(filepath.Join(root, "cli-home", ".claude", "credential"))
			f.check(err)
			c, err := identity.Verify(key.(ed25519.PublicKey), string(token), "example", time.Now())
			f.check(err)
			if c.ProjectID != p.ID || c.ThreadID != coord.ID || c.TurnID != turnID || c.ActorKind != kind || c.Principal != (identity.Principal{SenderID: subject}) || c.Role != "coordinator" || c.ExpiresAt-c.IssuedAt != 900 {
				t.Fatal("incorrect sandbox claims")
			}
			return c
		}
		first := checkIdentity(msgs[1].ID, "subject", "user")
		if data, err := os.ReadFile(filepath.Join(workspace, "result")); err != nil || string(data) != "local" {
			t.Fatal("missing sandbox workspace result")
		}
		_, err = f.o.SubmitUserMessageWithOptions(ctx, coord.ID, UserMessageOptions{Prompt: "Continue"})
		f.check(err)
		waitIdle(t, f.o, coord.ID)
		msgs, err = d.ListMessages(coord.ID, 10)
		f.check(err)
		if len(msgs) != 4 || checkIdentity(msgs[3].ID, "", "service").JTI == first.JTI {
			t.Fatal("stale identity on resume")
		}
		if data, err := os.ReadFile(filepath.Join(workspace, "resumed")); err != nil || string(data) != "yes" {
			t.Fatal("second turn did not resume the mounted CLI session")
		}
		return
	}
	result := call("spawn_worker_thread", wire{"title": "Remote", "brief": "Write a file", "bridge": "Studio", "driver": "claude"}).(wire)
	tid := result["thread_id"].(string)
	f.id = id.ID
	f.o.mu.Lock()
	done := f.o.threads[tid].active.done
	f.o.mu.Unlock()
	f.waitWorker(tid, done)
	msgs, err := d.ListMessages(tid, 10)
	f.check(err)
	if !h.replayed.Load() || h.callSeq.Load() < 1 || len(msgs) != 2 || strings.Count(msgs[1].Content, "Remote success") != 1 {
		t.Fatalf("unexpected replay=%v seq=%d messages=%+v", h.replayed.Load(), h.callSeq.Load(), msgs)
	}
	thread, err := d.GetThread(tid)
	f.check(err)
	if thread.WorkspaceMode != "shared" || thread.CheckoutPath != "" || thread.BranchName != "" {
		t.Fatal("server worktree created")
	}
	for _, path := range []string{filepath.Join(dir, "worktrees"), filepath.Join(repo, "result")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected server path %s", path)
		}
	}
	data, err := os.ReadFile(filepath.Join(workspace, "result"))
	f.check(err)
	if string(data) != "local" {
		t.Fatal("missing runner result")
	}
	// A missing mapped workspace must reach the thread through turn.lost.
	f.check(os.Rename(workspace, filepath.Join(dir, "moved")))
	failed := call("spawn_worker_thread", wire{"title": "Missing workspace", "brief": "Check directory", "bridge": "Studio", "driver": "claude"}).(wire)
	failedID := failed["thread_id"].(string)
	waitIdle(t, f.o, failedID)
	msgs, err = d.ListMessages(failedID, 10)
	f.check(err)
	if len(msgs) != 2 || !strings.Contains(msgs[1].Content, "bridge turn failed: configured workspace must be an existing absolute directory") {
		t.Fatalf("missing runner diagnostic: %+v", msgs)
	}
	f.check(f.o.RevokeBridge(id.ID))
	select {
	case <-exited:
		if cmd.ProcessState.Success() || !strings.Contains(stderr.String(), "revoked") {
			t.Fatal("expected terminal revocation")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("runner retried revoked identity")
	}
}

func TestBridgeMCPDefaultAndLocalOverride(t *testing.T) {
	f := newBridgeFixture(t, "agent")
	f.connect("one", 0)
	_, err := f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{DefaultBridgeID: &f.id})
	f.check(err)
	actor := mcp.Identity{ProjectID: f.w.ProjectID, ThreadID: *f.w.ParentThreadID, Role: "coordinator"}
	args := wire{"title": "Remote", "workspace_mode": "shared", "driver": "claude", "model": "example"}
	spawn := func() (any, error) { return f.o.DispatchMCPTool(f.ctx, actor, "spawn_worker_thread", args) }
	for _, selector := range []string{"", f.id, "Example"} {
		if selector != "" {
			args["bridge"] = selector
		}
		out, err := spawn()
		f.check(err)
		if out.(wire)["bridge_id"] != f.id {
			t.Fatalf("missing bridge for %q", selector)
		}
	}
	args["bridge"] = "local"
	if _, err = spawn(); !errors.Is(err, ErrDriverUnavailable) {
		t.Fatalf("expected local validation: %v", err)
	}
	if drivers := f.o.workerDriverChoices(f.w.ProjectID); len(drivers) != 1 || drivers[0] != "claude" {
		t.Fatalf("missing remote tool option: %v", drivers)
	}
	f.check(f.d.UpdateBridge(f.id, "Example", nil, model.BridgePolicy{ProjectAllowlist: []string{"other"}}))
	if len(f.o.workerDriverChoices(f.w.ProjectID)) != 0 {
		t.Fatal("restricted project driver in tool schema")
	}
	args["bridge"] = "unknown"
	if _, err = spawn(); err == nil {
		t.Fatal("unavailable bridge silently selected")
	}
}

func TestRunnerPolicyMCPOverridesDefault(t *testing.T) {
	f := newBridgeFixture(t, "runner")
	f.execPolicy = true
	f.connect("one", 0)
	f.check(f.d.CreateBridgePairing("other", model.BridgePairing{Name: "other", AllowedMode: "runner"}))
	other, err := f.d.RedeemBridgePairing("other", "runner", "other-key")
	f.check(err)
	_, err = f.d.UpdateProject(f.w.ProjectID, model.ProjectPatch{DefaultBridgeID: &other})
	f.check(err)
	coord, err := f.d.GetThread(*f.w.ParentThreadID)
	f.check(err)
	b := bindTestChannel(t, f.o, coord, "queue")
	f.check(f.o.ConfigureChannel(coord.ProjectID, b.ID, nil, nil, nil, false, &model.ExecutionPolicy{RunnerBridge: f.id}))
	actor := mcp.Identity{ProjectID: coord.ProjectID, ThreadID: coord.ID, Role: "coordinator"}
	args := wire{"title": "Implicit", "workspace_mode": "shared", "driver": "claude", "model": "example"}
	spawn := func() (any, error) { return f.o.DispatchMCPTool(f.ctx, actor, "spawn_worker_thread", args) }
	result, err := spawn()
	f.check(err)
	w := result.(wire)
	remote, err := f.o.ThreadBridge(w["thread_id"].(string))
	f.check(err)
	if w["bridge_id"] != "" || remote == nil || remote.ID != f.id {
		t.Fatal("default overrode policy or became a manual assignment")
	}
	for _, selector := range []string{other, "local"} {
		args["bridge"] = selector
		if _, err := spawn(); err == nil {
			t.Errorf("accepted conflicting bridge %s", selector)
		}
	}
}
