package model

import "errors"

var ErrInvalidHandle = errors.New("invalid Coordinator handle")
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

type CoordinatorDirectory struct {
	Project      DirectoryProject   `json:"project"`
	Coordinators []CoordinatorEntry `json:"coordinators"`
}

type AddressError struct {
	Code       string             `json:"code"`
	Detail     string             `json:"error"`
	Candidates []CoordinatorEntry `json:"candidates,omitempty"`
}

func (e *AddressError) Error() string { return e.Detail }
