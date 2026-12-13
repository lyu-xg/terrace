package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
	"golang.org/x/sys/unix"
)

// Drivers lists the agent CLIs this runner can start.
func Drivers(cfg *config.Config) []string {
	var out []string
	for _, name := range []string{"claude", "codex"} {
		if cfg.IsDriverAvailable(name) {
			out = append(out, name)
		}
	}
	return out
}

func openClient(dir, version string, cfg *config.Config) (*client, error) {
	data, err := os.ReadFile(filepath.Join(dir, "master.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s is not paired yet. Run terrace runner --pair first, then create a code in the worker's Runner dialog", dir)
	} else if err != nil {
		return nil, err
	}
	var t ticket
	if json.Unmarshal(data, &t) != nil {
		return nil, errors.New("invalid runner configuration")
	}
	c, err := connect(dir, t)
	if err != nil {
		return nil, err
	}
	c.build, c.drivers = version, strings.Join(Drivers(cfg), ",")
	return c, nil
}

// Check makes one authenticated request without taking work. A probe does not
// mark the runner online.
func Check(ctx context.Context, dir, version string, cfg *config.Config) (Pairing, error) {
	c, err := openClient(dir, version, cfg)
	if err != nil {
		return Pairing{}, err
	}
	defer c.http.CloseIdleConnections()
	var h hello
	if err := c.post(ctx, "hello?probe=1", nil, &h); err != nil {
		return Pairing{Address: c.address}, explain(err, c.address, false)
	}
	return Pairing{c.address, h.Name, h.Build}, nil
}

// BuildWarning is shared by the pairing prompt, connection check and daemon.
func BuildWarning(server, local string) string {
	if server == "" || local == "" || server == "(devel)" && local == "(devel)" {
		return "Build information is incomplete. Verify that the runner and server use the same release or source revision."
	}
	if server != local {
		return fmt.Sprintf("This runner is %s but the server is %s. Install the same build on both.", local, server)
	}
	return ""
}

