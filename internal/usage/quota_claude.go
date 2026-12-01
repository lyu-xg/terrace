package usage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const claudeQuotaFilename = "claude-quota.json"

var claudeWindows = []struct {
	name    string
	minutes int64
}{
	{"five_hour", 300},
	{"seven_day", 10080},
	{"seven_day_opus", 10080},
	{"seven_day_sonnet", 10080},
}

type claudeStreamWindow struct {
	Utilization *float64  `json:"utilization"`
	ResetsAt    int64     `json:"resetsAt"`
	ObservedAt  time.Time `json:"observed_at"`
}

func (window claudeStreamWindow) valid() bool {
	return window.Utilization != nil && *window.Utilization >= 0 && *window.Utilization <= 1 &&
		window.ResetsAt >= 0 && window.ResetsAt <= 253402300799
}

// RecordClaudeRateLimit saves only the reported quota windows. Stream frames
// can report multiple unified windows or a single named window. Claude may
// omit utilization even when it reports a reset, so it cannot imply zero use.
func RecordClaudeRateLimit(dir string, info map[string]any, now time.Time) error {
	if dir == "" || len(info) == 0 {
		return nil
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	var event struct {
		claudeStreamWindow
		RateLimitType  string                        `json:"rateLimitType"`
		UnifiedWindows map[string]claudeStreamWindow `json:"unifiedWindows"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return err
	}
	updates := make(map[string]claudeStreamWindow)
	for _, kind := range claudeWindows {
		window := event.UnifiedWindows[kind.name]
		if !window.valid() && event.RateLimitType == kind.name {
			window = event.claudeStreamWindow
		}
		if window.valid() {
			window.ObservedAt = now.UTC()
			updates[kind.name] = window
		}
	}
	if len(updates) == 0 {
		return nil
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	// Detached turns can write from separate processes. Serialize the
	// read/merge/rename, while snapshots can read the old or new file.
	// On macOS/APFS, concurrent openat(O_CREAT|O_NOFOLLOW) on a new lock file
	// can transiently return ENOENT; retry briefly before failing.
	var lock *os.File
	for range 8 {
		lock, err = root.OpenFile("claude-quota.lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
		if !errors.Is(err, os.ErrNotExist) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	windows := readClaudeWindows(root)
	for name, window := range updates {
		if !window.ObservedAt.Before(windows[name].ObservedAt) {
			windows[name] = window
		}
	}
	tmp, err := os.CreateTemp(dir, ".claude-quota-")
	if err != nil {
		return err
	}
	name := filepath.Base(tmp.Name())
	defer root.Remove(name)
	err = json.NewEncoder(tmp).Encode(windows)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return root.Rename(name, claudeQuotaFilename)
}

func readClaudeWindows(root *os.Root) map[string]claudeStreamWindow {
	data, _ := readQuotaFile(root, claudeQuotaFilename, false)
	var decoded map[string]claudeStreamWindow
	_ = json.Unmarshal(data, &decoded)
	windows := make(map[string]claudeStreamWindow)
	for _, kind := range claudeWindows {
		if w := decoded[kind.name]; w.valid() && !w.ObservedAt.IsZero() {
			windows[kind.name] = w
		}
	}
	return windows
}

func (r *QuotaReader) readClaudeStream(now time.Time) Quota {
	if r.options.ClaudeQuotaDir == "" {
		return Quota{}
	}
	root, err := os.OpenRoot(r.options.ClaudeQuotaDir)
	if err != nil {
		return Quota{}
	}
	defer root.Close()
	windows := readClaudeWindows(root)
	var fresh, stale []Meter
	var freshAt, staleAt time.Time
	for _, kind := range claudeWindows {
		window, found := windows[kind.name]
		if !found || window.ObservedAt.After(now) {
			continue
		}
		used := *window.Utilization * 100
		var reset *time.Time
		if window.ResetsAt > 0 {
			at := time.Unix(window.ResetsAt, 0).UTC()
			reset = &at
		}
		meter := usageMeter(kind.name, &used, kind.minutes, reset)
		if now.Sub(window.ObservedAt) >= snapshotMaxAge || reset != nil && !reset.After(now) {
			stale = append(stale, meter)
			if window.ObservedAt.After(staleAt) {
				staleAt = window.ObservedAt
			}
		} else {
			fresh = append(fresh, meter)
			if window.ObservedAt.After(freshAt) {
				freshAt = window.ObservedAt
			}
		}
	}
	if len(fresh) > 0 {
		return observed("claude", "cli_stream", freshAt, fresh)
	}
	if len(stale) > 0 {
		q := observed("claude", "cli_stream", staleAt, stale)
		q.Status = "stale"
		return q
	}
	return Quota{}
}

// newerClaudeQuota prefers a valid window over stale observations, then selects
// the latest snapshot. Equal timestamps favor the incoming snapshot.
func newerClaudeQuota(current, incoming Quota, now time.Time) Quota {
	if incoming.ObservedAt == nil {
		return current
	}
	if current.ObservedAt == nil {
		return incoming
	}
	currentFresh := claudeQuotaFresh(current, now, snapshotMaxAge)
	incomingFresh := claudeQuotaFresh(incoming, now, snapshotMaxAge)
	if incomingFresh && !currentFresh || incomingFresh == currentFresh && !incoming.ObservedAt.Before(*current.ObservedAt) {
		return incoming
	}
	return current
}

func claudeQuotaFresh(q Quota, now time.Time, age time.Duration) bool {
	return q.Status == "ok" && q.ObservedAt != nil && !q.ObservedAt.After(now) && now.Sub(*q.ObservedAt) < age && !resetPassed(q, now)
}
