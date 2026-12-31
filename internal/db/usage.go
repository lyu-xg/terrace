package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

func migrateUsageIndexes(tx *sql.Tx) error {
	_, err := tx.Exec(`
		CREATE INDEX IF NOT EXISTS idx_messages_assistant_usage
		ON messages(role, created_at, thread_id, author_label, usage_json)
		WHERE role = 'assistant';

		CREATE INDEX IF NOT EXISTS idx_messages_assistant_scoped_usage
		ON messages(role, thread_id, created_at, author_label, usage_json)
		WHERE role = 'assistant'
		  AND (instr(usage_json, '"cost_scope"') > 0 OR instr(usage_json, '"usage_scope"') > 0);

		CREATE INDEX IF NOT EXISTS idx_threads_usage
		ON threads(id, project_id, driver, model);
	`)
	return err
}

type persistedUsage struct {
	SessionTotals json.RawMessage `json:"session_totals"`
	Accounting    string          `json:"accounting"`
	Input         json.RawMessage `json:"input_tokens"`
	Output        json.RawMessage `json:"output_tokens"`
	CacheRead     json.RawMessage `json:"cache_read_tokens"`
	CacheCreation json.RawMessage `json:"cache_creation_tokens"`
	CacheWrite    json.RawMessage `json:"cache_write_tokens"` // Older Pi messages
	Thinking      json.RawMessage `json:"thinking_tokens"`
	Cost          json.RawMessage `json:"cost_usd"`
	ProviderCost  json.RawMessage `json:"provider_cost_usd"`
	TurnCost      json.RawMessage `json:"turn_cost_usd"`
	UsageScope    string          `json:"usage_scope"`
	CostScope     string          `json:"cost_scope"`
	Session       string          `json:"session_id"`
	Resumed       bool            `json:"session_resumed"`
}

type usageModel struct{ driver, model string }
type usageModelStats struct {
	usage.ModelTotals
	outcome usage.ModelEfficiency
}
type usageSession struct{ thread, driver, session string }

// Named sessions can resume after another one. Older snapshots have no
// session ID, so their baseline only survives a contiguous run of a driver.
type usageHistory struct {
	named map[usageSession]*usageWatermark
	last  map[string]*usageWatermark
}

func newUsageHistory() *usageHistory {
	return &usageHistory{map[usageSession]*usageWatermark{}, map[string]*usageWatermark{}}
}

type usageThreadMeta struct {
	projectID   string
	projectName string
	driver      string
	model       string
}

type usageWindowRow struct {
	threadID         string
	status           string
	fallback         bool
	historicalDriver string
	driver           string
	model            string
	projectID        string
	projectName      string
	at               time.Time
	data             persistedUsage
}

const usageOrderBy = `
	ORDER BY substr(m.created_at, 1, 19),
	         rtrim(rtrim(rtrim(substr(m.created_at, 20), 'Z'), '0'), '.'), m.rowid`

// Only the in-window report needs the two non-indexed outcome fields.
// Keep ledger-only reads and historical session baselines on covering indexes.
const usageColumns = `m.thread_id, m.author_label, m.usage_json, m.created_at, `
const ledgerColumns = usageColumns + `'', 0`
const reportColumns = usageColumns + `m.status, CASE WHEN json_valid(m.runtime_notice)
	THEN json_extract(m.runtime_notice,'$.reason') IS 'fallback' ELSE 0 END`

// UsageReport computes both projections from the same WAL snapshot and the
// same per-turn session deltas. Only persisted assistant rows count as turns.
func (d *Database) UsageReport(ctx context.Context, since, until time.Time) (usage.Ledger, usage.UsageEfficiency, error) {
	e := usage.UsageEfficiency{ByModel: []usage.ModelEfficiency{}}
	ledger, err := d.usageLedger(ctx, since, until, &e)
	return ledger, e, err
}

// UsageLedger projects exactly one row per persisted assistant turn. Cumulative
// snapshots outside the window initialize baselines without adding to totals.
func (d *Database) UsageLedger(ctx context.Context, since, until time.Time) (usage.Ledger, error) {
	return d.usageLedger(ctx, since, until, nil)
}

