package model

import (
	"errors"
	"slices"
)

const BridgeWireVersion = 1

var ErrBridgeSync = errors.New("bridge worker is not synced; reconcile before landing or reassigning")

type BridgePolicy struct {
	ProjectAllowlist  []string `json:"project_allowlist,omitempty"`
	MaxTurns          int      `json:"max_turns,omitempty"`
	AllowUnrestricted bool     `json:"allow_unrestricted,omitempty"`
}
type BridgeDriverCapability struct {
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	LoggedIn bool     `json:"logged_in"`
	Models   []string `json:"models"`
	Efforts  []string `json:"efforts"`
}
type BridgeCapabilities struct {
	OS                     string                   `json:"os"`
	Arch                   string                   `json:"arch"`
	MaxConcurrentTurns     int                      `json:"max_concurrent_turns"`
	SupportsLocalWorkspace bool                     `json:"supports_local_workspace,omitempty"`
	SupportsGitSync        bool                     `json:"supports_git_sync"`
	SupportsNativeSteer    bool                     `json:"supports_native_steer"`
	Drivers                []BridgeDriverCapability `json:"drivers"`
}

func (c BridgeCapabilities) Supports(driver, modelName, effort string) bool {
	for _, d := range c.Drivers {
		if d.Name == driver && d.LoggedIn && (modelName == "" || slices.Contains(d.Models, modelName)) && (effort == "" || slices.Contains(d.Efforts, effort)) {
			return true
		}
	}
	return false
}

type AgentBridge struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Mode          string             `json:"mode"`
	PublicKeyB64  string             `json:"public_key_b64"`
	WireVersion   int                `json:"wire_version"`
	ClientVersion string             `json:"client_version"`
	Labels        []string           `json:"labels"`
	Capabilities  BridgeCapabilities `json:"capabilities"`
	Policy        BridgePolicy       `json:"policy"`
	Ephemeral     bool               `json:"ephemeral"`
	ConnEpoch     int64              `json:"conn_epoch"`
	Status        string             `json:"status"`
	LastSeenAt    string             `json:"last_seen_at"`
	LastError     string             `json:"last_error"`
	CreatedBy     string             `json:"created_by"`
	CreatedAt     string             `json:"created_at"`
	UpdatedAt     string             `json:"updated_at"`
	RevokedAt     string             `json:"revoked_at"`
}
type BridgePairing struct {
	Name        string       `json:"name"`
	AllowedMode string       `json:"mode"`
	Ephemeral   bool         `json:"ephemeral"`
	Policy      BridgePolicy `json:"policy"`
	CreatedBy   string       `json:"-"`
}
type BridgeWorker struct {
	ThreadID     string `json:"thread_id"`
	BridgeID     string `json:"bridge_id"`
	SyncState    string `json:"sync_state"`
	LastHeadSHA  string `json:"last_head_sha"`
	LastSnapshot string `json:"last_snapshot"`
	UpdatedAt    string `json:"updated_at"`
}
type BridgeControl struct {
	ID       string `json:"control_id"`
	TurnID   string `json:"turn_id"`
	BridgeID string `json:"-"`
	Kind     string `json:"kind"`
	QueueID  string `json:"queue_id,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
	Reason   string `json:"reason,omitempty"`
}
