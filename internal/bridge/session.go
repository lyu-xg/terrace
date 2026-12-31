package bridge

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

const (
	Heartbeat   = 15 * time.Second
	ReadTimeout = 35 * time.Second // Detect a half-open socket before the connection lease expires.
	Lease       = 45 * time.Second // Connection ownership and local supervisor orphan protection.
	TurnGrace   = 10 * time.Minute // Accepted turns can survive multiple connection attempts.
	MaxFrame    = 20 << 20
)

type Inventory struct {
	TurnID    string `json:"turn_id"`
	LastSeq   int64  `json:"last_seq"`
	LeaseHeld bool   `json:"lease_held"`
	HasExit   bool   `json:"has_exit"`
}
type Frame struct {
	ListWorkerDrivers bool            `json:"list_worker_drivers,omitempty"`
	LocalOnly         bool            `json:"local_only,omitempty"`
	Type              string          `json:"type"`
	Epoch             int64           `json:"conn_epoch"`
	TurnID            string          `json:"turn_id"`
	Active            []Inventory     `json:"active_turns"`
	Records           []runner.Record `json:"records"`
	Reason            string          `json:"reason"`
	ControlID         string          `json:"control_id"`
	Accepted          bool            `json:"accepted"`
	CallID            string          `json:"call_id"`
	Token             string          `json:"token"`
	Tool              string          `json:"tool"`
	EvidenceUploadID  string          `json:"evidence_upload_id,omitempty"`
	Args              json.RawMessage `json:"args"`
	SpoolSeq          int64           `json:"spool_seq"`
}
type Session struct {
	ID, Mode    string
	Epoch       int64
	boot, token string
	ctx         context.Context
	cancel      context.CancelFunc
	conn        *websocket.Conn
	pong        time.Time
	ready       bool
	out         chan any
}

func (c *Session) Context() context.Context { return c.ctx }

