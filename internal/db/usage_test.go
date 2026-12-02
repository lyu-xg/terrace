package db

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

func TestUsageLedgerWindowsAndHistoricalAttribution(t *testing.T) {
	d := openTestDB(t)
	p, first := createProject(t, d)
	secondProject, second, err := d.CreateProject(model.Project{Name: "See also", WorkspacePath: t.TempDir()})
	check(t, err)
	now := time.Date(2026, 7, 3, 18, 20, 30, 600, time.UTC)

	insert := func(thread, label, role string, at time.Time, raw string) {
		t.Helper()
		msg, err := d.CreateMessage(model.Message{ThreadID: thread, AuthorLabel: label, Role: role}, nil)
		check(t, err)
		_, err = d.conn.Exec("UPDATE messages SET created_at=?, usage_json=? WHERE id=?", at.Format(time.RFC3339Nano), raw, msg.ID)
		check(t, err)
	}
	insert(first.ID, "agy:original", "assistant", now.Add(-45*24*time.Hour), `{"input_tokens":4}`)
	insert(first.ID, "claude:sonnet", "assistant", now.Add(-8*24*time.Hour), `{"input_tokens":8}`)
	insert(first.ID, "claude:sonnet", "assistant", now.Add(-5*24*time.Hour),
		`{"input_tokens":10,"output_tokens":2,"cache_read_tokens":3,"cache_creation_tokens":4,"thinking_tokens":1,"cost_usd":0.25}`)
	insert(first.ID, "", "assistant", now.Add(-24*time.Hour), `{"input_tokens":7}`)
	insert(second.ID, "pi:provider/model", "assistant", now.Add(-time.Hour),
		`{"input_tokens":5,"cache_write_tokens":6,"cost_usd":4.5,"provider_cost_usd":0.125}`)
	insert(second.ID, "pi:provider/model", "assistant", now.Add(-time.Minute), `{"cost_usd":5}`)
	insert(first.ID, "codex:", "assistant", now, `{invalid`)
	insert(first.ID, "", "user", now, `{"input_tokens":1000}`)
	insert(second.ID, "", "assistant", now.Add(time.Nanosecond), `{"input_tokens":1000}`)
	// Old author labels still carry their original driver and configured model.
	_, err = d.UpdateThread(first.ID, model.ThreadPatch{Driver: pointer("codex"), Model: pointer("new-model")})
	check(t, err)

	for _, tc := range []struct {
		window          usage.Window
		turns, reported int
		input           int64
	}{{"today", 4, 2, 12}, {"7d", 5, 3, 22}, {"30d", 6, 4, 30}, {"all", 7, 5, 34}} {
		t.Run(string(tc.window), func(t *testing.T) {
			since, ok := tc.window.Bounds(now)
			equal(t, ok, true)
			ledger, err := d.UsageLedger(t.Context(), since, now)
			check(t, err)
			equal(t, ledger.Totals.Turns, tc.turns)
			equal(t, ledger.Totals.TurnsWithUsage, tc.reported)
			equal(t, ledger.Totals.InputTokens, tc.input)
			equal(t, ledger.Totals.TelemetryCoverage, float64(tc.reported)/float64(tc.turns))
			if tc.window == "7d" {
				equal(t, ledger.Totals.OutputTokens, int64(2))
				equal(t, ledger.Totals.CacheReadTokens, int64(3))
				equal(t, ledger.Totals.CacheCreationTokens, int64(10))
				equal(t, ledger.Totals.ThinkingTokens, int64(1))
				equal(t, ledger.Totals.ReportedCostUSD, 0.375)
				equal(t, ledger.ByDriver[0].Driver, "claude")
				equal(t, ledger.ByDriver[0].InputTokens, int64(10))
				equal(t, ledger.ByModel[0].Model, "sonnet")
				equal(t, ledger.ByModel[1].Model, "")
				equal(t, ledger.ByModel[2].Model, "new-model")
				equal(t, ledger.ByProject[0].ProjectID, p.ID)
				equal(t, ledger.ByProject[0].ProjectName, p.Name)
				equal(t, ledger.ByProject[1].ProjectID, secondProject.ID)
			}
		})
	}
}

