package db

import (
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const execPolicyVersion = 56

func migrateExecPolicy(tx *sql.Tx) error {
	for _, table := range []string{"projects", "channel_bindings"} {
		if err := addColumn(tx, table, "exec_policy_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return nil
}

func encodeExecPolicy(p *model.ExecutionPolicy) (string, *model.ExecutionPolicy, error) {
	normalized, err := p.Normalize()
	if err != nil || normalized == nil {
		return "", nil, err
	}
	raw, err := json.Marshal(normalized)
	return string(raw), normalized, err
}

func decodeExecPolicy(raw string) (*model.ExecutionPolicy, error) {
	if raw == "" {
		return nil, nil
	}
	var p model.ExecutionPolicy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil, err
	}
	return p.Normalize()
}

// A queued delivery retains its binding even after disablement. Active
// bindings also follow parent and task ownership, including review attempts.
func (d *Database) ChannelExecutionPolicy(project, thread, binding string, related ...string) (*model.ExecutionPolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	args := []any{project, thread, binding}
	for _, id := range related {
		args = append(args, id)
	}
	policies, err := collect(d.conn, func(s scanner) (*model.ExecutionPolicy, error) {
		var raw string
		if err := s.Scan(&raw); err != nil {
			return nil, err
		}
		return decodeExecPolicy(raw)
	}, `WITH owners AS (
 SELECT owner_thread_id FROM project_tasks
 WHERE project_id=?1 AND (worker_thread_id=?2 OR id IN
   (SELECT task_id FROM project_task_attempts WHERE thread_id=?2))
)
SELECT exec_policy_json FROM channel_bindings
 WHERE project_id=?1 AND (id=?3 OR (disabled_at='' AND id IN (
   SELECT binding_id FROM channel_threads
   WHERE thread_id IN (?2`+strings.Repeat(",?", len(related))+`) OR thread_id IN (SELECT owner_thread_id FROM owners)
 )))
 ORDER BY id=?3, id`, args...)
	if err != nil {
		return nil, err
	}
	var policy *model.ExecutionPolicy
	for _, p := range policies {
		policy = model.MergeExecutionPolicy(policy, p)
	}
	return policy, nil
}
