package bridge

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/runner"
)

// A real websocket over net.Pipe keeps all reads, dials and timers inside
// the synctest clock, including the client's half-open read timeout.
type pipeUpgrade struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (w pipeUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

func reconnectClient(t *testing.T) (*client, *localTurn) {
	t.Helper()
	m, err := runner.New(t.TempDir(), "", "test", Lease)
	if err != nil {
		t.Fatal(err)
	}
	c := &client{manager: m, turns: map[string]*localTurn{}, endpoint: endpoint{url: "http://fixture", client: &http.Client{}}}
	return c, runningTurn(t, c)
}

func runningTurn(t *testing.T, c *client) *localTurn {
	t.Helper()
	turn := testLocalTurn(t, c.manager)
	turn.started, turn.retained = true, true
	if err := os.Mkdir(turn.files.ControlPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := turn.files.Touch(); err != nil {
		t.Fatal(err)
	}
	c.turns[turn.offer.TurnID] = turn
	return turn
}

func supervisorHeartbeat(t *testing.T, turn *localTurn) time.Time {
	t.Helper()
	info, err := os.Stat(filepath.Join(turn.files.ControlPath(), "heartbeat"))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

func TestBridgeReconnectRetainsSupervisor(t *testing.T) {
	if Heartbeat != 15*time.Second || ReadTimeout != 35*time.Second || Lease != 45*time.Second || TurnGrace != 10*time.Minute {
		t.Fatal("unexpected bridge timing contract")
	}
	synctest.Test(t, func(t *testing.T) {
		c, turn := reconnectClient(t)
		id := turn.offer.TurnID
		dropped := runningTurn(t, c)
		dropped.attachmentDir = t.TempDir()
		// The peer saw record 1. Record 2 was in flight and 3 was buffered.
		sent := `{"seq":1}
{"seq":2,"event":{"type":"text_delta","data":{"delta":"in flight"}}}
`
		spool := sent + `{"seq":3,"event":{"type":"text_delta","data":{"delta":"buffered"}}}
`
		turn.ack, turn.sent, turn.offset = 1, 2, int64(len(sent))
		if err := os.WriteFile(turn.files.SpoolPath(), []byte(spool), 0600); err != nil {
			t.Fatal(err)
		}
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		c.ID, c.Public, c.Private = "brg_test", b64.EncodeToString(pub), key
		peers := make(chan *websocket.Conn, 1)
		start := time.Now()
		var attempts []time.Duration
		c.endpoint.client.Transport = attachmentTransport(func(req *http.Request) (*http.Response, error) {
			attempts = append(attempts, time.Since(start))
			if len(attempts) <= 5 {
				return nil, errors.New("offline")
			}
			if time.Since(start) < 110*time.Second {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			local, remote := net.Pipe()
			w := pipeUpgrade{httptest.NewRecorder(), remote}
			peer, err := websocket.Accept(w, req, nil)
			if err != nil {
				return nil, err
			}
			peers <- peer
			resp := w.Result()
			resp.Body = local
			return resp, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.run(ctx) }()
		for range 11 {
			time.Sleep(10 * time.Second)
			synctest.Wait()
			if age := time.Since(supervisorHeartbeat(t, turn)); age < 0 || age >= Lease {
				t.Fatalf("heartbeat age %v after %v offline", age, time.Since(start))
			}
		}
		var peer *websocket.Conn
		select {
		case peer = <-peers:
		case <-time.After(20 * time.Second):
			t.Fatal("runner did not reconnect")
		}
		defer peer.CloseNow()
		read := func(v any) {
			t.Helper()
			if err := wsjson.Read(ctx, peer, v); err != nil {
				t.Fatal(err)
			}
		}
		send := func(v message) {
			t.Helper()
			if err := wsjson.Write(ctx, peer, v); err != nil {
				t.Fatal(err)
			}
		}
		var hello, auth message
		read(&hello)
		transcript := fmt.Sprintf("terrace-bridge-v1\n%s\n%s\nnonce\n1", c.ID, hello["client_nonce"])
		send(message{"type": "bridge.challenge", "wire_version": 1, "server_nonce": "nonce", "server_sig": b64.EncodeToString(ed25519.Sign(key, []byte(transcript)))})
		read(&auth)
		send(message{"type": "bridge.welcome", "session_token": "fixture"})
		var inventory Frame
		read(&inventory)
		if len(inventory.Active) != 2 ||
			!slices.Contains(inventory.Active, Inventory{TurnID: id, LastSeq: 2, LeaseHeld: true}) ||
			!slices.Contains(inventory.Active, Inventory{TurnID: dropped.offer.TurnID, LeaseHeld: true}) {
			t.Fatalf("lost turn in inventory: %+v", inventory)
		}
		send(message{"type": "bridge.resume", "turn_id": id, "after_seq": 1})
		send(message{"type": "bridge.retain", "turn_ids": []string{id}})
		var events Frame
		read(&events)
		synctest.Wait()
		if len(c.turns) != 1 || c.turns[id] != turn || dropped.ctx.Err() == nil || dropped.files.StopReason() != "stop" {
			t.Fatal("unretained supervisor was not stopped and removed")
		}
		if _, err := os.Stat(dropped.attachmentDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unretained attachments were not cleaned up: %v", err)
		}
		if events.Type != "turn.events" || events.TurnID != id || turn.ctx.Err() != nil || turn.files.StopReason() != "" {
			t.Fatal("turn did not resume cleanly")
		}
		if len(events.Records) != 2 {
			t.Fatalf("replayed %d records, want 2", len(events.Records))
		}
		for i, delta := range []string{"in flight", "buffered"} {
			r := events.Records[i]
			if r.Seq != int64(i+2) || r.Event == nil || r.Event.Type != "text_delta" || r.Event.Data["delta"] != delta {
				t.Fatalf("bad replay at index %d: %+v", i, r)
			}
		}
		// No ping or acknowledgement. ReadTimeout should trigger a fresh
		// offline interval before Lease, even with an unacknowledged batch.
		time.Sleep(ReadTimeout)
		synctest.Wait()
		if c.active.Load() != nil || turn.files.StopReason() != "" {
			t.Fatal("half-open socket did not enter a fresh grace period")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if time.Until(c.offlineUntil) < TurnGrace-time.Second {
			t.Fatal("reconnect did not reset the offline interval")
		}
		want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second, 25 * time.Second, 50 * time.Second, 75 * time.Second, 100 * time.Second, 125 * time.Second}
		if !slices.Equal(attempts, want) {
			t.Fatalf("dial times %v, want %v", attempts, want)
		}
	})
}

func TestBridgeHandshakeHeartbeatOutOfPhase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, turn := reconnectClient(t)
		c.offlineUntil = time.Now().Add(TurnGrace)
		// The next heartbeat falls due just after the handshake starts.
		if err := turn.touch(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(turnHeartbeat - time.Millisecond)
		c.endpoint.client.Transport = attachmentTransport(func(req *http.Request) (*http.Response, error) {
			time.Sleep(turnHeartbeat/2 + time.Millisecond)
			return nil, errDenied
		})
		s := &connection{client: c, ctx: t.Context()}
		if err := s.waitForHandshake(0); !errors.Is(err, errDenied) {
			t.Fatal(err)
		}
		if age := time.Since(supervisorHeartbeat(t, turn)); age < 0 || age >= turnHeartbeat {
			t.Fatalf("missed heartbeat during handshake: age %v", age)
		}
	})
}

func TestBridgeHandshakeErrorAtExpiry(t *testing.T) {
	for _, cause := range []error{
		errPin, errWire, errDenied,
		websocket.CloseError{Code: 4001}, websocket.CloseError{Code: 4009}, websocket.CloseError{Code: 1008},
		context.Canceled,
	} {
		t.Run(cause.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, turn := reconnectClient(t)
				c.offlineUntil = time.Now().Add(time.Second)
				c.endpoint.client.Transport = attachmentTransport(func(req *http.Request) (*http.Response, error) {
					<-req.Context().Done()
					return nil, cause
				})
				s := &connection{client: c, ctx: t.Context()}
				err := s.waitForHandshake(0)
				want := cause
				if cause == context.Canceled {
					want = context.DeadlineExceeded
				}
				if !errors.Is(err, want) {
					t.Fatalf("handshake returned %v, want %v", err, want)
				}
				if len(c.turns) != 0 || turn.ctx.Err() == nil || turn.files.StopReason() != "stop" {
					t.Fatal("grace expiry did not clean up the supervisor")
				}
			})
		})
	}
}

func TestBridgeReconnectExpiresDuringDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, turn := reconnectClient(t)
		second := testLocalTurn(t, c.manager)
		c.turns[second.offer.TurnID] = second
		attempts := 0
		c.endpoint.client.Transport = attachmentTransport(func(req *http.Request) (*http.Response, error) {
			attempts++
			if attempts <= 2 {
				return nil, errors.New("offline")
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.run(ctx) }()
		// The first failed dial establishes the disconnect time.
		time.Sleep(TurnGrace - time.Second)
		synctest.Wait()
		last := supervisorHeartbeat(t, turn)
		if time.Since(last) >= Lease || turn.files.StopReason() != "" {
			t.Fatal("supervisor expired early")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if turn.files.StopReason() != "stop" || turn.ctx.Err() == nil || second.ctx.Err() == nil {
			t.Fatal("active and preparing turns not cleaned up at grace expiry")
		}
		stopped := supervisorHeartbeat(t, turn)
		time.Sleep(2 * Lease)
		synctest.Wait()
		if !supervisorHeartbeat(t, turn).Equal(stopped) {
			t.Fatal("continued touching expired supervisor")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(c.turns) != 0 {
			t.Fatal("expired turns remain in inventory")
		}
	})
}

func TestBridgeDisconnectMessage(t *testing.T) {
	const secret = "token=sensitive\nBearer private"
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{fmt.Errorf("%s: %w", secret, context.DeadlineExceeded), "timeout"},
		{websocket.CloseError{Code: 1001, Reason: secret}, "websocket close 1001"},
		{errors.New(secret), "transport error"},
	} {
		line := disconnectMessage(tc.err, 10*time.Second)
		stamp, rest, _ := strings.Cut(line, " ")
		if _, err := time.Parse(time.RFC3339, stamp); err != nil || !strings.HasSuffix(stamp, "Z") || rest != "Bridge disconnected ("+tc.reason+"). Reconnecting in 10s" {
			t.Fatal("unexpected or unsafe disconnect log")
		}
	}
}
