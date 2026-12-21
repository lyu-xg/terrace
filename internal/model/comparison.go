package model

import "errors"

var (
	ErrComparisonInvalid  = errors.New("invalid comparison")
	ErrComparisonNotFound = errors.New("comparison not found")
	ErrComparisonState    = errors.New("invalid comparison state for this action")
	ErrComparisonWinner   = errors.New("winner_candidate_id must be a candidate in this comparison or none")
)

// ComparisonSnapshot also freezes routing for recovery of the group report.
type ComparisonSnapshot struct {
	Context string         `json:"context"`
	Origin  *ChannelOrigin `json:"origin,omitempty"`
	Cause   *RoutingCause  `json:"cause,omitempty"`
}

type WorkerComparison struct {
	ID                string                `json:"comparison_id"`
	ProjectID         string                `json:"project_id"`
	ParentThreadID    string                `json:"parent_thread_id"`
	Title             string                `json:"title"`
	Prompt            string                `json:"prompt,omitempty"`
	Mode              string                `json:"mode"`
	AccessMode        string                `json:"access_mode"`
	RepoID            string                `json:"repo_id"`
	Subdir            string                `json:"subdir"`
	BaseSHA           string                `json:"base_sha"`
	Snapshot          ComparisonSnapshot    `json:"-"`
	Blind             bool                  `json:"blind"`
	RevealedAt        string                `json:"revealed_at"`
	Status            string                `json:"status"`
	WinnerCandidateID string                `json:"winner_candidate_id"`
	WinnerLabel       string                `json:"winner_label"`
	ResolutionSummary string                `json:"resolution_summary,omitempty"`
	NotifiedAt        string                `json:"notified_at"`
	CreatedAt         string                `json:"created_at"`
	UpdatedAt         string                `json:"updated_at"`
	ResolvedAt        string                `json:"resolved_at"`
	Candidates        []ComparisonCandidate `json:"candidates"`
}

type ComparisonCandidate struct {
	ID             string  `json:"candidate_id"`
	ThreadID       string  `json:"thread_id"`
	SlotIndex      int     `json:"slot_index"`
	BlindLabel     string  `json:"blind_label"`
	Driver         string  `json:"driver,omitempty"`
	Model          string  `json:"model,omitempty"`
	Effort         string  `json:"effort,omitempty"`
	BridgeID       string  `json:"bridge_id,omitempty"`
	Bridge         string  `json:"bridge,omitempty"`
	Status         string  `json:"status"`
	FinishedAt     string  `json:"finished_at"`
	CreatedAt      string  `json:"created_at"`
	FinalMessageID string  `json:"final_message_id,omitempty"`
	RawOutput      *string `json:"raw_output,omitempty"`
	ComparisonMetrics
}

// ComparisonNotice omits the runtime objects in thread notices. A pinned
// candidate cannot switch, and nested model identities would break blind review.
type ComparisonNotice struct {
	Reason           string `json:"reason"`
	WorkspaceChanged bool   `json:"workspace_changed,omitempty"`
}

type ComparisonMetrics struct {
	InputTokens         int64             `json:"input_tokens"`
	OutputTokens        int64             `json:"output_tokens"`
	CacheReadTokens     int64             `json:"cache_read_tokens"`
	CacheCreationTokens int64             `json:"cache_creation_tokens"`
	CostUSD             float64           `json:"cost_usd"`
	WorkedMS            int64             `json:"worked_ms"`
	RuntimeNotice       *ComparisonNotice `json:"runtime_notice,omitempty"`
}
