package db

import (
	"database/sql"
	"encoding/json"
	"github.com/lyu-xg/terrace/internal/model"
)

const projectTasksVersion = 53

func migrateProjectTasks(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE projects ADD COLUMN allow_pipeline_checks INTEGER NOT NULL DEFAULT 0;
ALTER TABLE projects ADD COLUMN allow_cooperative_readonly_review INTEGER NOT NULL DEFAULT 0;
ALTER TABLE projects ADD COLUMN allow_repository_pipelines INTEGER NOT NULL DEFAULT 0;
CREATE TABLE project_tasks (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id)
        ON DELETE CASCADE,
    owner_thread_id TEXT REFERENCES threads(id)
        ON DELETE SET NULL,
    repo_id TEXT REFERENCES project_repos(id)
        ON DELETE SET NULL,
    title TEXT NOT NULL,
    brief TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN (
        'draft','waiting','ready','running','blocked',
        'ready_to_land','done','cancelled'
    )),
    stage TEXT NOT NULL DEFAULT '',
    generation INTEGER NOT NULL DEFAULT 1,
    revision INTEGER NOT NULL DEFAULT 1,
    fix_round INTEGER NOT NULL DEFAULT 0,
    max_fix_rounds INTEGER NOT NULL DEFAULT 2
        CHECK (max_fix_rounds BETWEEN 0 AND 5),
    worker_thread_id TEXT REFERENCES threads(id)
        ON DELETE SET NULL,
    base_sha TEXT NOT NULL DEFAULT '',
    head_sha TEXT NOT NULL DEFAULT '',
    spec_json TEXT NOT NULL,
    cause_json TEXT NOT NULL,
    blocked_reason TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(project_id, id)
);

CREATE TABLE project_task_deps (
    project_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    requires_id TEXT NOT NULL,
    PRIMARY KEY(project_id, task_id, requires_id),
    CHECK(task_id <> requires_id),
    FOREIGN KEY(project_id, task_id)
        REFERENCES project_tasks(project_id, id)
        ON DELETE CASCADE,
    FOREIGN KEY(project_id, requires_id)
        REFERENCES project_tasks(project_id, id)
        ON DELETE RESTRICT
);

CREATE TABLE project_task_attempts (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES project_tasks(id)
        ON DELETE CASCADE,
    generation INTEGER NOT NULL,
    stage TEXT NOT NULL,
    round INTEGER NOT NULL,
    attempt INTEGER NOT NULL DEFAULT 1,
    state TEXT NOT NULL CHECK (state IN (
        'reserved','running','passed','failed',
        'interrupted','cancelled'
    )),
    thread_id TEXT REFERENCES threads(id)
        ON DELETE SET NULL,
    message_id TEXT,
    turn_ok INTEGER NOT NULL DEFAULT 0,
    check_id TEXT,
    head_sha TEXT NOT NULL DEFAULT '',
    result_json TEXT NOT NULL DEFAULT '{}',
    started_at TEXT NOT NULL,
    finished_at TEXT,
    UNIQUE(task_id, generation, stage, round, attempt)
);

CREATE UNIQUE INDEX idx_task_active_attempt
    ON project_task_attempts(task_id)
    WHERE state IN ('reserved','running');

CREATE INDEX idx_tasks_ready
    ON project_tasks(project_id, state, updated_at);

CREATE INDEX idx_task_dependents
    ON project_task_deps(project_id, requires_id);

