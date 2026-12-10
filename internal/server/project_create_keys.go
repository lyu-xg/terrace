package server

import (
	"net/http"
	"sync"
	"time"
)

// projectCreateKeyTTL is how long a finished create answers repeats of its
// Idempotency-Key. It covers a double click and a client retry after a lost
// response; keys live in memory and do not survive a restart.
const projectCreateKeyTTL = 10 * time.Minute

const maxIdempotencyKeyLen = 128

// projectCreateKeys makes POST /api/projects idempotent per Idempotency-Key.
// The first request with a key creates the project. A repeat waits for it and
// returns the same project instead of creating another.
type projectCreateKeys struct {
	mu      sync.Mutex
	entries map[string]*projectCreateClaim
}

type projectCreateClaim struct {
	done chan struct{}
	// projectID and expires are written before done closes. An empty
	// projectID after done means the create failed and the key was released.
	projectID string
	expires   time.Time
}

// claim returns the claim for key and whether the caller owns it. The owner
// must call finish; anyone else waits on done.
func (k *projectCreateKeys) claim(key string, now time.Time) (*projectCreateClaim, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for id, c := range k.entries {
		if !c.expires.IsZero() && now.After(c.expires) {
			delete(k.entries, id)
		}
	}
	if c, ok := k.entries[key]; ok {
		return c, false
	}
	if k.entries == nil {
		k.entries = map[string]*projectCreateClaim{}
	}
	c := &projectCreateClaim{done: make(chan struct{})}
	k.entries[key] = c
	return c, true
}

// finish records the created project, or releases the key when projectID is
// empty so that a retry runs the create again.
func (k *projectCreateKeys) finish(key string, c *projectCreateClaim, projectID string, now time.Time) {
	k.mu.Lock()
	if projectID == "" {
		k.release(key, c)
	} else {
		c.projectID, c.expires = projectID, now.Add(projectCreateKeyTTL)
	}
	k.mu.Unlock()
	close(c.done)
}

// forget drops a finished claim whose project has since been deleted.
func (k *projectCreateKeys) forget(key string, c *projectCreateClaim) {
	k.mu.Lock()
	k.release(key, c)
	k.mu.Unlock()
}

func (k *projectCreateKeys) release(key string, c *projectCreateClaim) {
	if k.entries[key] == c {
		delete(k.entries, key)
	}
}

// projectCreateKey reads the optional Idempotency-Key header and scopes it to
// the signed-in user.
func (s *Server) projectCreateKey(r *http.Request) (string, error) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return "", nil
	}
	if len(key) > maxIdempotencyKeyLen {
		return "", badRequest("Idempotency-Key must be 1 to 128 visible ASCII characters")
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return "", badRequest("Idempotency-Key must be 1 to 128 visible ASCII characters")
		}
	}
	_, sub := s.auth.identity(r)
	return sub + "\x00" + key, nil
}
