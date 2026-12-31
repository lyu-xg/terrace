package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

func (o *Orchestrator) BridgeJob(c *bridge.Session, id string) *bridge.Job {
	o.mu.Lock()
	defer o.mu.Unlock()
	bt := o.bridgeTurns[id]
	if bt == nil || bt.session != c || bt.turn.detached == nil || bt.turn.reason != "" {
		return nil
	}
	return bt.job
}

func (o *Orchestrator) BridgeDisconnected(c *bridge.Session) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, bt := range o.bridgeTurns {
		if bt.session != c {
			continue
		}
		if bt.turn.detached == nil {
			o.endBridgeLocked(bt, errors.New("connection closed"))
			continue
		}
		bt.session = nil
	}
}

func (o *Orchestrator) BridgeFrame(c *bridge.Session, f bridge.Frame) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	invalid := errors.New("invalid bridge turn")
	if o.closed || o.bridges.Session(c.ID) != c {
		return invalid
	}
	switch f.Type {
	case "bridge.inventory":
		inventory := map[string]bridge.Inventory{}
		for _, item := range f.Active {
			inventory[item.TurnID] = item
		}
		retain := []string{}
		for id, bt := range o.bridgeTurns {
			if bt.owner != c.ID {
				continue
			}
			if bt.turn.detached == nil {
				if bt.session != c {
					o.endBridgeLocked(bt, errors.New("connection replaced"))
				}
				continue
			}
			item, ok := inventory[id]
			seq := bt.turn.detached.record.Sequence
			if !ok || !item.LeaseHeld && !item.HasExit || item.LastSeq < seq || !time.Now().Before(bt.deadline) {
				o.endBridgeLocked(bt, errMissingExit)
				continue
			}
			bt.turn.replayThrough = item.LastSeq
			bt.session = c
			bt.renewLocked()
			retain = append(retain, id)
			c.Send(map[string]any{"type": "bridge.resume", "turn_id": id, "after_seq": seq})
			controls, err := o.bridgeDB.PendingBridgeControls(c.ID, id)
			if err != nil {
				return err
			}
			for _, ctl := range controls {
				if ctl.Kind == "steer" {
					s := bt.turn.detached.snapshot
					if ctl.QueueID != s.NativeID || bt.turn.reason != "" {
						continue
					}
					if _, err := o.pendingSteerInputLocked(bt.thread, bt.turn, ctl.QueueID); err != nil {
						if !s.SoftOnly {
							bt.state.steers = []string{ctl.QueueID}
							if err := o.cancelLocked(bt.state, "steer"); err != nil {
								return err
							}
						}
						continue
					}
				}
				sendControl(c, ctl)
			}
		}
		c.Send(map[string]any{"type": "bridge.retain", "turn_ids": retain})
		o.resumeBridgeWaitingLocked(c.ID)
		return nil
	case "bridge.pong":
		for _, bt := range o.bridgeTurns {
			if bt.session == c && bt.turn.detached != nil && time.Now().Before(bt.deadline) {
				bt.renewLocked()
			}
		}
		return nil
	case "mcp.cancel":
		for _, bt := range o.bridgeTurns {
			if bt.session == c && bt.calls[f.CallID] != nil {
				bt.calls[f.CallID]()
			}
		}
		return nil
	}
	bt := o.bridgeTurns[f.TurnID]
	if bt == nil || bt.session != c || bt.owner != c.ID {
		return invalid
	}
	d := bt.turn.detached
	if d == nil {
		if !bt.offered {
			return invalid
		}
		switch f.Type {
		case "turn.accept":
			err := o.acceptBridgeLocked(bt)
			if err != nil && bt.turn.detached == nil {
				o.endBridgeLocked(bt, err)
			}
			return err
		case "turn.reject":
			reason := c.TurnReason(f.Reason, bt.turn.token)
			o.endBridgeLocked(bt, errors.New("offer rejected: "+reason))
			return nil
		}
		return invalid
	}
	if !time.Now().Before(bt.deadline) {
		o.endBridgeLocked(bt, errMissingExit)
		return invalid
	}
	switch f.Type {
	case "turn.preparing", "turn.started":
		bt.renewLocked()
	case "turn.events":
		for _, r := range f.Records {
			if r.Seq <= d.record.Sequence {
				continue
			}
			if r.Seq != d.record.Sequence+1 || d.snapshot.BridgeExit != nil || !bridgeRecord(r, d.snapshot.NativeID) {
				return invalid
			}
			if err := o.checkpointDetachedLocked(bt.thread, bt.turn, r, 0); err != nil {
				return err
			}
			close(bt.advance)
			bt.advance = make(chan struct{})
		}
		bt.renewLocked()
		c.Send(map[string]any{"type": "turn.ack", "turn_id": bt.id, "seq": d.record.Sequence})
	case "turn.pushed":
		if bt.job == nil {
			return invalid
		}
		// v1.4.0 runners send this before turn.finished even in local mode.
	case "turn.finished":
		o.endBridgeLocked(bt, nil)
	case "turn.lost":
		cause := errMissingExit
		if reason := c.TurnReason(f.Reason, bt.turn.token); reason != "" {
			cause = fmt.Errorf("bridge turn failed: %s", reason)
		}
		o.endBridgeLocked(bt, cause)
	case "turn.control_ack":
		if !f.Accepted {
			pending, err := o.bridgeDB.PendingBridgeControls(c.ID, bt.id)
			if err != nil {
				return err
			}
			for _, ctl := range pending {
				if ctl.ID != f.ControlID || ctl.Kind != "steer" || ctl.QueueID != d.snapshot.NativeID {
					continue
				}
				bt.state.steers = []string{ctl.QueueID}
				if err := o.cancelLocked(bt.state, "steer"); err != nil {
					return err
				}
			}
		}
		if err := o.bridgeDB.AckBridgeControl(c.ID, bt.id, f.ControlID); err != nil {
			return err
		}
	case "mcp.call":
		if f.Token != bt.turn.token || f.CallID == "" || len(bt.calls) >= 32 || bt.calls[f.CallID] != nil || bt.turn.reason != "" {
			c.Send(map[string]any{"type": "mcp.result", "call_id": f.CallID, "ok": false, "error": "invalid bridge call"})
			return nil
		}
		bt.renewLocked()
		ctx, cancel := context.WithCancel(c.Context())
		bt.calls[f.CallID] = cancel
		go o.bridgeCall(ctx, c, bt, f)
	default:
		return invalid
	}
	return nil
}

