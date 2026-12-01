package usage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	maxQuotaFiles = 24
	maxQuotaLines = 256
)

type localLog struct {
	path string
	info fs.FileInfo
}

type quotaLogDecoder func([]byte, time.Time) Quota

func (r *QuotaReader) readCodex(ctx context.Context, now time.Time) Quota {
	q := scanQuotaLogs(ctx, r.options.CodexSessions, "rollout-", now, codexEvent)
	if ctx.Err() != nil {
		return unavailable("codex", "timeout")
	}
	if q.ObservedAt == nil {
		return unavailable("codex", "no_local_snapshot")
	}
	return q
}

func codexEvent(line []byte, _ time.Time) Quota {
	type window struct {
		Used    *float64        `json:"used_percent"`
		Minutes int64           `json:"window_minutes"`
		Resets  json.RawMessage `json:"resets_at"`
	}
	var event struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Type       string `json:"type"`
			RateLimits *struct {
				LimitID   string  `json:"limit_id"`
				Primary   *window `json:"primary"`
				Secondary *window `json:"secondary"`
				Credits   *struct {
					HasCredits *bool           `json:"has_credits"`
					Unlimited  *bool           `json:"unlimited"`
					Balance    json.RawMessage `json:"balance"`
				} `json:"credits"`
			} `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &event) != nil || event.Type != "event_msg" || event.Payload.Type != "token_count" || event.Timestamp.IsZero() {
		return Quota{}
	}
	limits := event.Payload.RateLimits
	if limits == nil || limits.LimitID != "" && limits.LimitID != "codex" {
		return Quota{}
	}
	meters := []Meter{}
	for _, item := range []struct {
		name string
		data *window
	}{{"primary", limits.Primary}, {"secondary", limits.Secondary}} {
		if item.data != nil && item.data.Used != nil && *item.data.Used >= 0 {
			m := usageMeter(item.name, item.data.Used, item.data.Minutes, quotaTime(item.data.Resets))
			if m.RemainingPercent == nil {
				zero := 0.0
				m.UsedPercent, m.RemainingPercent = item.data.Used, &zero
			}
			meters = append(meters, m)
		}
	}
	q := observed("codex", "local_session_log", event.Timestamp, meters)
	if c := limits.Credits; c != nil {
		balance := creditBalance(c.Balance)
		if c.HasCredits != nil || c.Unlimited != nil || balance != nil {
			q.Credits = &Credits{HasCredits: c.HasCredits, Unlimited: c.Unlimited, Balance: balance}
		}
	}
	if len(meters) == 0 && q.Credits == nil {
		return Quota{}
	}
	return q
}

func (r *QuotaReader) readClaude(ctx context.Context, now time.Time) Quota {
	var statusLine Quota
	if path := r.options.ClaudeStatusFile; path != "" && ctx.Err() == nil {
		// The status file is opt-in. It can be atomically replaced by the
		// status-line script while other requests are reading a snapshot.
		if root, err := os.OpenRoot(filepath.Dir(path)); err == nil {
			defer root.Close()
			if data, modified := readQuotaFile(root, filepath.Base(path), false); data != nil {
				if q := claudeEvent(data, modified, "status_line"); q.ObservedAt != nil && !q.ObservedAt.After(now) {
					if now.Sub(*q.ObservedAt) < snapshotMaxAge && !resetPassed(q, now) {
						return q
					}
					statusLine = q
				}
			}
		}
	}
	q := scanQuotaLogs(ctx, r.options.ClaudeProjects, "", now, func(line []byte, _ time.Time) Quota {
		// Transcript modification times also change for unrelated events.
		// Only timestamped quota events can establish their observation time.
		return claudeEvent(line, time.Time{}, "local_session_log")
	})
	if statusLine.ObservedAt != nil && (ctx.Err() != nil || q.ObservedAt == nil || !q.ObservedAt.After(*statusLine.ObservedAt)) {
		return statusLine
	}
	if ctx.Err() != nil {
		return unavailable("claude", "timeout")
	}
	if q.ObservedAt == nil {
		return unavailable("claude", "no_claude_snapshot")
	}
	return q
}

func claudeEvent(data []byte, modified time.Time, source string) Quota {
	type limit struct {
		Used   *float64        `json:"used_percentage"`
		Resets json.RawMessage `json:"resets_at"`
	}
	var snapshot struct {
		Timestamp  json.RawMessage `json:"timestamp"`
		ObservedAt json.RawMessage `json:"observed_at"`
		RateLimits struct {
			FiveHour limit `json:"five_hour"`
			SevenDay limit `json:"seven_day"`
		} `json:"rate_limits"`
	}
	if json.Unmarshal(data, &snapshot) != nil {
		return Quota{}
	}
	if at := quotaTime(snapshot.ObservedAt); at != nil {
		modified = *at
	} else if at := quotaTime(snapshot.Timestamp); at != nil {
		modified = *at
	}
	if modified.IsZero() {
		return Quota{}
	}
	var meters []Meter
	for _, item := range []struct {
		name    string
		minutes int64
		data    limit
	}{{"five_hour", 300, snapshot.RateLimits.FiveHour}, {"seven_day", 10080, snapshot.RateLimits.SevenDay}} {
		if percent(item.data.Used) != nil {
			meters = append(meters, usageMeter(item.name, item.data.Used, item.minutes, quotaTime(item.data.Resets)))
		}
	}
	if len(meters) == 0 {
		return Quota{}
	}
	return observed("claude", source, modified, meters)
}

func scanQuotaLogs(ctx context.Context, path, prefix string, now time.Time, decode quotaLogDecoder) Quota {
	if path == "" || ctx.Err() != nil {
		return Quota{}
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return Quota{}
	}
	defer root.Close()

	// Keep only the newest regular log candidates by mtime, then choose the
	// newest actual event timestamp across those files.
	var files []localLog
	remaining := 8192
	var walk func(string, int)
	walk = func(dir string, depth int) {
		if depth > 6 || remaining <= 0 || ctx.Err() != nil {
			return
		}
		f, err := root.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return
		}
		entries, _ := f.ReadDir(remaining)
		f.Close()
		remaining -= len(entries)
		slices.SortFunc(entries, func(a, b fs.DirEntry) int { return cmp.Compare(b.Name(), a.Name()) })
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			child := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				walk(child, depth+1)
			} else if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), prefix) && strings.HasSuffix(entry.Name(), ".jsonl") {
				info, err := entry.Info()
				if err == nil && info.Mode().IsRegular() {
					files = append(files, localLog{child, info})
				}
			}
		}
	}
	walk(".", 0)
	slices.SortFunc(files, func(a, b localLog) int {
		return cmp.Or(b.info.ModTime().Compare(a.info.ModTime()), cmp.Compare(b.path, a.path))
	})
	var newest Quota
	for _, file := range files[:min(len(files), maxQuotaFiles)] {
		if ctx.Err() != nil {
			break
		}
		tail, modified := readQuotaFile(root, file.path, true)
		for range maxQuotaLines {
			if len(tail) == 0 || ctx.Err() != nil {
				break
			}
			end := bytes.LastIndexByte(tail, '\n')
			line := tail[end+1:]
			tail = tail[:max(0, end)]
			if !bytes.Contains(line, []byte(`"rate_limits"`)) {
				continue
			}
			q := decode(line, modified)
			if q.ObservedAt != nil && !q.ObservedAt.After(now) && (newest.ObservedAt == nil || q.ObservedAt.After(*newest.ObservedAt)) {
				newest = q
			}
		}
	}
	return newest
}

func readQuotaFile(root *os.Root, path string, tail bool) ([]byte, time.Time) {
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, time.Time{}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, time.Time{}
	}
	offset := max(0, info.Size()-maxQuotaBytes)
	if !tail && offset > 0 {
		return nil, time.Time{}
	}
	data, err := io.ReadAll(io.NewSectionReader(file, offset, min(info.Size(), maxQuotaBytes)))
	if err != nil {
		return nil, time.Time{}
	}
	if offset > 0 {
		// The first line may have begun before the bounded tail.
		_, data, _ = bytes.Cut(data, []byte{'\n'})
	}
	return bytes.TrimRight(data, "\r\n"), info.ModTime()
}