CREATE UNIQUE INDEX idx_tasks_worker ON project_tasks(worker_thread_id);
CREATE INDEX idx_attempts_thread ON project_task_attempts(thread_id);
`)
	return err
}

const taskColumns = `id,project_id,ifnull(owner_thread_id,''),ifnull(repo_id,''),title,brief,state,stage,generation,revision,fix_round,max_fix_rounds,ifnull(worker_thread_id,''),base_sha,head_sha,spec_json,cause_json,blocked_reason,created_at,updated_at`

func scanTask(s scanner) (model.ProjectTask, error) {
	var t model.ProjectTask
	var spec, cause string
	err := s.Scan(&t.ID, &t.ProjectID, &t.OwnerThreadID, &t.RepoID, &t.Title, &t.Brief, &t.State, &t.Stage, &t.Generation, &t.Revision, &t.FixRound, &t.MaxFixRounds, &t.WorkerThreadID, &t.BaseSHA, &t.HeadSHA, &spec, &cause, &t.BlockedReason, &t.CreatedAt, &t.UpdatedAt)
	t.Spec = json.RawMessage(spec)
	if err == nil {
		err = json.Unmarshal([]byte(cause), &t.Cause)
	}
	return t, err
}

func taskDetails(q queryer, t *model.ProjectTask) error {
	deps, err := collect(q, func(s scanner) ([2]string, error) { var d [2]string; err := s.Scan(&d[0], &d[1]); return d, err },
		`SELECT requires_id,state FROM project_task_deps d JOIN project_tasks p ON p.id=d.requires_id WHERE d.project_id=? AND task_id=? ORDER BY requires_id`, t.ProjectID, t.ID)
	if err != nil {
		return err
	}
	for _, d := range deps {
		t.Requires = append(t.Requires, d[0])
		if d[1] != "done" {
			t.Pending = append(t.Pending, d[0])
		}
	}
	t.Attempts, err = collect(q, func(s scanner) (model.TaskAttempt, error) {
		var a model.TaskAttempt
		var result string
		err := s.Scan(&a.ID, &a.TaskID, &a.Generation, &a.Stage, &a.Round, &a.Attempt, &a.State, &a.ThreadID, &a.MessageID, &a.CheckID, &a.HeadSHA, &result, &a.StartedAt, &a.FinishedAt, &a.TurnOK, &a.Message, &a.Missing)
		a.Result = json.RawMessage(result)
		return a, err
	}, `SELECT a.id,a.task_id,a.generation,a.stage,a.round,a.attempt,a.state,ifnull(a.thread_id,''),ifnull(a.message_id,''),ifnull(a.check_id,''),a.head_sha,a.result_json,a.started_at,ifnull(a.finished_at,''),a.turn_ok,
 CASE WHEN a.state='running' THEN substr(ifnull(m.content,''),1,65537) ELSE '' END,
 (a.message_id IS NOT NULL AND (m.id IS NULL OR m.status!='done')) OR (a.check_id IS NOT NULL AND (c.id IS NULL OR c.head_sha!=a.head_sha OR (a.state='passed' AND c.status!='passed')))
 FROM project_task_attempts a LEFT JOIN messages m ON m.id=a.message_id AND m.thread_id=a.thread_id AND m.role='assistant'
 LEFT JOIN thread_checks c ON c.id=a.check_id AND c.thread_id=a.thread_id
 WHERE task_id=? ORDER BY a.rowid`, t.ID)
	return err
}
func getTask(q queryer, p, id string) (*model.ProjectTask, error) {
	t, err := one(q.QueryRow("SELECT "+taskColumns+" FROM project_tasks WHERE project_id=? AND id=?", p, id), scanTask)
	if err == nil && t != nil {
		err = taskDetails(q, t)
	}
	return t, err
}
func (d *Database) GetProjectTask(p, id string) (*model.ProjectTask, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return getTask(d.conn, p, id)
}
func (d *Database) TaskForWorker(id string) (*model.ProjectTask, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, err := one(d.conn.QueryRow("SELECT "+taskColumns+" FROM project_tasks WHERE worker_thread_id=?", id), scanTask)
	if err == nil && t != nil {
		err = taskDetails(d.conn, t)
	}
	return t, err
}
func (d *Database) listTasks(where string, args ...any) ([]model.ProjectTask, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ts, err := collect(d.conn, scanTask, "SELECT "+taskColumns+" FROM project_tasks WHERE "+where+" ORDER BY rowid DESC", args...)
	if err != nil {
		return nil, err
	}
	for i := range ts {
		if err := taskDetails(d.conn, &ts[i]); err != nil {
			return nil, err
		}
	}
	return ts, nil
}
func (d *Database) ListProjectTasks(p string) ([]model.ProjectTask, error) {
	return d.listTasks("project_id=?", p)
}
func (d *Database) RunnableTasks() ([]model.ProjectTask, error) {
	return d.listTasks("state IN ('waiting','ready','running','ready_to_land')")
}

func taskMember(tx *sql.Tx, p, id, role string) error {
	var valid bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE project_id=? AND id=? AND role=?)", p, id, role).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return model.ErrTaskInvalid
	}
	return nil
}
func validateTask(tx *sql.Tx, t model.ProjectTask) error {
	if t.ProjectID == model.ChatProjectID {
		return sql.ErrNoRows
	}
	if t.OwnerThreadID != "" {
		if err := taskMember(tx, t.ProjectID, t.OwnerThreadID, "coordinator"); err != nil {
			return err
		}
	}
	if t.WorkerThreadID != "" {
		if err := taskMember(tx, t.ProjectID, t.WorkerThreadID, "worker"); err != nil {
			return err
		}
	}
	var valid bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM project_repos WHERE project_id=? AND id=?)", t.ProjectID, t.RepoID).Scan(&valid); err != nil {
		return err
	}
	if t.RepoID != "" && !valid {
		return model.ErrTaskInvalid
	}
	return nil
}
func addDeps(tx *sql.Tx, p, id string, deps []string) error {
	for _, dep := range deps {
		var ok bool
		err := tx.QueryRow(`WITH RECURSIVE ancestors(id) AS (
 SELECT id FROM project_tasks WHERE project_id=? AND id=?
 UNION SELECT d.requires_id FROM project_task_deps d JOIN ancestors a ON d.task_id=a.id WHERE d.project_id=?)
 SELECT EXISTS(SELECT 1 FROM ancestors) AND NOT EXISTS(SELECT 1 FROM ancestors WHERE id=?)`, p, dep, p, id).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return model.ErrTaskInvalid
		}
		if _, err := tx.Exec("INSERT INTO project_task_deps VALUES(?,?,?)", p, id, dep); err != nil {
			return model.ErrTaskInvalid
		}
	}
	return nil
}
func (d *Database) CreateProjectTask(t model.ProjectTask) (*model.ProjectTask, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ProjectTask, error) {
		if t.OwnerThreadID == "" || t.RepoID == "" || t.WorkerThreadID != "" || !json.Valid(t.Spec) || t.MaxFixRounds < 0 || t.MaxFixRounds > 5 {
			return nil, model.ErrTaskInvalid
		}
		if err := validateTask(tx, t); err != nil {
			return nil, err
		}
		t.ID = newID("task")
		if t.Cause == nil {
			t.Cause = model.NewRoutingCause()
		}
		cause, err := json.Marshal(t.Cause)
		if err != nil {
			return nil, err
		}
		stamp := now()
		_, err = tx.Exec(`INSERT INTO project_tasks(id,project_id,owner_thread_id,repo_id,title,brief,state,max_fix_rounds,spec_json,cause_json,created_at,updated_at) VALUES(?,?,?,?,?,?,'draft',?,?,?,?,?)`, t.ID, t.ProjectID, t.OwnerThreadID, t.RepoID, t.Title, t.Brief, t.MaxFixRounds, string(t.Spec), string(cause), stamp, stamp)
		if err != nil {
			return nil, err
		}
		if err := addDeps(tx, t.ProjectID, t.ID, t.Requires); err != nil {
			return nil, err
		}
		return getTask(tx, t.ProjectID, t.ID)
	})
}
func expectTaskRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return model.ErrTaskConflict
	}
	return nil
}
func (d *Database) SetTaskDependencies(t model.ProjectTask, deps []string) (*model.ProjectTask, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ProjectTask, error) {
		if err := expectTaskRow(tx.Exec("UPDATE project_tasks SET revision=revision+1,updated_at=? WHERE project_id=? AND id=? AND generation=? AND revision=? AND state='draft'", now(), t.ProjectID, t.ID, t.Generation, t.Revision)); err != nil {
			return nil, err
		}
		if _, err := tx.Exec("DELETE FROM project_task_deps WHERE project_id=? AND task_id=?", t.ProjectID, t.ID); err != nil {
			return nil, err
		}
		if err := addDeps(tx, t.ProjectID, t.ID, deps); err != nil {
			return nil, err
		}
		return getTask(tx, t.ProjectID, t.ID)
	})
}

// ChangeTask serializes the decision with the durable assignment. The queue ID
// is the attempt ID, so a restart cannot claim an unrelated turn as its result.
func (d *Database) ChangeTask(c model.TaskChange) (*model.ProjectTask, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.ProjectTask, error) {
		t, b := c.After, c.Before
		if c.Worker != nil {
			w := c.Worker
			if w.ProjectID != b.ProjectID || w.RepoID == nil || *w.RepoID != b.RepoID || w.ParentThreadID == nil || *w.ParentThreadID != b.OwnerThreadID || !w.PinRuntime || w.WorkspaceMode != "worktree" || w.Role != "worker" || c.Input == nil || w.ID != c.Input.ThreadID {
				return nil, model.ErrTaskInvalid
			}
			if _, err := createThread(tx, *w); err != nil {
				return nil, err
			}
		}
		if t.ProjectID != b.ProjectID || t.ID != b.ID || t.Generation != b.Generation || t.RepoID != b.RepoID || t.OwnerThreadID != b.OwnerThreadID {
			return nil, model.ErrTaskInvalid
		}
		if b.BaseSHA != "" && (t.BaseSHA != b.BaseSHA || string(t.Spec) != string(b.Spec) || t.MaxFixRounds != b.MaxFixRounds) || b.WorkerThreadID != "" && t.WorkerThreadID != b.WorkerThreadID {
			return nil, model.ErrTaskInvalid
		}
		if err := validateTask(tx, t); err != nil {
			return nil, err
		}
		stamp := now()
		err := expectTaskRow(tx.Exec(`UPDATE project_tasks SET state=?,stage=?,revision=revision+1,updated_at=?,fix_round=?,max_fix_rounds=?,worker_thread_id=nullif(?,''),base_sha=?,head_sha=?,spec_json=?,blocked_reason=?
 WHERE project_id=? AND id=? AND generation=? AND revision=? AND state=? AND ifnull(owner_thread_id,'')=? AND ifnull(repo_id,'')=? AND ifnull(worker_thread_id,'')=?`,
			t.State, t.Stage, stamp, t.FixRound, t.MaxFixRounds, t.WorkerThreadID, t.BaseSHA, t.HeadSHA, string(t.Spec), t.BlockedReason, b.ProjectID, b.ID, b.Generation, b.Revision, b.State, b.OwnerThreadID, b.RepoID, b.WorkerThreadID))
		if err != nil {
			return nil, err
		}
		if a := c.Attempt; a != nil {
			if a.ThreadID != "" {
				if err := taskMember(tx, b.ProjectID, a.ThreadID, "worker"); err != nil {
					return nil, err
				}
			}
			if a.State == "reserved" {
				round := t.FixRound
				if t.Stage == "fix" {
					round++
				}
				_, err = tx.Exec(`INSERT INTO project_task_attempts(id,task_id,generation,stage,round,attempt,state,head_sha,started_at)
 SELECT ?,?,?,?,?,count(*)+1,'reserved',?,? FROM project_task_attempts WHERE task_id=? AND generation=? AND stage=? AND round=?`, a.ID, b.ID, b.Generation, t.Stage, round, t.HeadSHA, stamp, b.ID, b.Generation, t.Stage, round)
			} else {
				if a.Result == nil {
					a.Result = json.RawMessage("{}")
				}
				err = expectTaskRow(tx.Exec(`UPDATE project_task_attempts SET state=?,thread_id=nullif(?,''),check_id=coalesce(check_id,nullif(?,'')),head_sha=?,result_json=?,finished_at=CASE WHEN ?='running' THEN NULL ELSE ? END
 WHERE id=? AND task_id=? AND generation=? AND stage=? AND state IN ('reserved','running')`, a.State, a.ThreadID, a.CheckID, a.HeadSHA, string(a.Result), a.State, stamp, a.ID, b.ID, b.Generation, b.Stage))
			}
			if err != nil {
				return nil, err
			}
			if a.State != "running" && a.State != "reserved" {
				if _, err := tx.Exec("DELETE FROM queued_turns WHERE id=? AND thread_id=?", a.ID, a.ThreadID); err != nil {
					return nil, err
				}
			}
		}
		if q := c.Input; q != nil {
			if c.Attempt == nil || q.ThreadID != c.Attempt.ThreadID || q.ID != c.Attempt.ID || q.ProjectID != b.ProjectID || q.NotifyCoordinatorOnDone || c.Attempt.State != "running" {
				return nil, model.ErrTaskInvalid
			}
			q.CreatedAt = stamp
			if err := insertQueuedTurn(tx, *q, "[]"); err != nil {
				return nil, err
			}
		}
		return getTask(tx, b.ProjectID, b.ID)
	})
}

// TaskPeers deliberately includes other projects. Only the radar sees the
// inventory, and it redacts peer identities outside the requesting project.
func (d *Database) TaskPeers() ([]model.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.Thread, error) {
		var w model.Thread
		err := s.Scan(&w.ID, &w.ProjectID, &w.RepoPath, &w.Workdir, &w.CheckoutPath, &w.BranchName, &w.BaseBranch, &w.BaseSHA)
		return w, err
	}, `SELECT id,project_id,repo_path,workdir,checkout_path,branch_name,base_branch,base_sha FROM threads
 WHERE workspace_mode='worktree' AND role='worker' AND status!='resolved' AND worktree_cleaned=0 AND landed_head=''
 AND NOT EXISTS(SELECT 1 FROM project_task_attempts a WHERE a.thread_id=threads.id AND a.stage='independent_review' AND a.state NOT IN ('running','reserved'))
 ORDER BY id`)
}
