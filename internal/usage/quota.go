package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
)

const (
	snapshotMaxAge    = 6 * time.Hour
	maxQuotaBytes     = 256 << 10
	defaultAgyTimeout = 20 * time.Second
	maxAgyTimeout     = 30 * time.Second
	defaultPiTimeout  = 10 * time.Second
	maxPiTimeout      = 20 * time.Second
)

type Meter struct {
	Meter            string     `json:"meter"`
	Group            string     `json:"group,omitempty"`
	UsedPercent      *float64   `json:"used_percent,omitempty"`
	RemainingPercent *float64   `json:"remaining_percent,omitempty"`
	RemainingAmount  *float64   `json:"remaining_amount,omitempty"`
	WindowMinutes    int64      `json:"window_minutes,omitempty"`
	ResetsAt         *time.Time `json:"resets_at,omitempty"`
}

type Credits struct {
	HasCredits *bool    `json:"has_credits,omitempty"`
	Unlimited  *bool    `json:"unlimited,omitempty"`
	Balance    *float64 `json:"balance,omitempty"`
}

type ProviderBalance struct {
	Provider string  `json:"provider"`
	Currency string  `json:"currency"`
	Amount   float64 `json:"amount"`
}

type Quota struct {
	Driver     string            `json:"driver"`
	Source     string            `json:"source,omitempty"`
	Status     string            `json:"status"`
	Refreshing bool              `json:"refreshing,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	Note       string            `json:"note,omitempty"`
	ObservedAt *time.Time        `json:"observed_at,omitempty"`
	Meters     []Meter           `json:"meters"`
	Credits    *Credits          `json:"credits,omitempty"`
	Balances   []ProviderBalance `json:"balances,omitempty"`
}

type QuotaOptions struct {
	DisabledDrivers    []string
	TempDir            string
	ClaudeBin          string
	AgyBin             string
	PiBin              string
	PiAgentDir         string
	KimiUsageURL       string // Override for hermetic tests only.
	DeepSeekBalanceURL string // Override for hermetic tests only.
	HTTPClient         *http.Client
	CodexSessions      string
	ClaudeProjects     string
	ClaudeStatusFile   string
	ClaudeQuotaDir     string
	Now                func() time.Time
	AgyTimeout         time.Duration
	PiTimeout          time.Duration
}

type agyVersionCache struct {
	mu    sync.Mutex
	path  string
	info  os.FileInfo
	valid bool
}

type QuotaReader struct {
	options      QuotaOptions
	agy          quotaCache
	agyVersion   agyVersionCache
	codex        quotaCache
	kimi         quotaCache
	deepSeek     quotaCache
	claude       quotaCache
	claudeActive quotaCache
}

func NewQuotaReader(opts QuotaOptions) *QuotaReader {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.AgyTimeout <= 0 {
		opts.AgyTimeout = defaultAgyTimeout
	} else if opts.AgyTimeout > maxAgyTimeout {
		opts.AgyTimeout = maxAgyTimeout
	}
	if opts.PiTimeout <= 0 {
		opts.PiTimeout = defaultPiTimeout
	} else if opts.PiTimeout > maxPiTimeout {
		opts.PiTimeout = maxPiTimeout
	}
	return &QuotaReader{
		options:      opts,
		claudeActive: quotaCache{expireOnReset: true},
		kimi:         quotaCache{expireOnReset: true},
	}
}

func (r *QuotaReader) PiTimeout() time.Duration {
	return r.options.PiTimeout
}

func (r *QuotaReader) AgyTimeout() time.Duration {
	return r.options.AgyTimeout
}

func (r *QuotaReader) Snapshots(ctx context.Context, refresh bool) []Quota {
	mode := refreshAsync
	if refresh {
		mode = refreshAndWait
	}
	return r.snapshots(ctx, mode)
}

// CachedSnapshots does not start a provider process.
func (r *QuotaReader) CachedSnapshots(ctx context.Context) []Quota {
	return r.snapshots(ctx, cacheOnly)
}

func (c *quotaCache) hasCachedSnapshot() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.value.ObservedAt != nil || c.pending != nil
}

func (r *QuotaReader) snapshots(ctx context.Context, probeMode cacheMode) []Quota {
	// Pi providers have independent deadlines and caches, but share a card.
	const (
		claudeSlot = iota
		codexSlot
		piSlot
		agySlot
		deepSeekSlot
		slotCount
	)
	type result struct {
		index int
		quota Quota
	}
	type readerSpec struct {
		slot         int
		driver       string
		cache        *quotaCache
		ttl, timeout time.Duration
		mode         cacheMode
		read         quotaRead
	}
	claudeMode, codexMode := cachedOrWait, cachedOrWait
	if probeMode == refreshAndWait {
		claudeMode, codexMode = refreshAndWait, refreshAndWait
	}
	readers := []readerSpec{
		{claudeSlot, "claude", &r.claude, time.Minute, 2 * time.Second, claudeMode, r.readClaude},
		{codexSlot, "codex", &r.codex, time.Minute, 2 * time.Second, codexMode, r.readCodex},
	}
	disabled := func(id string) bool { return slices.Contains(r.options.DisabledDrivers, id) }
	readers = slices.DeleteFunc(readers, func(spec readerSpec) bool { return disabled(spec.driver) })
	var kimi, deepSeek bool
	if !disabled("pi") {
		kimi, deepSeek = configuredPiProviders(r.options.PiAgentDir)
	}
	if kimi {
		readers = append(readers, readerSpec{piSlot, "pi", &r.kimi, 5 * time.Minute, r.options.PiTimeout, probeMode, r.readKimi})
	}
	if deepSeek {
		readers = append(readers, readerSpec{deepSeekSlot, "pi", &r.deepSeek, 5 * time.Minute, r.options.PiTimeout, probeMode, r.readDeepSeek})
	}
	if !disabled("agy") && (config.IsExecutable(r.options.AgyBin) || r.agy.hasCachedSnapshot()) {
		readers = append(readers, readerSpec{agySlot, "agy", &r.agy, 5 * time.Minute, r.options.AgyTimeout, probeMode, r.readAgy})
	}
	results := make(chan result, len(readers))
	for _, reader := range readers {
		go func() {
			now := r.options.Now().UTC()
			fallback := unavailable(reader.driver, "timeout")
			if reader.mode == cacheOnly {
				fallback = unavailable(reader.driver, "refresh_required")
			}
			q := reader.cache.get(ctx, now, reader.ttl, reader.timeout, reader.mode, fallback, reader.read)
			ageLimit := snapshotMaxAge
			if reader.driver == "agy" || reader.driver == "pi" {
				ageLimit = reader.ttl
			}
			if reader.driver == "claude" {
				q = r.claudeQuota(ctx, q, now, probeMode)
			}
			if q.ObservedAt != nil && (now.Sub(*q.ObservedAt) >= ageLimit || resetPassed(q, now)) {
				q.Status = "stale"
			}
			results <- result{reader.slot, q}
		}()
	}
	var quotas [slotCount]Quota
	for range readers {
		item := <-results
		quotas[item.index] = item.quota
	}
	if !disabled("pi") {
		quotas[piSlot] = combinePi(quotas[piSlot], quotas[deepSeekSlot])
	}
	return slices.DeleteFunc(quotas[:deepSeekSlot], func(q Quota) bool { return q.Driver == "" })
}

func resetPassed(q Quota, now time.Time) bool {
	for _, m := range q.Meters {
		if m.ResetsAt != nil && !m.ResetsAt.After(now) {
			return true
		}
	}
	return false
}

type quotaRead func(context.Context, time.Time) Quota

type cacheMode int

const (
	cacheOnly cacheMode = iota
	refreshAsync
	cachedOrWait
	refreshAndWait
)

type quotaCache struct {
	expireOnReset bool
	mu            sync.Mutex
	value         Quota
	fetched       time.Time
	pending       chan struct{}
}

func (c *quotaCache) get(ctx context.Context, now time.Time, ttl, timeout time.Duration, mode cacheMode, fallback Quota, read quotaRead) Quota {
	c.mu.Lock()
	fresh := !c.fetched.IsZero() && now.Sub(c.fetched) < ttl &&
		(!c.expireOnReset || c.value.Status != "ok" || !resetPassed(c.value, now))
	if mode == cacheOnly || (mode != refreshAndWait && c.pending == nil && fresh) {
		value := c.value
		c.mu.Unlock()
		if value.Driver == "" {
			return fallback
		}
		return value
	}
	if c.pending == nil {
		c.pending = make(chan struct{})
		go func() {
			// An abandoned browser request must not cancel other callers'
			// shared refresh. The refresh still has its own deadline.
			deadline, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			value := read(deadline, now)
			c.mu.Lock()
			if value.Reason == "timeout" && c.value.ObservedAt != nil {
				value = c.value
				value.Status, value.Reason = "stale", "timeout"
			}
			c.value, c.fetched = value, now
			close(c.pending)
			c.pending = nil
			c.mu.Unlock()
		}()
	}
	pending := c.pending
	previous := c.value
	c.mu.Unlock()
	if mode == refreshAsync {
		if previous.ObservedAt == nil {
			previous = unavailable(fallback.Driver, "")
			previous.Status = "pending"
		}
		previous.Refreshing = true
		return previous
	}

	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case <-pending:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.value
	case <-wait.Done():
		if previous.ObservedAt != nil {
			previous.Status, previous.Reason = "stale", "timeout"
			return previous
		}
		return fallback
	}
}

func unavailable(driver, reason string) Quota {
	q := Quota{Driver: driver, Status: "unavailable", Reason: reason, Meters: []Meter{}}
	switch reason {
	case "no_claude_snapshot":
		q.Note = "Run a Claude turn to collect reported limits, or use /usage in Claude CLI"
	case "multi_provider":
		q.Note = "Plan limits depend on the provider configured in Pi"
	}
	return q
}

func observed(driver, source string, at time.Time, meters []Meter) Quota {
	at = at.UTC()
	return Quota{Driver: driver, Source: source, Status: "ok", ObservedAt: &at, Meters: meters}
}

func percent(v *float64) *float64 {
	if v == nil || *v < 0 || *v > 100 {
		return nil
	}
	return v
}

func usageMeter(name string, used *float64, minutes int64, reset *time.Time) Meter {
	m := Meter{Meter: name, UsedPercent: percent(used), WindowMinutes: max(0, minutes), ResetsAt: reset}
	if m.UsedPercent != nil {
		remaining := 100 - *m.UsedPercent
		m.RemainingPercent = &remaining
	}
	return m
}

// Provider dates are parsed to typed instants so no raw strings enter the API.
func quotaTime(raw json.RawMessage) *time.Time {
	var text string
	if json.Unmarshal(raw, &text) == nil && text != "" {
		if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
			at = at.UTC()
			return &at
		}
	}
	var seconds int64
	if json.Unmarshal(raw, &seconds) == nil && seconds > 0 {
		at := time.Unix(seconds, 0).UTC()
		if at.Year() <= 9999 {
			return &at
		}
	}
	return nil
}

type cappedOutput struct{ buf bytes.Buffer }

func (b *cappedOutput) Write(chunk []byte) (int, error) {
	if b.buf.Len()+len(chunk) > maxQuotaBytes {
		return 0, errors.New("quota output limit exceeded")
	}
	return b.buf.Write(chunk)
}

func (r *QuotaReader) agyHeadlessSupported(ctx context.Context, path string) (execPath string, supported bool, timedOut bool) {
	resolved := path
	if eval, err := filepath.EvalSymlinks(path); err == nil {
		resolved = eval
	}
	info, statErr := os.Stat(resolved)
	if statErr == nil {
		r.agyVersion.mu.Lock()
		if r.agyVersion.valid && r.agyVersion.path == resolved &&
			r.agyVersion.info != nil && os.SameFile(r.agyVersion.info, info) &&
			r.agyVersion.info.Size() == info.Size() && r.agyVersion.info.ModTime().Equal(info.ModTime()) {
			r.agyVersion.mu.Unlock()
			return resolved, true, false
		}
		r.agyVersion.mu.Unlock()
	}
	// Older releases can interpret /usage as an ordinary agent prompt.
	// Probe the version within the same budget as the quota command, using the
	// exact resolved binary path that will run /usage.
	version, err := runQuotaQuery(exec.CommandContext(ctx, resolved, "--version"))
	if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) {
		return resolved, false, true
	}
	supported = err == nil && agySupportsHeadlessUsage(version)
	if supported && statErr == nil {
		r.agyVersion.mu.Lock()
		r.agyVersion.path = resolved
		r.agyVersion.info = info
		r.agyVersion.valid = true
		r.agyVersion.mu.Unlock()
	}
	return resolved, supported, false
}

func (r *QuotaReader) readAgy(ctx context.Context, observedAt time.Time) Quota {
	path, err := exec.LookPath(r.options.AgyBin)
	if err != nil {
		return unavailable("agy", "cli_missing")
	}
	execPath, supported, timedOut := r.agyHeadlessSupported(ctx, path)
	if timedOut {
		return unavailable("agy", "timeout")
	}
	if !supported {
		return unavailable("agy", "cli_version")
	}
	output, err := runQuotaQuery(exec.CommandContext(ctx, execPath, "-p", "/usage", "--output-format", "json"))
	if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) {
		return unavailable("agy", "timeout")
	}
	if err != nil {
		return unavailable("agy", "command_failed")
	}
	meters := agyMeters(output)
	if len(meters) == 0 {
		return unavailable("agy", "unrecognized_response")
	}
	return observed("agy", "headless_cli", observedAt, meters)
}

var agyVersion = regexp.MustCompile(`(?:^|\s)v?([0-9]+\.[0-9]+\.[0-9]+)(?:\s|$|[-+])`)

func agySupportsHeadlessUsage(output []byte) bool {
	match := agyVersion.FindSubmatch(output)
	if match == nil {
		return false
	}
	var major, minor, patch int
	n, _ := fmt.Sscanf(string(match[1]), "%d.%d.%d", &major, &minor, &patch)
	return n == 3 && (major > 1 || major == 1 && (minor > 1 || minor == 1 && patch >= 11))
}

func runQuotaQuery(cmd *exec.Cmd) ([]byte, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
	cmd.WaitDelay = 100 * time.Millisecond
	var output cappedOutput
	cmd.Stdout = &output
	err := cmd.Run()
	if cmd.Process != nil && err != nil {
		// A failed parent can leave a descendant holding the output pipe.
		_ = cmd.Cancel()
	}
	return output.buf.Bytes(), err
}

type agyBucket struct {
	ID                json.RawMessage `json:"id"`
	RemainingFraction *float64        `json:"remaining_fraction"`
	RemainingAmount   *float64        `json:"remaining_amount"`
	UsedPercent       *float64        `json:"used_percent"`
	ResetTime         json.RawMessage `json:"reset_time"`
	WindowMinutes     int64           `json:"window_minutes"`
	Window            string          `json:"window"`
	Disabled          bool            `json:"disabled"`
}

type agyGroups struct {
	Groups []struct {
		Name    string            `json:"name"`
		Buckets []json.RawMessage `json:"buckets"`
	} `json:"groups"`
}

type agyEnvelope struct {
	agyGroups
	Status     string          `json:"status"`
	Quota      json.RawMessage `json:"quota"`
	Buckets    json.RawMessage `json:"buckets"`
	Result     json.RawMessage `json:"result"`
	Structured json.RawMessage `json:"structured_output"`
	Response   json.RawMessage `json:"response"`
	Command    struct {
		Name string    `json:"name"`
		Data agyGroups `json:"data"`
	} `json:"command"`
}

func agyMeters(raw json.RawMessage) []Meter {
	var envelope agyEnvelope
	_ = json.Unmarshal(raw, &envelope)
	if envelope.Status != "" && envelope.Status != "SUCCESS" {
		return nil
	}
	if meters := envelope.meters(raw); len(meters) > 0 {
		return meters
	}
	// Headless output can wrap quota JSON in a result, structured output
	// or a JSON string response. Raw JSON keys are never published.
	for _, payload := range []json.RawMessage{envelope.Result, envelope.Structured, envelope.Response} {
		var encoded string
		if json.Unmarshal(payload, &encoded) == nil && encoded != "" {
			payload = []byte(encoded)
		}
		var nested agyEnvelope
		_ = json.Unmarshal(payload, &nested)
		if nested.Status != "" && nested.Status != "SUCCESS" {
			continue
		}
		if meters := nested.meters(payload); len(meters) > 0 {
			return meters
		}
	}
	return nil
}

func (e agyEnvelope) meters(raw json.RawMessage) []Meter {
	if e.Command.Name == "usage" || e.Command.Name == "quota" {
		if meters := e.Command.Data.meters(); len(meters) > 0 {
			return meters
		}
	}
	if meters := e.agyGroups.meters(); len(meters) > 0 {
		return meters
	}
	for _, candidate := range []json.RawMessage{e.Quota, e.Buckets} {
		if meters := parseAgyBuckets(candidate); len(meters) > 0 {
			return meters
		}
	}
	var buckets []json.RawMessage
	if json.Unmarshal(raw, &buckets) == nil {
		return agyBucketMeters(buckets, "")
	}
	// A single direct bucket is recognized by its own values. Sibling
	// metadata objects are never candidates unless nested in quota/buckets.
	return agyBucketMeters([]json.RawMessage{raw}, "")
}

func (groups agyGroups) meters() []Meter {
	var meters []Meter
	for _, group := range groups.Groups {
		for _, m := range agyBucketMeters(group.Buckets, group.Name) {
			meters = append(meters, m)
			if len(meters) == 12 {
				return meters
			}
		}
	}
	return meters
}

func parseAgyBuckets(raw json.RawMessage) []Meter {
	var fields map[string]json.RawMessage
	var buckets []json.RawMessage
	if json.Unmarshal(raw, &buckets) != nil && json.Unmarshal(raw, &fields) == nil {
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		buckets = append(buckets, raw) // A single top-level bucket is valid.
		for _, key := range keys {
			buckets = append(buckets, fields[key])
		}
	}
	return agyBucketMeters(buckets, "")
}

// agyGroupKey maps known Antigravity model groups to a closed allowlist enum so
// arbitrary provider strings never enter the API response.
func agyGroupKey(groupName, bucketID string) string {
	name := strings.ToLower(strings.TrimSpace(groupName))
	id := strings.ToLower(strings.TrimSpace(bucketID))
	switch {
	case name == "gemini models" || name == "gemini" || strings.HasPrefix(id, "gemini-"):
		return "gemini"
	case name == "claude and gpt models" || name == "claude & gpt models" ||
		(strings.Contains(name, "claude") && strings.Contains(name, "gpt")) ||
		strings.HasPrefix(id, "3p-"):
		return "claude_gpt"
	default:
		return ""
	}
}

func agyBucketMeters(buckets []json.RawMessage, groupName string) []Meter {
	var meters []Meter
	for _, rawBucket := range buckets {
		var bucket agyBucket
		if json.Unmarshal(rawBucket, &bucket) != nil || bucket.Disabled {
			continue
		}
		minutes := bucket.WindowMinutes
		if minutes == 0 {
			switch strings.ToLower(strings.TrimSpace(bucket.Window)) {
			case "weekly", "7d", "seven_day":
				minutes = 7 * 24 * 60
			case "daily", "1d", "24h":
				minutes = 24 * 60
			case "five_hour", "5h":
				minutes = 5 * 60
			case "hourly", "1h":
				minutes = 60
			}
		}
		var bucketID string
		_ = json.Unmarshal(bucket.ID, &bucketID)
		reset := quotaTime(bucket.ResetTime)
		if reset != nil && reset.Unix() <= 0 {
			reset = nil // Antigravity uses the Unix epoch for an inactive reset timer.
		}
		m := usageMeter("bucket", bucket.UsedPercent, minutes, reset)
		m.Group = agyGroupKey(groupName, bucketID)
		if f := bucket.RemainingFraction; m.UsedPercent == nil && f != nil && *f >= 0 && *f <= 1 {
			used := (1 - *f) * 100
			m.UsedPercent = &used
			remaining := *f * 100
			m.RemainingPercent = &remaining
		}
		if bucket.RemainingAmount != nil && *bucket.RemainingAmount >= 0 {
			m.RemainingAmount = bucket.RemainingAmount
		}
		if m.UsedPercent != nil || m.RemainingAmount != nil {
			meters = append(meters, m)
		}
		if len(meters) == 12 {
			break
		}
	}
	return meters
}

func creditBalance(raw json.RawMessage) *float64 {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var balance float64
	var encoded string
	var err error
	if json.Unmarshal(raw, &encoded) == nil {
		balance, err = strconv.ParseFloat(encoded, 64)
	} else {
		err = json.Unmarshal(raw, &balance)
	}
	if err != nil || !(balance >= 0 && balance <= 1e15) {
		return nil
	}
	return &balance
}
