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
// bindings and persistent isolation requirements also follow parents
// and task owners, including independent reviews. Disabling a binding
// removes it from channel_threads. The original Coordinator, topic keys,
// outbound records and delivery receipts still identify isolated threads.
func (d *Database) ChannelExecutionPolicy(project, thread, binding string, related ...string) (*model.ExecutionPolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	args := []any{project, binding, thread}
	for _, id := range related {
		args = append(args, id)
	}
	policies, err := collect(d.conn, func(s scanner) (*model.ExecutionPolicy, error) {
		var raw string
		if err := s.Scan(&raw); err != nil {
			return nil, err
		}
		return decodeExecPolicy(raw)
	}, `WITH targets AS (
 SELECT id FROM threads WHERE id IN (?3`+strings.Repeat(",?", len(related))+`)
 UNION
 SELECT owner_thread_id FROM project_tasks
 WHERE project_id=?1 AND (worker_thread_id=?3 OR id IN
   (SELECT task_id FROM project_task_attempts WHERE thread_id=?3))
)
SELECT exec_policy_json FROM channel_bindings b
 WHERE project_id=?1 AND (id=?2 OR id IN (
   SELECT binding_id FROM channel_threads WHERE thread_id IN (SELECT id FROM targets)
 ) OR (disabled_at!='' AND exec_policy_json!=''
   AND (json_extract(exec_policy_json,'$.runner_bridge') IS NOT NULL
        OR json_extract(exec_policy_json,'$.sandbox_mode') IS NOT NULL)
   AND (b.thread_id IN (SELECT id FROM targets)
     OR EXISTS(SELECT 1 FROM channel_keys k
       WHERE k.binding_id=b.id AND k.thread_id IN (SELECT id FROM targets))
     OR EXISTS(SELECT 1 FROM channel_outbound_keys ok
       WHERE ok.binding_id=b.id AND ok.thread_id IN (SELECT id FROM targets))
     OR EXISTS(SELECT 1 FROM channel_events e
       WHERE e.binding_id=b.id AND e.thread_id IN (SELECT id FROM targets)))))
 ORDER BY id=?2, id`, args...)
	if err != nil {
		return nil, err
	}
	var policy *model.ExecutionPolicy
	for _, p := range policies {
		policy = model.MergeExecutionPolicy(policy, p)
	}
	return policy, policy.Validate()
}