func TestUsageLedgerSessionDeltasRespectWindowAndScope(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	now := time.Date(2026, 7, 3, 18, 20, 30, 0, time.UTC)
	for _, sample := range []struct {
		hour    int
		id      string
		input   int
		cost    float64
		resumed bool
	}{
		{-48, "a", 80, 2, false}, {-20, "a", 100, 3, true},
		{-19, "a", 100, 3, true}, {-18, "a", 90, 2.5, true},
		{-17, "a", 110, 3.25, true}, {-16, "b", 12, 0.5, false},
		{-15, "external", 800, 20, true}, {-14, "external", 810, 20.125, true},
	} {
		msg, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", AuthorLabel: "claude:sonnet",
			Usage: map[string]any{"input_tokens": sample.input, "cost_usd": sample.cost,
				"usage_scope": "session", "cost_scope": "session", "session_id": sample.id, "session_resumed": sample.resumed}},
			nil)
		check(t, err)
		_, err = d.conn.Exec("UPDATE messages SET created_at=? WHERE id=?", now.Add(time.Duration(sample.hour)*time.Hour).Format(time.RFC3339Nano), msg.ID)
		check(t, err)
	}
	ledger, err := d.UsageLedger(t.Context(), now.Add(-24*time.Hour), now)
	check(t, err)
	equal(t, ledger.Totals.Turns, 7)
	equal(t, ledger.Totals.InputTokens, int64(52))
	if math.Abs(ledger.Totals.ReportedCostUSD-1.875) > 1e-9 {
		t.Fatalf("unexpected session-delta cost: %+v", ledger.Totals)
	}
	all, err := d.UsageLedger(t.Context(), time.Time{}, now)
	check(t, err)
	equal(t, all.Totals.Turns, 8)
	equal(t, all.Totals.InputTokens, int64(132))
	equal(t, all.Totals.ReportedCostUSD, 3.875)
}

func TestUsageLedgerMalformedCountersAndCostProvenance(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	now := time.Date(2026, 7, 3, 18, 20, 30, 0, time.UTC)
	for i, sample := range []struct{ label, raw string }{
		{"", `{"cost_usd":4.5}`},
		{"claude:sonnet", `{"input_tokens":"unknown","cost_usd":"unknown","cost_scope":"session","session_id":"a","session_resumed":true}`},
		{"claude:sonnet", `{"cost_usd":100,"cost_scope":"session","session_id":"a","session_resumed":true}`},
		{"claude:sonnet", `{"cost_usd":104,"turn_cost_usd":0.5,"cost_scope":"session","session_id":"a","session_resumed":true}`},
		{"claude:sonnet", `{"cost_usd":105,"cost_scope":"session","session_id":"a","session_resumed":true}`},
	} {
		msg, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", AuthorLabel: sample.label}, nil)
		check(t, err)
		at := now.Add(time.Duration(i-6) * time.Second).Format(time.RFC3339Nano)
		_, err = d.conn.Exec("UPDATE messages SET created_at=?, usage_json=? WHERE id=?", at, sample.raw, msg.ID)
		check(t, err)
	}
	_, err := d.UpdateThread(thread.ID, model.ThreadPatch{Driver: pointer("claude")})
	check(t, err)
	ledger, err := d.UsageLedger(t.Context(), time.Time{}, now)
	check(t, err)
	equal(t, ledger.Totals.Turns, 5)
	equal(t, ledger.Totals.TurnsWithUsage, 3)
	equal(t, ledger.Totals.ReportedCostUSD, 1.5)
}

func TestUsageLedgerOrdersCodexSnapshotsAcrossWindow(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	start := time.Date(2026, 7, 3, 18, 20, 30, 0, time.UTC)
	for _, sample := range []struct {
		at      time.Time
		tokens  int
		resumed bool
	}{{start, 100, false}, {start.Add(250 * time.Millisecond), 150, true}} {
		msg, err := d.CreateMessage(model.Message{
			ThreadID: thread.ID, Role: "assistant", AuthorLabel: "codex:model",
			Usage: map[string]any{"input_tokens": sample.tokens, "usage_scope": "session", "session_id": "codex-fixture",
				"session_resumed": sample.resumed},
		}, nil)
		check(t, err)
		_, err = d.conn.Exec("UPDATE messages SET created_at=? WHERE id=?", sample.at.Format(time.RFC3339Nano), msg.ID)
		check(t, err)
	}
	ledger, err := d.UsageLedger(t.Context(), start.Add(time.Millisecond), start.Add(time.Second))
	check(t, err)
	equal(t, ledger.Totals.Turns, 1)
	equal(t, ledger.Totals.InputTokens, int64(50))
}

func TestUsageLedgerConcurrentWithWritesAndReads(t *testing.T) {
	d := openTestDB(t)
	p, thread := createProject(t, d)

	var wg sync.WaitGroup
	errCh := make(chan error, 3)

	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 25 {
			if _, err := d.CreateMessage(model.Message{
				ThreadID: thread.ID, Role: "assistant", AuthorLabel: "claude:sonnet",
				Usage: map[string]any{"input_tokens": 10, "output_tokens": 2},
			}, nil); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 25 {
			if _, err := d.ListThreads(p.ID); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 25 {
			if _, err := d.UsageLedger(t.Context(), time.Time{}, time.Now().UTC().Add(time.Minute)); err != nil {
				errCh <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	final, err := d.UsageLedger(t.Context(), time.Time{}, time.Now().UTC().Add(time.Minute))
	check(t, err)
	equal(t, final.Totals.Turns, 25)
	equal(t, final.Totals.InputTokens, int64(250))
}