func Run(ctx context.Context, dir, version string, cfg *config.Config) error {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	c, err := openClient(dir, version, cfg)
	if err != nil {
		return err
	}
	defer c.http.CloseIdleConnections()
	if c.drivers == "" {
		slog.Warn("no Claude Code or Codex CLI found on PATH; turns will fail until one is installed")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return errors.New("runner already running")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	manager, err := runner.New(dir, exe, version, leaseTime)
	if err != nil {
		return err
	}
	if err := drainSupervisors(ctx, manager, dir); err != nil {
		return err
	}
	connected := false
	var h hello
	if err := c.post(ctx, "hello", nil, &h); err == nil {
		connected = true
		slog.Info("connected to Terrace, waiting for work", "server", c.address, "runner", h.Name)
		if warning := BuildWarning(h.Build, version); warning != "" {
			slog.Warn(warning)
		}
	} else if refused(err) {
		return explain(err, c.address, false)
	} else if ctx.Err() == nil {
		slog.Warn("cannot connect yet, retrying every few seconds", "reason", explain(err, c.address, false))
	}
	for ctx.Err() == nil {
		var o *offer
		err := c.post(ctx, "claim", nil, &o)
		switch {
		case ctx.Err() != nil:
		case refused(err):
			return explain(err, c.address, false)
		case err != nil && connected:
			connected = false
			slog.Warn("lost connection to Terrace, retrying", "reason", explain(err, c.address, false))
		case err == nil && !connected:
			connected = true
			slog.Info("connected to Terrace, waiting for work", "server", c.address)
		}
		if err == nil && o != nil {
			c.execute(ctx, manager, cfg, o)
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	return nil
}

// A daemon restart does not imply that the previous detached CLI stopped.
// Do not reuse its worktree until both the lease and guardians are gone.
func drainSupervisors(ctx context.Context, manager *runner.Manager, dir string) error {
	entries, err := os.ReadDir(filepath.Join(dir, "turns"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		turn, err := manager.Turn(entry.Name())
		if err != nil || !entry.IsDir() {
			continue
		}
		if err := waitSupervisor(ctx, turn); err != nil {
			return err
		}
	}
	return nil
}

func waitSupervisor(ctx context.Context, turn runner.Turn) error {
	for {
		alive, err := turn.Alive()
		if err != nil {
			return err
		}
		if !alive {
			active, err := turn.AgentGroupAlive(model.DetachedAgentGroup{})
			if err != nil || !active {
				return err
			}
		} else if err := turn.Stop("stop"); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (c *client) execute(parent context.Context, manager *runner.Manager, cfg *config.Config, o *offer) {
	files, err := manager.Turn(o.ID)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	fail := func(reason string) {
		_ = c.post(parent, o.ID+"/record", runner.Record{Seq: 1, Exit: &runner.Exit{Interrupted: true, Error: reason}}, nil)
	}
	req := &o.Request
	if !workerRequest(*req) || req.UnrestrictedMode || (o.Driver != "claude" && o.Driver != "codex") || !cfg.IsDriverAvailable(o.Driver) || !cfg.IsValidModelEffort(o.Driver, req.Model, req.Effort) {
		if (o.Driver == "claude" || o.Driver == "codex") && !cfg.IsDriverAvailable(o.Driver) {
			fail(o.Driver + " is not installed on this runner")
		} else {
			fail("unsupported driver, effort or permissions")
		}
		return
	}
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			var stop string
			if err := c.post(ctx, o.ID+"/heartbeat", nil, &stop); err != nil || stop != "" {
				cancel()
				return
			}
			_ = files.Touch()
		}
	}()
	root, err := c.checkout(ctx, o)
	if err != nil {
		if errors.Is(err, errRunnerFilters) {
			fail("Remote branch not synced: " + errRunnerFilters.Error())
			return
		}
		fail("Remote branch not synced: cannot fetch the pinned base or reuse this checkout. " + recovery(o))
		return
	}
	work, err := filepath.EvalSymlinks(filepath.Join(root, o.Subdir))
	realRoot, rootErr := filepath.EvalSymlinks(root)
	rel, relErr := filepath.Rel(realRoot, work)
	if err != nil || rootErr != nil || relErr != nil || !filepath.IsLocal(rel) {
		fail("invalid work directory")
		return
	}
	req.Workdir = work
	req.Runner = &model.RunnerPaths{DataDir: c.dir, CheckoutRoot: realRoot}
	req.CtxDir = filepath.Join(c.dir, "ctx", req.ThreadID)
	req.ExtraDirs = nil
	req.MCPBridgeCmd = nil
	socketDir, err := os.MkdirTemp(c.dir, "hub-")
	if err != nil {
		fail("cannot create hub directory")
		return
	}
	defer os.RemoveAll(socketDir)
	req.HubSock = filepath.Join(socketDir, mcp.RunnerHubSocket)
	// A resumed Codex turn can trim the tail of a long project context.
	req.SystemContext = runnerGuidance + "\n\n" + strings.NewReplacer(RootMarker, realRoot, WorkMarker, work).Replace(req.SystemContext)
	listener, err := net.Listen("unix", req.HubSock)
	if err != nil {
		fail("cannot listen on runner hub socket")
		return
	}
	defer listener.Close()
	submit := &submission{client: c, offer: o, root: realRoot, head: o.Base, files: files}
	hubCtx, stopHub := context.WithCancel(ctx)
	defer stopHub()
	go c.relayHub(hubCtx, listener, submit)
	var stop string
	if err := c.post(ctx, o.ID+"/heartbeat", nil, &stop); err != nil || stop != "" {
		fail("lease lost before launch")
		return
	}
	if _, err = manager.Start(files, o.Driver, *req); err != nil {
		fail("cannot start supervisor")
		return
	}
	exit, err := c.stream(ctx, o.ID, files)
	stopHub()
	_ = listener.Close()
	// Drain a submit already in progress before inspecting or reusing HEAD.
	submit.mu.Lock()
	defer submit.mu.Unlock()
	if err != nil {
		cancel()
		_ = waitSupervisor(parent, files)
		// If the network is down, the lease deadline still fences this turn.
		_ = c.post(parent, o.ID+"/lost", nil, nil)
		return
	}
	if exit.Exit.Error != "" || exit.Exit.Interrupted {
		exit.Exit.Error = strings.TrimSpace(exit.Exit.Error + "\nRemote branch not synced: turn did not complete successfully. " + recovery(o))
	} else if !submit.paired() {
		exit.Exit.Error = "Remote branch not synced: checkout metadata changed. " + recovery(o)
	} else if _, err := submit.cleanHead(ctx); errors.Is(err, errRunnerFilters) {
		exit.Exit.Error = "Remote branch not synced: " + errRunnerFilters.Error()
	} else if err != nil {
		exit.Exit.Error = "Remote branch not synced: uncommitted changes or wrong branch. " + recovery(o)
	} else if err := c.push(ctx, o, root); err != nil {
		exit.Exit.Error = "Remote branch not synced: push or fast-forward failed. " + recovery(o)
	}
	_ = c.post(ctx, o.ID+"/record", exit, nil)
}

// Drain complete lines only. A released supervisor lease requires a final
// read because the writer can exit between EOF and Alive.
func (c *client) stream(ctx context.Context, id string, files runner.Turn) (runner.Record, error) {
	var rec runner.Record
	f, err := os.Open(files.SpoolPath())
	if err != nil {
		return rec, err
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	var partial []byte
	var dead, done, failed bool
	for {
		line, err := reader.ReadBytes('\n')
		partial = append(partial, line...)
		if err == nil {
			rec = runner.Record{}
			if err = json.Unmarshal(partial, &rec); err != nil {
				return rec, err
			}
			partial = nil
			if rec.Exit != nil {
				// A driver may report an error event and still return nil to
				// the supervisor. A clean local commit alone cannot prove success.
				if (!done || failed) && rec.Exit.Error == "" {
					rec.Exit.Error = "Missing successful driver completion."
				}
				return rec, nil
			}
			if rec.Event != nil {
				done = done || rec.Event.Type == "done"
				failed = failed || rec.Event.Type == "error"
			}
			if err = c.post(ctx, id+"/record", rec, nil); err != nil {
				return rec, err
			}
			continue
		}
		if !errors.Is(err, io.EOF) || dead {
			return rec, err
		}
		alive, err := files.Alive()
		if err != nil {
			return rec, err
		}
		if !alive {
			dead = true
			continue
		}
		select {
		case <-ctx.Done():
			return rec, ctx.Err()
		case <-time.After(runner.PollInterval):
		}
	}
}

func (c *client) relayHub(ctx context.Context, l net.Listener, submit *submission) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
			scanner := bufio.NewScanner(conn)
			scanner.Buffer(nil, 4<<20)
			if !scanner.Scan() {
				return
			}
			var call struct {
				Token, Tool string
				Args        json.RawMessage
			}
			if json.Unmarshal(scanner.Bytes(), &call) != nil {
				return
			}
			if call.Tool == mcp.SubmitWorktree {
				_ = json.NewEncoder(conn).Encode(submit.call(ctx, call.Token, call.Args))
				return
			}
			var reply json.RawMessage
			if err := c.post(ctx, submit.offer.ID+"/mcp", json.RawMessage(scanner.Bytes()), &reply); err != nil {
				return
			}
			_ = json.NewEncoder(conn).Encode(reply)
		}()
	}
}
