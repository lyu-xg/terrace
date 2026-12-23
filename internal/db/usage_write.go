package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

// Reconstruct legacy thread totals on demand, without rewriting historical
// messages. Reads and usage writes share d.mu. Discard state on rollback.
type threadMeter struct {
	totals  usage.Totals
	history *usageHistory
}

func (d *Database) loadMeters(q usageQueryer, ids []string) error {
	if d.meters == nil {
		d.meters = make(map[string]*threadMeter)
	}
	for batch := range slices.Chunk(ids, usageThreadBatchSize) {
		pending := make(map[string]*threadMeter, len(batch))
		for _, id := range batch {
			pending[id] = &threadMeter{history: newUsageHistory()}
		}
		totals := make(map[string]usage.ThreadTotals)
		if err := scanThreadUsage(context.Background(), q, batch, totals, pending); err != nil {
			return err
		}
		for id, meter := range pending {
			meter.totals = totals[id].Totals
			d.meters[id] = meter
		}
	}
	return nil
}

func (d *Database) withThreadTokens(t *model.Thread, err error) (*model.Thread, error) {
	if err != nil || t == nil {
		return t, err
	}
	threads := []model.Thread{*t}
	if err := d.projectThreadTokens(threads); err != nil {
		return nil, err
	}
	return &threads[0], nil
}

func (d *Database) projectThreadTokens(threads []model.Thread) error {
	var missing []string
	for i := range threads {
		if d.meters[threads[i].ID] == nil {
			missing = append(missing, threads[i].ID)
		}
	}
	if err := d.loadMeters(d.conn, missing); err != nil {
		return err
	}
	for i := range threads {
		t := &threads[i]
		if totals := d.meters[t.ID].totals; totals.TurnsWithUsage > 0 {
			t.TotalInputTokens, t.TotalOutputTokens = int(totals.InputTokens), int(totals.OutputTokens)
		}
	}
	return nil
}

// Only the nested source snapshot may seed a later write. Never use the
// top-level per-turn numbers as a cumulative baseline.
func (meter *threadMeter) restore(row usageWindowRow) {
	if row.data.Accounting == "delta" && len(row.data.SessionTotals) > 0 {
		var source persistedUsage
		if json.Unmarshal(row.data.SessionTotals, &source) != nil {
			return
		}
		source.Session = row.data.Session
		row.data = source
	}
	row.totals(meter.history)
}

func (d *Database) RecordTurnUsage(threadID, messageID, driver string, data map[string]any) (map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := transaction(d.conn, func(tx *sql.Tx) (map[string]any, error) {
		return d.recordTurnUsage(tx, threadID, messageID, driver, data)
	})
	if err != nil {
		delete(d.meters, threadID)
	}
	return result, err
}

var tokenKeys = [...]string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "thinking_tokens"}

func (d *Database) recordTurnUsage(tx *sql.Tx, threadID, messageID, driver string, data map[string]any) (map[string]any, error) {
	if d.meters[threadID] == nil {
		if err := d.loadMeters(tx, []string{threadID}); err != nil {
			return nil, err
		}
	}
	meter := d.meters[threadID]
	var previous []byte
	if err := tx.QueryRow("SELECT usage_json FROM messages WHERE id=? AND thread_id=? AND role='assistant'", messageID, threadID).Scan(&previous); err != nil {
		return nil, err
	}
	prior := usageWindowRow{driver: driver, historicalDriver: driver}
	if err := json.Unmarshal(previous, &prior.data); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	row := usageWindowRow{threadID: threadID, driver: driver, historicalDriver: driver}
	if err := json.Unmarshal(raw, &row.data); err != nil {
		return nil, err
	}
	baseline := meter.history.baseline(row)
	turn := row.delta(baseline)
	meter.totals.Add(turn)
	// A supervisor can checkpoint several usage events for one live message.
	// Sum their deltas on that message as well as on the thread.
	if prior.data.Accounting == "delta" {
		turn.Add(prior.delta(nil))
	}
	out := maps.Clone(data)
	if out == nil {
		out = map[string]any{}
	}
	out["accounting"], out["usage_scope"] = "delta", "turn"
	// Preserve Pi's local estimate separately from reported provider cost.
	if row.data.ProviderCost != nil || prior.data.ProviderCost != nil {
		out["provider_cost_usd"] = turn.ReportedCostUSD
	}
	if driver == "claude" && (row.data.TurnCost != nil || prior.data.TurnCost != nil) {
		out["turn_cost_usd"] = turn.ReportedCostUSD
	}
	if driver != "pi" && (row.data.Cost != nil || prior.data.Cost != nil) {
		out["cost_scope"], out["cost_usd"] = "turn", turn.ReportedCostUSD
	}
	counts := [...]int64{turn.InputTokens, turn.OutputTokens, turn.CacheReadTokens, turn.CacheCreationTokens, turn.ThinkingTokens}
	for i, key := range tokenKeys {
		if _, ok := out[key]; ok || counts[i] != 0 {
			out[key] = counts[i]
		}
	}
	if baseline != nil {
		snapshot := map[string]any{}
		if row.cumulativeTokens() {
			snapshot["usage_scope"] = "session"
			for i, key := range tokenKeys {
				if value := baseline.tokens[i]; value != nil {
					snapshot[key] = *value
				}
			}
		}
		if row.cumulativeCost() && baseline.cost != nil {
			snapshot["cost_scope"], snapshot["cost_usd"] = "session", *baseline.cost
		}
		out["session_totals"] = snapshot
	}
	raw, err = json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec("UPDATE messages SET usage_json=? WHERE id=?", string(raw), messageID); err != nil {
		return nil, err
	}
	_, err = tx.Exec("UPDATE threads SET total_input_tokens=?, total_output_tokens=?, updated_at=? WHERE id=?", meter.totals.InputTokens, meter.totals.OutputTokens, now(), threadID)
	return out, err
}
