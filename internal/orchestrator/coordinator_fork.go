package orchestrator

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

var ErrInvalidForkSource = errors.New("only an active Coordinator can be forked")

type sessionForker interface {
	ForkSession(ctx context.Context, sessionID, workdir string, policy *model.ExecutionPolicy) (string, error)
}

func (o *Orchestrator) forkSourceLocked(id string) (*model.Thread, error) {
	t, err := o.requireThreadLocked(id)
	if err != nil {
		return nil, err
	}
	if o.driverDisabled(t.Driver) {
		return nil, ErrDriverUnavailable
	}
	if t.Role != "coordinator" || t.Status == "resolved" {
		return nil, ErrInvalidForkSource
	}
	_, err = o.availableProjectLocked(t.ProjectID)
	return t, err
}

func (o *Orchestrator) canForkNativeLocked(t *model.Thread) bool {
	s := o.threads[t.ID]
	return t.Driver == "codex" && t.RemoteSessionID != "" && t.Status != "running" &&
		(t.RuntimeNotice == nil || t.RuntimeNotice.Selected == nil) &&
		(s == nil || s.active == nil && s.settling == nil)
}

func (o *Orchestrator) nativeFork(ctx context.Context, source model.Thread, head string) *model.ForkSession {
	if o.drivers == nil {
		return nil
	}
	policy, err := o.threadExecutionPolicy(source)
	if err != nil || policy.RequiresBridge() {
		return nil
	}
	driver, err := o.drivers(source.Driver)
	forker, ok := driver.(sessionForker)
	if err != nil || !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, err := forker.ForkSession(ctx, source.RemoteSessionID, source.Workdir, policy)
	id = strings.TrimSpace(id)
	if err != nil || ctx.Err() != nil || id == "" || id == source.RemoteSessionID {
		return nil
	}
	return &model.ForkSession{ID: id, Head: head}
}

func (o *Orchestrator) ForkCoordinator(ctx context.Context, id, title, upTo string) (*model.Thread, int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	source, err := o.forkSourceLocked(id)
	if err != nil {
		return nil, 0, err
	}
	// A fork has no channel binding. Never copy a restricted transcript
	// into a peer that would lose its delivery's placement requirements.
	policy, err := o.threadExecutionPolicy(*source)
	if err != nil {
		return nil, 0, err
	}
	if policy.RequiresBridge() {
		project, err := o.availableProjectLocked(source.ProjectID)
		if err != nil {
			return nil, 0, err
		}
		if !project.ExecPolicy.RequiresBridge() || policy.RunnerBridge != project.ExecPolicy.RunnerBridge || policy.SandboxMode != project.ExecPolicy.SandboxMode {
			return nil, 0, ErrInvalidForkSource
		}
	}
	var native *model.ForkSession
	if !policy.RequiresBridge() && o.canForkNativeLocked(source) {
		head, settled, err := o.store.CoordinatorForkHead(id)
		if err != nil {
			return nil, 0, err
		}
		if settled && (upTo == "" || upTo == head) {
			// Never block other threads on the CLI. Revalidate both session and
			// lifecycle here. The transaction also compares the transcript head.
			before := *source
			o.mu.Unlock()
			native = o.nativeFork(ctx, before, head)
			o.mu.Lock()
			source, err = o.forkSourceLocked(id)
			if err != nil {
				return nil, 0, err
			}
			if current, e := o.threadExecutionPolicy(*source); e != nil || current.RequiresBridge() {
				return nil, 0, ErrInvalidForkSource
			}
			if !o.canForkNativeLocked(source) || source.RemoteSessionID != before.RemoteSessionID || source.UpdatedAt != before.UpdatedAt {
				native = nil
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	peer, count, err := o.store.ForkCoordinator(*source, title, upTo, native)
	if err == nil {
		o.bus.Publish("thread.created", map[string]any{"project_id": source.ProjectID, "thread": *peer})
	}
	return peer, count, err
}
