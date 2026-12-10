package server

import (
	"crypto/sha256"
	"hash"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	// projectCreateKeyTTL is how long a finished create answers repeats of
	// its Idempotency-Key. It covers a double click and a client retry after
	// a lost response; keys live in memory and do not survive a restart.
	projectCreateKeyTTL = 10 * time.Minute
	// maxProjectCreateKeys bounds the table. The oldest finished keys go
	// first; keys in flight are never evicted.
	maxProjectCreateKeys = 4096
	maxIdempotencyKeyLen = 128
	// statusClientClosedRequest answers a repeat whose client went away
	// while it waited. Nobody reads it; it keeps the log free of errors.
	statusClientClosedRequest = 499
)

var errIdempotencyKeyReused = conflict("This Idempotency-Key was already used with a different request body")

// projectCreateKeys makes POST /api/projects idempotent per Idempotency-Key.
// The first request with a key creates the project. A repeat with the same
// body waits for it and returns the same project instead of creating another.
type projectCreateKeys struct {
	mu      sync.Mutex
	entries map[string]*projectCreateClaim
}

type projectCreateClaim struct {
	done     chan struct{}
	bodyHash [sha256.Size]byte
	// projectID and expires are written before done closes. An empty
	// projectID after done means the create failed and the key was released.
	projectID string
	expires   time.Time
}

// claim returns the claim for key and whether the caller owns it. The owner
// must call finish; anyone else waits on done. A key held for another body is
// a conflict.
func (k *projectCreateKeys) claim(key string, bodyHash [sha256.Size]byte, now time.Time) (*projectCreateClaim, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for id, c := range k.entries {
		if !c.expires.IsZero() && now.After(c.expires) {
			delete(k.entries, id)
		}
	}
	if c, ok := k.entries[key]; ok {
		if c.bodyHash != bodyHash {
			return nil, false, errIdempotencyKeyReused
		}
		return c, false, nil
	}
	for len(k.entries) >= maxProjectCreateKeys {
		if !k.evictOldestFinished() {
			break
		}
	}
	if k.entries == nil {
		k.entries = map[string]*projectCreateClaim{}
	}
	c := &projectCreateClaim{done: make(chan struct{}), bodyHash: bodyHash}
	k.entries[key] = c
	return c, true, nil
}

func (k *projectCreateKeys) evictOldestFinished() bool {
	var oldestKey string
	var oldest *projectCreateClaim
	for id, c := range k.entries {
		if !c.expires.IsZero() && (oldest == nil || c.expires.Before(oldest.expires)) {
			oldestKey, oldest = id, c
		}
	}
	if oldest == nil {
		return false
	}
	delete(k.entries, oldestKey)
	return true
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

// projectCreateKey reads the optional Idempotency-Key header, scopes it to the
// signed-in user, and starts hashing the request body for the key's record.
func (s *Server) projectCreateKey(r *http.Request) (string, hash.Hash, error) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", nil, nil
	}
	if len(values) > 1 {
		return "", nil, badRequest("Send at most one Idempotency-Key header")
	}
	key := values[0]
	valid := key != "" && len(key) <= maxIdempotencyKeyLen
	for i := 0; valid && i < len(key); i++ {
		valid = key[i] >= 0x21 && key[i] <= 0x7e
	}
	if !valid {
		return "", nil, badRequest("Idempotency-Key must be 1 to 128 visible ASCII characters")
	}
	body := sha256.New()
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.TeeReader(r.Body, body), r.Body}
	_, sub := s.auth.identity(r)
	return sub + "\x00" + key, body, nil
}
