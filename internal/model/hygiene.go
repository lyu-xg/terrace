package model

const HygieneListLimit = 200

type HygieneOptions struct {
	Policy       HygienePolicy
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
	Auto            bool            `json:"auto"`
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
	OpenRequest, Busy, Locked    bool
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

// DoneWorkerPolicy applies to manual scans as well as scheduled resolutions.
type DoneWorkerPolicy struct {
	Auto                   bool `json:"auto"`
	CooldownDays           int  `json:"cooldown_days"`
	IncludeWorktreeWorkers bool `json:"include_worktree_workers"`
	MaxPerRun              int  `json:"max_per_run"`
}

func DefaultDoneWorkerPolicy() DoneWorkerPolicy {
	return DoneWorkerPolicy{CooldownDays: 7, IncludeWorktreeWorkers: true, MaxPerRun: 50}
}

func (p DoneWorkerPolicy) Valid() bool {
	return p.CooldownDays >= 1 && p.CooldownDays <= 3650 && p.MaxPerRun >= 1 && p.MaxPerRun <= 10000
}

type DoneWorkerOverride struct {
	Auto                   *bool `json:"auto,omitempty"`
	CooldownDays           *int  `json:"cooldown_days,omitempty"`
	IncludeWorktreeWorkers *bool `json:"include_worktree_workers,omitempty"`
	MaxPerRun              *int  `json:"max_per_run,omitempty"`
}

type HygienePolicy struct {
	DoneWorkers DoneWorkerPolicy              `json:"done_workers"`
	Projects    map[string]DoneWorkerOverride `json:"projects,omitempty"`
}

func (h HygienePolicy) ForProject(id string) DoneWorkerPolicy {
	p, overrides := h.DoneWorkers, h.Projects[id]
	if overrides.Auto != nil {
		p.Auto = *overrides.Auto
	}
	if overrides.CooldownDays != nil {
		p.CooldownDays = *overrides.CooldownDays
	}
	if overrides.IncludeWorktreeWorkers != nil {
		p.IncludeWorktreeWorkers = *overrides.IncludeWorktreeWorkers
	}
	if overrides.MaxPerRun != nil {
		p.MaxPerRun = *overrides.MaxPerRun
	}
	return p
}

type HygieneGuard struct {
	ProjectID string
	Candidate HygieneCandidate
	Policy    DoneWorkerPolicy
}

type HygieneSkip string

func (s HygieneSkip) Error() string { return string(s) }

// These checks are repeated in the transaction that writes the resolution.
func (c HygieneCandidate) Skip(p DoneWorkerPolicy) string {
	switch {
	case c.OpenRequest:
		return "open_request"
	case c.Busy:
		return "active_turn"
	case c.Locked:
		return "locked"
	case c.ActivityAgeDays < float64(p.CooldownDays):
		return "cooldown"
	case c.Workspace == "worktree" && !p.IncludeWorktreeWorkers:
		return "worktree_excluded"
	case c.Workspace != "shared" && c.Workspace != "worktree":
		return "dirty_worktree"
	}
	return ""
}

type DoneWorkerDecision struct {
	ProjectID       string  `json:"project_id"`
	ThreadID        string  `json:"thread_id"`
	Workspace       string  `json:"workspace"`
	Note            string  `json:"note,omitempty"`
	ActivityAgeDays float64 `json:"activity_age_days"`
	Decision        string  `json:"decision"`
	Reason          string  `json:"reason"`
}

type DoneWorkerReport struct {
	DryRun          bool                 `json:"dry_run"`
	Eligible        int                  `json:"eligible"`
	Resolved        int                  `json:"resolved"`
	SkippedByReason map[string]int       `json:"skipped_by_reason"`
	Workers         []DoneWorkerDecision `json:"workers"`
}
