package bridge

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestSandboxFailClosed(t *testing.T) {
	for _, opt := range []RunOptions{{Sandbox: "invalid"}, {Sandbox: "bwrap", BwrapBin: "/missing/bwrap"}, {SandboxRO: []string{"/tmp"}}, {Sandbox: "bwrap", SandboxRW: []string{"/run:/data"}}} {
		if err := opt.initSandbox(t.Context()); err == nil {
			t.Fatal("unsafe sandbox configuration accepted")
		}
	}
	s := connection{client: &client{}}
	if err := s.configureSandbox(nil, &model.TurnRequest{ExecPolicy: &model.ExecutionPolicy{SandboxMode: "bwrap"}}); err == nil {
		t.Fatal("missing sandbox accepted")
	}
}

func TestBwrapConcurrentTurns(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	host := t.TempDir()
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		runtime = host
	}
	l, err := net.Listen("unix", filepath.Join(runtime, fmt.Sprintf("test-%d.sock", os.Getpid())))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	type process struct {
		cmd      *exec.Cmd
		input    io.WriteCloser
		output   *bufio.Reader
		stderr   bytes.Buffer
		turn     *localTurn
		hub, ctx string
	}
	var procs [2]process
	for i := range procs {
		p := &procs[i]
		s, _, turn := localFixture(t)
		p.turn = turn
		turn.attachmentDir = s.attachmentDir(turn.offer.TurnID)
		turn.offer.Thread = fmt.Sprintf("thread%d", i)
		turn.offer.AccessMode = model.AccessReadOnly
		s.Sandbox = "bwrap"
		tools := t.TempDir()
		if err := os.WriteFile(filepath.Join(tools, "sample"), []byte("visible"), 0600); err != nil {
			t.Fatal(err)
		}
		s.SandboxRO = []string{tools + ":" + sandboxHome + "/tools"}
		s.SandboxRW = []string{t.TempDir() + ":/scratch"}
		if err := s.initSandbox(ctx); err != nil {
			t.Fatal(err)
		}
		req, err := s.checkout(ctx, turn)
		if err != nil {
			t.Fatal(err)
		}
		req.HubSock, err = s.listenHub(turn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(turn.close)
		p.hub = req.HubSock
		if err = s.configureSandbox(turn, &req); err != nil {
			t.Fatal(err)
		}
		p.ctx = req.CtxDir
		if req.Prompt != req.Attachments[0].FilePath || req.Prompt != sandboxAttachments+"/file" {
			t.Fatal("attachment path not rewritten")
		}
		if err = os.WriteFile(filepath.Join(turn.attachmentDir, "private"), []byte(fmt.Sprint(i)), 0600); err != nil {
			t.Fatal(err)
		}
		const probe = `
import errno, glob, os, pathlib, stat, sys
P = pathlib.Path
assert (P.home()/"tools/sample").read_text()=="visible"
P("/scratch/result").write_text("ok")
me = os.environ["MARKER"]
peer = "turn" + str(1-int(me[-1]))
paths = [P.home(), P("/tmp"), P("/dev/shm"), P("/run")]
for d in paths:
    (d/me).write_text(me)
print("ready",flush=True)
other_pid = input()
assert not P("/proc",other_pid).exists()
for proc in glob.glob("/proc/[0-9]*/environ"):
    assert ("MARKER="+peer).encode() not in P(proc).read_bytes()
for d in paths:
    assert not (d/peer).exists()
for name in sys.argv[1:]:
    assert not P(name).exists(), name
assert stat.S_ISSOCK(P("/run/terrace-turn/hub.sock").stat().st_mode)
assert P("/run/terrace-turn/attachments/file").read_text()=="attachment"
assert P("/run/terrace-turn/attachments/private").read_text()==me[-1]
for d in ["/workspace","/run/terrace-turn/attachments",P.home()/"tools"]:
    try: (P(d)/"forbidden").write_text("x")
    except OSError as e: assert e.errno in (errno.EROFS,errno.EACCES)
    else: raise AssertionError("writable "+d)
print("ok",flush=True)
input()
`
		args := append(req.Sandbox.Args, "--", "/usr/bin/python3", "-c", probe, host, l.Addr().String(), s.Dir)
		p.cmd = exec.CommandContext(ctx, req.Sandbox.Binary, args...)
		p.cmd.Env = []string{"HOME=" + req.Sandbox.Home, fmt.Sprintf("MARKER=turn%d", i)}
		p.cmd.Stderr = &p.stderr
		p.input, err = p.cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := p.cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		p.output = bufio.NewReader(out)
	}
	for i := range procs {
		p, other := &procs[i], &procs[1-i]
		p.cmd.Args = append(p.cmd.Args, other.hub, other.ctx, other.turn.dir, other.turn.attachmentDir)
		if err := p.cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	// Both barriers keep the peer alive during every negative assertion.
	for _, want := range []string{"ready\n", "ok\n"} {
		for i := range procs {
			p := &procs[i]
			if got, err := p.output.ReadString('\n'); err != nil || got != want {
				cancel()
				_ = p.cmd.Wait()
				t.Fatalf("turn %d: %q %v %s", i, got, err, p.stderr.String())
			}
		}
		for i := range procs {
			fmt.Fprintln(procs[i].input, procs[1-i].cmd.Process.Pid)
		}
	}
	for i := range procs {
		p := &procs[i]
		if err := p.cmd.Wait(); err != nil {
			t.Fatalf("%v %s", err, p.stderr.String())
		}
		p.turn.close()
		for _, path := range []string{filepath.Dir(p.hub), p.ctx, p.turn.attachmentDir} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("left turn files at %s", path)
			}
		}
	}
}

