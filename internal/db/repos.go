package db

import (
	"database/sql"

	"github.com/lyu-xg/terrace/internal/model"
)

const repoColumns = "id, project_id, name, path, is_default, created_at, check_cmd"

func migrateProjectRepos(tx *sql.Tx) error {
	if _, err := tx.Exec(`
		CREATE TABLE project_repos (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			path TEXT NOT NULL,
			is_default INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)),
			created_at TEXT NOT NULL,
			UNIQUE (project_id, name),
			UNIQUE (project_id, path)
		);
		CREATE UNIQUE INDEX idx_project_repos_default ON project_repos(project_id) WHERE is_default=1;
		INSERT INTO project_repos (id, project_id, name, path, is_default, created_at)
			SELECT 'repo_' || id, id, 'Default', workspace_path, 1, created_at FROM projects;
	`); err != nil {
		return err
	}
	for _, column := range []struct{ name, declaration string }{
		{"repo_id", "TEXT REFERENCES project_repos(id) ON DELETE SET NULL"},
		{"repo_name", "TEXT NOT NULL DEFAULT ''"},
		{"repo_path", "TEXT NOT NULL DEFAULT ''"},
		{"checkout_path", "TEXT NOT NULL DEFAULT ''"},
		{"worktree_cleaned", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumn(tx, "threads", column.name, column.declaration); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`
		CREATE INDEX idx_threads_repo ON threads(repo_id);
		UPDATE threads AS t SET (repo_id, repo_name, repo_path) = (
			SELECT id, name, path FROM project_repos WHERE project_id=t.project_id AND is_default=1
		) WHERE role='worker' AND (workspace_mode='worktree' OR workdir=(
			SELECT workspace_path FROM projects WHERE id=t.project_id
		));
	`)
	return err
}

func scanRepo(s scanner) (model.ProjectRepo, error) {
	var repo model.ProjectRepo
	err := s.Scan(&repo.ID, &repo.ProjectID, &repo.Name, &repo.Path, &repo.IsDefault, &repo.CreatedAt, &repo.CheckCmd)
	return repo, err
}

func getProjectRepo(q queryer, projectID, id string) (*model.ProjectRepo, error) {
	return one(q.QueryRow("SELECT "+repoColumns+" FROM project_repos WHERE project_id=? AND id=?", projectID, id), scanRepo)
}

func (d *Database) ListProjectRepos(projectID string) ([]model.ProjectRepo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanRepo, "SELECT "+repoColumns+" FROM project_repos WHERE project_id=? ORDER BY is_default DESC, created_at, id", projectID)
}

func insertDefaultRepo(q queryer, p model.Project) error {
	_, err := q.Exec("INSERT INTO project_repos ("+repoColumns+") VALUES (?, ?, ?, ?, 1, ?, '')",
		"repo_"+p.ID, p.ID, "Default", p.WorkspacePath, p.CreatedAt)
	return err
}

func syncDefaultRepoPath(q queryer, projectID, path string) error {
	repo, err := one(q.QueryRow("SELECT "+repoColumns+" FROM project_repos WHERE project_id=? AND is_default=1", projectID), scanRepo)
	if err != nil || repo == nil || path == repo.Path {
		return err
	}
	_, err = setRepoPath(q, *repo, path)
	return err
}

