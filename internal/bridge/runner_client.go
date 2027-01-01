package bridge

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"golang.org/x/sys/unix"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

type RunOptions struct {
	Sandbox, BwrapBin        string
	SandboxRO, SandboxRW     []string
	Dir, Executable, Version string
	DefaultWorkdir           string
	Workspaces               map[string]string
	Drivers                  []model.BridgeDriverCapability
	MaxTurns                 int
	AllowUnrestricted        bool
}

type client struct {
	active atomic.Pointer[connection]
	Identity
	RunOptions
	endpoint
	caps         model.BridgeCapabilities
	manager      *runner.Manager
	turns        map[string]*localTurn
	calls        chan localCall
	offlineUntil time.Time // Cleared only after bridge.retain or grace expiry.
}
type message = map[string]any

// The session loop owns turn state. Supervisors, their spools and the local
// sockets outlive a connection. Only a retained turn may resume streaming.
func Run(ctx context.Context, id Identity, opts RunOptions) error {
	if id.Mode != "runner" {
		return errors.New("agent identities require a custom client")
	}
	if opts.MaxTurns < 1 {
		return errors.New("max-turns must be positive")
	}
	if err := opts.initSandbox(ctx); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(opts.Dir, "runner.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return errors.New("bridge already running")
	}
	ep, err := transport(id.Server, id.Public, PairOptions{})
	if err != nil {
		return err
	}
	defer ep.client.CloseIdleConnections()
	manager, err := runner.New(opts.Dir, opts.Executable, opts.Version, Lease)
	if err != nil {
		return err
	}
	c := &client{Identity: id, RunOptions: opts, endpoint: ep, manager: manager, turns: map[string]*localTurn{}, calls: make(chan localCall)}
	c.sweepSpools()
	c.caps = model.BridgeCapabilities{OS: runtime.GOOS, Arch: runtime.GOARCH, MaxConcurrentTurns: opts.MaxTurns, SupportsExecPolicy: true, SupportsTurnIdentity: true, SupportsCoordinator: true, SupportsBwrapSandbox: opts.Sandbox == "bwrap", SupportsLocalWorkspace: true, SupportsNativeSteer: true, Drivers: opts.Drivers}
	return c.run(ctx)
}

func (c *client) run(ctx context.Context) error {
	defer func() {
		for _, t := range c.turns {
			t.close()
		}
	}()
	var delay time.Duration
	for ctx.Err() == nil {
		connected, err := c.connect(ctx, delay)
		if ctx.Err() != nil {
			break
		}
		if terminal := terminalBridgeError(err); terminal != nil {
			return terminal
		}
		if c.offlineUntil.IsZero() && len(c.turns) > 0 {
			c.offlineUntil = time.Now().Add(TurnGrace)
		}
		if delay == 0 || connected {
			delay = time.Second
		} else {
			delay = min(10*time.Second, 2*delay)
		}
		fmt.Fprintln(os.Stderr, disconnectMessage(err, delay))
	}
	return nil
}

func terminalBridgeError(err error) error {
	switch websocket.CloseStatus(err) {
	case 4001:
		return errWire
	case 4009:
		return errors.New("duplicate bridge identity (clone trap): pair this device separately")
	case 1008:
		return errors.New("bridge revoked or identity rejected")
	}
	if errors.Is(err, errPin) || errors.Is(err, errWire) || errors.Is(err, errDenied) {
		return err
	}
	return nil
}

// Transport errors can contain URLs, credentials and arbitrary peer text.
// Log only locally defined categories and numeric websocket close codes.
func disconnectMessage(err error, delay time.Duration) string {
	reason := "transport error"
	var netErr net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		reason = "timeout"
	case websocket.CloseStatus(err) != -1:
		reason = fmt.Sprintf("websocket close %d", websocket.CloseStatus(err))
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		reason = "connection closed"
	case errors.Is(err, unix.ECONNREFUSED):
		reason = "connection refused"
	case errors.Is(err, unix.ECONNRESET):
		reason = "connection reset"
	}
	return fmt.Sprintf("%s Bridge disconnected (%s). Reconnecting in %s", time.Now().UTC().Format(time.RFC3339), reason, delay)
}

func (c *client) sweepSpools() {
	active := make(map[string]bool, len(c.turns))
	for id := range c.turns {
		active[id] = true
	}
	if err := c.sweepAttachments(active); err != nil {
		fmt.Fprintln(os.Stderr, "Sweep bridge attachments:", err)
	}
	if err := c.manager.Sweep(active, time.Now().Add(-runner.Retention)); err != nil {
		fmt.Fprintln(os.Stderr, "Sweep bridge turn spools:", err)
	}
}

