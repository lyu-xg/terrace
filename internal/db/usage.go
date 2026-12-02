package db

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/usage"
)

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
type usageSession struct{ thread, driver, session string }

// UsageLedger projects exactly one row per persisted assistant turn. Flagged
// snapshots outside the window initialize baselines without adding to totals.
func (d *Database) UsageLedger(ctx context.Context, since, until time.Time) (usage.Ledger, error) {
	const second = "2006-01-02T15:04:05"
	lower := ""
	if !since.IsZero() {
		lower = since.UTC().Format(second)
	}
	// Use the dedicated read-only WAL pool so slow ledger scans never contend
	// with the single write connection or interleave with d.mu-guarded reads.
	rows, err := d.roConn.QueryContext(ctx, `
		SELECT m.thread_id, m.author_label, m.usage_json, m.created_at, t.driver, t.model, p.id, p.name
		FROM messages m
		JOIN threads t ON t.id=m.thread_id
		JOIN projects p ON p.id=t.project_id
		WHERE m.role='assistant' AND m.created_at < ?
		  AND (m.created_at >= ? OR instr(m.usage_json, '"cost_scope"') > 0 OR instr(m.usage_json, '"usage_scope"') > 0)
		ORDER BY substr(m.created_at, 1, 19),
		         rtrim(rtrim(rtrim(substr(m.created_at, 20), 'Z'), '0'), '.'), m.rowid`, until.UTC().Truncate(time.Second).Add(time.Second).Format(second), lower)
	if err != nil {
		return usage.Ledger{}, err
	}
	defer rows.Close()

	ledger := usage.Ledger{ByDriver: []usage.DriverTotals{}, ByModel: []usage.ModelTotals{}, ByProject: []usage.ProjectTotals{}}
	drivers := map[string]*usage.DriverTotals{}
	models := map[usageModel]*usage.ModelTotals{}
	projects := map[string]*usage.ProjectTotals{}
	sessions := map[usageSession]*usageWatermark{}
	for rows.Next() {
		var threadID, label, raw, created, driver, model, projectID, projectName string
		if err := rows.Scan(&threadID, &label, &raw, &created, &driver, &model, &projectID, &projectName); err != nil {
			return usage.Ledger{}, err
		}
		at, err := time.Parse(time.RFC3339Nano, created)
		if err != nil || at.After(until) {
			continue
		}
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
		key := usageSession{threadID, driver, data.Session}
		var baseline *usageWatermark
		if data.Session != "" && (data.UsageScope == "session" || data.CostScope == "session") {
			baseline = sessions[key]
			if baseline == nil {
				baseline = &usageWatermark{}
				sessions[key] = baseline
			}
		}
		turn := data.totals(historicalDriver, baseline)
		if at.Before(since) {
			continue
		}

		if drivers[driver] == nil {
			drivers[driver] = &usage.DriverTotals{Driver: driver}
		}
		attribution := usageModel{driver, model}
		if models[attribution] == nil {
			models[attribution] = &usage.ModelTotals{Driver: driver, Model: model}
		}
		if projects[projectID] == nil {
			projects[projectID] = &usage.ProjectTotals{ProjectID: projectID, ProjectName: projectName}
		}
		ledger.Totals.Add(turn)
		drivers[driver].Add(turn)
		models[attribution].Add(turn)
		projects[projectID].Add(turn)
	}
	if err := rows.Err(); err != nil {
		return usage.Ledger{}, err
	}
	for _, row := range drivers {
		ledger.ByDriver = append(ledger.ByDriver, *row)
	}
	for _, row := range models {
		ledger.ByModel = append(ledger.ByModel, *row)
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
