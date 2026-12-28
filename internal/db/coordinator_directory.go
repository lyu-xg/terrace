package db

import (
	"database/sql"
	"sort"
	"strings"
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/text/unicode/norm"
)

const directoryTitle = `CASE WHEN t.channel_generated_title=1 THEN h.handle_key ELSE t.title END`
const directoryIdentity = `t.id,t.project_id,` + directoryTitle + `,h.handle_key,t.is_default`
const directoryFrom = ` FROM threads t JOIN coordinator_handles h ON h.thread_id=t.id AND h.retired_at IS NULL
	WHERE t.role='coordinator'`
const directorySelect = "SELECT " + directoryIdentity + `,EXISTS(SELECT 1 FROM channel_threads ct WHERE ct.thread_id=t.id),t.status` + directoryFrom

func identityFields(c *model.CoordinatorEntry) []any {
	return []any{&c.ThreadID, &c.ProjectID, &c.Title, &c.Handle, &c.IsDefault, &c.ChannelBound, &c.Status}
}

func scanCoordinator(s scanner) (model.CoordinatorEntry, error) {
	var c model.CoordinatorEntry
	err := s.Scan(identityFields(&c)...)
	c.Address = c.ProjectID + "/" + c.Handle
	return c, err
}

func addressError(code, detail string) error { return &model.AddressError{Code: code, Detail: detail} }

func addressText(value string) (string, error) {
	if strings.IndexFunc(value, unicode.IsControl) >= 0 || strings.ContainsAny(value, "*?") {
		return "", addressError("invalid_address", "address contains a wildcard or control character")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", addressError("invalid_address", "address is empty")
	}
	return value, nil
}

// Canonical decompositions compare equal exactly when the corresponding NFC
// names do. Preserve literal grapheme joiners, including in long combining runs
// where x/text normally inserts an extra joiner to bound its streaming buffer.
func projectNameKey(name string) string {
	nfd := norm.NFD.String(name)
	if !strings.ContainsRune(nfd, '\u034f') {
		return nfd
	}
	type mark struct {
		r     rune
		class uint8
	}
	var marks []mark
	var out strings.Builder
	flush := func() {
		sort.SliceStable(marks, func(i, j int) bool { return marks[i].class < marks[j].class })
		for _, m := range marks {
			out.WriteRune(m.r)
		}
		marks = marks[:0]
	}
	for _, r := range name {
		for _, part := range norm.NFD.String(string(r)) {
			class := norm.NFD.PropertiesString(string(part)).CCC()
			if class == 0 {
				flush()
				out.WriteRune(part)
			} else {
				marks = append(marks, mark{part, class})
			}
		}
	}
	flush()
	return out.String()
}

func projectMatches(q queryer, name string, directory bool) ([]model.DirectoryProject, error) {
	scan := func(s scanner) (model.DirectoryProject, error) {
		var p model.DirectoryProject
		err := s.Scan(&p.ID, &p.Name)
		return p, err
	}
	byID, err := one(q.QueryRow("SELECT id,name FROM projects WHERE kind='workspace' AND id=?", name), scan)
	if err != nil {
		return nil, err
	}
	if byID != nil {
		return []model.DirectoryProject{*byID}, nil
	}
	if !directory && strings.HasPrefix(name, "proj_") {
		return nil, nil
	}
	if !directory && (strings.HasPrefix(name, "thr_") || strings.Contains(name, "/")) {
		return nil, addressError("invalid_address", "use a project ID or a unique project name")
	}
	projects, err := collect(q, scan, "SELECT id,name FROM projects WHERE kind='workspace' ORDER BY id")
	if err != nil {
		return nil, err
	}
	matches := projects[:0]
	key := projectNameKey(name)
	for _, p := range projects {
		if projectNameKey(p.Name) == key {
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

func uniqueProject(q queryer, name string, directory bool) (model.DirectoryProject, error) {
	matches, err := projectMatches(q, name, directory)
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

func (d *Database) ListCoordinatorDirectoryWithOptions(project string, includeResolved bool) (model.CoordinatorDirectory, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.roConn, func(tx *sql.Tx) (model.CoordinatorDirectory, error) {
		var dir model.CoordinatorDirectory
		name, err := addressText(project)
		if err != nil {
			return dir, err
		}
		dir.Project, err = uniqueProject(tx, name, true)
		if err != nil {
			return dir, err
		}
		if !includeResolved {
			err = tx.QueryRow("SELECT count(*)"+directoryFrom+" AND t.project_id=? AND t.status='resolved'", dir.Project.ID).Scan(&dir.OmittedResolvedCount)
			if err != nil {
				return dir, err
			}
		}
		dir.Coordinators, err = listCoordinatorFocus(tx, dir.Project.ID, includeResolved)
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
		p, err := uniqueProject(q, name, false)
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
	projects, err := projectMatches(q, value, false)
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
