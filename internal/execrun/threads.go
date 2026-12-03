package execrun

import (
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

// runThreads tracks the target and its workers as assignments change during a run.
type runThreads struct {
	target       *model.Thread
	waitWorkers  bool
	byID         map[string]*model.Thread
	coordinators model.CoordinatorIndex
	before       map[string]bool
	touched      map[string]bool
}

func newRunThreads(target *model.Thread, threads []model.Thread, waitWorkers bool) *runThreads {
	r := &runThreads{target: target, waitWorkers: waitWorkers, before: make(map[string]bool), touched: make(map[string]bool)}
	r.refresh(threads)
	for i := range threads {
		if threads[i].Role == "worker" {
			r.before[threads[i].ID] = true
		}
	}
	return r
}

// After a gap in the event stream, a worker may have been adopted or deleted.
func (r *runThreads) refresh(threads []model.Thread) {
	r.byID = map[string]*model.Thread{r.target.ID: r.target}
	r.coordinators = model.IndexCoordinators(threads)
	for i := range threads {
		r.byID[threads[i].ID] = &threads[i]
	}
}

// handle updates the ownership index even for events outside this run. Only events
// from the target or its workers reach the output or trigger an activity poll.
func (r *runThreads) handle(ev model.Event, emit func(model.Event, *model.Thread)) bool {
	if project, _ := ev.Data["project_id"].(string); project != "" && project != r.target.ProjectID {
		return false
	}
	threadID, _ := ev.Data["thread_id"].(string)
	switch ev.Type {
	case "thread.created", "thread.updated":
		t, ok := decodeEventThread(ev.Data["thread"])
		if !ok {
			return false
		}
		threadID = t.ID
		r.byID[t.ID] = &t
		if t.Role == "coordinator" {
			r.coordinators[t.ID] = &t
		}
	case "thread.deleted":
		delete(r.byID, threadID)
		delete(r.coordinators, threadID)
		return false
	}

	t := r.byID[threadID]
	if t == nil {
		return false
	}
	if t.ID != r.target.ID {
		if !r.waitWorkers || t.Role != "worker" {
			return false
		}
		if owner := r.coordinators.Owner(*t); owner == nil || owner.ID != r.target.ID {
			return false
		}
		switch ev.Type {
		case "thread.created", "thread.updated", "message.tool", "message.done":
			r.touched[t.ID] = true
		}
	}

	emit(ev, t)
	switch ev.Type {
	case "message.done", "thread.updated", "thread.created", "queue.updated", "message.created":
		return true
	}
	return false
}

func (r *runThreads) workerSummaries(threads []model.Thread) []WorkerSummary {
	summaries := make([]WorkerSummary, 0)
	coordinators := model.IndexCoordinators(threads)
	for _, t := range threads {
		if t.Role != "worker" {
			continue
		}
		if owner := coordinators.Owner(t); owner == nil || owner.ID != r.target.ID {
			continue
		}
		createdInRun := !r.before[t.ID]
		if !createdInRun && !r.touched[t.ID] {
			continue
		}
		pending := ""
		if t.PendingRequest != nil && t.PendingRequest.Status == "pending" {
			pending = t.PendingRequest.Question
		}
		summaries = append(summaries, WorkerSummary{
			ThreadID:       t.ID,
			Title:          t.Title,
			Status:         t.Status,
			Driver:         t.Driver,
			Model:          t.Model,
			WorkspaceMode:  t.WorkspaceMode,
			BranchName:     t.BranchName,
			LastSummary:    t.LastSummary,
			PendingRequest: pending,
			CreatedInRun:   createdInRun,
		})
	}
	slices.SortFunc(summaries, func(a, b WorkerSummary) int {
		if a.CreatedInRun != b.CreatedInRun {
			if a.CreatedInRun {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ThreadID, b.ThreadID)
	})
	return summaries
}
