package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/evidence"
)

type evidenceStage struct {
	mu           sync.Mutex
	dir          string
	names        map[string]string
	count, total int
}

type uploadReceipt struct {
	ID   string `json:"upload_id"`
	SHA  string `json:"sha256"`
	Size int    `json:"size_bytes"`
}

func (j *Job) initContext(ctx context.Context) {
	j.ctx, j.cancel = context.WithCancel(ctx)
	context.AfterFunc(j.ctx, j.evidence.clear)
}

func (j *Job) Close() {
	j.cancel()
	j.evidence.clear()
}

func (s *evidenceStage) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir != "" {
		os.RemoveAll(s.dir)
		s.dir = ""
		s.names = nil
	}
}

func validEvidenceName(name string) bool {
	return name != "" && name != "." && name != ".." && strings.TrimSpace(name) == name && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0 && !evidence.SensitiveName(name)
}

func (j *Job) uploadEvidence(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if j.ReadOnly {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.ContentLength > evidence.MaxBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	name := r.Header.Get("X-Terrace-Evidence-Name")
	digest, err := hex.DecodeString(r.Header.Get("X-Terrace-Evidence-SHA256"))
	if !validEvidenceName(name) || err != nil || len(digest) != sha256.Size {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// Reserve a slot before reading the body. Never hold the lock across network I/O.
	s := &j.evidence
	s.mu.Lock()
	if s.count >= 16 {
		s.mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	s.count++
	s.mu.Unlock()
	data, err := io.ReadAll(io.LimitReader(r.Body, evidence.MaxBytes+1))
	if len(data) > evidence.MaxBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil || len(data) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	if hash != hex.EncodeToString(digest) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	id := rand.Text()
	status := j.stageEvidence(ctx, id, name, data)
	if status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(uploadReceipt{id, hash, len(data)})
}

func (j *Job) stageEvidence(ctx context.Context, id, name string, data []byte) int {
	s := &j.evidence
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || j.ctx.Err() != nil {
		return http.StatusForbidden
	}
	if s.total+len(data) > 64<<20 {
		return http.StatusRequestEntityTooLarge
	}
	if s.dir == "" {
		dir, err := os.MkdirTemp("", "terrace-evidence-")
		if err != nil {
			return http.StatusInternalServerError
		}
		s.dir = dir
		s.names = map[string]string{}
	}
	if err := os.WriteFile(filepath.Join(s.dir, id), data, 0600); err != nil {
		return http.StatusInternalServerError
	}
	s.names[id] = name
	s.total += len(data)
	return http.StatusOK
}

// TakeEvidence consumes a server-generated handle exactly once, within this turn.
func (j *Job) TakeEvidence(id string) (string, []byte, error) {
	s := &j.evidence
	s.mu.Lock()
	defer s.mu.Unlock()
	name, ok := s.names[id]
	if !ok || j.ctx.Err() != nil || j.ReadOnly {
		return "", nil, errors.New("invalid or consumed evidence upload")
	}
	delete(s.names, id)
	path := filepath.Join(s.dir, id)
	data, err := os.ReadFile(path)
	if os.Remove(path) != nil || err != nil {
		return "", nil, errors.New("cannot consume evidence upload")
	}
	return name, data, nil
}
