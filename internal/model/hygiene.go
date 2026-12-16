package model

const HygieneListLimit = 200

type HygieneOptions struct {
	ProjectID    string
	Titles, Keys bool
}

type HygieneReport struct {
	GeneratedAt       string           `json:"generated_at"`
	Instance          HygieneInstance  `json:"instance"`
	Projects          []HygieneProject `json:"projects"`
	ProjectsTruncated bool             `json:"projects_truncated,omitempty"`
}

type HygieneInstance struct {
	Version       string `json:"version"`
	Schema        int    `json:"schema"`
	DBBytes       int64  `json:"db_bytes"`
	WALBytes      int64  `json:"wal_bytes"`
	FreelistBytes int64  `json:"freelist_bytes"`
	BackupsBytes  int64  `json:"backups_bytes"`
}

type HygieneProject struct {
	ProjectID   string          `json:"project_id"`
	Title       string          `json:"title,omitempty"`
	Threads     []HygieneThread `json:"threads"`
	DoneWorkers HygieneWorkers  `json:"done_workers"`
	Turns7d     HygieneTurns    `json:"turns_7d"`
	Memory      HygieneMemory   `json:"memory"`
	// Private inputs to the read-only Git checks after releasing the SQLite snapshot.
	Candidates []HygieneCandidate `json:"-"`
}

type HygieneThread struct {
	ThreadID      string `json:"thread_id"`
	Title         string `json:"title,omitempty"`
	Role          string `json:"role"`
	Status        string `json:"status"`
	ContextTokens int    `json:"context_tokens"`
	ContextWindow int    `json:"context_window"`
	Pressure      string `json:"pressure"`
	Burn24h       int64  `json:"burn_24h"`
	ChannelBound  bool   `json:"channel_bound"`
}

type HygieneWorkers struct {
	Unresolved      int             `json:"unresolved"`
	Eligible        int             `json:"eligible"`
	SkippedByReason map[string]int  `json:"skipped_by_reason"`
	List            []HygieneWorker `json:"list"`
}

type HygieneWorker struct {
	ThreadID        string  `json:"thread_id"`
	Title           string  `json:"title,omitempty"`
	Workspace       string  `json:"workspace"`
	ActivityAgeDays float64 `json:"activity_age_days"`
	SkipReason      string  `json:"skip_reason,omitempty"`
}

type HygieneCandidate struct {
	HygieneWorker
	Repo, Checkout, Branch, Base string
	OpenRequest, Busy            bool
}

type HygieneTurns struct {
	Done        int `json:"done"`
	Error       int `json:"error"`
	Interrupted int `json:"interrupted"`
	Fallbacks   int `json:"fallbacks"`
	Retries     int `json:"retries"`
}

type HygieneMemory struct {
	Live          int            `json:"live"`
	Superseded    int            `json:"superseded"`
	Pinned        int            `json:"pinned"`
	Stale14d      int            `json:"stale_14d"`
	ByCategory    map[string]int `json:"by_category"`
	OpenProposals int            `json:"open_proposals"` // No proposal storage yet.
	Keys          []string       `json:"keys,omitempty"`
}
