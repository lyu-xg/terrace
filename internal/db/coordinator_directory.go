package db

import (
	"database/sql"
	"strings"
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/text/unicode/norm"
)

const directorySelect = `SELECT t.id,t.project_id,t.title,h.handle_key,t.is_default,
	EXISTS(SELECT 1 FROM channel_threads ct WHERE ct.thread_id=t.id),t.status
	FROM threads t JOIN coordinator_handles h ON h.thread_id=t.id AND h.retired_at IS NULL
	WHERE t.role='coordinator'`

func scanCoordinator(s scanner) (model.CoordinatorEntry, error) {
	var c model.CoordinatorEntry
	err := s.Scan(&c.ThreadID, &c.ProjectID, &c.Title, &c.Handle, &c.IsDefault, &c.ChannelBound, &c.Status)
	c.Address = c.ProjectID + "/" + c.Handle
	return c, err
}

func addressError(code, detail string) error { return &model.AddressError{Code: code, Detail: detail} }

func addressText(value string) (string, error) {
	if strings.IndexFunc(value, unicode.IsControl) >= 0 || strings.ContainsAny(value, "*?") {
		return "", addressError("invalid_address", "address contains a wildcard or control character")
	}
	value = norm.NFC.String(strings.TrimSpace(value))
	if value == "" {
		return "", addressError("invalid_address", "address is empty")
	}
	return value, nil
}

func projectMatches(q queryer, name string) ([]model.DirectoryProject, error) {
	scan := func(s scanner) (model.DirectoryProject, error) {
		var p model.DirectoryProject
		err := s.Scan(&p.ID, &p.Name)
		return p, err
	}
	if strings.HasPrefix(name, "proj_") {
		return collect(q, scan, "SELECT id,name FROM projects WHERE id=?", name)
	}
	if strings.HasPrefix(name, "thr_") || strings.Contains(name, "/") {
		return nil, addressError("invalid_address", "use a project ID or a unique project name")
	}
	projects, err := collect(q, scan, "SELECT id,name FROM projects ORDER BY id")
	if err != nil {
		return nil, err
	}
	matches := projects[:0]
	for _, p := range projects {
		if norm.NFC.String(p.Name) == name {
			matches = append(matches, p)
		}
	}
	return matches, nil
}

func defaultsFor(q queryer, projects []model.DirectoryProject) ([]model.CoordinatorEntry, error) {
	var rows []model.CoordinatorEntry
	for _, p := range projects {
		c, err := one(q.QueryRow(directorySelect+" AND t.project_id=? AND t.is_default=1", p.ID), scanCoordinator)
		if err != nil {
			return nil, err
		}
		if c != nil {
			rows = append(rows, *c)
		}
	}
	return rows, nil
}

func uniqueProject(q queryer, name string) (model.DirectoryProject, error) {
	matches, err := projectMatches(q, name)
	var zero model.DirectoryProject
	if err != nil {
		return zero, err
	}
	switch len(matches) {
	case 0:
		return zero, addressError("not_found", "project not found")
	case 1:
		return matches[0], nil
	}
	candidates, err := defaultsFor(q, matches)
	if err != nil {
		return zero, err
	}
	return zero, &model.AddressError{Code: "ambiguous_address", Detail: "project name is ambiguous; use a project ID", Candidates: candidates}
}

func (d *Database) ListCoordinatorDirectory(project string) (model.CoordinatorDirectory, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.roConn, func(tx *sql.Tx) (model.CoordinatorDirectory, error) {
		var dir model.CoordinatorDirectory
		name, err := addressText(project)
		if err != nil {
			return dir, err
		}
		dir.Project, err = uniqueProject(tx, name)
		if err != nil {
			return dir, err
		}
		dir.Coordinators, err = collect(tx, scanCoordinator, directorySelect+" AND t.project_id=? ORDER BY t.is_default DESC,h.handle_key,t.id", dir.Project.ID)
		return dir, err
	})
}

func handleMatch(q queryer, project, key string) (*model.CoordinatorEntry, error) {
	var retired bool
	if err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM coordinator_handles WHERE project_id=? AND handle_key=? AND retired_at IS NOT NULL)", project, key).Scan(&retired); err != nil {
		return nil, err
	}
	if retired {
		return nil, addressError("retired_handle", "handle has been retired; use a project ID or current qualified address")
	}
	return one(q.QueryRow(directorySelect+" AND h.project_id=? AND h.handle_key=?", project, key), scanCoordinator)
}

// ResolveCoordinatorAddress resolves identity independently of delivery eligibility.
// A sender can use resolveCoordinatorAddress inside its own acceptance transaction.
func (d *Database) ResolveCoordinatorAddress(localProject, address string) (*model.CoordinatorEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.roConn, func(tx *sql.Tx) (*model.CoordinatorEntry, error) {
		return resolveCoordinatorAddress(tx, localProject, address)
	})
}

func resolveCoordinatorAddress(q queryer, localProject, address string) (*model.CoordinatorEntry, error) {
	value, err := addressText(address)
	if err != nil {
		return nil, err
	}
	name, handle, qualified := strings.Cut(value, "/")
	missing := addressError("not_found", "Coordinator not found")
	if qualified {
		key := handleKey(handle)
		if name == "" || name != strings.TrimSpace(name) || !validHandle(key) {
			return nil, addressError("invalid_address", "expected project/handle")
		}
		p, err := uniqueProject(q, name)
		if err != nil {
			return nil, err
		}
		c, err := handleMatch(q, p.ID, key)
		if err == nil && c == nil {
			return nil, missing
		}
		return c, err
	}
	if strings.HasPrefix(value, "thr_") {
		c, err := one(q.QueryRow(directorySelect+" AND t.id=?", value), scanCoordinator)
		if err == nil && c == nil {
			return nil, missing
		}
		return c, err
	}
	projects, err := projectMatches(q, value)
	if err != nil {
		return nil, err
	}
	candidates, err := defaultsFor(q, projects)
	if err != nil {
		return nil, err
	}
	if key := handleKey(value); !strings.HasPrefix(value, "proj_") && validHandle(key) {
		c, err := handleMatch(q, localProject, key)
		if err != nil {
			return nil, err
		}
		if c != nil {
			for _, candidate := range candidates {
				if candidate.ThreadID == c.ThreadID {
					c = nil
					break
				}
			}
			if c != nil {
				candidates = append(candidates, *c)
			}
		}
	}
	switch len(candidates) {
	case 0:
		return nil, missing
	case 1:
		return &candidates[0], nil
	default:
		return nil, &model.AddressError{Code: "ambiguous_address", Detail: "address is ambiguous; use a qualified address or thread ID", Candidates: candidates}
	}
}
