package model

import "time"

type Runtime struct {
	Driver string `json:"driver"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

type FallbackPolicy struct {
	Enabled  bool      `json:"enabled"`
	Runtimes []Runtime `json:"runtimes"`
}

// RuntimeNotice records a per-attempt decision. Thread.Driver and Model remain
// the user's selection throughout the switch.
type RuntimeNotice struct {
	Guardrail        *GuardTrip `json:"guardrail,omitempty"`
	WorkspaceChanged bool       `json:"workspace_changed,omitempty"`
	Retry            bool       `json:"retry,omitempty"`
	Limited          Runtime    `json:"limited"`
	Selected         *Runtime   `json:"selected,omitempty"`
	Until            time.Time  `json:"until"`
	Estimated        bool       `json:"estimated,omitempty"`
	Reason           string     `json:"reason"`
}
