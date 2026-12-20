package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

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

// UsageLedger projects exactly one row per persisted assistant turn. Flagged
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
	sessions := map[usageSession]*usageWatermark{}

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
	historicalDriver, historicalModel, hasLabel := strings.Cut(label, ":")
	if !hasLabel {
		historicalDriver = ""
	}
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
		if row.data.isSessionScoped() && !row.at.Before(since) {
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

func seedSessionBaselines(ctx context.Context, tx *sql.Tx, threadMeta map[string]usageThreadMeta, scopedThreads []string, lower string, since, until time.Time, sessions map[usageSession]*usageWatermark) error {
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
			FROM messages m
			WHERE m.role='assistant'
			  AND (instr(m.usage_json, '"cost_scope"') > 0 OR instr(m.usage_json, '"usage_scope"') > 0)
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
			if !ok || !row.at.Before(since) || !row.data.isSessionScoped() {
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

func (row usageWindowRow) totals(sessions map[usageSession]*usageWatermark) usage.Totals {
	var baseline *usageWatermark
	if row.data.isSessionScoped() {
		key := usageSession{row.threadID, row.driver, row.data.Session}
		baseline = sessions[key]
		if baseline == nil {
			baseline = &usageWatermark{}
			sessions[key] = baseline
		}
	}
	return row.data.totals(row.historicalDriver, baseline)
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

func readThreadUsageBatch(ctx context.Context, tx *sql.Tx, ids []string, result map[string]usage.ThreadTotals) error {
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
	rows, err := tx.QueryContext(ctx, `
		SELECT m.thread_id, t.driver, m.author_label, m.usage_json, m.worked_ms
		FROM messages m JOIN threads t ON t.id = m.thread_id
		WHERE m.role = 'assistant' AND m.thread_id IN (?`+strings.Repeat(",?", len(args)-1)+`)`+usageOrderBy, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	sessions := map[usageSession]*usageWatermark{}
	for rows.Next() {
		var row usageWindowRow
		var label string
		var raw []byte
		var worked int64
		if err := rows.Scan(&row.threadID, &row.driver, &label, &raw, &worked); err != nil {
			return err
		}
		if driver, _, ok := strings.Cut(label, ":"); ok && driver != "" {
			row.driver, row.historicalDriver = driver, driver
		}
		_ = json.Unmarshal(raw, &row.data)
		turn := row.totals(sessions)
		if row.driver == "codex" {
			turn.InputTokens = max(0, turn.InputTokens-turn.CacheReadTokens-turn.CacheCreationTokens)
		}
		total := result[row.threadID]
		total.Add(turn)
		total.WorkedMS += worked
		result[row.threadID] = total
	}
	return rows.Err()
}

func (data persistedUsage) isSessionScoped() bool {
	return data.Session != "" && (data.UsageScope == "session" || data.CostScope == "session")
}

type usageWatermark struct {
	tokens [5]*int64
	cost   *float64
}

func (data persistedUsage) totals(historicalDriver string, baseline *usageWatermark) usage.Totals {
	turn := usage.Totals{Turns: 1}
	if data.CacheCreation == nil {
		data.CacheCreation = data.CacheWrite
	}
	counts := [...]json.RawMessage{data.Input, data.Output, data.CacheRead, data.CacheCreation, data.Thinking}
	targets := [...]*int64{&turn.InputTokens, &turn.OutputTokens, &turn.CacheReadTokens, &turn.CacheCreationTokens, &turn.ThinkingTokens}
	for i, raw := range counts {
		count := usageNumber[int64](raw)
		if count == nil {
			continue
		}
		if data.UsageScope == "session" && baseline == nil {
			continue
		}
		turn.TurnsWithUsage = 1
		*targets[i] = *count
		if data.UsageScope == "session" {
			*targets[i] = usageDelta(count, &baseline.tokens[i], data.Resumed)
		}
	}

	cost := usageNumber[float64](data.ProviderCost)
	// Pi's cost_usd includes local estimates. Unlabeled legacy messages
	// have no cost provenance even when today's thread runtime is known.
	if cost == nil && historicalDriver != "" && historicalDriver != "pi" {
		cost = usageNumber[float64](data.Cost)
	}
	if cost != nil && (data.CostScope != "session" || baseline != nil) {
		turn.TurnsWithUsage = 1
		turn.ReportedCostUSD = *cost
		if data.CostScope == "session" {
			turn.ReportedCostUSD = usageDelta(cost, &baseline.cost, data.Resumed)
		}
	}
	if historicalDriver == "claude" {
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
