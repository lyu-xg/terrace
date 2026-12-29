package model

// PushSubscription is one browser's Web Push subscription, owned by an SSO
// subject. Endpoint and keys are secrets: they are stored, never logged, and
// never returned by the API.
type PushSubscription struct {
	ID            string `json:"id"`
	Subject       string `json:"-"`
	Endpoint      string `json:"-"`
	P256dh        string `json:"-"`
	Auth          string `json:"-"`
	Label         string `json:"label"`
	Locale        string `json:"locale"`
	Service       string `json:"service"`
	CreatedAt     string `json:"created_at"`
	LastSeenAt    string `json:"last_seen_at"`
	LastSuccessAt string `json:"last_success_at"`
	Failures      int    `json:"failures"`
}

// NotifySettings is one subject's notification preferences.
type NotifySettings struct {
	Projects map[string]ProjectNotifySettings `json:"projects"`
}

type ProjectNotifySettings struct {
	Muted bool `json:"muted,omitempty"`
}

// PendingAsk is an open request that needs the user, joined with the names a
// notification shows.
type PendingAsk struct {
	RequestID   string
	ProjectID   string
	ProjectName string
	ThreadID    string
	ThreadTitle string
	Kind        string
	Ask         string
	CreatedAt   string
	HasChoices  bool
	// Approvals and choice cards have final text when raised. A worker's
	// question can still change until the report arrives.
	Settled bool
}

// Notification records one notification decision per subject and item, so a
// restart or retry never sends twice.
type Notification struct {
	ID         string
	Subject    string
	DedupeKey  string
	Kind       string
	ProjectID  string
	ThreadID   string
	RequestID  string
	Title      string
	Body       string
	State      string // pending | sent | suppressed | failed | resolved
	Reason     string
	Attempts   int
	CreatedAt  string
	SentAt     string
	OpenedAt   string
	ResolvedAt string
}
