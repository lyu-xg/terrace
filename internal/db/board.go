package db

import (
	"cmp"
	"database/sql"
	"errors"

	"github.com/lyu-xg/terrace/internal/model"
)

const boardVersion = 46

func migrateProjectBoards(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE project_boards (
    project_id       TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    scope_kind       TEXT NOT NULL DEFAULT 'project'
                     CHECK (scope_kind IN ('project', 'thread')),
    scope_id         TEXT NOT NULL DEFAULT '',
    title            TEXT NOT NULL DEFAULT 'Status Board',
    content          TEXT NOT NULL DEFAULT '',
    version          INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    updated_by_kind  TEXT NOT NULL DEFAULT ''
                     CHECK (updated_by_kind IN ('', 'user', 'coordinator', 'worker')),
    updated_by_id    TEXT NOT NULL DEFAULT '',
    updated_by_label TEXT NOT NULL DEFAULT '',
    updated_at       TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, scope_kind, scope_id),
    CHECK ((scope_kind = 'project' AND scope_id = '') OR (scope_kind = 'thread' AND scope_id != ''))
);
`)
	return err
}

func (d *Database) GetProjectBoard(projectID string) (model.Board, error) {
	return projectBoard(d.conn, projectID)
}

// The left join distinguishes a missing project from an unwritten board in
// one read, including when a project is being deleted.
func projectBoard(q queryer, projectID string) (model.Board, error) {
	b := model.Board{ProjectID: projectID, ScopeKind: "project", MaxBytes: model.MaxBoardBytes}
	err := q.QueryRow(`SELECT coalesce(b.title,?), coalesce(b.content,''), coalesce(b.version,0),
		coalesce(b.updated_by_kind,''), coalesce(b.updated_by_id,''), coalesce(b.updated_by_label,''), coalesce(b.updated_at,'')
		FROM projects p LEFT JOIN project_boards b ON b.project_id=p.id AND b.scope_kind='project' AND b.scope_id=''
		WHERE p.id=?`, model.DefaultBoardTitle, projectID).Scan(&b.Title, &b.Content, &b.Version, &b.UpdatedByKind, &b.UpdatedByID, &b.UpdatedByLabel, &b.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Board{}, model.ErrProjectNotFound
	}
	b.SizeBytes = len(b.Content)
	return b, err
}

func (d *Database) UpdateProjectBoard(projectID string, in model.BoardUpdate) (model.Board, bool, error) {
	if err := in.Validate(); err != nil {
		return model.Board{}, false, err
	}
	// BEGIN IMMEDIATE serializes competing writers before the version check.
	changed := false
	board, err := transaction(d.conn, func(tx *sql.Tx) (model.Board, error) {
		b, err := projectBoard(tx, projectID)
		if err != nil {
			return model.Board{}, err
		}
		if !in.Force && in.ExpectedVersion != b.Version {
			return model.Board{}, &model.BoardConflictError{ExpectedVersion: in.ExpectedVersion, Current: b}
		}
		title := b.Title
		if in.Title != nil {
			title = cmp.Or(model.NormalizeBoardTitle(*in.Title), model.DefaultBoardTitle)
		}
		if !in.Force && b.Version > 0 && in.Content == b.Content && title == b.Title {
			return b, nil
		}
		b.Version++
		b.Title, b.Content, b.SizeBytes = title, in.Content, len(in.Content)
		b.UpdatedByKind, b.UpdatedByID, b.UpdatedByLabel, b.UpdatedAt = in.UpdatedByKind, in.UpdatedByID, in.UpdatedByLabel, now()
		_, err = tx.Exec(`INSERT INTO project_boards(project_id,title,content,version,updated_by_kind,updated_by_id,updated_by_label,updated_at)
			VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(project_id,scope_kind,scope_id) DO UPDATE SET
			title=excluded.title,content=excluded.content,version=excluded.version,updated_by_kind=excluded.updated_by_kind,
			updated_by_id=excluded.updated_by_id,updated_by_label=excluded.updated_by_label,updated_at=excluded.updated_at`,
			projectID, b.Title, b.Content, b.Version, b.UpdatedByKind, b.UpdatedByID, b.UpdatedByLabel, b.UpdatedAt)
		changed = true
		return b, err
	})
	return board, changed && err == nil, err
}