// A slow client must never block the scheduler. Unacknowledged controls
// and committed sequences are replayed after reconnect.
func (c *Session) Send(v any) bool {
	select {
	case <-c.ctx.Done():
		return false
	case c.out <- v:
		return true
	default:
		c.cancel()
		return false
	}
}
func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	// Serialize admission with Close so no Add can race the final Wait.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	s.connects.Add(1)
	s.mu.Unlock()
	defer s.connects.Done()

	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(MaxFrame)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var h struct {
		Type    string                   `json:"type"`
		Wire    int                      `json:"wire_version"`
		ID      string                   `json:"bridge_id"`
		Version string                   `json:"client_version"`
		Mode    string                   `json:"mode"`
		Boot    string                   `json:"instance_boot_id"`
		Nonce   string                   `json:"client_nonce"`
		Caps    model.BridgeCapabilities `json:"capabilities"`
	}
	if wsjson.Read(ctx, ws, &h) != nil || h.Type != "bridge.hello" {
		return
	}
	if h.Wire != version {
		wsjson.Write(ctx, ws, map[string]any{"type": "bridge.error", "code": "wire_version_mismatch", "expected": version, "got": h.Wire})
		ws.Close(4001, "WireVersionMismatch")
		return
	}
	b, err := s.db.GetBridge(h.ID)
	if err != nil || b == nil || b.Status == "revoked" || b.Mode != h.Mode || h.Boot == "" || h.Nonce == "" || strings.ContainsAny(h.Nonce, "\r\n") {
		ws.Close(1008, "invalid identity")
		return
	}
	nonce := randomSecret()
	transcript := fmt.Sprintf("terrace-bridge-v1\n%s\n%s\n%s\n%d", h.ID, h.Nonce, nonce, version)
	sig := b64.EncodeToString(ed25519.Sign(s.key, []byte(transcript)))
	if wsjson.Write(ctx, ws, map[string]any{"type": "bridge.challenge", "wire_version": version, "server_nonce": nonce, "server_sig": sig}) != nil {
		return
	}
	var a struct {
		Type      string `json:"type"`
		Signature string `json:"client_sig"`
	}
	if wsjson.Read(ctx, ws, &a) != nil || a.Type != "bridge.auth" || !verify(b.PublicKeyB64, a.Signature, transcript) {
		ws.Close(1008, "invalid signature")
		return
	}
	live, stop := context.WithCancel(r.Context())
	defer stop()
	c := &Session{ID: h.ID, Mode: b.Mode, boot: h.Boot, token: randomSecret(), conn: ws, pong: time.Now(), ctx: live, cancel: stop, out: make(chan any, 128)}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	old := s.sessions[h.ID]
	if old != nil && old.ctx.Err() == nil && old.boot != c.boot && time.Since(old.pong) < Lease {
		s.db.BridgeError(h.ID, "duplicate concurrent connection rejected (clone trap)")
		s.mu.Unlock()
		s.hooks.BridgeUpdated(h.ID)
		ws.Close(4009, "DuplicateBridgeIdentity")
		return
	}
	c.Epoch, err = s.db.ConnectBridge(h.ID, h.Version, h.Caps)
	if err != nil {
		s.mu.Unlock()
		return
	}
	if old != nil {
		old.cancel()
	}
	s.sessions[h.ID] = c
	s.mu.Unlock()
	defer s.disconnect(c)
	context.AfterFunc(live, func() { ws.CloseNow() })
	if wsjson.Write(ctx, ws, map[string]any{"type": "bridge.welcome", "conn_epoch": c.Epoch, "session_token": c.token, "heartbeat_ms": Heartbeat.Milliseconds(), "lease_ttl_ms": Lease.Milliseconds(), "max_frame_bytes": MaxFrame}) != nil {
		return
	}
	var inventory Frame
	if wsjson.Read(ctx, ws, &inventory) != nil || inventory.Type != "bridge.inventory" {
		return
	}
	cancel()
	s.mu.Lock()
	c.pong = time.Now()
	c.ready = true
	s.mu.Unlock()
	go s.writer(c)
	if s.hooks.BridgeFrame(c, inventory) != nil {
		return
	}
	s.hooks.BridgeUpdated(h.ID)
	for {
		var f Frame
		if wsjson.Read(live, ws, &f) != nil || s.Session(c.ID) != c {
			return
		}
		switch f.Type {
		case "bridge.pong", "bridge.ping":
			if f.Epoch != c.Epoch {
				return
			}
			if f.Type == "bridge.ping" {
				c.Send(c.beat("bridge.pong"))
				continue
			}
			s.mu.Lock()
			c.pong = time.Now()
			s.mu.Unlock()
			if s.db.BridgeHeartbeat(c.ID, c.Epoch) != nil {
				return
			}
			if s.hooks.BridgeFrame(c, f) != nil {
				return
			}
		case "bridge.inventory":
			return
		default:
			if e := s.hooks.BridgeFrame(c, f); e != nil {
				c.Send(map[string]any{"type": "bridge.error", "code": "invalid_turn_frame", "turn_id": f.TurnID})
			}
		}
	}
}
func (s *Server) disconnect(c *Session) {
	c.cancel()
	s.mu.Lock()
	current := s.sessions[c.ID] == c
	if current {
		delete(s.sessions, c.ID)
		s.db.DisconnectBridge(c.ID, c.Epoch)
	}
	s.mu.Unlock()
	if current {
		s.hooks.BridgeDisconnected(c)
		s.hooks.BridgeUpdated(c.ID)
	}
}
func (c *Session) beat(kind string) any {
	return map[string]any{"type": kind, "conn_epoch": c.Epoch, "ts_ms": time.Now().UnixMilli()}
}
func (s *Server) writer(c *Session) {
	ticker := time.NewTicker(Heartbeat)
	defer ticker.Stop()
	defer c.cancel()
	for {
		var msg any
		select {
		case <-c.ctx.Done():
			return
		case msg = <-c.out:
		case <-ticker.C:
			if s.Session(c.ID) != c {
				return
			}
			msg = c.beat("bridge.ping")
		}
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		err := wsjson.Write(ctx, c.conn, msg)
		cancel()
		if err != nil {
			return
		}
	}
}
