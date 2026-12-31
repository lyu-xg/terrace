package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

const turnHeartbeat = 5 * time.Second

type localTurn struct {
	root, dir               string
	offer                   incoming
	files                   runner.Turn
	ctx                     context.Context
	cancel                  context.CancelFunc
	closeHub                func() error
	attachmentDir           string
	preparing               sync.WaitGroup
	prepared                chan preparation
	started, exit, retained bool
	sent, ack, offset       int64
	beat                    time.Time
}
type preparation struct {
	req model.TurnRequest
	err error
}

// The session loop owns both the map and each turn's heartbeat, including
// the gap between sending inventory and receiving the retain decision.
func (c *client) touchOffline() {
	if c.offlineUntil.IsZero() || !time.Now().Before(c.offlineUntil) {
		return
	}
	for _, t := range c.turns {
		if t.started && !t.exit && time.Since(t.beat) >= turnHeartbeat {
			if err := t.touch(); err != nil {
				fmt.Fprintln(os.Stderr, "Bridge supervisor heartbeat failed")
			}
		}
	}
}

func (c *client) expireOffline() bool {
	if c.offlineUntil.IsZero() || time.Now().Before(c.offlineUntil) {
		return false
	}
	for id, t := range c.turns {
		t.close()
		delete(c.turns, id)
	}
	c.offlineUntil = time.Time{}
	c.sweepSpools()
	return true
}

func (t *localTurn) touch() error {
	t.beat = time.Now()
	return t.files.Touch()
}

func (t *localTurn) close() {
	t.cancel()
	if t.started && !t.exit {
		_ = t.files.Stop("stop")
	}
	// Run may return immediately after this call on SIGTERM. Finish cleanup
	// here and wait for any in-flight attachment writer before removing files.
	if t.closeHub != nil {
		if err := t.closeHub(); err != nil {
			fmt.Fprintln(os.Stderr, "Close bridge hub:", err)
		}
		t.closeHub = nil
	}
	t.preparing.Wait()
	if t.attachmentDir != "" {
		if err := os.RemoveAll(t.attachmentDir); err != nil {
			fmt.Fprintln(os.Stderr, "Remove bridge attachments:", err)
		}
	}
}

func (t *localTurn) control(f model.BridgeControl) bool {
	if f.Kind == "stop" && !t.started {
		t.cancel()
		return true
	}
	if !t.started || t.exit {
		return false
	}
	switch f.Kind {
	case "stop":
		return t.files.Stop(f.Reason) == nil
	case "steer":
		return t.files.Steer(f.QueueID, f.Prompt) == nil
	case "forget_steer":
		return t.files.ForgetSteer(f.QueueID) == nil
	}
	return false
}

func (s *connection) prepare(t *localTurn) {
	t.preparing.Go(func() {
		req, err := s.checkout(t.ctx, t)
		t.prepared <- preparation{req, err}
	})
}

func (c *client) listenHub(t *localTurn) (string, error) {
	// Short private socket path even when data-dir is long (Darwin sun_path).
	tmp, err := os.MkdirTemp("/tmp", "terrace-hub-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(tmp, "hub.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	t.closeHub = func() error {
		return errors.Join(l.Close(), os.RemoveAll(tmp))
	}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go c.localHub(t, conn)
		}
	}()
	return path, nil
}

func (s *connection) start(t *localTurn, req model.TurnRequest) error {
	if t.ctx.Err() != nil {
		return t.ctx.Err()
	}
	var err error
	req.HubSock, err = s.listenHub(t)
	if err != nil {
		return err
	}
	if err = s.configureSandbox(t, &req); err != nil {
		return err
	}
	_, err = s.manager.Start(t.files, t.offer.Driver, req)
	t.started = err == nil
	return err
}

// Only newline-terminated records have been committed by the supervisor.
// On reconnect seek from the start and skip the server's durable prefix.
func (t *localTurn) batch() ([]runner.Record, error) {
	file, err := os.Open(t.files.SpoolPath())
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if _, err = file.Seek(t.offset, 0); err != nil {
		return nil, err
	}
	in := bufio.NewReader(file)
	var records []runner.Record
	for bytes := 0; bytes < 1<<20 && len(records) < 64; {
		line, e := in.ReadBytes('\n')
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		t.offset += int64(len(line))
		var r runner.Record
		if json.Unmarshal(line, &r) != nil {
			return nil, errors.New("corrupt bridge spool")
		}
		if r.Seq <= t.sent {
			continue
		}
		if r.Seq != t.sent+1 || len(line) > MaxFrame-4096 {
			return nil, errors.New("invalid bridge record")
		}
		if bytes+len(line) > MaxFrame-4096 {
			t.offset -= int64(len(line))
			break
		}
		records = append(records, r)
		t.sent, t.exit = r.Seq, r.Exit != nil
		bytes += len(line)
	}
	return records, nil
}

