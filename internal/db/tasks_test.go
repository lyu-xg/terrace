package db

import (
	"errors"
	"github.com/lyu-xg/terrace/internal/model"
	"testing"
)

func removeTaskMigration(t *testing.T, d *Database) {
	removeScheduleMigration(t, d)
	t.Helper()
	_, err := d.conn.Exec(`DROP TABLE project_task_deps; DROP TABLE project_task_attempts; DROP TABLE project_tasks;
 ALTER TABLE projects DROP COLUMN allow_pipeline_checks;
 ALTER TABLE projects DROP COLUMN allow_cooperative_readonly_review;
 ALTER TABLE projects DROP COLUMN allow_repository_pipelines;
 DELETE FROM schema_migrations WHERE version=53`)
	check(t, err)
}
func TestProjectTasksMigration(t *testing.T) {
	d := openTestDB(t)
	p, _ := createProject(t, d)
	removeTaskMigration(t, d)
	_, err := d.conn.Exec("CREATE TABLE project_task_attempts(broken)")
	check(t, err)
	if d.migrate() == nil {
		t.Fatal("migration conflict ignored")
	}
	var v int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&v))
	equal(t, v, 52)
	_, err = d.conn.Exec("DROP TABLE project_task_attempts")
	check(t, err)
	check(t, d.migrate())
	check(t, d.migrate())
	got, err := d.GetProject(p.ID)
	check(t, err)
	if got.AllowPipelineChecks || got.AllowCooperativeReadonlyReview || got.AllowRepositoryPipelines {
		t.Fatal("unsafe upgrade")
	}
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&v))
	equal(t, v, projectSchedulesVersion)
}
func TestTaskGraph(t *testing.T) {
	d := openTestDB(t)
	p, o := createProject(t, d)
	other, x := createProject(t, d)
	repos, err := d.ListProjectRepos(p.ID)
	check(t, err)
	task := model.ProjectTask{ProjectID: p.ID, OwnerThreadID: o.ID, RepoID: repos[0].ID, Spec: []byte("{}")}
	a, err := d.CreateProjectTask(task)
	check(t, err)
	task.Requires = []string{a.ID}
	b, err := d.CreateProjectTask(task)
	check(t, err)
	_, err = d.SetTaskDependencies(*a, []string{b.ID})
	if !errors.Is(err, model.ErrTaskInvalid) {
		t.Fatal(err)
	}
	task.OwnerThreadID = x.ID
	if _, err = d.CreateProjectTask(task); err == nil {
		t.Fatal("foreign owner")
	}
	task.ProjectID = other.ID
	if _, err = d.CreateProjectTask(task); err == nil {
		t.Fatal("foreign repo")
	}
	r, err := d.ListProjectRepos(other.ID)
	check(t, err)
	task.RepoID = r[0].ID
	if _, err = d.CreateProjectTask(task); err == nil {
		t.Fatal("foreign dependency")
	}
	c := model.TaskChange{Before: *a, After: *a}
	c.After.State = "cancelled"
	_, err = d.ChangeTask(c)
	check(t, err)
	if _, err = d.ChangeTask(c); !errors.Is(err, model.ErrTaskConflict) {
		t.Fatal(err)
	}
	b, err = d.GetProjectTask(p.ID, b.ID)
	check(t, err)
	equal(t, len(b.Pending), 1)
	_, err = d.DeleteProject(p.ID)
	check(t, err)
}

func TestTaskConcurrentDependenciesAndAttemptReceipts(t *testing.T) {
	d := openTestDB(t)
	p, owner := createProject(t, d)
	repos, err := d.ListProjectRepos(p.ID)
	check(t, err)
	newTask := func() model.ProjectTask {
		t.Helper()
		task, err := d.CreateProjectTask(model.ProjectTask{Title: "Change", Brief: "Implement", ProjectID: p.ID, OwnerThreadID: owner.ID, RepoID: repos[0].ID, Spec: []byte("{}")})
		check(t, err)
		return *task
	}
	a, b := newTask(), newTask()
	results := make(chan error, 2)
	for _, pair := range [][2]model.ProjectTask{{a, b}, {b, a}} {
		go func() { _, err := d.SetTaskDependencies(pair[0], []string{pair[1].ID}); results <- err }()
	}
	success := 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else if !errors.Is(err, model.ErrTaskInvalid) {
			t.Fatal(err)
		}
	}
	equal(t, success, 1)

	task := newTask()
	reserve := model.TaskChange{Before: task, After: task, Attempt: &model.TaskAttempt{ID: "stage_reservation", State: "reserved"}}
	reserve.After.State = "running"
	reserve.After.Stage = "implement"
	for range 2 {
		go func() { _, err := d.ChangeTask(reserve); results <- err }()
	}
	success = 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else if !errors.Is(err, model.ErrTaskConflict) {
			t.Fatal(err)
		}
	}
	equal(t, success, 1)
	current, err := d.GetProjectTask(p.ID, task.ID)
	check(t, err)
	equal(t, len(current.Attempts), 1)
	if _, err = d.SetTaskDependencies(*current, []string{a.ID}); !errors.Is(err, model.ErrTaskConflict) {
		t.Fatal(err)
	}

	other, _ := createProject(t, d)
	foreign, err := d.CreateThread(model.Thread{ProjectID: other.ID, Role: "worker"})
	check(t, err)
	attempt := current.Attempts[0]
	attempt.State = "running"
	attempt.ThreadID = foreign.ID
	linking := model.TaskChange{Before: *current, After: *current, Attempt: &attempt}
	if _, err = d.ChangeTask(linking); !errors.Is(err, model.ErrTaskInvalid) {
		t.Fatal("foreign worker", err)
	}
	local, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "worker"})
	check(t, err)
	attempt.ThreadID = local.ID
	linking.After.WorkerThreadID = local.ID
	current, err = d.ChangeTask(linking)
	check(t, err)
	msg, err := d.CreateMessage(model.Message{ThreadID: local.ID, Role: "assistant", Status: "done"}, nil)
	check(t, err)
	done := "done"
	check(t, d.UpdateMessage(msg.ID, model.MessagePatch{TaskAttemptID: attempt.ID, TaskTurnOK: true, Status: &done}))
	_, err = d.DeleteThread(local.ID)
	check(t, err)
	current, err = d.GetProjectTask(p.ID, task.ID)
	check(t, err)
	equal(t, current.Attempts[0].MessageID, msg.ID)
	equal(t, current.Attempts[0].Missing, true)
}

func TestTaskPeerInventoryAcrossProjects(t *testing.T) {
	d := openTestDB(t)
	for range 2 {
		p, _ := createProject(t, d)
		for range 66 {
			_, err := d.CreateThread(model.Thread{ProjectID: p.ID, Role: "worker", WorkspaceMode: "worktree"})
			check(t, err)
		}
	}
	peers, err := d.TaskPeers()
	check(t, err)
	equal(t, len(peers), 132)
}
