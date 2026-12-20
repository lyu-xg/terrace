package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

type planStepPatch struct {
	ID     string  `json:"id"`
	Title  *string `json:"title"`
	Status *string `json:"status"`
	Note   *string `json:"note"`
}

func (o *Orchestrator) updateWorkerPlan(ctx context.Context, id mcp.Identity, args map[string]any) (map[string]any, error) {
	if id.Role != "worker" {
		return nil, errors.New("only workers can update their own plan")
	}
	input := struct {
		Mode  string          `json:"mode"`
		Steps []planStepPatch `json:"steps"`
	}{Mode: "replace"}
	if raw, supplied := args["mode"]; supplied {
		mode, _ := raw.(string)
		if mode != "replace" && mode != "patch" {
			return nil, errors.New("mode must be replace or patch")
		}
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return nil, fmt.Errorf("invalid plan update: %w", err)
	}
	if input.Steps == nil {
		return nil, errors.New("steps must be an array")
	}
	if len(input.Steps) > model.MaxPlanSteps {
		return nil, fmt.Errorf("a plan update can contain at most %d steps", model.MaxPlanSteps)
	}

	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := o.availableProjectLocked(id.ProjectID); err != nil {
		return nil, err
	}
	thread, err := o.store.GetThread(id.ThreadID)
	if err != nil {
		return nil, err
	}
	if thread == nil || thread.ProjectID != id.ProjectID || thread.Role != "worker" || thread.Status == "resolved" {
		return nil, errors.New("an open worker thread is required")
	}

	var turn *activeTurn
	if state := o.threads[thread.ID]; state != nil {
		turn = state.active
	}
	if turn != nil && turn.detached != nil && turn.detached.record.BridgeID == "" && turn.detached.started && !turn.explicitPlan {
		if err := o.catchUpDetachedPlanLocked(ctx, *thread, turn); err != nil {
			return nil, err
		}
		thread, err = o.store.GetThread(thread.ID)
		if err != nil {
			return nil, err
		}
		if thread == nil {
			return nil, ErrThreadNotFound
		}
	}
	steps, err := applyPlanUpdate(thread.Plan, input.Mode, input.Steps)
	if err != nil {
		return nil, err
	}
	plan, err := o.saveWorkerPlanLocked(thread, steps, turn)
	if err != nil {
		return nil, err
	}
	if turn != nil {
		turn.explicitPlan = true
	}
	return map[string]any{"ok": true, "plan": plan}, nil
}

func applyPlanUpdate(existing *model.ThreadPlan, mode string, patches []planStepPatch) ([]model.PlanStep, error) {
	steps := make([]model.PlanStep, 0, len(patches))
	switch mode {
	case "replace":
		for _, patch := range patches {
			step := model.PlanStep{ID: patch.ID}
			patch.apply(&step)
			steps = append(steps, step)
		}
	case "patch":
		if existing == nil {
			return nil, errors.New("publish a plan before patching it")
		}
		steps = append(steps, existing.Steps...)
		indices := make(map[string]int, len(steps))
		for i, step := range steps {
			indices[step.ID] = i
		}
		for _, patch := range patches {
			i, ok := indices[patch.ID]
			if !ok {
				return nil, fmt.Errorf("unknown or repeated step id %q in patch", patch.ID)
			}
			delete(indices, patch.ID)
			patch.apply(&steps[i])
		}
	default:
		return nil, errors.New("mode must be replace or patch")
	}
	return steps, nil
}

func (p planStepPatch) apply(step *model.PlanStep) {
	if p.Title != nil {
		step.Title = strings.TrimSpace(*p.Title)
	}
	if p.Status != nil {
		step.Status = *p.Status
	}
	if p.Note != nil {
		step.Note = strings.TrimSpace(*p.Note)
	}
}

func (o *Orchestrator) saveWorkerPlanLocked(thread *model.Thread, steps []model.PlanStep, explicit *activeTurn) (*model.ThreadPlan, error) {
	if err := model.ValidatePlan(steps); err != nil {
		return nil, err
	}
	var patch model.ThreadPatch
	if thread.Plan == nil || !slices.Equal(thread.Plan.Steps, steps) {
		patch.Plan = &model.ThreadPlan{Steps: steps}
	}
	var updated *model.Thread
	var err error
	if explicit != nil && explicit.detached != nil && !explicit.explicitPlan {
		snapshot := explicit.detached.snapshot
		snapshot.ExplicitPlan = true
		updated, err = o.updateDetachedThreadLocked(thread.ID, explicit, patch, snapshot)
	} else if patch.Plan != nil {
		updated, err = o.store.UpdateThread(thread.ID, patch)
	} else {
		return thread.Plan, nil
	}
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, ErrThreadNotFound
	}
	if patch.Plan != nil {
		o.publishWorkerPlan(updated, updated.Plan)
	}
	return updated.Plan, nil
}

func (o *Orchestrator) publishWorkerPlan(thread *model.Thread, plan *model.ThreadPlan) {
	o.bus.Publish("thread.plan", map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "plan": plan,
	})
}

func (o *Orchestrator) nativePlanSteps(thread model.Thread, turn *activeTurn, event model.DriverEvent) []model.PlanStep {
	if thread.Role != "worker" || turn.explicitPlan || turn.ctx.Err() != nil || turn.reason != "" {
		return nil
	}
	steps, err := decodeNativePlan(event.Data)
	logTurnError(thread.ID, "read native worker plan", err)
	if err != nil {
		return nil
	}
	return steps
}

func decodeNativePlan(data map[string]any) ([]model.PlanStep, error) {
	if message := eventString(data, "error"); message != "" {
		return nil, errors.New(message)
	}
	steps, ok := data["steps"].([]model.PlanStep)
	if !ok {
		items, ok := data["steps"].([]any)
		if !ok || len(items) > model.MaxPlanSteps {
			return nil, errors.New("invalid native plan snapshot")
		}
		// Plans can arrive directly from the normalizer or through a JSON event stream.
		encoded, err := json.Marshal(items)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(encoded, &steps); err != nil {
			return nil, err
		}
	}
	return steps, model.ValidatePlan(steps)
}

func (o *Orchestrator) saveNativePlanLocked(threadID string, stream *turnStream) {
	thread, err := o.store.GetThread(threadID)
	if err == nil && thread != nil && thread.Status != "resolved" {
		_, err = o.saveWorkerPlanLocked(thread, stream.pendingPlan, nil)
	}
	if err == nil {
		stream.pendingPlan = nil
	}
	logTurnError(threadID, "persist native worker plan", err)
}

type workerPlanProgress struct {
	Done        int                    `json:"done"`
	Total       int                    `json:"total"`
	CurrentStep *workerCurrentPlanStep `json:"current_step"`
}

type workerCurrentPlanStep struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Position int    `json:"position"`
}

func summarizeWorkerPlan(plan *model.ThreadPlan) *workerPlanProgress {
	if plan == nil || len(plan.Steps) == 0 {
		return nil
	}
	progress := &workerPlanProgress{Total: len(plan.Steps)}
	for i, step := range plan.Steps {
		switch step.Status {
		case "done":
			progress.Done++
		case "in_progress":
			progress.CurrentStep = &workerCurrentPlanStep{ID: step.ID, Title: step.Title, Position: i + 1}
		}
	}
	return progress
}
