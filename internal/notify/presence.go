package notify

import (
	"slices"
	"sync"
	"time"
)

// Presence tracks which signed-in users are at a Terrace tab right now. Each
// WebSocket reports its page's visibility, focus and time since the last
// input; a user is present while any of their tabs is visible, focused and
// used within AwayAfter. A tab that stops reporting counts as away, and so
// does a user with no tab: unknown presence must never silence a push.
type Presence struct {
	mu        sync.Mutex
	conns     map[string]presenceEntry
	awayAfter time.Duration
	staleness time.Duration
}

type presenceEntry struct {
	subject   string
	threadIDs []string
	visible   bool
	focused   bool
	lastInput time.Time
	updated   time.Time
}

// PresenceReport is one page's state as the browser sends it.
type PresenceReport struct {
	Visible bool  `json:"visible"`
	Focused bool  `json:"focused"`
	IdleMS  int64 `json:"idle_ms"`
	// Older clients omit this field. An empty array means no project thread is visible.
	ThreadIDs []string `json:"thread_ids,omitempty"`
}

const (
	defaultAwayAfter = 180 * time.Second
	// Pages report every 30 s while visible. Two missed reports mean the page
	// was suspended (a locked phone) or lost its connection.
	defaultStaleness = 75 * time.Second
)

func NewPresence() *Presence {
	return &Presence{conns: map[string]presenceEntry{}, awayAfter: defaultAwayAfter, staleness: defaultStaleness}
}

// Update records a report from one connection. The idle time is relative, so
// the browser's clock never matters.
func (p *Presence) Update(connID, subject string, report PresenceReport, now time.Time) {
	if subject == "" || connID == "" {
		return
	}
	idle := time.Duration(max(report.IdleMS, 0)) * time.Millisecond
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(now)
	p.conns[connID] = presenceEntry{
		subject: subject, visible: report.Visible, focused: report.Focused,
		threadIDs: slices.Clone(report.ThreadIDs), lastInput: now.Add(-idle), updated: now,
	}
}

// prune forgets connections that stopped reporting, so an entry whose Drop
// never came cannot outlive its staleness. The caller holds p.mu.
func (p *Presence) prune(now time.Time) {
	for id, entry := range p.conns {
		if now.Sub(entry.updated) >= p.staleness {
			delete(p.conns, id)
		}
	}
}

// Drop forgets a closed connection. The connection's reader calls it after
// its last Update.
func (p *Presence) Drop(connID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.conns, connID)
}

// Present reports whether the subject is using a Terrace tab.
func (p *Presence) Present(subject string, now time.Time) bool {
	return p.present(subject, nil, now)
}

// PresentInThread narrows presence to tabs showing the thread. Legacy tabs
// without a list of visible threads retain their account-wide behavior.
func (p *Presence) PresentInThread(subject, threadID string, now time.Time) bool {
	return p.present(subject, &threadID, now)
}

func (p *Presence) present(subject string, threadID *string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(now)
	for _, entry := range p.conns {
		if entry.subject != subject || !entry.visible || !entry.focused || now.Sub(entry.lastInput) >= p.awayAfter {
			continue
		}
		if threadID == nil || entry.threadIDs == nil || (*threadID != "" && slices.Contains(entry.threadIDs, *threadID)) {
			return true
		}
	}
	return false
}
