package db

import (
	"database/sql"
	"encoding/json"

	"github.com/lyu-xg/terrace/internal/model"
)

const fallbackVersion = 39

func migrateFallback(tx *sql.Tx) error {
	for _, field := range [][2]string{{"projects", "coordinator_fallback"}, {"projects", "worker_fallback"}, {"threads", "runtime_notice"}, {"threads", "history_after"}, {"messages", "runtime_notice"}} {
		if err := addColumn(tx, field[0], field[1], "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	// Previous resets had no durable boundary. Never export older conversation
	// to a different provider just because a project later opts in.
	_, err := tx.Exec(`UPDATE threads SET history_after=coalesce((SELECT id FROM messages WHERE thread_id=threads.id ORDER BY created_at DESC,rowid DESC LIMIT 1),'')`)
	return err
}

func policyJSON(p model.FallbackPolicy) string {
	if p.Runtimes == nil {
		p.Runtimes = []model.Runtime{}
	}
	raw, _ := json.Marshal(p) // strings and a boolean only
	return string(raw)
}
