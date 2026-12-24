package server

import (
	"maps"
	"slices"

	"github.com/lyu-xg/terrace/internal/model"
)

func blindThread(t model.Thread, label string) model.Thread {
	t.Title = label
	t.Driver, t.Model, t.Effort, t.BridgeID = "", "", "", ""
	t.RemoteSessionID, t.LastSummary, t.RuntimeNotice = "", "", nil
	t.ContextWindow = 0
	t.SetContextPressure(0)
	return t
}

func blindMessage(m model.Message, label string) model.Message {
	m.AuthorLabel = ""
	if m.Role == "assistant" {
		m.AuthorLabel = label
	}
	// Driver usage is an open-ended map and can include nested model metadata.
	// The comparison exposes normalized token counts separately.
	m.Usage, m.RuntimeNotice = nil, nil
	if m.ReplyTo != nil {
		m.ReplyTo = m.ReplyTo.Clone()
		m.ReplyTo.AuthorLabel = ""
	}
	return m
}

func blindQueued(q model.PublicQueuedTurn) model.PublicQueuedTurn {
	q.Driver, q.Model, q.Effort, q.AuthorLabel = "", "", "", ""
	if q.ReplyTo != nil {
		q.ReplyTo = q.ReplyTo.Clone()
		q.ReplyTo.AuthorLabel = ""
	}
	return q
}

func maskRecent(threads []model.RecentThread, labels map[string]string) {
	for i, t := range threads {
		if label := labels[t.ID]; label != "" {
			threads[i].Title, threads[i].LastSummary = label, ""
		}
	}
}

func (s *Server) maskThreadList(project string, threads []model.Thread) error {
	labels, err := s.orch.BlindComparisonLabels(project, "")
	if err != nil {
		return err
	}
	for i, t := range threads {
		if label := labels[t.ID]; label != "" {
			threads[i] = blindThread(t, label)
		}
	}
	return nil
}

// browserThreadData projects a single thread's HTTP response or event. Never
// mutate the shared event bus, replay buffer, or orchestrator's live objects.
// Deltas and other events without thread/message metadata need no DB read.
func (s *Server) browserThreadData(id string, data response) (response, error) {
	if id == "" {
		switch t := data["thread"].(type) {
		case model.Thread:
			id = t.ID
		case *model.Thread:
			if t != nil {
				id = t.ID
			}
		case threadView:
			id = t.ID
		default:
			if data["message"] == nil && data["queue"] == nil {
				return data, nil
			}
			id, _ = data["thread_id"].(string)
		}
	}
	if id == "" {
		return data, nil
	}
	labels, err := s.orch.BlindComparisonLabels("", id)
	if err != nil {
		return nil, err
	}
	label := labels[id]
	if label == "" {
		return data, nil
	}
	out := maps.Clone(data)
	for k, v := range data {
		switch x := v.(type) {
		case model.Thread:
			out[k] = blindThread(x, label)
		case *model.Thread:
			if x != nil {
				out[k] = blindThread(*x, label)
			}
		case threadView:
			x.Thread = blindThread(x.Thread, label)
			out[k] = x
		case model.Message:
			out[k] = blindMessage(x, label)
		case *model.Message:
			if x != nil {
				out[k] = blindMessage(*x, label)
			}
		case []model.Message:
			items := slices.Clone(x)
			for i, m := range items {
				items[i] = blindMessage(m, label)
			}
			out[k] = items
		case model.PublicQueuedTurn:
			out[k] = blindQueued(x)
		case []model.PublicQueuedTurn:
			items := slices.Clone(x)
			for i, q := range items {
				items[i] = blindQueued(q)
			}
			out[k] = items
		}
	}
	return out, nil
}
