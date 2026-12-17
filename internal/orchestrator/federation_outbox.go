package orchestrator

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

type federationSend func(context.Context, model.FederationPeer, model.FederationLink, model.FederationExchange) error

type federationService struct {
	store      federationStore
	instanceID string
	send       federationSend
	wake       chan struct{}
	cancel     context.CancelFunc
	done       chan struct{}
}

// StartFederation is called once during server construction, before any turns.
func (o *Orchestrator) StartFederation(store federationStore, id string, send federationSend) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &federationService{store: store, instanceID: id, send: send, wake: make(chan struct{}, 1), cancel: cancel, done: make(chan struct{})}
	o.federation = f
	go func() {
		defer close(f.done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			o.dispatchFederation(ctx)
			select {
			case <-ctx.Done():
				return
			case <-f.wake:
			case <-ticker.C:
			}
		}
	}()
}

func (o *Orchestrator) StopFederation(ctx context.Context) error {
	if f := o.federation; f != nil {
		f.cancel()
		return waitFor(ctx, f.done)
	}
	return nil
}

func (o *Orchestrator) wakeOutbox() {
	if f := o.federation; f != nil {
		select {
		case f.wake <- struct{}{}:
		default:
		}
	}
}

func (o *Orchestrator) dispatchFederation(ctx context.Context) {
	f := o.federation
	if ctx.Err() != nil {
		return
	}
	if err := f.store.ExpireFederationExchanges(); err != nil {
		logTurnError("", "expire federation drafts", err)
		return
	}
	due, err := f.store.ListDueFederationExchanges(time.Now(), 32)
	if err != nil {
		logTurnError("", "read federation outbox", err)
		return
	}
	for _, item := range due {
		if ctx.Err() != nil {
			return
		}
		o.sendFederation(ctx, item)
	}
}

func (o *Orchestrator) sendFederation(ctx context.Context, item model.FederationExchange) {
	f := o.federation
	l, p, err := f.store.FederationDelivery(item)
	if err != nil {
		return
	}
	e := &item
	if fmt.Sprintf("%x", sha256.Sum256([]byte(e.PayloadBody))) != e.PayloadSHA256 {
		logTurnError(l.ThreadID, "reject changed federation payload", f.store.UpdateFederationExchange(*e, "failed", e.Attempts, time.Time{}, "payload hash mismatch"))
		return
	}
	if err = f.send(ctx, *p, *l, *e); err != nil {
		if ctx.Err() != nil {
			return
		}
		if !federation.RetryableDelivery(err) {
			logTurnError(l.ThreadID, "record permanent federation delivery failure", f.store.UpdateFederationExchange(*e, "failed", e.Attempts+1, time.Time{}, "signed delivery rejected"))
			return
		}
		delays := [...]time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute}
		next := time.Now().Add(delays[min(e.Attempts, len(delays)-1)])
		logTurnError(l.ThreadID, "record federation retry", f.store.UpdateFederationExchange(*e, e.State, e.Attempts+1, next, "signed delivery not acknowledged"))
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	msg, err := f.store.AcknowledgeFederationMessage(*e)
	if err != nil {
		logTurnError(l.ThreadID, "record federation acknowledgement", err)
		return
	}
	o.publishPeerMessage(&model.Thread{ID: l.ThreadID, ProjectID: l.ProjectID}, *msg)
}
