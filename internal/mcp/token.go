package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/lyu-xg/terrace/internal/model"
	"sync"
)

// Identity binds a capability to one project's thread and its role.
type Identity struct {
	BridgeID  string
	ProjectID string
	ThreadID  string
	Role      string
}

// TokenRegistry holds the capabilities issued to active turns. Its zero value is ready to use.
type TokenRegistry struct {
	mu     sync.RWMutex
	tokens map[string]capability
}

type capability struct {
	identity Identity
	ctx      context.Context
	cancel   context.CancelFunc
}

func NewTokenRegistry() *TokenRegistry {
	return &TokenRegistry{}
}

func (r *TokenRegistry) Issue(projectID, threadID, role string) string {
	if role == "chat" || projectID == model.ChatProjectID {
		return ""
	}
	var secret [32]byte
	rand.Read(secret[:])
	token := hex.EncodeToString(secret[:])

	r.Restore(token, Identity{ProjectID: projectID, ThreadID: threadID, Role: role})
	return token
}

func (r *TokenRegistry) Restore(token string, identity Identity) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if identity.Role == "chat" || identity.ProjectID == model.ChatProjectID || token == "" {
		if prev, exists := r.tokens[token]; exists {
			prev.cancel()
			delete(r.tokens, token)
		}
		return
	}
	if r.tokens == nil {
		r.tokens = make(map[string]capability)
	}
	if prev, exists := r.tokens[token]; exists && prev.cancel != nil {
		prev.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.tokens[token] = capability{
		identity: identity, ctx: ctx, cancel: cancel,
	}
}

func (r *TokenRegistry) Lookup(token string) (Identity, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.tokens[token]
	return entry.identity, ok
}

// bind atomically resolves a token's identity and binds request to that
// capability's cancellation context so concurrent Restore/Revoke cannot split
// an old identity from its context.
func (r *TokenRegistry) bind(request context.Context, token, bridgeID string) (Identity, context.Context, context.CancelFunc, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.tokens[token]
	if !ok || entry.identity.BridgeID != bridgeID {
		return Identity{}, nil, nil, false
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if deadline, ok := request.Deadline(); ok {
		ctx, cancel = context.WithDeadline(entry.ctx, deadline)
	} else {
		ctx, cancel = context.WithCancel(entry.ctx)
	}
	stop := context.AfterFunc(request, cancel)
	return entry.identity, ctx, func() {
		stop()
		cancel()
	}, true
}

func (r *TokenRegistry) Revoke(token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.tokens[token]; ok {
		delete(r.tokens, token)
		entry.cancel()
	}
}

func (r *TokenRegistry) RevokeBridge(id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for token, entry := range r.tokens {
		if entry.identity.BridgeID == id {
			delete(r.tokens, token)
			entry.cancel()
		}
	}
}
