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
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestUsageThreadBatches(t *testing.T) {
	d := openTestDB(t)
	p, coord := createProject(t, d)
	// Keep the connection with the reduced variable limit in the read pool.
	d.roConn.SetMaxIdleConns(1)
	conn, err := d.roConn.Conn(t.Context())
	check(t, err)
	_, err = sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_VARIABLE_NUMBER, 500)
	check(t, err)
	check(t, conn.Close())

	ids := make([]string, 1002)
	for i := range ids {
		ids[i] = fmt.Sprintf("missing-%d", i)
	}
	for _, i := range []int{0, 500, 1000} {
		thread, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &coord.ID})
		check(t, err)
		ids[i] = thread.ID
		_, err = d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", WorkedMS: int64(i + 1),
			Usage: map[string]any{"output_tokens": i + 2}}, nil)
		check(t, err)
	}
	ids[1001] = ids[0]
	got, err := d.ThreadUsage(t.Context(), ids)
	check(t, err)
	equal(t, len(got), 3)
	for _, i := range []int{0, 500, 1000} {
		total := got[ids[i]]
		equal(t, total.Turns, 1)
		equal(t, total.WorkedMS, int64(i+1))
		equal(t, total.OutputTokens, int64(i+2))
	}
}

func TestUsageReportOutcomesAndWindow(t *testing.T) {
	d := openTestDB(t)
	until := time.Date(2026, 7, 8, 12, 0, 0, 500, time.UTC)
	since := until.Add(-7 * 24 * time.Hour)
	_, empty, err := d.UsageReport(t.Context(), time.Time{}, until)
	check(t, err)
	equal(t, empty.ByModel == nil, false)
	equal(t, len(empty.ByModel), 0)
	equal(t, empty.WasteRatio, 0.0)
	equal(t, empty.Workers, usage.WorkerOutcomes{})

	p, coord := createProject(t, d)
	worker := func(status string, updated time.Time) string {
		t.Helper()
		th, err := d.CreateThread(model.Thread{ProjectID: p.ID, Status: status})
		check(t, err)
		_, err = d.conn.Exec("UPDATE threads SET updated_at=? WHERE id=?", updated.Format(time.RFC3339Nano), th.ID)
		check(t, err)
		return th.ID
	}
	resolved, done := worker("resolved", since), worker("done", until)
	failed, stopped := worker("error", until), worker("idle", until)
	active := worker("running", until)
	worker("done", since.Add(-time.Nanosecond))
	worker("resolved", until.Add(time.Nanosecond))
	add := func(thread, label, status, raw, notice string, at time.Time) {
		t.Helper()
		_, err := d.conn.Exec(`INSERT INTO messages(id,thread_id,role,author_label,status,usage_json,runtime_notice,created_at)
			VALUES(?,?,'assistant',?,?,?,?,?)`, newID("msg"), thread, label, status, raw, notice, at.Format(time.RFC3339Nano))
		check(t, err)
	}
	// Only the 20-token delta belongs to the failed turn. Its worker later succeeded.
	add(resolved, "codex:alpha", "done", `{"usage_scope":"session","session_id":"s","input_tokens":100}`, `{"reason":"fallback"}`, since.Add(-time.Hour))
	add(resolved, "codex:alpha", "error", `{"usage_scope":"session","session_id":"s","input_tokens":120,"session_resumed":true}`, "", since)
	add(resolved, "codex:alpha", "done", `{"usage_scope":"turn","input_tokens":80,"output_tokens":10,"cache_read_tokens":50,"thinking_tokens":7}`, `{"reason":"fallback"}`, until)
	add(done, "pi:beta", "done", `{"output_tokens":10}`, "invalid", until)
	add(stopped, "pi:beta", "interrupted", `{"input_tokens":5}`, "", until)
	add(failed, "pi:beta", "error", `{"input_tokens":15}`, `{"retry":true}`, until)
	add(active, "pi:gamma", "streaming", `{"input_tokens":4}`, "", until)
	add(coord.ID, "pi:beta", "done", `{"output_tokens":6}`, "", until)
	add(coord.ID, "pi:beta", "error", `{"input_tokens":999}`, "", until.Add(time.Nanosecond))
	ledger, e, err := d.UsageReport(t.Context(), since, until)
	check(t, err)
	equal(t, e.TotalTokens, ledger.Totals.InputTokens+ledger.Totals.OutputTokens)
	equal(t, e.TotalTokens, int64(100))
	equal(t, e.CompletedTurns, 3)
	equal(t, e.FailedTurns, 3)
	equal(t, e.WastedTokens, int64(40))
	equal(t, e.WasteRatio, 0.4)
	equal(t, e.FallbackSwitches, 1)
	equal(t, e.Workers, usage.WorkerOutcomes{Resolved: 1, Done: 1, Failed: 1, Cancelled: 1, Active: 1,
		CompletionRate: 0.5, AvgTokensPerCompletedWorker: 35})
	equal(t, len(e.ByModel), 3)
	equal(t, e.ByModel[0], usage.ModelEfficiency{Driver: "codex", Model: "alpha", CompletedTurns: 1,
		FailedTurns: 1, PassRate: 0.5, TotalTokens: 60, AvgTokensPerTurn: 30, WastedTokens: 20})
	equal(t, e.ByModel[1], usage.ModelEfficiency{Driver: "pi", Model: "beta", CompletedTurns: 2,
		FailedTurns: 2, PassRate: 0.5, TotalTokens: 36, AvgTokensPerTurn: 9, WastedTokens: 20})
	equal(t, e.ByModel[2], usage.ModelEfficiency{Driver: "pi", Model: "gamma", TotalTokens: 4, AvgTokensPerTurn: 4})
}

