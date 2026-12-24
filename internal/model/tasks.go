package model

import (
	"encoding/json"
	"errors"
)

var ErrTaskConflict = errors.New("task revision or execution state changed")
var ErrTaskInvalid = errors.New("invalid task or dependency")

type ProjectTask struct {
	ID             string          `json:"id"`
	ProjectID      string          `json:"project_id"`
	OwnerThreadID  string          `json:"owner_thread_id"`
	RepoID         string          `json:"repo_id"`
	Title          string          `json:"title"`
	Brief          string          `json:"brief"`
	State          string          `json:"state"`
	Stage          string          `json:"stage"`
	Generation     int             `json:"generation"`
	Revision       int             `json:"revision"`
	FixRound       int             `json:"fix_round"`
	MaxFixRounds   int             `json:"max_fix_rounds"`
	WorkerThreadID string          `json:"worker_thread_id"`
	BaseSHA        string          `json:"base_sha"`
	HeadSHA        string          `json:"head_sha"`
	Spec           json.RawMessage `json:"spec"`
	Cause          *RoutingCause   `json:"-"`
	BlockedReason  string          `json:"blocked_reason"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
	Requires       []string        `json:"requires"`
	Pending        []string        `json:"pending"`
	Attempts       []TaskAttempt   `json:"attempts"`
}
type TaskAttempt struct {
	ID         string          `json:"id"`
	TaskID     string          `json:"task_id"`
	Generation int             `json:"generation"`
	Stage      string          `json:"stage"`
	Round      int             `json:"round"`
	Attempt    int             `json:"attempt"`
	State      string          `json:"state"`
	ThreadID   string          `json:"thread_id"`
	MessageID  string          `json:"message_id"`
	CheckID    string          `json:"check_id"`
	HeadSHA    string          `json:"head_sha"`
	Result     json.RawMessage `json:"result"`
	StartedAt  string          `json:"started_at"`
	FinishedAt string          `json:"finished_at"`
	TurnOK     bool            `json:"turn_ok"`
	Message    string          `json:"-"`
	Missing    bool            `json:"missing"`
}

// TaskChange commits the next state and its optional attempt mutation together.
type TaskChange struct {
	Before  ProjectTask
	After   ProjectTask
	Attempt *TaskAttempt
	Worker  *Thread
	Input   *QueuedTurn
}

type TaskStore interface {
	CreateProjectTask(ProjectTask) (*ProjectTask, error)
	GetProjectTask(project, id string) (*ProjectTask, error)
	ListProjectTasks(project string) ([]ProjectTask, error)
	RunnableTasks() ([]ProjectTask, error)
	ChangeTask(TaskChange) (*ProjectTask, error)
	TaskForWorker(id string) (*ProjectTask, error)
	TaskPeers() ([]Thread, error)
}
