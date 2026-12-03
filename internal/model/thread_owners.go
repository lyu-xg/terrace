package model

// CoordinatorIndex contains one project's Coordinators by ID. The empty key
// points to the default Coordinator, which owns workers without a valid parent.
type CoordinatorIndex map[string]*Thread

// IndexCoordinators builds an index from the threads of one project.
func IndexCoordinators(threads []Thread) CoordinatorIndex {
	index := CoordinatorIndex{}
	var sole *Thread
	for i := range threads {
		t := &threads[i]
		if t.Role != "coordinator" {
			continue
		}
		index[t.ID] = t
		sole = t
		if t.IsDefault {
			index[""] = t
		}
	}
	// The single Coordinator returned by an older server has no is_default field.
	if len(index) == 1 {
		index[""] = sole
	}
	return index
}

// Owner returns the effective owner, including for a worker with a stale parent ID.
func (index CoordinatorIndex) Owner(worker Thread) *Thread {
	if worker.ParentThreadID != nil {
		if t := index[*worker.ParentThreadID]; t != nil {
			return t
		}
	}
	return index[""]
}