func (d *Database) usageLedger(ctx context.Context, since, until time.Time, efficiency *usage.UsageEfficiency) (usage.Ledger, error) {
	const second = "2006-01-02T15:04:05"
	ledger := usage.Ledger{ByDriver: []usage.DriverTotals{}, ByModel: []usage.ModelTotals{}, ByProject: []usage.ProjectTotals{}}
	if !since.IsZero() && until.Before(since) {
		if err := ctx.Err(); err != nil {
			return usage.Ledger{}, err
		}
		return ledger, nil
	}

	// Use the dedicated read-only WAL pool inside a single snapshot transaction
	// so ledger scans never contend with the write connection and all covering
	// index reads see a consistent point in time.
	tx, err := d.roConn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return usage.Ledger{}, err
	}
	defer tx.Rollback()

	threadMeta, err := loadUsageThreadMeta(ctx, tx)
	if err != nil {
		return usage.Ledger{}, err
	}

	upper := until.UTC().Truncate(time.Second).Add(time.Second).Format(second)
	lower := since.UTC().Format(second)
	columns := ledgerColumns
	var completedWorkers map[string]bool
	var workerTokens int64
	if efficiency != nil {
		columns = reportColumns
		completedWorkers, err = workerOutcomes(ctx, tx, lower, upper, since, until, &efficiency.Workers)
		if err != nil {
			return usage.Ledger{}, err
		}
	}
	drivers := map[string]*usage.DriverTotals{}
	models := map[usageModel]*usageModelStats{}
	projects := map[string]*usage.ProjectTotals{}
	sessions := newUsageHistory()

	addRow := func(row usageWindowRow) {
		turn := row.totals(sessions)
		if row.at.Before(since) {
			return
		}
		if drivers[row.driver] == nil {
			drivers[row.driver] = &usage.DriverTotals{Driver: row.driver}
		}
		attribution := usageModel{row.driver, row.model}
		if models[attribution] == nil {
			models[attribution] = &usageModelStats{ModelTotals: usage.ModelTotals{Driver: row.driver, Model: row.model}}
		}
		if projects[row.projectID] == nil {
			projects[row.projectID] = &usage.ProjectTotals{ProjectID: row.projectID, ProjectName: row.projectName}
		}
		ledger.Totals.Add(turn)
		drivers[row.driver].Add(turn)
		models[attribution].Add(turn)
		projects[row.projectID].Add(turn)
		if efficiency != nil {
			tokens := turn.InputTokens + turn.OutputTokens
			if completedWorkers[row.threadID] {
				workerTokens += tokens
			}
			if row.fallback {
				efficiency.FallbackSwitches++
			}
			outcome := &models[attribution].outcome
			switch row.status {
			case "done":
				outcome.CompletedTurns++
			case "error", "interrupted", "cancelled", "failed":
				outcome.FailedTurns++
				outcome.WastedTokens += tokens
			}
		}
	}

	if since.IsZero() {
		rows, err := tx.QueryContext(ctx, `
			SELECT `+columns+`
			FROM messages m
			WHERE m.role='assistant' AND m.created_at < ?`+usageOrderBy, upper)
		if err != nil {
			return usage.Ledger{}, err
		}
		defer rows.Close()
		for rows.Next() {
			row, ok, err := scanUsageRow(rows, threadMeta, until)
			if err != nil {
				return usage.Ledger{}, err
			}
			if !ok {
				continue
			}
			addRow(row)
		}
		if err := rows.Err(); err != nil {
			return usage.Ledger{}, err
		}
	} else {
		windowRows, scopedThreads, err := queryWindowUsageRows(ctx, tx, threadMeta, columns, lower, upper, since, until)
		if err != nil {
			return usage.Ledger{}, err
		}
		if len(scopedThreads) > 0 {
			if err := seedSessionBaselines(ctx, tx, threadMeta, scopedThreads, lower, since, until, sessions); err != nil {
				return usage.Ledger{}, err
			}
		}
		for _, row := range windowRows {
			addRow(row)
		}
	}

	for _, row := range drivers {
		ledger.ByDriver = append(ledger.ByDriver, *row)
	}
	for _, row := range models {
		ledger.ByModel = append(ledger.ByModel, row.ModelTotals)
		if efficiency != nil {
			addModelEfficiency(efficiency, row)
		}
	}
	if efficiency != nil {
		finishEfficiency(efficiency, workerTokens)
	}
	for _, row := range projects {
		if row.ProjectID == model.ChatProjectID {
			row.ProjectID = ""
			row.ProjectName = "Chat"
			row.Kind = "chat"
		}
		ledger.ByProject = append(ledger.ByProject, *row)
	}
	slices.SortFunc(ledger.ByDriver, func(a, b usage.DriverTotals) int { return cmp.Compare(a.Driver, b.Driver) })
	slices.SortFunc(ledger.ByModel, func(a, b usage.ModelTotals) int {
		return cmp.Or(cmp.Compare(a.Driver, b.Driver), cmp.Compare(a.Model, b.Model))
	})
	slices.SortFunc(ledger.ByProject, func(a, b usage.ProjectTotals) int {
		return cmp.Or(cmp.Compare(a.ProjectName, b.ProjectName), cmp.Compare(a.ProjectID, b.ProjectID))
	})
	return ledger, nil
}

