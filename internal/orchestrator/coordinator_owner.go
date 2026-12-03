package orchestrator

import "github.com/lyu-xg/terrace/internal/model"

// workerOwner also handles workers created before parent IDs were recorded.
func (o *Orchestrator) workerOwner(worker model.Thread) (*model.Thread, error) {
	if worker.ParentThreadID != nil {
		parent, err := o.store.GetThread(*worker.ParentThreadID)
		if err != nil {
			return nil, err
		}
		if parent != nil && parent.Role == "coordinator" && parent.ProjectID == worker.ProjectID {
			return parent, nil
		}
	}
	return o.store.GetCoordinatorThread(worker.ProjectID)
}
