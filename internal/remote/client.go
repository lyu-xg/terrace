package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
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

func Run(ctx context.Context, dir, version string, cfg *config.Config) error {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, "master.json"))
	if err != nil {
		return errors.New("pair this runner first")
	}
	var t ticket
	if json.Unmarshal(data, &t) != nil {
		return errors.New("invalid runner configuration")
	}
	c, err := connect(dir, t)
	if err != nil {
		return err
	}
	defer c.http.CloseIdleConnections()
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
	for ctx.Err() == nil {
		var o *offer
		err := c.post(ctx, "claim", nil, &o)
		if err != nil && ctx.Err() == nil {
			slog.Warn("runner disconnected, retrying")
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
		fail("unsupported driver, effort or permissions")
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
	} else if _, err := cleanHead(ctx, root, o.Branch); err != nil {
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