func bridgeRecord(r runner.Record, nativeID string) bool {
	// Bridge v1.3 has no negotiated local deadline authority.
	if r.GuardTrip != nil || r.Exit != nil && r.Exit.GuardTrip != nil {
		return false
	}
	if r.Start != nil {
		return r.Seq == 1 && validRecord(r)
	}
	count := 0
	if r.Event != nil {
		count++
	}
	if r.Exit != nil {
		count++
	}
	if r.Steer != nil {
		if nativeID == "" || nativeID != r.Steer.ID {
			return false
		}
		count++
	}
	return count == 1
}
func sendControl(c *bridge.Session, ctl model.BridgeControl) {
	c.Send(struct {
		Type string `json:"type"`
		model.BridgeControl
	}{"turn.control", ctl})
}
func (o *Orchestrator) bridgeControlLocked(d *detachedTurn, kind, queue, prompt, reason string) error {
	ctl, err := o.bridgeDB.AddBridgeControl(model.BridgeControl{BridgeID: d.record.BridgeID, TurnID: d.record.MessageID, Kind: kind, QueueID: queue, Prompt: prompt, Reason: reason})
	if err == nil {
		if bt := o.bridgeTurns[ctl.TurnID]; bt != nil && bt.session != nil {
			sendControl(bt.session, ctl)
		}
	}
	return err
}
func (o *Orchestrator) bridgeCall(ctx context.Context, c *bridge.Session, bt *bridgeTurn, f bridge.Frame) {
	reply := map[string]any{"type": "mcp.result", "call_id": f.CallID, "ok": false, "error": "call canceled"}
	defer func() {
		o.mu.Lock()
		bt.calls[f.CallID]()
		delete(bt.calls, f.CallID)
		o.mu.Unlock()
		c.Send(reply)
	}()
	if f.Tool == "update_plan" {
		// Waiting for a spool checkpoint is bounded within this connection.
		const checkpointTimeout = 45 * time.Second
		timer := time.NewTimer(checkpointTimeout)
		defer timer.Stop()
		for {
			o.mu.Lock()
			ready, advance := bt.turn.detached.record.Sequence >= f.SpoolSeq, bt.advance
			o.mu.Unlock()
			if ready {
				break
			}
			select {
			case <-advance:
			case <-ctx.Done():
				return
			case <-timer.C:
				reply["error"] = "spool sequence not reached"
				return
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	if f.Tool == "project_library_promote_file" {
		if bt.mode != "runner" || bt.job == nil || f.EvidenceUploadID == "" {
			reply["error"] = "remote evidence requires a runner upload"
			return
		}
		name, data, err := bt.job.TakeEvidence(f.EvidenceUploadID)
		if err != nil {
			reply["error"] = err.Error()
			return
		}
		ctx = mcp.WithEvidence(ctx, name, data)
	}
	line, err := json.Marshal(map[string]any{"token": f.Token, "tool": f.Tool, "args": f.Args, "list_worker_drivers": f.ListWorkerDrivers, "local_only": f.LocalOnly})
	if err != nil {
		return
	}
	result := o.hub.DispatchForBridge(ctx, c.ID, line)
	if failure, ok := result.(map[string]string); ok && failure["error"] != "" {
		reply["error"] = failure["error"]
		return
	}
	delete(reply, "error")
	reply["ok"], reply["result"] = true, result
}