func repoAvailable(q queryer, projectID, exceptID, name, path string) error {
	var exists bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM project_repos WHERE project_id=? AND id!=? AND (name=? OR path=?))`,
		projectID, exceptID, name, path).Scan(&exists)
	if err == nil && exists {
		return model.ErrRepoConflict
	}
	return err
}

func (d *Database) CreateProjectRepo(repo model.ProjectRepo) (*model.ProjectRepo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ProjectRepo, error) {
		if err := repoAvailable(tx, repo.ProjectID, "", repo.Name, repo.Path); err != nil {
			return nil, err
		}
		repo.ID, repo.CreatedAt = newID("repo"), now()
		repo.IsDefault = false
		_, err := tx.Exec("INSERT INTO project_repos ("+repoColumns+") VALUES (?, ?, ?, ?, 0, ?, ?)",
			repo.ID, repo.ProjectID, repo.Name, repo.Path, repo.CreatedAt, repo.CheckCmd)
		return &repo, err
	})
}

func repoUnused(q queryer, id string) error {
	var active bool
	err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE repo_id=? AND status!='resolved')", id).Scan(&active)
	if err == nil && active {
		return model.ErrRepoInUse
	}
	return err
}

func setRepoPath(q queryer, repo model.ProjectRepo, path string) (model.ProjectRepo, error) {
	if err := repoUnused(q, repo.ID); err != nil {
		return repo, err
	}
	if err := repoAvailable(q, repo.ProjectID, repo.ID, repo.Name, path); err != nil {
		return repo, err
	}
	repo.Path = path
	_, err := q.Exec("UPDATE project_repos SET path=? WHERE id=?", path, repo.ID)
	return repo, err
}

func (d *Database) UpdateProjectRepo(projectID, repoID string, patch model.ProjectRepoPatch, idleCoordinatorIDs []string) (*model.ProjectRepo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ProjectRepo, error) {
		repo, err := getProjectRepo(tx, projectID, repoID)
		if err != nil || repo == nil {
			return nil, err
		}
		if patch.Name != nil {
			repo.Name = *patch.Name
		}
		if patch.Path != nil && *patch.Path != repo.Path {
			changed, err := setRepoPath(tx, *repo, *patch.Path)
			if err != nil {
				return nil, err
			}
			repo.Path = changed.Path
		}
		if patch.Name != nil {
			if err := repoAvailable(tx, projectID, repoID, repo.Name, repo.Path); err != nil {
				return nil, err
			}
			if _, err := tx.Exec("UPDATE project_repos SET name=? WHERE id=?", repo.Name, repoID); err != nil {
				return nil, err
			}
			if _, err := tx.Exec("UPDATE threads SET repo_name=? WHERE repo_id=?", repo.Name, repoID); err != nil {
				return nil, err
			}
		}
		if patch.CheckCmd != nil {
			repo.CheckCmd = *patch.CheckCmd
			if _, err := tx.Exec("UPDATE project_repos SET check_cmd=? WHERE id=?", repo.CheckCmd, repoID); err != nil {
				return nil, err
			}
		}
		if patch.SetDefault && !repo.IsDefault {
			if _, err := tx.Exec("UPDATE project_repos SET is_default=0 WHERE project_id=? AND is_default=1", projectID); err != nil {
				return nil, err
			}
			if _, err := tx.Exec("UPDATE project_repos SET is_default=1 WHERE id=?", repoID); err != nil {
				return nil, err
			}
			repo.IsDefault = true
		}
		if repo.IsDefault {
			if _, err := tx.Exec("UPDATE projects SET workspace_path=?, updated_at=? WHERE id=? AND workspace_path!=?", repo.Path, now(), projectID, repo.Path); err != nil {
				return nil, err
			}
			for _, idleCoordinatorID := range idleCoordinatorIDs {
				if _, err := tx.Exec(`UPDATE threads SET workdir=?, remote_session_id='', updated_at=?
					WHERE id=? AND project_id=? AND role='coordinator' AND status!='running' AND workdir!=?`,
					repo.Path, now(), idleCoordinatorID, projectID, repo.Path); err != nil {
					return nil, err
				}
			}
		}
		return repo, nil
	})
}

func (d *Database) DeleteProjectRepo(projectID, repoID string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (bool, error) {
		repo, err := getProjectRepo(tx, projectID, repoID)
		if err != nil || repo == nil {
			return false, err
		}
		if err := repoUnused(tx, repoID); err != nil {
			return false, err
		}
		if repo.IsDefault {
			return false, model.ErrDefaultRepo
		}
		return affected(tx.Exec("DELETE FROM project_repos WHERE id=?", repoID))
	})
}