// Keep projects in the outer loop so SQLite can seek idx_threads_project
// by project, role and time range even without ANALYZE statistics.
const workerOutcomesQuery = `
	SELECT t.id, t.updated_at, t.status, ` + idleTurnStatus + `
	FROM projects p CROSS JOIN threads t ON t.project_id=p.id
	WHERE t.role='worker' AND t.updated_at>=? AND t.updated_at<?`

// Worker outcomes are current states of workers updated in the window, not
// counts of transitions. As in Overview, a stopped turn can leave a worker idle.
func workerOutcomes(ctx context.Context, tx *sql.Tx, lower, upper string, since, until time.Time, w *usage.WorkerOutcomes) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, workerOutcomesQuery, lower, upper)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	completed := make(map[string]bool)
	for rows.Next() {
		var id, updated, status, last string
		if err := rows.Scan(&id, &updated, &status, &last); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339Nano, updated)
		if err != nil || at.Before(since) || at.After(until) {
			continue
		}
		if status == "idle" && last == "interrupted" {
			status = last
		}
		switch status {
		case "resolved":
			w.Resolved++
			completed[id] = true
		case "done":
			w.Done++
			completed[id] = true
		case "error", "failed":
			w.Failed++
		case "interrupted", "cancelled":
			w.Cancelled++
		default:
			w.Active++
		}
	}
	return completed, rows.Err()
}

func addModelEfficiency(e *usage.UsageEfficiency, row *usageModelStats) {
	m := row.outcome
	m.Driver, m.Model = row.Driver, row.Model
	m.TotalTokens = row.InputTokens + row.OutputTokens
	// Every model here has at least one recorded turn. Streaming rows
	// contribute to recorded volume but have no pass/fail outcome yet.
	m.AvgTokensPerTurn = float64(m.TotalTokens) / float64(row.Turns)
	if terminal := m.CompletedTurns + m.FailedTurns; terminal > 0 {
		m.PassRate = float64(m.CompletedTurns) / float64(terminal)
	}
	e.CompletedTurns += m.CompletedTurns
	e.FailedTurns += m.FailedTurns
	e.TotalTokens += m.TotalTokens
	e.WastedTokens += m.WastedTokens
	e.ByModel = append(e.ByModel, m)
}

