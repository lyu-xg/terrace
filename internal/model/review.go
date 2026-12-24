package model

// ThreadCheck records the outcome of one explicit check command against a commit.
type ThreadCheck struct {
	TaskAttemptID string `json:"-"`
	ID            string `json:"id"`
	ThreadID      string `json:"thread_id"`
	HeadSHA       string `json:"head_sha"`
	Command       string `json:"command"`
	Status        string `json:"status"`
	Summary       string `json:"summary"`
	LogTail       string `json:"log_tail"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at,omitempty"`
}
