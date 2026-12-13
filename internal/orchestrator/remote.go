package orchestrator

import (
	"context"
	"errors"

	"github.com/lyu-xg/terrace/internal/model"
)

type runnerStore interface {
	RunnerPlacement(string) (string, bool, error)
	PlaceRunner(thread, id, source string, ackUnsynced bool) error
}

func (o *Orchestrator) placement(id string) (string, bool, error) {
	if store, ok := o.store.(runnerStore); ok {
		return store.RunnerPlacement(id)
	}
	return "", false, nil
}

// Serialize changes of host with scheduling, land and cleanup. Switching
// hosts resets the CLI session in the placement transaction.
// With the listener off, a worker can still move back to Local.
func (o *Orchestrator) PlaceRunner(ctx context.Context, thread, id, source string, ackUnsynced bool) error {
	if o.remote == nil && id != "" {
		return errors.New("remote runners disabled")
	}
	_, _, release, err := o.reserveWorker(ctx, thread, false, false, true)
	if err != nil {
		return err
	}
	defer release()
	store, ok := o.store.(runnerStore)
	if !ok {
		return errors.New("runner registry unavailable")
	}
	return store.PlaceRunner(thread, id, source, ackUnsynced)
}

func (o *Orchestrator) startRemote(thread model.Thread, turn *activeTurn, request model.TurnRequest, stream *turnStream) error {
	d := turn.detached
	err := o.remote.Start(turn.ctx, o.shutdown, turn.input.runnerID, d.record.MessageID, thread, d.files, request, o.hub.DispatchRemote)
	if err != nil {
		return err
	}
	o.mu.Lock()
	d.started = true
	o.mu.Unlock()
	defer o.forgetReview(thread.ID)
	return o.tailDetached(thread, turn, stream)
}