func (s *connection) advance(t *localTurn) error {
	id := t.offer.TurnID
	lost := func(err error) error {
		reason := turnReason(err.Error(), t.offer.TurnIdentityToken, t.offer.MCP, s.welcome.Token)
		fmt.Fprintln(os.Stderr, "Bridge turn", id, reason)
		s.finishTurn(id)
		return s.send(message{"type": "turn.lost", "turn_id": id, "reason": reason})
	}
	if !t.started {
		select {
		case p := <-t.prepared:
			if p.err != nil {
				// Retry interrupted attachment downloads on the new connection.
				if errors.Is(p.err, context.Canceled) && t.ctx.Err() == nil {
					s.prepare(t)
					return nil
				}
				return lost(p.err)
			}
			if err := s.start(t, p.req); err != nil {
				return lost(err)
			}
			return s.send(message{"type": "turn.started", "turn_id": id})
		default:
			if time.Since(t.beat) >= turnHeartbeat {
				t.beat = time.Now()
				return s.send(message{"type": "turn.preparing", "turn_id": id})
			}
			return nil
		}
	}
	if !t.exit && time.Since(t.beat) >= turnHeartbeat {
		if err := t.touch(); err != nil {
			return lost(err)
		}
	}
	if t.ack < t.sent {
		return nil
	}
	if !t.exit {
		alive, err := t.files.Alive()
		if err != nil {
			return lost(err)
		}
		records, err := t.batch()
		if err != nil {
			return lost(err)
		}
		if len(records) > 0 {
			return s.send(message{"type": "turn.events", "turn_id": id, "records": records})
		}
		if !alive && !t.exit {
			return lost(errors.New("supervisor exited without final record"))
		}
		if !t.exit {
			return nil
		}
	}
	s.finishTurn(id)
	return s.send(message{"type": "turn.finished", "turn_id": id})
}

type localCall struct {
	turn  *localTurn
	frame Frame
	reply chan any
}

func (call localCall) respond(v any) { call.reply <- v }

// Read the last complete record at the time of the call, even when the
// network sender is behind. update_plan fences on this exact sequence.
func spoolSequence(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	// Grow the read window geometrically for large buffered events.
	for size := int64(4096); size <= 4*MaxFrame; size *= 2 {
		buf := make([]byte, min(size, end))
		if _, err = f.ReadAt(buf, end-int64(len(buf))); err != nil {
			return 0, err
		}
		last := bytes.LastIndexByte(buf, '\n')
		if last < 0 {
			if size >= end {
				break
			}
			continue
		}
		start := bytes.LastIndexByte(buf[:last], '\n') + 1
		if start == 0 && size < end {
			continue
		}
		var r runner.Record
		if err = json.Unmarshal(buf[start:last], &r); err != nil {
			return 0, err
		}
		return r.Seq, nil
	}
	return 0, errors.New("no complete supervisor record")
}
func (c *client) localHub(t *localTurn, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(t.ctx, func() { conn.Close() })
	defer stop()
	// One newline-delimited request per connection. A JSON decoder may
	// leave the delimiter unread when the closing brace ends a refill.
	line, err := bufio.NewReader(io.LimitReader(conn, MaxFrame)).ReadBytes('\n')
	var f Frame
	if err != nil || json.Unmarshal(line, &f) != nil || f.Token != t.offer.MCP || f.Tool == "" && !f.ListWorkerDrivers {
		return
	}
	seq, err := spoolSequence(t.files.SpoolPath())
	if err != nil {
		return
	}
	f.EvidenceUploadID = ""
	if f.Tool == "project_library_promote_file" {
		f.EvidenceUploadID, err = c.uploadFile(t, f.Args)
		if err != nil {
			json.NewEncoder(conn).Encode(message{"error": err.Error()})
			return
		}
	}
	f.SpoolSeq, f.CallID = seq, randomSecret()
	call := localCall{t, f, make(chan any, 1)}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		var b [256]byte
		for {
			if _, err := conn.Read(b[:]); err != nil {
				return
			}
		}
	}()
	select {
	case <-gone:
		return
	case <-t.ctx.Done():
		return
	case c.calls <- call:
	}
	select {
	case reply := <-call.reply:
		json.NewEncoder(conn).Encode(reply)
	case <-gone:
		call.reply = nil
		select {
		case c.calls <- call:
		case <-t.ctx.Done():
		}
	case <-t.ctx.Done():
	}
}
func (s *connection) relay(call localCall) error {
	f := call.frame
	if call.reply == nil {
		if _, ok := s.pending[f.CallID]; ok {
			delete(s.pending, f.CallID)
			return s.send(message{"type": "mcp.cancel", "call_id": f.CallID, "turn_id": call.turn.offer.TurnID})
		}
		return nil
	}
	if !call.turn.retained || call.turn.ctx.Err() != nil {
		call.respond(message{"error": "bridge turn disconnected"})
		return nil
	}
	s.pending[f.CallID] = call
	frame := message{"type": "mcp.call", "turn_id": call.turn.offer.TurnID, "call_id": f.CallID, "spool_seq": f.SpoolSeq, "tool": f.Tool, "args": f.Args, "token": f.Token, "list_worker_drivers": f.ListWorkerDrivers, "local_only": f.LocalOnly}
	if f.EvidenceUploadID != "" {
		frame["evidence_upload_id"] = f.EvidenceUploadID
	}
	return s.send(frame)
}