func TestUsageReportRanksModelsWithoutTruncatingTotals(t *testing.T) {
	d := openTestDB(t)
	_, coord := createProject(t, d)
	for i := 21; i >= 0; i-- {
		_, err := d.CreateMessage(model.Message{ThreadID: coord.ID, Role: "assistant",
			AuthorLabel: fmt.Sprintf("pi:model-%02d", i), Usage: map[string]any{"input_tokens": 1}}, nil)
		check(t, err)
	}
	_, e, err := d.UsageReport(t.Context(), time.Time{}, time.Now().UTC())
	check(t, err)
	equal(t, e.TotalTokens, int64(22))
	equal(t, e.CompletedTurns, 22)
	equal(t, len(e.ByModel), 20)
	for i, row := range e.ByModel {
		equal(t, row.Model, fmt.Sprintf("model-%02d", i))
	}
}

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
	b, err := d.BudgetUsage(t.Context(), thread.ProjectID, thread.ID, now.Add(-24*time.Hour), now)
	check(t, err)
	equal(t, b.Thread, ledger.Totals)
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

	// Ledger and baseline reads stay on covering indexes. Only in-window
	// outcomes need table lookups for status and runtime notices.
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
			name:  "worker_outcomes",
			query: workerOutcomesQuery,
			args:  []any{"2026-07-01T00:00:00", "2026-07-08T00:00:00"},
			want:  "SEARCH t USING INDEX idx_threads_project (project_id=? AND role=? AND updated_at>? AND updated_at<?)",
		},
		{
			name:  "window",
			query: "SELECT m.thread_id, m.author_label, m.usage_json, m.created_at FROM messages m WHERE m.role='assistant' AND m.created_at >= ? AND m.created_at < ?" + usageOrderBy,
			args:  []any{"2026-07-01T00:00:00", "2026-07-08T00:00:00"},
			want:  "USING COVERING INDEX idx_messages_assistant_usage",
		},
		{
			name:  "window_outcomes",
			query: "SELECT " + reportColumns + " FROM messages m WHERE m.role='assistant' AND m.created_at >= ? AND m.created_at < ?" + usageOrderBy,
			args:  []any{"2026-07-01T00:00:00", "2026-07-08T00:00:00"},
			want:  "USING INDEX idx_messages_assistant_usage",
		},
		{
			name:  "historical_baselines",
			query: `SELECT ` + ledgerColumns + ` FROM messages m INDEXED BY idx_messages_assistant_usage WHERE m.role='assistant' AND m.thread_id IN (?, ?) AND m.created_at < ?` + usageOrderBy,
			args:  []any{"t1", "t2", "2026-07-01T00:00:00"},
			want:  "USING COVERING INDEX idx_messages_assistant_usage",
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
			t.Fatalf("%s query plan missed expected index:\nwant substring: %s\ngot:\n%s", tc.name, tc.want, plan)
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
	for _, window := range []usage.Window{"7d", "30d", "all"} {
		since, _ := window.Bounds(now)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		ledger, e, err := d.UsageReport(ctx, since, now)
		cancel()
		check(t, err)
		equal(t, e.CompletedTurns, ledger.Totals.Turns)
		equal(t, e.TotalTokens, ledger.Totals.InputTokens)
	}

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

func TestUsageLegacyCutoffsAndMixedAccounting(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	until := time.Date(2026, 8, 10, 12, 0, 0, 400000000, time.UTC)
	add := func(at time.Time, status, raw string) {
		t.Helper()
		_, err := d.conn.Exec(`INSERT INTO messages(id,thread_id,role,author_label,status,usage_json,created_at)
   VALUES(?,?,'assistant','agy:model',?,?,?)`, newID("msg"), thread.ID, status, raw, at.Format(time.RFC3339Nano))
		check(t, err)
	}
	add(until.Add(-32*24*time.Hour), "done", `{"input_tokens":6000000,"output_tokens":60,"cache_read_tokens":70,"thinking_tokens":4,"cost_usd":1}`)
	add(until.Add(-9*24*time.Hour), "done", `{"input_tokens":8000000,"output_tokens":80,"cache_read_tokens":90,"thinking_tokens":6,"cost_usd":2}`)
	add(until.Add(-24*time.Hour-time.Nanosecond), "done", `{"input_tokens":10000000,"output_tokens":100,"cache_read_tokens":110,"thinking_tokens":8,"cost_usd":3}`)
	add(until.Add(-24*time.Hour), "error", `{"input_tokens":10100000,"output_tokens":105,"cache_read_tokens":115,"thinking_tokens":10,"cost_usd":3.5}`)
	for _, tc := range []struct {
		window                   usage.Window
		turns                    int
		in, out, cache, thinking int64
		cost                     float64
	}{
		{"today", 1, 100000, 5, 5, 2, 0.5}, {"7d", 2, 2100000, 25, 25, 4, 1.5}, {"30d", 3, 4100000, 45, 45, 6, 2.5}, {"all", 4, 10100000, 105, 115, 10, 3.5},
	} {
		t.Run(string(tc.window), func(t *testing.T) {
			since, _ := tc.window.Bounds(until)
			l, e, err := d.UsageReport(t.Context(), since, until)
			check(t, err)
			only, err := d.UsageLedger(t.Context(), since, until)
			check(t, err)
			equal(t, only.Totals, l.Totals)
			equal(t, l.Totals.Turns, tc.turns)
			equal(t, l.Totals.InputTokens, tc.in)
			equal(t, l.Totals.OutputTokens, tc.out)
			equal(t, l.Totals.CacheReadTokens, tc.cache)
			equal(t, l.Totals.ThinkingTokens, tc.thinking)
			equal(t, l.Totals.ReportedCostUSD, tc.cost)
			equal(t, e.TotalTokens, tc.in+tc.out)
			equal(t, e.ByModel[0].AvgTokensPerTurn, float64(tc.in+tc.out)/float64(tc.turns))
			equal(t, e.WastedTokens, int64(100005))
		})
	}
	add(until.Add(-3*time.Hour), "done", `{"input_tokens":20,"output_tokens":110,"cache_read_tokens":7,"cost_usd":0.25}`)
	add(until.Add(-2*time.Hour), "done", `{"accounting":"delta","input_tokens":7,"output_tokens":3,"cache_read_tokens":2,"cost_usd":0.125}`)
	add(until.Add(-time.Hour), "done", `{"input_tokens":28,"output_tokens":113,"cache_read_tokens":9,"cost_usd":0.5}`)
	totals, err := d.ThreadUsage(t.Context(), []string{thread.ID})
	check(t, err)
	l, err := d.UsageLedger(t.Context(), time.Time{}, until)
	check(t, err)
	equal(t, totals[thread.ID].Totals, l.Totals)
	equal(t, l.Totals.InputTokens, int64(10100035))
	equal(t, l.Totals.OutputTokens, int64(221))
	equal(t, l.Totals.CacheReadTokens, int64(126))
	equal(t, l.Totals.ReportedCostUSD, 4.125)
}

func TestUsageDriverSemanticsAndComparison(t *testing.T) {
	d := openTestDB(t)
	p, parent := createProject(t, d)
	g, err := d.CreateComparison(model.WorkerComparison{ProjectID: p.ID, ParentThreadID: parent.ID}, []model.Thread{{
		ProjectID: p.ID, ParentThreadID: &parent.ID, Role: "worker", AccessMode: model.AccessReadOnly, PinRuntime: true, WorkspaceMode: "shared", Driver: "codex",
	}})
	check(t, err)
	id := g.Candidates[0].ThreadID
	add := func(driver string, raw map[string]any, write bool) map[string]any {
		t.Helper()
		m := model.Message{ThreadID: id, Role: "assistant", AuthorLabel: driver + ":sample"}
		if !write {
			m.Usage = raw
		}
		msg, err := d.CreateMessage(m, nil)
		check(t, err)
		if write {
			out, err := d.RecordTurnUsage(id, msg.ID, driver, raw)
			check(t, err)
			equal(t, out["accounting"], any("delta"))
			return out
		}
		return nil
	}
	// Early Codex was anonymous and cumulative, then explicitly session scoped.
	add("codex", map[string]any{"input_tokens": 100, "cache_read_tokens": 70, "output_tokens": 4}, false)
	add("codex", map[string]any{"input_tokens": 200, "cache_read_tokens": 150, "output_tokens": 7}, false)
	add("codex", map[string]any{"input_tokens": 230, "cache_read_tokens": 170, "output_tokens": 9, "usage_scope": "session", "session_id": "c", "session_resumed": true}, false)
	add("codex", map[string]any{"input_tokens": 40, "cache_read_tokens": 30, "output_tokens": 1, "usage_scope": "turn"}, false)
	for _, input := range []int{100, 70} {
		out := add("codex", map[string]any{"input_tokens": input, "cache_read_tokens": input - 10, "cache_creation_tokens": 3, "output_tokens": 2, "usage_scope": "turn"}, true)
		equal(t, out["input_tokens"], any(int64(7)))
	}
	for _, cost := range []float64{1, 1.5} {
		add("claude", map[string]any{"input_tokens": 5, "cache_read_tokens": 100, "cost_usd": cost, "cost_scope": "session", "session_id": "s"}, true)
	}
	add("pi", map[string]any{"input_tokens": 6, "cache_read_tokens": 8, "cache_write_tokens": 4, "cost_usd": 5.0, "provider_cost_usd": 0.25}, true)
	add("agy", map[string]any{"input_tokens": 3}, true)
	add("pi", map[string]any{"input_tokens": 1, "cost_usd": 4.0}, true)
	add("agy", map[string]any{"input_tokens": 10}, true)
	l, e, err := d.UsageReport(t.Context(), time.Time{}, time.Now().Add(time.Minute))
	check(t, err)
	totals, err := d.ThreadUsage(t.Context(), []string{id})
	check(t, err)
	equal(t, l.Totals, totals[id].Totals)
	b, err := d.BudgetUsage(t.Context(), p.ID, id, time.Time{}, time.Now().Add(time.Minute))
	check(t, err)
	equal(t, b.Thread, l.Totals)
	equal(t, b.Project, l.Totals)
	equal(t, l.Totals.InputTokens, int64(114))
	equal(t, l.Totals.OutputTokens, int64(14))
	equal(t, l.Totals.ReportedCostUSD, 1.75)
	equal(t, e.TotalTokens, int64(128))
	result, err := d.FinishComparisonCandidate(g.ID, id, "done", func(model.WorkerComparison) string { return "ready" })
	check(t, err)
	c := result.Candidates[0]
	equal(t, c.InputTokens, l.Totals.InputTokens)
	equal(t, c.OutputTokens, l.Totals.OutputTokens)
	equal(t, c.CacheReadTokens, l.Totals.CacheReadTokens)
	equal(t, c.CacheCreationTokens, l.Totals.CacheCreationTokens)
	equal(t, c.CostUSD, l.Totals.ReportedCostUSD)
	_, err = d.conn.Exec("UPDATE worker_comparison_candidates SET metrics_json='{}' WHERE thread_id=?", id)
	check(t, err)
	add("agy", map[string]any{"input_tokens": 10000}, true)
	frozen, err := d.GetComparison(g.ID, false)
	check(t, err)
	equal(t, frozen.Candidates[0].InputTokens, c.InputTokens)
	equal(t, frozen.Candidates[0].CostUSD, c.CostUSD)
}

func TestUsageResumeAcrossUpgradeAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	d, err := Open(path, "")
	check(t, err)
	_, thread := createProject(t, d)
	for _, input := range []int{80, 100} {
		_, err = d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", AuthorLabel: "agy:model", Usage: map[string]any{"input_tokens": input, "output_tokens": input / 10, "cost_usd": input / 20}}, nil)
		check(t, err)
	}
	check(t, d.AddThreadTokens(thread.ID, 180, 18))
	got, err := d.GetThread(thread.ID)
	check(t, err)
	equal(t, got.TotalInputTokens, 100)
	for _, input := range []int{120, 140} {
		check(t, d.Close())
		d, err = Open(path, "")
		check(t, err)
		m, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", AuthorLabel: "agy:model"}, nil)
		check(t, err)
		out, err := d.RecordTurnUsage(thread.ID, m.ID, "agy", map[string]any{"session_id": "a", "session_resumed": true, "usage_scope": "session", "input_tokens": input, "output_tokens": input / 10, "cost_usd": input / 20})
		check(t, err)
		equal(t, out["input_tokens"], any(int64(20)))
		equal(t, out["cost_usd"], any(1.0))
		var in, output int
		check(t, d.conn.QueryRow("SELECT total_input_tokens,total_output_tokens FROM threads WHERE id=?", thread.ID).Scan(&in, &output))
		equal(t, in, input)
		equal(t, output, input/10)
	}
	check(t, d.Close())
}

