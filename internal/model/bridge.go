package model

import "slices"

const BridgeWireVersion = 1

type BridgePolicy struct {
	ProjectAllowlist  []string `json:"project_allowlist,omitempty"`
	MaxTurns          int      `json:"max_turns,omitempty"`
	AllowUnrestricted bool     `json:"allow_unrestricted,omitempty"`
}
type BridgeDriverCapability struct {
	// Canonical model ID -> effort -> exact model ID from the runner catalog.
	EffortModels      map[string]map[string]string `json:"effort_models,omitempty"`
	PersistentSession bool                         `json:"persistent_session,omitempty"`
	Name              string                       `json:"name"`
	Version           string                       `json:"version"`
	LoggedIn          bool                         `json:"logged_in"`
	Models            []string                     `json:"models"`
	Efforts           []string                     `json:"efforts"`
}
type BridgeCapabilities struct {
	SupportsTurnIdentity   bool                     `json:"turn_identity,omitempty"`
	SupportsCoordinator    bool                     `json:"coordinator,omitempty"`
	SupportsBwrapSandbox   bool                     `json:"bwrap_sandbox,omitempty"`
	SupportsExecPolicy     bool                     `json:"exec_policy,omitempty"`
	OS                     string                   `json:"os"`
	Arch                   string                   `json:"arch"`
	MaxConcurrentTurns     int                      `json:"max_concurrent_turns"`
	SupportsLocalWorkspace bool                     `json:"supports_local_workspace,omitempty"`
	SupportsNativeSteer    bool                     `json:"supports_native_steer"`
	Drivers                []BridgeDriverCapability `json:"drivers"`
}

// A sandbox must opt in separately for each driver's session store.
func (c BridgeCapabilities) CanResume(driver string) bool {
	if !c.SupportsBwrapSandbox {
		return true
	}
	for _, d := range c.Drivers {
		if d.Name == driver {
			return d.PersistentSession
		}
	}
	return false
}

func (c BridgeCapabilities) Supports(driver, modelName, effort string) bool {
	_, _, ok := c.Runtime(driver, modelName, effort)
	return ok
}

// Runtime validates the exact pair that will be put on the wire. A canonical
// ID selects the group, while a noncanonical variant fixes its effort.
func (c BridgeCapabilities) Runtime(driver, modelName, effort string) (string, string, bool) {
	for _, d := range c.Drivers {
		if d.Name != driver || !d.LoggedIn {
			continue
		}
		if driver == "agy" && modelName != "" {
			if !slices.Contains(d.Models, modelName) {
				var canonical, tier string
				for group, variants := range d.EffortModels {
					for level, id := range variants {
						if id != modelName {
							continue
						}
						if canonical != "" || group == "" || level == "" || effort != "" && effort != level {
							return "", "", false
						}
						canonical, tier = group, level
					}
				}
				if canonical == "" {
					return "", "", false
				}
				modelName, effort = canonical, tier
			}
			if variants, ok := d.EffortModels[modelName]; ok && effort != "" && variants[effort] == "" {
				return "", "", false
			}
		}
		if (modelName == "" || slices.Contains(d.Models, modelName)) && (effort == "" || slices.Contains(d.Efforts, effort)) {
			return modelName, effort, true
		}
		return "", "", false
	}
	return "", "", false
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
	ThreadID  string `json:"thread_id"`
	BridgeID  string `json:"bridge_id"`
	UpdatedAt string `json:"updated_at"`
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