func TestSandboxCanonicalBoundaries(t *testing.T) {
	state, home, links := t.TempDir(), t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(state, links+"/data"))
	must(os.Symlink(home, links+"/home"))
	t.Setenv("HOME", links+"/home")
	must(os.Mkdir(state+"/turns", 0700))
	must(os.Mkdir(state+"/cli-home", 0700))
	must(os.Symlink("../turns", state+"/cli-home/bad"))
	for _, name := range []string{"identity.json", "runner.lock", "cli-home/auth"} {
		must(os.WriteFile(state+"/"+name, []byte("private"), 0600))
	}
	o := RunOptions{Dir: links + "/data"}
	_, err := o.sandboxArgs()
	must(err)
	for _, src := range []string{home, links + "/home", state, links + "/data/identity.json", state + "/runner.lock", state + "/turns", state + "/cli-home", state + "/cli-home/bad"} {
		for i := range 2 {
			cfg := o
			mount := []string{src + ":/data"}
			if i == 0 {
				cfg.SandboxRO = mount
			} else {
				cfg.SandboxRW = mount
			}
			if _, err := cfg.sandboxArgs(); err == nil {
				t.Errorf("accepted %s writable=%v", src, i == 1)
			}
		}
	}
	s := connection{client: &client{RunOptions: o}}
	for _, dir := range []string{home, links + "/data/turns"} {
		if err := s.bwrapTurn(&localTurn{dir: dir}, &model.TurnRequest{ThreadID: "worker", HubSock: t.TempDir() + "/hub"}); err == nil {
			t.Errorf("unsafe workspace %s", dir)
		}
	}
	o.SandboxRW = []string{state + "/cli-home/auth:/data"}
	if _, err := o.sandboxArgs(); err == nil {
		t.Fatal("writable state file accepted")
	}
	o.SandboxRW = nil
	t.Setenv("HOME", links+"/missing")
	if _, err := o.sandboxArgs(); err == nil {
		t.Fatal("unresolved HOME accepted")
	}
	t.Setenv("HOME", home)
	o.Dir = t.TempDir()
	must(os.Symlink(state+"/turns", o.Dir+"/cli-home"))
	if _, err := o.sandboxArgs(); err == nil {
		t.Fatal("aliased cli-home accepted")
	}
}

func TestSandboxReservedMounts(t *testing.T) {
	l, err := (&RunOptions{Dir: t.TempDir()}).sandboxPaths()
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	reject := func(spec string) {
		t.Helper()
		for _, rw := range []bool{false, true} {
			if err := l.addMount(spec, rw); err == nil {
				t.Errorf("accepted %q writable=%v", spec, rw)
			}
		}
	}
	for _, dst := range []string{"/", sandboxHome, "/run", sandboxRoot, "/run/other", "/a/../tmp", "relative", "/data:extra"} {
		reject(src + ":" + dst)
	}
	for _, root := range []string{"/tmp", "/proc", "/dev", sandboxWork, "/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/etc"} {
		reject(src + ":" + root)
		reject(src + ":" + root + "/subdir")
	}
	for _, c := range []string{"\x00", "\r", "\n", "\t", "\x1b", "\x7f", "\u0085"} {
		if c != "\x00" {
			if err := os.Mkdir(src+"/"+c, 0700); err != nil {
				t.Fatal(err)
			}
		}
		reject(src + "/" + c + ":/data")
		reject(src + ":/data" + c)
	}
}

func TestBwrapSessionMounts(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap unavailable")
	}
	s, _, turn := localFixture(t)
	s.Sandbox = "bwrap"
	s.Drivers = []model.BridgeDriverCapability{{Name: "agy"}, {Name: "codex"}, {Name: "claude"}, {Name: "pi"}}
	for _, dir := range []string{".codex", ".gemini", ".claude"} {
		path := filepath.Join(s.Dir, "cli-home", dir)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		spec := path + ":" + sandboxHome + "/" + dir
		if dir == ".claude" {
			s.SandboxRO = append(s.SandboxRO, spec)
		} else {
			s.SandboxRW = append(s.SandboxRW, spec)
		}
	}
	if err := s.initSandbox(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.caps = model.BridgeCapabilities{SupportsBwrapSandbox: true, Drivers: s.Drivers}
	turn.offer.Session = "resume"
	turn.offer.Attachments = nil
	for name, want := range map[string]string{"agy": "resume", "codex": "resume", "claude": "", "pi": ""} {
		turn.offer.Driver = name
		req, err := s.checkout(t.Context(), turn)
		if err != nil {
			t.Fatal(err)
		}
		req.HubSock = t.TempDir() + "/hub"
		if err = s.bwrapTurn(turn, &req); err != nil {
			t.Fatal(err)
		}
		if req.RemoteSessionID != want || req.Sandbox.PersistentSession != (want != "") {
			t.Errorf("%s got %q", name, req.RemoteSessionID)
		}
	}
}