func TestUsageRepeatedCheckpointsPreserveCost(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	for _, driver := range []string{"agy", "pi", "claude"} {
		msg, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", AuthorLabel: driver + ":model"}, nil)
		check(t, err)
		for i := 1; i <= 2; i++ {
			data := map[string]any{"input_tokens": 10, "cost_usd": i}
			switch driver {
			case "agy":
				data["input_tokens"] = i * 10
			case "pi":
				data["provider_cost_usd"] = 1
			case "claude":
				data["session_id"], data["cost_scope"], data["turn_cost_usd"] = "a", "session", 1
			}
			_, err = d.RecordTurnUsage(thread.ID, msg.ID, driver, data)
			check(t, err)
		}
	}
	l, err := d.UsageLedger(t.Context(), time.Time{}, time.Now().Add(time.Minute))
	check(t, err)
	equal(t, l.Totals.InputTokens, int64(60))
	equal(t, l.Totals.ReportedCostUSD, 6.0)
}

func TestBudgetUsageLiveAndHistorical(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	now := time.Now().UTC()
	for idx, status := range []string{"done", "streaming", "done"} {
		row, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Status: status, AuthorLabel: "codex:test", Usage: map[string]any{"input_tokens": 100 + idx*20, "cache_read_tokens": 20 + idx*5, "usage_scope": "session", "session_id": "a", "session_resumed": idx > 0}}, nil)
		check(t, err)
		_, err = d.conn.Exec("UPDATE messages SET created_at=? WHERE id=?", now.Add(time.Duration(idx-3)*time.Hour).Format(time.RFC3339Nano), row.ID)
		check(t, err)
	}
	_, err := d.UpdateThread(thread.ID, model.ThreadPatch{Status: pointer("running")})
	check(t, err)
	b, err := d.BudgetUsage(t.Context(), thread.ProjectID, thread.ID, now.Add(-90*time.Minute), now)
	check(t, err)
	equal(t, b.Project.InputTokens, int64(30))
	equal(t, b.Thread.CacheReadTokens, int64(10))
	equal(t, b.Thread.Turns, 2)
}

