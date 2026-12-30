package db

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"

	"github.com/lyu-xg/terrace/internal/model"
)

func (d *Database) ChannelInventory(project string) (model.ChannelInventory, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var inventory model.ChannelInventory
	query := "SELECT " + bindingColumns + " FROM channel_bindings"
	var args []any
	if project != "" {
		query += " WHERE project_id=?"
		args = append(args, project)
	}
	var err error
	inventory.Bindings, err = collect(d.conn, scanBinding, query+" ORDER BY rowid", args...)
	if err == nil {
		inventory.Discoveries, err = listChannelDiscoveries(d.conn)
	}
	if err == nil {
		inventory.Outbound, err = collect(d.conn, func(s scanner) (model.ChannelOutboundProgress, error) {
			var p model.ChannelOutboundProgress
			err := s.Scan(&p.BindingID, &p.ThreadID, &p.SeenSeq, &p.Unseen)
			return p, err
		}, `SELECT c.binding_id,t.id,t.outbound_seen_seq,(SELECT count(*) FROM messages m`+unseenOutbound+`)
 FROM channel_threads c JOIN threads t ON t.id=c.thread_id
 WHERE (?1='' OR t.project_id=?1) ORDER BY c.binding_id,t.id`, project)
	}
	if err != nil || project != "" {
		return inventory, err
	}
	rows, err := d.conn.Query("SELECT id,title FROM threads WHERE role='coordinator'")
	if err != nil {
		return inventory, err
	}
	defer rows.Close()
	inventory.CoordinatorTitles = map[string]string{}
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return inventory, err
		}
		inventory.CoordinatorTitles[id] = title
	}
	return inventory, rows.Err()
}

// Simulate entries in order in the actual write transaction. A later entry
// sees earlier creations and the same constraints as a single Web binding.
func (d *Database) ApplyChannelBindings(entries []model.ChannelBindEntry, dryRun bool, ready func(project, thread string) error) ([]model.ChannelPlanResult, error) {
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: expected at least one binding", model.ErrChannelInput)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, err := d.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	results := make([]model.ChannelPlanResult, 0, len(entries))
	var rejected error
	provisional := map[string]bool{}
	for _, entry := range entries {
		result, err := planChannelBinding(tx, entry, ready)
		if err != nil {
			// Input and conflict checks precede all writes for this entry. Any
			// storage or runtime failure aborts the entire transaction immediately.
			if !errors.Is(err, model.ErrChannelInput) && !errors.Is(err, model.ErrChannelConflict) {
				return nil, err
			}
			if rejected == nil {
				rejected = err
			}
			result.Status = "error"
			result.Error = err.Error()
		} else if result.Status == "created" {
			provisional[result.Binding.ID] = true
		}
		results = append(results, result)
	}
	if !dryRun && rejected == nil {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return results, nil
	}
	if err := tx.Rollback(); err != nil {
		return nil, err
	}
	for i := range results {
		r := &results[i]
		if !provisional[r.Binding.ID] {
			continue
		}
		r.Binding.ID = ""
		if rejected != nil && !dryRun {
			r.Status = "not_applied"
			r.ResetSession = false
		} else if r.Status == "created" {
			r.Status = "would_create"
		} else {
			r.Status = "already_planned"
		}
	}
	return results, rejected
}

func planChannelBinding(tx *sql.Tx, e model.ChannelBindEntry, ready func(project, thread string) error) (model.ChannelPlanResult, error) {
	b := bindingDefaults(model.ChannelBinding{ProjectID: e.ProjectID, AdapterID: e.AdapterID, ConversationID: e.ConversationID,
		ConversationKind: e.ConversationKind, ThreadID: e.ThreadID, TopicMode: e.TopicMode, RunningMode: e.RunningMode, OwnerIDs: e.OwnerIDs})
	if err := validateBinding(b); err != nil {
		return model.ChannelPlanResult{Binding: b}, err
	}
	if b.ThreadID == "" {
		err := tx.QueryRow("SELECT id FROM threads WHERE project_id=? AND role='coordinator' AND is_default=1", b.ProjectID).Scan(&b.ThreadID)
		if errors.Is(err, sql.ErrNoRows) {
			err = fmt.Errorf("%w: project has no default Coordinator", model.ErrChannelInput)
		}
		if err != nil {
			return model.ChannelPlanResult{Binding: b}, err
		}
	}
	result := model.ChannelPlanResult{Binding: b}
	existing, err := activeBinding(tx, b.AdapterID, b.ConversationID)
	if err != nil {
		return result, err
	}
	if existing != nil {
		result.Binding.ConversationTitle = existing.ConversationTitle
		result.Binding.LastSeen = existing.LastSeen
		if existing.ProjectID != b.ProjectID || existing.ThreadID != b.ThreadID || existing.ConversationKind != b.ConversationKind ||
			existing.TopicMode != b.TopicMode || existing.RunningMode != b.RunningMode || !maps.Equal(ownerSet(existing.OwnerIDs), ownerSet(b.OwnerIDs)) {
			return result, fmt.Errorf("%w: conversation already has a different binding", model.ErrChannelConflict)
		}
		// Echo the requested, equivalent owner membership. Repeating a large
		// stored list in every no-op row can exceed the client response limit.
		result.Binding.ID = existing.ID
		result.Status = "unchanged"
		return result, nil
	}
	if ready != nil {
		if err := ready(b.ProjectID, b.ThreadID); err != nil {
			return result, err
		}
	}
	// Creation consumes discovery metadata. Keep its observed kind in the report
	// so the operator can compare it with the requested routing contract.
	var discoveredKind string
	err = tx.QueryRow(`SELECT coalesce((SELECT kind FROM channel_discoveries
   WHERE adapter_id=? AND conversation_id=? AND last_seen>?), '')`, b.AdapterID, b.ConversationID, discoveryCutoff()).Scan(&discoveredKind)
	if err != nil {
		return result, err
	}
	created, reset, err := createChannelBinding(tx, b, e.ResetSession)
	if err != nil {
		return result, err
	}
	return model.ChannelPlanResult{Binding: *created, Status: "created", ResetSession: reset, DiscoveredKind: discoveredKind}, nil
}

func ownerSet(ids []string) map[string]bool {
	owners := make(map[string]bool, len(ids))
	for _, id := range ids {
		owners[id] = true
	}
	return owners
}
