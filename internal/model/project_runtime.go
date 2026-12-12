package model

import "errors"

var ErrRuntimeTargetsChanged = errors.New("project defaults changed since preview")

type ProjectRuntime struct {
	Role   string `json:"-"`
	Driver string `json:"driver"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

type RuntimeUpdate struct {
	Projects  []Project
	Unchanged int
}

type RuntimeTarget struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at"`
}

// Targets returns only the projects that would change, in project list order.
func (r ProjectRuntime) Targets(projects []Project) []RuntimeTarget {
	targets := make([]RuntimeTarget, 0)
	for _, p := range projects {
		driver, selected, effort := p.WorkerDriver, p.WorkerModel, p.WorkerEffort
		if r.Role == "coordinator" {
			driver, selected, effort = p.CoordinatorDriver, p.CoordinatorModel, p.CoordinatorEffort
		}
		if driver != r.Driver || selected != r.Model || effort != r.Effort {
			targets = append(targets, RuntimeTarget{p.ID, p.Name, p.UpdatedAt})
		}
	}
	return targets
}
