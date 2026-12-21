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
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

type localTurn struct {
	offer                   incoming
	files                   runner.Turn
	ctx                     context.Context
	cancel                  context.CancelFunc
	prepared                chan preparation
	publishing              chan publication
	started, exit, retained bool
	sent, ack, offset       int64
	beat                    time.Time
}
type preparation struct {
	req model.TurnRequest
	err error
}
type publication struct {
	snap Snapshot
	err  error
}

func (t *localTurn) close() {
	t.cancel()
	if t.started && !t.exit {
		_ = t.files.Stop("stop")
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
	f := t.offer
	req, err := s.checkout(t.ctx, f)
	t.prepared <- preparation{req, err}
}
func (s *connection) start(t *localTurn, req model.TurnRequest) error {
	// Short private socket path even when data-dir is long (Darwin sun_path).
	tmp, err := os.MkdirTemp("/tmp", "terrace-hub-")
	if err != nil {
		return err
	}
	req.HubSock = filepath.Join(tmp, "hub.sock")
	l, err := net.Listen("unix", req.HubSock)
	if err != nil {
		os.RemoveAll(tmp)
		return err
	}
	context.AfterFunc(t.ctx, func() { l.Close(); os.RemoveAll(tmp) })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go s.client.localHub(t, conn)
		}
	}()
	if t.ctx.Err() != nil {
		return t.ctx.Err()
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
		fmt.Fprintln(os.Stderr, "Bridge turn", id, err)
		t.close()
		delete(s.turns, id)
		return s.send(message{"type": "turn.lost", "turn_id": id})
	}
	if !t.started {
		select {
		case p := <-t.prepared:
			if p.err != nil {
				// Fetches are read-only. An interrupted push is never retried.
				if errors.Is(p.err, context.Canceled) && t.ctx.Err() == nil {
					go s.prepare(t)
					return nil
				}
				return lost(p.err)
			}
			if err := s.start(t, p.req); err != nil {
				return lost(err)
			}
			return s.send(message{"type": "turn.started", "turn_id": id})
		default:
			if time.Since(t.beat) > 5*time.Second {
				t.beat = time.Now()
				return s.send(message{"type": "turn.preparing", "turn_id": id})
			}
			return nil
		}
	}
	if time.Since(t.beat) > 5*time.Second {
		if err := t.files.Touch(); err != nil {
			return lost(err)
		}
		t.beat = time.Now()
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
	if t.publishing == nil {
		t.publishing = make(chan publication, 1)
		go func() {
			snap, err := s.publish(t.ctx, t.offer)
			t.publishing <- publication{snap, err}
		}()
	}
	select {
	case p := <-t.publishing:
		if p.err != nil {
			return lost(p.err)
		}
		t.close()
		delete(s.turns, id)
		if err := s.send(message{"type": "turn.pushed", "turn_id": id, "head_sha": p.snap.Head, "dirty": p.snap.Dirty, "untracked": p.snap.Untracked, "git_op": p.snap.GitOp}); err != nil {
			return err
		}
		return s.send(message{"type": "turn.finished", "turn_id": id})
	default:
		return nil
	}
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
	var f Frame
	if json.NewDecoder(io.LimitReader(conn, MaxFrame)).Decode(&f) != nil || f.Token != t.offer.MCP || f.Tool == "" {
		return
	}
	seq, err := spoolSequence(t.files.SpoolPath())
	if err != nil {
		return
	}
	f.SpoolSeq, f.CallID = seq, randomSecret()
	call := localCall{t, f, make(chan any, 1)}
	gone := make(chan struct{})
	go func() { var b [1]byte; conn.Read(b[:]); close(gone) }()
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
	return s.send(message{"type": "mcp.call", "turn_id": call.turn.offer.TurnID, "call_id": f.CallID, "spool_seq": f.SpoolSeq, "tool": f.Tool, "args": f.Args, "token": f.Token})
}