func finishEfficiency(e *usage.UsageEfficiency, workerTokens int64) {
	if e.TotalTokens > 0 {
		e.WasteRatio = float64(e.WastedTokens) / float64(e.TotalTokens)
	}
	w := &e.Workers
	completed := w.Resolved + w.Done
	if terminal := completed + w.Failed + w.Cancelled; terminal > 0 {
		w.CompletionRate = float64(completed) / float64(terminal)
	}
	if completed > 0 {
		w.AvgTokensPerCompletedWorker = float64(workerTokens) / float64(completed)
	}
	slices.SortFunc(e.ByModel, func(a, b usage.ModelEfficiency) int {
		return cmp.Or(cmp.Compare(b.TotalTokens, a.TotalTokens), cmp.Compare(a.Driver, b.Driver), cmp.Compare(a.Model, b.Model))
	})
	e.ByModel = e.ByModel[:min(20, len(e.ByModel))]
}

func loadUsageThreadMeta(ctx context.Context, tx *sql.Tx) (map[string]usageThreadMeta, error) {
	projectNames := map[string]string{}
	pRows, err := tx.QueryContext(ctx, `SELECT id, name FROM projects`)
	if err != nil {
		return nil, err
	}
	for pRows.Next() {
		var id, name string
		if err := pRows.Scan(&id, &name); err != nil {
			pRows.Close()
			return nil, err
		}
		projectNames[id] = name
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return nil, err
	}
	pRows.Close()

	threads := map[string]usageThreadMeta{}
	tRows, err := tx.QueryContext(ctx, `SELECT id, project_id, driver, model FROM threads`)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()
	for tRows.Next() {
		var id, projectID, driver, model string
		if err := tRows.Scan(&id, &projectID, &driver, &model); err != nil {
			return nil, err
		}
		name, ok := projectNames[projectID]
		if !ok {
			continue
		}
		threads[id] = usageThreadMeta{
			projectID:   projectID,
			projectName: name,
			driver:      driver,
			model:       model,
		}
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	return threads, nil
}

// Bare runtime names and historical "driver:" labels both record an
// unspecified model. Other legacy labels (e.g. "Assistant") carry no runtime.
func usageRuntime(label string) (string, string) {
	driver, name, qualified := strings.Cut(label, ":")
	if !qualified {
		switch driver {
		case "agy", "claude", "codex", "pi":
		default:
			return "", ""
		}
	}
	return driver, strings.TrimSpace(name)
}

func scanUsageRow(rows *sql.Rows, threadMeta map[string]usageThreadMeta, until time.Time) (usageWindowRow, bool, error) {
	var threadID, label, raw, created, status string
	var fallback bool
	if err := rows.Scan(&threadID, &label, &raw, &created, &status, &fallback); err != nil {
		return usageWindowRow{}, false, err
	}
	meta, ok := threadMeta[threadID]
	if !ok {
		return usageWindowRow{}, false, nil
	}
	at, err := time.Parse(time.RFC3339Nano, created)
	if err != nil || at.After(until) {
		return usageWindowRow{}, false, nil
	}
	driver, model := meta.driver, meta.model
	historicalDriver, historicalModel := usageRuntime(label)
	if historicalDriver != "" {
		driver, model = historicalDriver, historicalModel
	}
	data := persistedUsage{}
	// Invalid legacy blobs count toward turns, with any valid individual
	// fields retained when a sibling field has an unexpected type.
	_ = json.Unmarshal([]byte(raw), &data)
	return usageWindowRow{
		threadID:         threadID,
		status:           status,
		fallback:         fallback,
		historicalDriver: historicalDriver,
		driver:           driver,
		model:            model,
		projectID:        meta.projectID,
		projectName:      meta.projectName,
		at:               at,
		data:             data,
	}, true, nil
}

func queryWindowUsageRows(ctx context.Context, tx *sql.Tx, threadMeta map[string]usageThreadMeta, columns, lower, upper string, since, until time.Time) ([]usageWindowRow, []string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT `+columns+`
		FROM messages m
		WHERE m.role='assistant' AND m.created_at >= ? AND m.created_at < ?`+usageOrderBy, lower, upper)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var windowRows []usageWindowRow
	scopedSet := map[string]struct{}{}
	for rows.Next() {
		row, ok, err := scanUsageRow(rows, threadMeta, until)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		windowRows = append(windowRows, row)
		if row.needsBaseline() && !row.at.Before(since) {
			scopedSet[row.threadID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(scopedSet) == 0 {
		return windowRows, nil, nil
	}
	scopedThreads := make([]string, 0, len(scopedSet))
	for id := range scopedSet {
		scopedThreads = append(scopedThreads, id)
	}
	slices.Sort(scopedThreads)
	return windowRows, scopedThreads, nil
}

const usageThreadBatchSize = 500

func seedSessionBaselines(ctx context.Context, tx *sql.Tx, threadMeta map[string]usageThreadMeta, scopedThreads []string, lower string, since, until time.Time, sessions *usageHistory) error {
	for batch := range slices.Chunk(scopedThreads, usageThreadBatchSize) {
		placeholders := strings.Repeat("?,", len(batch))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(batch)+1)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, lower)
		rows, err := tx.QueryContext(ctx, `
			SELECT `+ledgerColumns+`
			FROM messages m INDEXED BY idx_messages_assistant_usage
			WHERE m.role='assistant'
			  AND m.thread_id IN (`+placeholders+`)
			  AND m.created_at < ?`+usageOrderBy, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			row, ok, err := scanUsageRow(rows, threadMeta, until)
			if err != nil {
				rows.Close()
				return err
			}
			if !ok || !row.at.Before(since) {
				continue
			}
			_ = row.totals(sessions)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	return nil
}

// Before usage_scope, both agy and Codex persisted cumulative counters.
// Codex app-server now subtracts its rollout baseline before emitting "turn".
func (row usageWindowRow) cumulativeTokens() bool {
	return row.data.Accounting != "delta" && (row.data.UsageScope == "session" ||
		row.data.UsageScope == "" && (row.driver == "agy" || row.driver == "codex") &&
			(row.data.Input != nil || row.data.Output != nil || row.data.CacheRead != nil ||
				row.data.CacheCreation != nil || row.data.Thinking != nil || row.data.Cost != nil))
}

func (row usageWindowRow) cumulativeCost() bool {
	return row.data.Accounting != "delta" && (row.data.CostScope == "session" ||
		row.driver == "agy" && row.data.CostScope == "" && row.cumulativeTokens())
}

func (row usageWindowRow) needsBaseline() bool {
	return row.cumulativeTokens() || row.cumulativeCost()
}

func (h *usageHistory) baseline(row usageWindowRow) *usageWatermark {
	last := h.last[row.threadID]
	if last != nil && last.driver != row.driver {
		delete(h.last, row.threadID)
		last = nil
	}
	if !row.needsBaseline() {
		return nil
	}
	key := usageSession{row.threadID, row.driver, row.data.Session}
	b := h.named[key]
	if b == nil {
		b = &usageWatermark{driver: row.driver, session: key.session}
		// The first identified resume may follow a legacy anonymous row.
		if last != nil && last.session == "" && (key.session == "" || row.data.Resumed) {
			*b = *last
			b.session = key.session
		}
		if key.session != "" {
			h.named[key] = b
		}
	}
	h.last[row.threadID] = b
	return b
}

// ThreadUsage reads only metering columns for the selected page. Apply
// session deltas before splitting Codex's cache-inclusive input.
func (d *Database) ThreadUsage(ctx context.Context, ids []string) (map[string]usage.ThreadTotals, error) {
	result := make(map[string]usage.ThreadTotals, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	// Keep all batches on one snapshot, even as new turns are persisted.
	tx, err := d.roConn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for batch := range slices.Chunk(ids, usageThreadBatchSize) {
		if err := readThreadUsageBatch(ctx, tx, batch, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

type usageQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readThreadUsageBatch(ctx context.Context, tx usageQueryer, ids []string, result map[string]usage.ThreadTotals) error {
	return scanThreadUsage(ctx, tx, ids, result, nil)
}

func scanThreadUsage(ctx context.Context, tx usageQueryer, ids []string, result map[string]usage.ThreadTotals, meters map[string]*threadMeter) error {
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		// A single IN clause counts repeated IDs once. Preserve that across batches.
		if _, counted := result[id]; !counted {
			args = append(args, id)
		}
	}
	if len(args) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, threadUsageQuery+` AND m.thread_id IN (?`+strings.Repeat(",?", len(args)-1)+`)`+usageOrderBy, args...)
	if err != nil {
		return err
	}
	return scanThreadUsageRows(rows, result, meters)
}

const threadUsageQuery = `
	SELECT m.thread_id, t.driver, m.author_label, m.usage_json, m.worked_ms
	FROM messages m INDEXED BY idx_messages_thread JOIN threads t ON t.id = m.thread_id
	WHERE m.role = 'assistant'`

func scanThreadUsageRows(rows *sql.Rows, result map[string]usage.ThreadTotals, meters map[string]*threadMeter) error {
	defer rows.Close()
	sessions := newUsageHistory()
	for rows.Next() {
		var row usageWindowRow
		var label string
		var raw []byte
		var worked int64
		if err := rows.Scan(&row.threadID, &row.driver, &label, &raw, &worked); err != nil {
			return err
		}
		if driver, _ := usageRuntime(label); driver != "" {
			row.driver, row.historicalDriver = driver, driver
		}
		_ = json.Unmarshal(raw, &row.data)
		turn := row.totals(sessions)
		if meters != nil {
			meter := meters[row.threadID]
			meter.restore(row)
		}
		total := result[row.threadID]
		total.Add(turn)
		total.WorkedMS += worked
		result[row.threadID] = total
	}
	return rows.Err()
}

type usageWatermark struct {
	driver, session string
	tokens          [5]*int64
	cost            *float64
}

func (row usageWindowRow) totals(h *usageHistory) usage.Totals {
	return row.delta(h.baseline(row))
}

func (row usageWindowRow) delta(baseline *usageWatermark) usage.Totals {
	data := row.data
	turn := usage.Totals{Turns: 1}
	if data.CacheCreation == nil {
		data.CacheCreation = data.CacheWrite
	}
	counts := [...]json.RawMessage{data.Input, data.Output, data.CacheRead, data.CacheCreation, data.Thinking}
	targets := [...]*int64{&turn.InputTokens, &turn.OutputTokens, &turn.CacheReadTokens, &turn.CacheCreationTokens, &turn.ThinkingTokens}
	var values [5]*int64
	reset := false
	for i, raw := range counts {
		values[i] = usageNumber[int64](raw)
		if row.cumulativeTokens() && values[i] != nil && baseline.tokens[i] != nil && *values[i] < *baseline.tokens[i] {
			reset = true
		}
	}
	// A drop starts a new counter series, even if another field grew.
	// Claude result costs retain their separate high-water semantics.
	if reset && (row.driver == "agy" || row.driver == "codex") {
		baseline.tokens, baseline.cost = [5]*int64{}, nil
		data.Resumed = false
	}
	for i, count := range values {
		if count == nil {
			continue
		}
		turn.TurnsWithUsage = 1
		*targets[i] = *count
		if row.cumulativeTokens() {
			*targets[i] = usageDelta(count, &baseline.tokens[i], data.Resumed)
		}
	}
	// Codex's raw input includes cache hits. Split only after differencing.
	if row.driver == "codex" && data.Accounting != "delta" {
		turn.InputTokens = max(0, turn.InputTokens-turn.CacheReadTokens-turn.CacheCreationTokens)
	}

	cost := usageNumber[float64](data.ProviderCost)
	// Pi's cost_usd includes local estimates. Unlabeled legacy messages
	// have no cost provenance even when today's thread runtime is known.
	if cost == nil && row.historicalDriver != "" && row.historicalDriver != "pi" {
		cost = usageNumber[float64](data.Cost)
	}
	if cost != nil {
		turn.TurnsWithUsage = 1
		turn.ReportedCostUSD = *cost
		if row.cumulativeCost() {
			if row.driver == "agy" && baseline.cost != nil && *cost < *baseline.cost {
				baseline.cost, data.Resumed = nil, false
			}
			turn.ReportedCostUSD = usageDelta(cost, &baseline.cost, data.Resumed)
		}
	}
	if row.historicalDriver == "claude" {
		// Newer Claude releases provide a process-local delta. Its cumulative
		// result above still advances the baseline for later snapshots.
		if perTurn := usageNumber[float64](data.TurnCost); perTurn != nil {
			turn.TurnsWithUsage = 1
			turn.ReportedCostUSD = *perTurn
		}
	}
	return turn
}

func usageNumber[T int64 | float64](raw json.RawMessage) *T {
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil || value == nil || *value < 0 {
		return nil
	}
	return value
}

func usageDelta[T int64 | float64](current *T, prior **T, resumed bool) T {
	if *prior == nil {
		*prior = current
		if resumed {
			// A resumed session can predate Terrace or its usage telemetry.
			return 0
		}
		return *current
	}
	if *current <= **prior {
		return 0
	}
	delta := *current - **prior
	*prior = current
	return delta
}

type BudgetUsage = usage.BudgetUsage

// BudgetUsage attributes usage to assistant creation time like UsageLedger.
// Include live assistants even if they started before the rolling window.
func (d *Database) BudgetUsage(ctx context.Context, projectID, threadID string, since, until time.Time) (BudgetUsage, error) {
	result := BudgetUsage{ByThread: map[string]usage.Totals{}, CostDrivers: map[string]bool{}}
	tx, err := d.roConn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	meta := map[string]usageThreadMeta{}
	threads, err := tx.QueryContext(ctx, "SELECT id,driver,model FROM threads WHERE project_id=?", projectID)
	if err != nil {
		return result, err
	}
	defer threads.Close()
	for threads.Next() {
		var id string
		m := usageThreadMeta{projectID: projectID}
		if err := threads.Scan(&id, &m.driver, &m.model); err != nil {
			return result, err
		}
		meta[id] = m
	}
	if err := threads.Err(); err != nil {
		return result, err
	}
	const second = "2006-01-02T15:04:05"
	var oldest string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(min(m.created_at),'') FROM threads t CROSS JOIN messages m ON m.thread_id=t.id
 WHERE t.project_id=? AND (t.status='running' OR EXISTS (
 SELECT 1 FROM detached_turns d WHERE d.thread_id=t.id))
 AND m.role='assistant' AND m.status='streaming'`, projectID).Scan(&oldest)
	if err != nil {
		return result, err
	}
	lower := since.UTC().Format(second)
	if len(oldest) >= 19 {
		lower = min(lower, oldest[:19])
	}
	upper := until.UTC().Add(time.Second).Format(second)
	rows, err := tx.QueryContext(ctx, `SELECT `+usageColumns+`m.status,0 FROM messages m
 WHERE m.role='assistant' AND m.thread_id IN (SELECT id FROM threads WHERE project_id=?)
 AND m.created_at>=? AND m.created_at<?`+usageOrderBy, projectID, lower, upper)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	var window []usageWindowRow
	scoped := map[string]bool{}
	var ids []string
	for rows.Next() {
		row, ok, err := scanUsageRow(rows, meta, until)
		if err != nil {
			return result, err
		}
		if !ok {
			continue
		}
		window = append(window, row)
		if row.needsBaseline() && !scoped[row.threadID] {
			ids = append(ids, row.threadID)
			scoped[row.threadID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	history := newUsageHistory()
	if err := seedSessionBaselines(ctx, tx, meta, ids, lower, since, until, history); err != nil {
		return result, err
	}
	for _, row := range window {
		delta := row.totals(history)
		if row.at.Before(since) && row.status != "streaming" {
			continue
		}
		result.Project.Add(delta)
		t := result.ByThread[row.threadID]
		t.Add(delta)
		result.ByThread[row.threadID] = t
		if usageNumber[float64](row.data.ProviderCost) != nil ||
			row.historicalDriver == "claude" && usageNumber[float64](row.data.TurnCost) != nil ||
			row.historicalDriver != "" && row.historicalDriver != "pi" && usageNumber[float64](row.data.Cost) != nil {
			result.CostDrivers[row.driver] = true
		}
	}
	result.Thread = result.ByThread[threadID]
	return result, nil
}