// After a crash, the old supervisor may still hold its lease. Leave its
// attachments alone until both the supervisor and the CLI have exited.
func (c *client) sweepAttachments(active map[string]bool) error {
	if c.Dir == "" {
		return nil
	}
	root := c.attachmentDir("")
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid bridge attachments directory")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var result error
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || active[id] {
			continue
		}
		turn, err := c.manager.Turn(id)
		if err != nil {
			continue
		}
		alive, err := turn.Alive()
		if err == nil && !alive {
			alive, err = turn.AgentGroupAlive(model.DetachedAgentGroup{})
		}
		if err == nil && !alive {
			err = os.RemoveAll(c.attachmentDir(id))
		}
		result = errors.Join(result, err)
	}
	return result
}

func (c *client) finishTurn(id string) {
	c.turns[id].close()
	delete(c.turns, id)
	c.sweepSpools()
}

var errDenied = errors.New("bridge revoked or access denied")

type incoming struct {
	Type      string          `json:"type"`
	Code      string          `json:"code"`
	Wire      int             `json:"wire_version"`
	Nonce     string          `json:"server_nonce"`
	Signature string          `json:"server_sig"`
	Token     string          `json:"session_token"`
	Epoch     int64           `json:"conn_epoch"`
	Retain    []string        `json:"turn_ids"`
	After     int64           `json:"after_seq"`
	Seq       int64           `json:"seq"`
	Call      string          `json:"call_id"`
	OK        bool            `json:"ok"`
	Result    json.RawMessage `json:"result"`
	Error     string          `json:"error"`
	model.BridgeControl
	Thread            string                 `json:"thread_id"`
	Project           string                 `json:"project_id"`
	Role              string                 `json:"role"`
	ChannelBound      bool                   `json:"channel_bound"`
	ForwardAsk        bool                   `json:"forward_ask"`
	SVPRead           bool                   `json:"svp_read"`
	SVPScheduled      bool                   `json:"svp_scheduled"`
	FederationTools   bool                   `json:"federation_tools"`
	ExplainWorker     bool                   `json:"explain_worker"`
	PinRuntime        bool                   `json:"pin_runtime"`
	Driver            string                 `json:"driver"`
	Model             string                 `json:"model"`
	Effort            string                 `json:"effort"`
	System            string                 `json:"system_context_template"`
	Context           string                 `json:"turn_context"`
	Session           string                 `json:"remote_session_id"`
	MCP               string                 `json:"mcp_token"`
	TurnIdentityToken string                 `json:"turn_identity_token,omitempty"`
	ExecPolicy        *model.ExecutionPolicy `json:"exec_policy,omitempty"`
	Unrestricted      bool                   `json:"unrestricted_mode"`
	AccessMode        string                 `json:"access_mode"`
	ExternalReadOnly  bool                   `json:"external_read_only"`
	Workspace         Workspace              `json:"workspace"`
	Attachments       []Attachment           `json:"attachments"`
}
type connection struct {
	*client
	ws      *websocket.Conn
	welcome incoming
	ctx     context.Context
	pending map[string]localCall
	ready   bool
}

func (c *client) connect(parent context.Context, delay time.Duration) (bool, error) {
	live, stop := context.WithCancel(parent)
	defer stop()
	s := &connection{client: c, ctx: live, pending: map[string]localCall{}}
	err := s.waitForHandshake(delay)
	if s.ws != nil {
		defer s.ws.CloseNow()
	}
	if err != nil {
		return false, err
	}
	c.active.Store(s)
	defer c.active.Store(nil)
	err = s.serve(parent)
	return s.ready, err
}