func TestUsageAssistantAuthorLabel(t *testing.T) {
	d := openTestDB(t)
	_, thread := createProject(t, d)
	equal(t, model.AssistantAuthorLabel("agy", "  "), "agy")
	equal(t, model.AssistantAuthorLabel("agy", "gemini-4-neon-high"), "agy:gemini-4-neon-high")
	for _, label := range []string{model.AssistantAuthorLabel("agy", ""), "agy:"} {
		_, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Status: "done",
			AuthorLabel: label, Usage: map[string]any{"input_tokens": 7, "usage_scope": "turn"}}, nil)
		check(t, err)
	}
	_, err := d.UpdateThread(thread.ID, model.ThreadPatch{Driver: pointer("codex"), Model: pointer("other")})
	check(t, err)
	until := time.Now().UTC()
	report, efficiency, err := d.UsageReport(t.Context(), time.Time{}, until)
	check(t, err)
	ledger, err := d.UsageLedger(t.Context(), time.Time{}, until)
	check(t, err)
	for _, l := range []usage.Ledger{report, ledger} {
		equal(t, len(l.ByDriver), 1)
		equal(t, l.ByDriver[0].Driver, "agy")
		equal(t, len(l.ByModel), 1)
		equal(t, l.ByModel[0].Model, "")
		equal(t, l.ByModel[0].Turns, 2)
		equal(t, l.ByModel[0].InputTokens, int64(14))
	}
	equal(t, len(efficiency.ByModel), 1)
	equal(t, efficiency.ByModel[0].Driver, "agy")
	equal(t, efficiency.ByModel[0].Model, "")
	equal(t, efficiency.ByModel[0].CompletedTurns, 2)
}
