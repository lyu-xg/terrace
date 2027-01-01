package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func (o *Orchestrator) askUser(ctx context.Context, id mcp.Identity, args map[string]any) (any, error) {
	var input struct {
		Question      string               `json:"question"`
		Options       []model.ChoiceOption `json:"options"`
		AllowOther    bool                 `json:"allow_other"`
		AllowMultiple bool                 `json:"allow_multiple"`
	}
	input.AllowOther = true
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return nil, fmt.Errorf("%w: %v", model.ErrInvalidChoice, err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.closed {
		return nil, ErrClosed
	}
	t, err := o.requireThreadLocked(id.ThreadID)
	if err != nil {
		return nil, err
	}
	state := o.threads[t.ID]
	if id.Role != "coordinator" || t.Role != id.Role || t.ProjectID != id.ProjectID || state == nil || state.active == nil || state.settling != nil {
		return nil, model.ErrRequestUnavailable
	}
	turn := state.active
	if turn.live == nil || turn.finished || turn.reason != "" || turn.input.peer != nil || turn.input.cause.IsExternal() || turn.input.scheduledKind() == model.ScheduledBrief {
		return nil, model.ErrRequestUnavailable
	}
	fresh, err := o.store.CreateChoiceRequest(model.ThreadRequest{
		ProjectID: t.ProjectID, ThreadID: t.ID, SourceMessageID: turn.live.ID, Question: input.Question,
		Choice: &model.ChoicePrompt{Options: input.Options, AllowMultiple: input.AllowMultiple, AllowOther: input.AllowOther},
	})
	if err != nil {
		return nil, err
	}
	turn.signal = "needs_user"
	req := fresh.PendingRequest
	if old := t.PendingRequest; old != nil && old.ID != req.ID {
		o.publishDismissedChoice(old, "Replaced by a newer request")
	}
	o.publishChoice(req)
	o.publishThreadWithRunningStateLocked(fresh)
	return map[string]any{"status": "pending", "request_id": req.ID, "choice": req.Choice,
		"instruction": "End this turn briefly without repeating the options. Wait for the user's selection or reply."}, nil
}

func (o *Orchestrator) publishChoice(req *model.ThreadRequest) {
	o.bus.Publish("choice.updated", map[string]any{"project_id": req.ProjectID, "thread_id": req.ThreadID, "request": req})
}

func (o *Orchestrator) publishDismissedChoice(req *model.ThreadRequest, summary string) {
	if req == nil || req.Choice == nil {
		return
	}
	closed := *req
	closed.Status, closed.ResolutionSummary = "dismissed", summary
	o.publishChoice(&closed)
}

func (o *Orchestrator) AnswerChoice(ctx context.Context, threadID, requestID string, a model.ChoiceAnswer) (*model.ThreadRequest, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.closed {
		return nil, ErrClosed
	}
	t, err := o.requireThreadLocked(threadID)
	if err != nil {
		return nil, err
	}
	if state := o.threads[threadID]; state != nil && state.settling != nil {
		return nil, ErrOpenRequest
	}
	req, queueID, err := o.store.AnswerChoiceRequest(threadID, requestID, a)
	if err != nil || queueID == "" {
		return req, err
	}
	state := o.stateLocked(threadID)
	defer o.pruneLocked(threadID, state)
	state.unpauseLocked()
	clearChoiceSignalLocked(state, req)
	t.PendingRequest = nil
	if t.Status == "waiting_user" {
		t.Status = "idle"
	}
	o.publishChoice(req)
	o.publishThreadWithRunningStateLocked(t)
	if state.active == nil && state.settling == nil {
		started, err := o.startNextLocked(t, state, nil)
		logTurnError(threadID, "resume after choice answer", err)
		if started {
			return req, nil
		}
	} else if steerWaitLocked(state) == nil && len(state.steers) == 0 && !state.paused {
		// Never jump an older input or wait for a previous steer. The answer is
		// already durable, so a failed attempt must not invite resubmission.
		item, err := o.store.PeekNextQueuedTurn(threadID)
		if err == nil && item != nil && item.ID == queueID && item.ChoiceRequestID == req.ID {
			var input turnInput
			input, err = o.queueInput([]model.QueuedTurn{*item})
			if err == nil {
				turn := state.active
				_, err = o.stageSteerLocked(ctx, t, state, item, input)
				// The synchronous split can move this card before the POST
				// returns. Don't mutate the already published choice event.
				if anchor := turn.requestAnchors[req.ID]; anchor != "" {
					moved := *req
					moved.SourceMessageID = anchor
					req = &moved
				}
				if err == nil {
					return req, nil
				}
			}
		}
		logTurnError(threadID, "steer choice answer", err)
	}
	o.publishQueueLocked(t)
	return req, nil
}

// Only the outbox needs a plain-text equivalent of the interactive card.
func channelChoiceReply(final string, req *model.ThreadRequest) string {
	var labels int
	for _, opt := range req.Choice.Options {
		if strings.Contains(final, opt.Label) {
			labels++
		}
	}
	if labels >= 2 {
		return final
	}
	var b strings.Builder
	if strings.TrimSpace(final) != "" {
		b.WriteString(final)
		b.WriteString("\n\n")
	}
	if !strings.Contains(final, req.Question) {
		b.WriteString(req.Question)
		b.WriteString("\n")
	}
	for i, opt := range req.Choice.Options {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%d. **%s**", i+1, opt.Label)
		if opt.Recommended {
			b.WriteString(" (Recommended)")
		}
		if opt.Description != "" {
			b.WriteString(" — ")
			b.WriteString(opt.Description)
		}
	}
	return b.String()
}
