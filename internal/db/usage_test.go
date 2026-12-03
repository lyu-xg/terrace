package db

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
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

func TestUsageLedgerCoveringIndexesLargeRowsAndTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage_perf.db")
	d, err := Open(path, "")
	check(t, err)
	defer d.Close()

	// Verify migration 25 upgrade is idempotent on a pre-v25 schema.
	_, err = d.conn.Exec(`
		DROP INDEX IF EXISTS idx_messages_assistant_usage;
		DROP INDEX IF EXISTS idx_messages_assistant_scoped_usage;
		DROP INDEX IF EXISTS idx_threads_usage;
		DELETE FROM schema_migrations WHERE version = 25;
	`)
	check(t, err)
	check(t, d.Close())

	d, err = Open(path, "")
	check(t, err)
	defer d.Close()

	var hasV25 bool
	check(t, d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=25)").Scan(&hasV25))
	equal(t, hasV25, true)

	// Confirm every ledger query plan stays on covering indexes instead of scanning messages/threads.
	explainPlan := func(query string, args ...any) string {
		t.Helper()
		rows, err := d.roConn.Query("EXPLAIN QUERY PLAN "+query, args...)
		check(t, err)
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			check(t, rows.Scan(&id, &parent, &notused, &detail))
			lines = append(lines, detail)
		}
		check(t, rows.Err())
		return strings.Join(lines, "\n")
	}
	for _, tc := range []struct {
		name, query, want string
		args              []any
	}{
		{
			name:  "threads_meta",
			query: "SELECT id, project_id, driver, model FROM threads",
			want:  "USING COVERING INDEX idx_threads_usage",
		},
		{
			name:  "window",
			query: "SELECT m.thread_id, m.author_label, m.usage_json, m.created_at FROM messages m WHERE m.role='assistant' AND m.created_at >= ? AND m.created_at < ?" + usageOrderBy,
			args:  []any{"2026-07-01T00:00:00", "2026-07-08T00:00:00"},
			want:  "USING COVERING INDEX idx_messages_assistant_usage",
		},
		{
			name:  "scoped_baselines",
			query: `SELECT m.thread_id, m.author_label, m.usage_json, m.created_at FROM messages m WHERE m.role='assistant' AND (instr(m.usage_json, '"cost_scope"') > 0 OR instr(m.usage_json, '"usage_scope"') > 0) AND m.thread_id IN (?, ?) AND m.created_at < ?` + usageOrderBy,
			args:  []any{"t1", "t2", "2026-07-01T00:00:00"},
			want:  "USING COVERING INDEX idx_messages_assistant_scoped_usage",
		},
		{
			name:  "all",
			query: "SELECT m.thread_id, m.author_label, m.usage_json, m.created_at FROM messages m WHERE m.role='assistant' AND m.created_at < ?" + usageOrderBy,
			args:  []any{"2026-07-08T00:00:00"},
			want:  "USING COVERING INDEX idx_messages_assistant_usage",
		},
	} {
		plan := explainPlan(tc.query, tc.args...)
		if !strings.Contains(plan, tc.want) {
			t.Fatalf("%s query plan missed covering index:\nwant substring: %s\ngot:\n%s", tc.name, tc.want, plan)
		}
	}

	project, activeThread := createProject(t, d)
	inactiveThread, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Inactive scoped"})
	check(t, err)
	unlabeledThread, err := d.CreateThread(model.Thread{ProjectID: project.ID, Title: "Unlabeled scoped", Driver: "codex"})
	check(t, err)

	// Populate ~16 MB of overflow pages in tool_calls_json/content across historical rows.
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	largeToolJSON := fmt.Sprintf(`[{"id":"tc_1","name":"bash","output":%q}]`, strings.Repeat("x", 256*1024))
	largeContent := strings.Repeat("c", 16*1024)
	tx, err := d.conn.Begin()
	check(t, err)
	stmt, err := tx.Prepare(`INSERT INTO messages (id, thread_id, role, author_label, content, tool_calls_json, usage_json, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'done', ?)`)
	check(t, err)
	for i := range 50 {
		at := now.Add(-time.Duration(40-i/2) * 24 * time.Hour).Add(time.Duration(i) * time.Minute)
		_, err = stmt.Exec(fmt.Sprintf("msg_old_%02d", i), inactiveThread.ID, "assistant", "codex:model",
			largeContent, largeToolJSON,
			fmt.Sprintf(`{"input_tokens":%d,"usage_scope":"session","session_id":"old-sess","session_resumed":%t}`, 100*(i+1), i > 0),
			at.Format(time.RFC3339Nano))
		check(t, err)
	}
	// Pre-window baseline on activeThread (session "active-sess" at 200 tokens) + in-window delta (+75 tokens).
	_, err = stmt.Exec("msg_pre_active", activeThread.ID, "assistant", "codex:model",
		largeContent, largeToolJSON,
		`{"input_tokens":200,"usage_scope":"session","session_id":"active-sess","session_resumed":false}`,
		now.Add(-10*24*time.Hour).Format(time.RFC3339Nano))
	check(t, err)
	_, err = stmt.Exec("msg_in_active", activeThread.ID, "assistant", "codex:model",
		largeContent, largeToolJSON,
		`{"input_tokens":275,"usage_scope":"session","session_id":"active-sess","session_resumed":true}`,
		now.Add(-2*24*time.Hour).Format(time.RFC3339Nano))
	check(t, err)
	// Pre-window and in-window unlabeled rows inherit current thread driver.
	_, err = stmt.Exec("msg_pre_unlabeled", unlabeledThread.ID, "assistant", "",
		largeContent, largeToolJSON,
		`{"input_tokens":50,"usage_scope":"session","session_id":"unlabeled-sess","session_resumed":false}`,
		now.Add(-10*24*time.Hour).Format(time.RFC3339Nano))
	check(t, err)
	_, err = stmt.Exec("msg_in_unlabeled", unlabeledThread.ID, "assistant", "",
		largeContent, largeToolJSON,
		`{"input_tokens":80,"usage_scope":"session","session_id":"unlabeled-sess","session_resumed":true}`,
		now.Add(-time.Hour).Format(time.RFC3339Nano))
	check(t, err)
	// Non-assistant large row must be excluded.
	_, err = stmt.Exec("msg_user_big", activeThread.ID, "user", "",
		largeContent, largeToolJSON, `{"input_tokens":999999}`,
		now.Add(-30*time.Minute).Format(time.RFC3339Nano))
	check(t, err)
	check(t, stmt.Close())
	check(t, tx.Commit())

	// Window 7d should finish quickly and produce exact session deltas.
	start := time.Now()
	ledger7d, err := d.UsageLedger(t.Context(), now.Add(-7*24*time.Hour), now)
	elapsed := time.Since(start)
	check(t, err)
	equal(t, ledger7d.Totals.Turns, 2)
	equal(t, ledger7d.Totals.InputTokens, int64(105))
	if elapsed > 2*time.Second {
		t.Fatalf("7d UsageLedger on large-row DB was too slow: %v", elapsed)
	}

	// All-time window includes all 54 assistant turns (inactiveThread 5000 + active 275 + unlabeled 80 = 5355).
	ledgerAll, err := d.UsageLedger(t.Context(), time.Time{}, now)
	check(t, err)
	equal(t, ledgerAll.Totals.Turns, 54)
	equal(t, ledgerAll.Totals.InputTokens, int64(5355))

	// Degenerate window (until < since) returns an empty ledger cleanly.
	empty, err := d.UsageLedger(t.Context(), now, now.Add(-time.Second))
	check(t, err)
	equal(t, empty.Totals.Turns, 0)
	equal(t, len(empty.ByDriver), 0)

	// Expired context returns DeadlineExceeded without disrupting subsequent calls.
	expiredCtx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = d.UsageLedger(expiredCtx, now.Add(-7*24*time.Hour), now)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	after, err := d.UsageLedger(t.Context(), now.Add(-7*24*time.Hour), now)
	check(t, err)
	equal(t, after.Totals.Turns, 2)
	equal(t, after.Totals.InputTokens, int64(105))
}
