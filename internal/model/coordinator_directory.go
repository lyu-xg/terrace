package model

import "errors"

var ErrInvalidHandle = errors.New("invalid Coordinator handle")

const MaxCharterLength = 200

var ErrInvalidCharter = errors.New("Coordinator charter must fit on one line of at most 200 characters")
var ErrHandleTaken = errors.New("Coordinator handle is already used or retired in this project")

type DirectoryProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CoordinatorEntry includes only directory metadata suitable for peer discovery.
type CoordinatorEntry struct {
	ThreadID     string `json:"thread_id"`
	ProjectID    string `json:"project_id"`
	Title        string `json:"title"`
	Handle       string `json:"handle"`
	Address      string `json:"address"`
	IsDefault    bool   `json:"is_default"`
	ChannelBound bool   `json:"channel_bound"`
	Status       string `json:"status"`
}

type DirectoryCoordinator struct {
	CoordinatorEntry
	Charter      string           `json:"charter"`
	Current      string           `json:"current"`
	LastActiveAt *string          `json:"last_active_at"`
	Workers      DirectoryWorkers `json:"workers"`
}

type DirectoryWorkers struct {
	Count  int      `json:"count"`
	Titles []string `json:"titles"`
}

type PeerProject struct {
	DirectoryProject
	Description string `json:"description"`
}

type CoordinatorDirectory struct {
	OmittedResolvedCount int                    `json:"omitted_resolved_count,omitempty"`
	Project              DirectoryProject       `json:"project"`
	Coordinators         []DirectoryCoordinator `json:"coordinators"`
}

type AddressError struct {
	Code       string             `json:"code"`
	Detail     string             `json:"error"`
	Candidates []CoordinatorEntry `json:"candidates,omitempty"`
}

func (e *AddressError) Error() string { return e.Detail }