func (s *connection) waitForHandshake(delay time.Duration) error {
	// Only the handshake runs concurrently. It gets a snapshot, never the
	// mutable turn map. Join it before touching the websocket or welcome.
	active := []Inventory{}
	for id, t := range s.turns {
		t.retained = false
		active = append(active, Inventory{TurnID: id, LastSeq: t.sent, LeaseHeld: !t.exit, HasExit: t.exit})
	}
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		if delay > 0 {
			select {
			case <-ctx.Done():
				done <- ctx.Err()
				return
			case <-time.After(delay):
			}
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		done <- s.handshake(ctx, active)
	}()
	tick := time.NewTicker(turnHeartbeat / 2)
	defer tick.Stop()
	var expiry <-chan time.Time
	if !s.offlineUntil.IsZero() {
		s.touchOffline()
		timer := time.NewTimer(time.Until(s.offlineUntil))
		defer timer.Stop()
		expiry = timer.C
	}
	for {
		select {
		case <-expiry:
			cancel() // Discard the stale inventory, even if the dial just succeeded.
			s.expireOffline()
		case <-tick.C:
			s.touchOffline()
		case err := <-done:
			// Always clean up expired turns, even when a terminal error wins.
			if (s.expireOffline() || ctx.Err() != nil) && terminalBridgeError(err) == nil {
				return context.DeadlineExceeded
			}
			return err
		}
	}
}

func (s *connection) handshake(ctx context.Context, active []Inventory) error {
	c := s.client
	ws, err := c.endpoint.dial(ctx)
	if err != nil {
		return err
	}
	s.ws = ws
	ws.SetReadLimit(MaxFrame)
	nonce := randomSecret()
	hello := message{"type": "bridge.hello", "wire_version": version, "mode": c.Mode, "bridge_id": c.ID, "client_version": c.Version, "instance_boot_id": c.Boot, "client_nonce": nonce, "capabilities": c.caps}
	if err = wsjson.Write(ctx, ws, hello); err != nil {
		return err
	}
	var challenge incoming
	if err = wsjson.Read(ctx, ws, &challenge); err != nil {
		return err
	}
	if challenge.Wire != version {
		return errWire
	}
	transcript := fmt.Sprintf("terrace-bridge-v1\n%s\n%s\n%s\n%d", c.ID, nonce, challenge.Nonce, version)
	if challenge.Type != "bridge.challenge" || !verify(c.Public, challenge.Signature, transcript) {
		return errPin
	}
	if err = wsjson.Write(ctx, ws, message{"type": "bridge.auth", "client_sig": b64.EncodeToString(ed25519.Sign(c.Private, []byte(transcript)))}); err != nil {
		return err
	}
	if err = wsjson.Read(ctx, ws, &s.welcome); err != nil {
		return err
	}
	if s.welcome.Type != "bridge.welcome" || s.welcome.Token == "" {
		return errDenied
	}
	return wsjson.Write(ctx, ws, message{"type": "bridge.inventory", "active_turns": active})
}

func (s *connection) send(v message) error {
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	return wsjson.Write(ctx, s.ws, v)
}
func (s *connection) serve(parent context.Context) error {
	frames := make(chan incoming)
	failure := make(chan error, 1)
	go func() {
		for {
			var f incoming
			ctx, cancel := context.WithTimeout(s.ctx, ReadTimeout)
			err := wsjson.Read(ctx, s.ws, &f)
			cancel()
			if err != nil {
				failure <- err
				return
			}
			select {
			case frames <- f:
			case <-s.ctx.Done():
				return
			}
		}
	}()
	defer func() {
		for _, call := range s.pending {
			call.respond(message{"error": "bridge disconnected during call"})
		}
	}()
	var calls <-chan localCall
	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case err := <-failure:
			return err
		case f := <-frames:
			if s.expireOffline() {
				return context.DeadlineExceeded
			}
			if err := s.handle(parent, f); err != nil {
				return err
			}
			if f.Type == "bridge.retain" {
				calls = s.calls
			}
		case call := <-calls:
			if err := s.relay(call); err != nil {
				return err
			}
		case <-tick.C:
			if s.expireOffline() {
				return context.DeadlineExceeded
			}
			s.touchOffline()
			for _, t := range s.turns {
				if t.retained {
					if err := s.advance(t); err != nil {
						return err
					}
				}
			}
		}
	}
}

func (f *incoming) normalizeRuntime(caps model.BridgeCapabilities) bool {
	name, effort, ok := caps.Runtime(f.Driver, f.Model, f.Effort)
	if ok {
		f.Model, f.Effort = name, effort
	}
	return ok
}

// Keep the offer canonical. The run-turn child has no cached agy catalog,
// so pass it the exact model ID from the runner's advertised capabilities.
func (s *connection) resolveAgyModel(req *model.TurnRequest) {
	if req.Model == "" {
		return
	}
	for _, d := range s.caps.Drivers {
		if d.Name != "agy" || !d.LoggedIn {
			continue
		}
		if variant := d.EffortModels[req.Model][req.Effort]; variant != "" {
			req.Model, req.Effort = variant, ""
		} else if !slices.Contains(d.Models, req.Model) && !s.caps.Supports("agy", req.Model, req.Effort) {
			return
		}
		req.AgyCatalogModel = req.Model
		return
	}
}

