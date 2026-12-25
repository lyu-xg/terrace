package model

// TaskPlanProgress summarizes a running thread's checklist progress.
type TaskPlanProgress struct {
	Done        int    `json:"done"`
	Total       int    `json:"total"`
	CurrentStep string `json:"current_step,omitempty"`
}

// OverviewNeedsYouItem describes one open user-owned request waiting for action.
type OverviewNeedsYouItem struct {
	ProjectID         string    `json:"project_id"`
	ProjectName       string    `json:"project_name"`
	ProjectThemeColor string    `json:"project_theme_color,omitempty"`
	ThreadID          string    `json:"thread_id"`
	ThreadTitle       string    `json:"thread_title"`
	ThreadRole        string    `json:"thread_role"`
	ThreadIsDefault   bool      `json:"thread_is_default,omitempty"`
	RequestID         string    `json:"request_id"`
	Kind              string    `json:"kind"`
	Action            string    `json:"action,omitempty"`
	Question          string    `json:"question"`
	SourceMessageID   string    `json:"source_message_id,omitempty"`
	CreatedAt         string    `json:"created_at"`
	Approval          *Approval `json:"approval,omitempty"`
}

// OverviewRunningItem describes one currently running thread across projects.
type OverviewRunningItem struct {
	ProjectID         string            `json:"project_id"`
	ProjectName       string            `json:"project_name"`
	ProjectThemeColor string            `json:"project_theme_color,omitempty"`
	ThreadID          string            `json:"thread_id"`
	ThreadTitle       string            `json:"thread_title"`
	ThreadRole        string            `json:"thread_role"`
	ThreadIsDefault   bool              `json:"thread_is_default,omitempty"`
	Driver            string            `json:"driver"`
	Model             string            `json:"model"`
	CurrentTool       string            `json:"current_tool,omitempty"`
	LivePreview       string            `json:"live_preview,omitempty"`
	PlanProgress      *TaskPlanProgress `json:"plan_progress,omitempty"`
	UpdatedAt         string            `json:"updated_at"`
}

// OverviewRecentDoneItem describes a recently finished, errored, or interrupted worker thread.
type OverviewRecentDoneItem struct {
	ProjectID         string `json:"project_id"`
	ProjectName       string `json:"project_name"`
	ProjectThemeColor string `json:"project_theme_color,omitempty"`
	ThreadID          string `json:"thread_id"`
	ThreadTitle       string `json:"thread_title"`
	Status            string `json:"status"`
	LastSummary       string `json:"last_summary,omitempty"`
	UpdatedAt         string `json:"updated_at"`
}

// TasksOverviewCounts summarizes the item counts returned by GET /api/overview/tasks.
type TasksOverviewCounts struct {
	NeedsYou   int `json:"needs_you"`
	Running    int `json:"running"`
	RecentDone int `json:"recent_done"`
}

// TasksOverview is the cross-project snapshot returned by GET /api/overview/tasks.
type TasksOverview struct {
	Heartbeats []HeartbeatUpdate        `json:"heartbeats,omitempty"`
	NeedsYou   []OverviewNeedsYouItem   `json:"needs_you"`
	Running    []OverviewRunningItem    `json:"running"`
	RecentDone []OverviewRecentDoneItem `json:"recent_done"`
	Counts     TasksOverviewCounts      `json:"counts"`
}

// Only locally rendered changes reach the overview. Private thread IDs and
// the summarizer's output are never part of this projection.
type HeartbeatUpdate struct {
	Project string `json:"project"`
	Name    string `json:"name"`
	Summary string `json:"summary"`
	At      string `json:"at"`
}
