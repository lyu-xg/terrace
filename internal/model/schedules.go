package model

import (
	"errors"
	"strings"
	"time"
)

type ScheduledKind string

const (
	ScheduledBrief   ScheduledKind = "svp"
	ProjectHeartbeat ScheduledKind = "heartbeat"
)

func IsHeartbeatThread(id string) bool { return strings.HasPrefix(id, "thr_heartbeat_") }

// ValidHeartbeat checks the complete execution profile, including the request
// decoded by a detached supervisor. No authority is inferred from a prompt.
func (r TurnRequest) ValidHeartbeat() bool {
	return r.Scheduled == ProjectHeartbeat && IsHeartbeatThread(r.ThreadID) &&
		r.ScheduledCause.ScheduledRoot() && r.Role == "worker" && r.ProjectID != "" &&
		r.ReadOnly && r.PinRuntime && !r.UnrestrictedMode && !r.Compact &&
		!r.SVP && !r.ScheduledBrief && !r.CanForwardAsk && !r.FederationTools &&
		!r.ChannelBound && !r.ExternalReadOnly && r.MCPToken == "" && r.HubSock == "" &&
		len(r.MCPBridgeCmd) == 0 && r.Workdir == "" && r.RemoteSessionID == "" &&
		r.ExtraDirs == nil && r.Attachments == nil && r.TurnContext == ""
}

func (c *RoutingCause) ScheduledRoot() bool {
	return c != nil && strings.HasPrefix(c.RootID, "cause_") && len(c.RootID) >= len("cause_")+26 &&
		strings.Trim(c.RootID[len("cause_"):], "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == "" &&
		c.SameCause(&RoutingCause{RootID: c.RootID, ApprovalFloor: ApprovalFloorScheduled}) &&
		c.SuppressesAutoApproval() && c.RestrictsUnrestricted()
}

var (
	ErrScheduleInvalid  = errors.New("invalid schedule")
	ErrScheduleConflict = errors.New("schedule changed or busy")
	ErrScheduleMissing  = errors.New("schedule not found")
)

type ScheduleConfig struct {
	Name     string  `json:"name"`
	Enabled  bool    `json:"enabled"`
	Trigger  string  `json:"trigger_kind"`
	Interval *int    `json:"interval_seconds"`
	Event    *string `json:"event_kind"`
	Driver   string  `json:"driver"`
	Model    string  `json:"model"`
}

func (c ScheduleConfig) Valid() bool {
	if strings.TrimSpace(c.Name) == "" || len(c.Name) > 120 || (c.Driver == "") != (c.Model == "") || len(c.Model) > 128 || strings.ContainsAny(c.Model, " \t\r\n\x00") || strings.HasPrefix(c.Model, "-") {
		return false
	}
	switch c.Driver {
	case "", "codex", "claude", "pi":
	default:
		return false
	}
	if c.Trigger == "interval" {
		return c.Interval != nil && *c.Interval >= 300 && *c.Interval <= 604800 && c.Event == nil
	}
	if c.Trigger == "event" && c.Interval == nil && c.Event != nil {
		switch *c.Event {
		case "task.blocked", "task.ready_to_land", "request.opened", "guardrail.tripped", "check.failed":
			return true
		}
	}
	return false
}

type Schedule struct {
	ScheduleConfig
	ID          string              `json:"id"`
	ProjectID   string              `json:"project_id"`
	Revision    int                 `json:"revision"`
	NextDue     string              `json:"next_due_at"`
	Pending     bool                `json:"pending"`
	LastStatus  string              `json:"last_status"`
	LastError   string              `json:"last_error"`
	Fingerprint string              `json:"-"`
	Observed    string              `json:"-"`
	Previous    []HeartbeatEvidence `json:"-"`
}
type HeartbeatEvidence struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	State string `json:"state"`
}

// HeartbeatSummary is also the overview fallback after the alert run expires.
func HeartbeatSummary(evidence []HeartbeatEvidence) string {
	var labels []string
	for _, e := range evidence[:min(3, len(evidence))] {
		labels = append(labels, e.Kind+" "+e.ID)
	}
	text := []rune(strings.Join(labels, ", "))
	return string(text[:min(len(text), 180)])
}

type ScheduleRun struct {
	ProjectID   string              `json:"-"`
	ID          string              `json:"id"`
	ScheduleID  string              `json:"schedule_id"`
	Revision    int                 `json:"schedule_revision"`
	Key         string              `json:"occurrence_key"`
	State       string              `json:"state"`
	Started     string              `json:"started_at"`
	Finished    string              `json:"finished_at"`
	Summary     string              `json:"summary"`
	Error       string              `json:"error"`
	ThreadID    string              `json:"-"`
	MessageID   string              `json:"-"`
	Cause       *RoutingCause       `json:"-"`
	Fingerprint string              `json:"-"`
	Snapshot    []HeartbeatEvidence `json:"-"`
	Delta       bool                `json:"-"`
}

type ScheduleStore interface {
	Schedules(string) ([]Schedule, error)
	Schedule(string, string) (*Schedule, error)
	SaveSchedule(string, string, int, ScheduleConfig, time.Time) (*Schedule, error)
	DeleteSchedule(string, string, int) error
	ScheduleRuns(string, string) ([]ScheduleRun, error)
	ActiveSchedules() ([]ScheduleRun, error)
	ClaimSchedule(Schedule, time.Time, bool) (*ScheduleRun, error)
	FinishSchedule(ScheduleRun, string, string, string, time.Time) error
	AllocateHeartbeat(Schedule, ScheduleRun) (*Thread, error)
	HeartbeatThread(string) (*Thread, error)
	ValidateHeartbeat(string, string, int, *RoutingCause) error
}

type HeartbeatAlert struct{ ID, ProjectID, ThreadID, Summary string }