func (s *connection) handle(parent context.Context, f incoming) error {
	t := s.turns[f.TurnID]
	switch f.Type {
	case "bridge.ping":
		return s.send(message{"type": "bridge.pong", "conn_epoch": s.welcome.Epoch})
	case "bridge.resume":
		if t == nil || f.After < 0 || f.After > t.sent {
			return errors.New("invalid bridge resume")
		}
		t.exit = t.exit && f.After == t.sent
		t.ack, t.sent, t.offset = f.After, f.After, 0
	case "bridge.retain":
		s.ready = true
		s.offlineUntil = time.Time{}
		for id, t := range s.turns {
			if !slices.Contains(f.Retain, id) {
				s.finishTurn(id)
			} else {
				t.retained = true
			}
		}
	case "turn.offer":
		if f.Role == "" {
			f.Role = "worker"
		}
		files, err := s.manager.Turn(f.TurnID)
		reason := ""
		switch {
		case err != nil || t != nil || !component.MatchString(f.Thread) || (f.Role != "worker" && f.Role != "coordinator") || f.MCP == "" || !validWorkspace(f.Workspace):
			reason = "invalid turn offer"
		case f.ExecPolicy.NeedsTurnIdentity() != (f.TurnIdentityToken != ""):
			reason = "invalid turn identity offer"
		case f.ExecPolicy != nil && f.ExecPolicy.SandboxMode != "" && s.Sandbox != "bwrap":
			reason = "required sandbox unavailable"
		case f.ExplainWorker && !model.IsExplainWorker(f.Thread):
			reason = "invalid explain worker"
		case len(s.turns) >= s.MaxTurns:
			reason = "capacity reached"
		case !f.normalizeRuntime(s.caps):
			reason = "driver unavailable"
		case f.Unrestricted && !s.AllowUnrestricted:
			reason = "unrestricted mode disabled on runner"
		}
		for _, other := range s.turns {
			if other.offer.Thread == f.Thread {
				reason = "worker already running"
			}
		}
		if reason != "" {
			return s.send(message{"type": "turn.reject", "turn_id": f.TurnID, "reason": reason})
		}
		if err := s.send(message{"type": "turn.accept", "turn_id": f.TurnID}); err != nil {
			return err
		}
		ctx, stop := context.WithCancel(parent)
		t = &localTurn{
			offer: f, files: files, retained: true, ctx: ctx, cancel: stop,
			attachmentDir: s.attachmentDir(f.TurnID), prepared: make(chan preparation, 1),
		}
		s.turns[f.TurnID] = t
		s.prepare(t)
	case "turn.ack":
		if t != nil && f.Seq <= t.sent {
			t.ack = max(t.ack, f.Seq)
		}
	case "turn.control":
		accepted := t != nil && t.control(f.BridgeControl)
		return s.send(message{"type": "turn.control_ack", "turn_id": f.TurnID, "control_id": f.ID, "accepted": accepted})
	case "mcp.result":
		if call, ok := s.pending[f.Call]; ok {
			delete(s.pending, f.Call)
			if f.OK {
				call.respond(f.Result)
			} else {
				call.respond(message{"error": f.Error})
			}
		}
	case "bridge.error":
		if f.Code == "wire_version_mismatch" {
			return errWire
		}
		if t != nil {
			s.finishTurn(f.TurnID)
			return errors.New("server rejected turn frame")
		}
	}
	return nil
}

// Dial opens the pinned transport for a custom agent. The caller must
// complete the mutual challenge before sending the inventory.
func (i Identity) Dial(ctx context.Context) (*websocket.Conn, error) {
	ep, err := transport(i.Server, i.Public, PairOptions{})
	if err != nil {
		return nil, err
	}
	return ep.dial(ctx)
}
func (ep endpoint) dial(ctx context.Context) (*websocket.Conn, error) {
	ws, res, err := websocket.Dial(ctx, ep.url+"/bridge/v1/connect", &websocket.DialOptions{HTTPClient: ep.client, HTTPHeader: headers()})
	if err != nil {
		if res != nil {
			switch res.StatusCode {
			case http.StatusUpgradeRequired:
				return nil, errWire
			case 401, 403:
				return nil, errDenied
			}
		}
		return nil, err
	}
	return ws, nil
}
